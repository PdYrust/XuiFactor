package shim

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/PdYrust/XuiFactor/internal/shim/grpcpb"
)

type ProxyConfig struct {
	FrontendListen string
	BackendNetwork string
	BackendAddress string
	Snapshot       PolicySnapshot
}

type InboundTotal struct {
	InboundTag string
	Email      string
	RawUp      int64
	RawDown    int64
	ExtraUp    int64
	ExtraDown  int64
}

type Proxy struct {
	cfg      ProxyConfig
	frontLn  net.Listener
	frontSrv *grpc.Server

	beMu      sync.Mutex
	backendCC *grpc.ClientConn
	statsBE   grpcpb.StatsServiceClient
	handlerBE grpcpb.HandlerServiceClient
	routerBE  grpcpb.RoutingServiceClient

	mu                sync.RWMutex
	table             *CompiledTable
	factorer          *Factorer
	realRawLast       map[string]int64
	cumRaw            map[string]int64     // shimStatName -> cumulative raw bytes observed on current Xray instance
	cumRawAll         map[string]int64     // shimStatName -> lifetime raw bytes across Reset=true polls too
	cumExtra          map[string]int64     // realStatName -> cumulative extra bytes added on current Xray instance
	cumExtraByInbound map[pairKey][2]int64 // (email, tag) -> [extraUp, extraDown]
	lastReported      map[string]int64     // realStatName -> last returned value to 3x-ui

	closeOnce sync.Once
	closeErr  error
}

const maxGRPCMessageBytes = 64 << 20 // matches 3x-ui's maxStatsReplyBytes

func newFrontendServer(p *Proxy) *grpc.Server {
	srv := grpc.NewServer(
		grpc.ForceServerCodec(grpcpb.ServerCodec()),
		grpc.MaxRecvMsgSize(maxGRPCMessageBytes),
		grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			cc, err := p.ensureBackend(stream.Context())
			if err != nil {
				return status.Errorf(codes.Unavailable, "xray backend unavailable: %v", err)
			}
			return grpcpb.ProxyUnknownStream(stream, cc)
		}),
	)
	sp := &statsProxy{p: p}
	hp := &handlerProxy{p: p}
	rp := &routerProxy{p: p}
	grpcpb.RegisterStatsServiceServer(srv, sp)
	grpcpb.RegisterHandlerServiceServer(srv, hp)
	grpcpb.RegisterRoutingServiceServer(srv, rp)
	// Compatibility aliases matching xray-core's commander (v2ray.core.*).
	registerV2Aliases(srv, rp)
	return srv
}

func registerV2Aliases(srv *grpc.Server, rp *routerProxy) {
	rawUnary := func(fullMethod string) grpc.MethodHandler {
		return func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			cc, err := rp.p.ensureBackend(ctx)
			if err != nil {
				return nil, status.Errorf(codes.Unavailable, "xray backend unavailable: %v", err)
			}
			in := new(grpcpb.RawBytes)
			if err := dec(in); err != nil {
				return nil, err
			}
			out := new(grpcpb.RawBytes)
			if err := cc.Invoke(ctx, fullMethod, in, out); err != nil {
				return nil, err
			}
			return out, nil
		}
	}
	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "v2ray.core.app.router.command.RoutingService",
		HandlerType: (*grpcpb.RoutingServiceServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "TestRoute", Handler: rawUnary("/xray.app.router.command.RoutingService/TestRoute")},
			{MethodName: "GetBalancerInfo", Handler: rawUnary("/xray.app.router.command.RoutingService/GetBalancerInfo")},
			{MethodName: "OverrideBalancerTarget", Handler: rawUnary("/xray.app.router.command.RoutingService/OverrideBalancerTarget")},
			{MethodName: "AddRule", Handler: rawUnary("/xray.app.router.command.RoutingService/AddRule")},
			{MethodName: "RemoveRule", Handler: rawUnary("/xray.app.router.command.RoutingService/RemoveRule")},
			{MethodName: "ListRule", Handler: rawUnary("/xray.app.router.command.RoutingService/ListRule")},
		},
		Streams: []grpc.StreamDesc{
			{StreamName: "SubscribeRoutingStats", Handler: func(_ any, stream grpc.ServerStream) error {
				cc, err := rp.p.ensureBackend(stream.Context())
				if err != nil {
					return status.Errorf(codes.Unavailable, "xray backend unavailable: %v", err)
				}
				return grpcpb.ProxyUnknownStream(stream, cc)
			}, ServerStreams: true},
		},
	}, rp)
}

func StartProxy(_ context.Context, cfg ProxyConfig) (*Proxy, error) {
	if strings.TrimSpace(cfg.FrontendListen) == "" {
		return nil, errors.New("shim frontend listen address is required")
	}
	if strings.TrimSpace(cfg.BackendAddress) == "" {
		return nil, errors.New("shim backend address is required")
	}
	if cfg.BackendNetwork == "" {
		cfg.BackendNetwork = "tcp"
	}

	// Bind the frontend port immediately before the backend finishes booting
	// so 3x-ui never hits ECONNREFUSED during Xray startup.
	frontLn, err := net.Listen("tcp", cfg.FrontendListen)
	if err != nil {
		return nil, fmt.Errorf("listen shim frontend %s: %w", cfg.FrontendListen, err)
	}

	p := &Proxy{
		cfg:               cfg,
		frontLn:           frontLn,
		table:             Compile(cfg.Snapshot),
		factorer:          NewFactorer(),
		realRawLast:       make(map[string]int64),
		cumRaw:            make(map[string]int64),
		cumRawAll:         make(map[string]int64),
		cumExtra:          make(map[string]int64),
		cumExtraByInbound: make(map[pairKey][2]int64),
		lastReported:      make(map[string]int64),
	}

	p.frontSrv = newFrontendServer(p)
	go func() { _ = p.frontSrv.Serve(frontLn) }()
	return p, nil
}

func (p *Proxy) ensureBackend(ctx context.Context) (*grpc.ClientConn, error) {
	p.beMu.Lock()
	defer p.beMu.Unlock()
	if p.backendCC != nil {
		return p.backendCC, nil
	}
	timeout := 10 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < timeout {
			timeout = rem
		}
	}
	cc, err := dialBackendWithRetry(ctx, p.cfg.BackendNetwork, p.cfg.BackendAddress, timeout)
	if err != nil {
		return nil, err
	}
	p.backendCC = cc
	p.statsBE = grpcpb.NewStatsServiceClient(cc)
	p.handlerBE = grpcpb.NewHandlerServiceClient(cc)
	p.routerBE = grpcpb.NewRoutingServiceClient(cc)
	return cc, nil
}

func (p *Proxy) clients(ctx context.Context) (grpcpb.StatsServiceClient, grpcpb.HandlerServiceClient, grpcpb.RoutingServiceClient, error) {
	if _, err := p.ensureBackend(ctx); err != nil {
		return nil, nil, nil, err
	}
	p.beMu.Lock()
	s, h, r := p.statsBE, p.handlerBE, p.routerBE
	p.beMu.Unlock()
	return s, h, r, nil
}

// ReconcileBackendUsers live-relabels existing users inside the running Xray
// instance via ListInbounds + GetInboundUsers + RemoveUser + AddUser whenever
// the policy snapshot changes, so enabling/changing/disabling an inbound factor
// takes effect immediately without restarting Xray. RemoveUser MUST run before
// AddUser because Xray's VLESS/Trojan/VMess validators delete by credential.
func (p *Proxy) ReconcileBackendUsers(ctx context.Context) error {
	_, handlerBE, _, err := p.clients(ctx)
	if err != nil {
		return err
	}
	p.mu.RLock()
	curTable := p.table
	p.mu.RUnlock()

	tagSet := make(map[string]bool)
	for _, tag := range curTable.KnownTags() {
		tagSet[tag] = true
	}
	if listResp, err := handlerBE.Passthrough(ctx, "ListInbounds", grpcpb.EncodeListInboundsTagsOnlyAny()); err == nil && listResp != nil {
		for _, tag := range grpcpb.DecodeListInboundTags(listResp.Data) {
			tagSet[tag] = true
		}
	}

	tags := make([]string, 0, len(tagSet))
	for tag := range tagSet {
		tags = append(tags, tag)
	}
	sort.Strings(tags)

	for _, tag := range tags {
		resp, err := handlerBE.GetInboundUsers(ctx, &grpcpb.GetInboundUserRequest{Tag: tag})
		if err != nil {
			// Inbound may not exist in Xray yet (e.g. disabled or removed); skip.
			continue
		}
		users, err := grpcpb.DecodeInboundUsers(resp.Raw)
		if err != nil {
			continue
		}
		for _, u := range users {
			if u.Email == "" || u.AccountValue == nil {
				continue
			}
			origEmail := curTable.OriginalEmailForInbound(tag, u.Email)
			wantEmail := curTable.RewriteEmailForInbound(tag, origEmail)
			if wantEmail == u.Email {
				continue
			}
			// Remove the old email BEFORE adding the new email!
			// Xray's VLESS/Trojan/VMess validators index users by credential (UUID/key)
			// and Del(oldEmail) deletes by credential — running Del AFTER Add would
			// delete the newly added user's credential from the validator map!
			if remAny, err := grpcpb.EncodeRemoveUserAny(u.Email); err != nil {
				continue
			} else if _, err := handlerBE.AlterInbound(ctx, &grpcpb.AlterInboundRequest{Tag: tag, Operation: remAny}); err != nil {
				continue
			}
			addAny, err := grpcpb.EncodeAddUserWithAccountAny(wantEmail, u.Level, u.AccountType, u.AccountValue)
			if err != nil {
				continue
			}
			_, _ = handlerBE.AlterInbound(ctx, &grpcpb.AlterInboundRequest{Tag: tag, Operation: addAny})
		}
	}
	return nil
}

func dialBackendWithRetry(ctx context.Context, network, addr string, timeout time.Duration) (*grpc.ClientConn, error) {
	deadline := time.Now().Add(timeout)
	for {
		dialer := &net.Dialer{Timeout: 2 * time.Second}
		cc, err := grpc.NewClient("passthrough:///"+addr,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(dialCtx context.Context, _ string) (net.Conn, error) {
				return dialer.DialContext(dialCtx, network, addr)
			}),
			grpc.WithDefaultCallOptions(
				grpc.CallContentSubtype(grpcpb.CodecName),
				grpc.MaxCallRecvMsgSize(maxGRPCMessageBytes),
			),
		)
		if err == nil {
			cc.Connect()
			connReady := false
			for {
				st := cc.GetState()
				if st == connectivity.Ready {
					connReady = true
					break
				}
				if st == connectivity.Shutdown || time.Now().After(deadline) {
					break
				}
				waitCtx, cancel := context.WithDeadline(ctx, deadline)
				if !cc.WaitForStateChange(waitCtx, st) {
					cancel()
					break
				}
				cancel()
			}
			if connReady {
				return cc, nil
			}
			_ = cc.Close()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("timed out waiting for xray backend %s://%s", network, addr)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (p *Proxy) Addr() string {
	if p == nil || p.frontLn == nil {
		return ""
	}
	return p.frontLn.Addr().String()
}

func (p *Proxy) Reload(snap PolicySnapshot, savedRemainders map[FactorKey][2]int64) {
	next := Compile(snap)
	p.mu.Lock()
	p.table = next
	if savedRemainders != nil {
		p.factorer.RestoreRemainders(savedRemainders)
	}
	p.mu.Unlock()
}

func (p *Proxy) SnapshotRemainders() map[FactorKey][2]int64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.factorer.SnapshotRemainders()
}

// SnapshotInboundTotals returns the per-(email, inboundTag) cumulative raw and
// extra byte counters tracked by the shim on the current Xray instance.
func (p *Proxy) SnapshotInboundTotals() []InboundTotal {
	p.mu.RLock()
	defer p.mu.RUnlock()
	byKey := make(map[pairKey]*InboundTotal)
	for shimName, raw := range p.cumRawAll {
		tag, email, isUp, ok := parseShimUserStat(shimName)
		if !ok {
			continue
		}
		k := pairKey{email: email, inboundTag: tag}
		tot := byKey[k]
		if tot == nil {
			tot = &InboundTotal{InboundTag: tag, Email: email}
			byKey[k] = tot
		}
		if isUp {
			tot.RawUp = raw
		} else {
			tot.RawDown = raw
		}
	}
	for k, tot := range byKey {
		if extra, ok := p.cumExtraByInbound[k]; ok {
			tot.ExtraUp = extra[0]
			tot.ExtraDown = extra[1]
		}
	}
	out := make([]InboundTotal, 0, len(byKey))
	for _, tot := range byKey {
		out = append(out, *tot)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Email != out[j].Email {
			return out[i].Email < out[j].Email
		}
		return out[i].InboundTag < out[j].InboundTag
	})
	return out
}

func (p *Proxy) Close() error {
	p.closeOnce.Do(func() {
		if p.frontSrv != nil {
			p.frontSrv.GracefulStop()
		}
		if p.frontLn != nil {
			_ = p.frontLn.Close()
		}
		p.beMu.Lock()
		if p.backendCC != nil {
			_ = p.backendCC.Close()
			p.backendCC = nil
		}
		p.beMu.Unlock()
	})
	return p.closeErr
}

// FrontendListen returns the address the shim gRPC frontend listens on.
func (p *Proxy) FrontendListen() string {
	return p.cfg.FrontendListen
}

type statsProxy struct {
	grpcpb.UnimplementedStatsServiceServer
	p *Proxy
}

func (s *statsProxy) GetStats(ctx context.Context, req *grpcpb.GetStatsRequest) (*grpcpb.GetStatsResponse, error) {
	if IsPendingCounterKey(req.Name) || isShimUserCounterName(req.Name) {
		return nil, status.Errorf(codes.NotFound, "%s not found", req.Name)
	}
	statsBE, _, _, err := s.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return statsBE.GetStats(ctx, req)
}

func (s *statsProxy) GetStatsOnline(ctx context.Context, req *grpcpb.GetStatsRequest) (*grpcpb.GetStatsResponse, error) {
	statsBE, _, _, err := s.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return statsBE.GetStatsOnline(ctx, req)
}

func (s *statsProxy) GetSysStats(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	statsBE, _, _, err := s.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return statsBE.GetSysStats(ctx, raw)
}

func (s *statsProxy) GetStatsOnlineIpList(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	statsBE, _, _, err := s.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return statsBE.GetStatsOnlineIpList(ctx, raw)
}

func (s *statsProxy) GetUsersStats(ctx context.Context, req *grpcpb.GetUsersStatsRequest) (*grpcpb.GetUsersStatsResponse, error) {
	statsBE, _, _, err := s.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := statsBE.GetUsersStats(ctx, req)
	if err != nil {
		return nil, err
	}
	p := s.p.currentTable()
	merged := make(map[string]*grpcpb.UserStat, len(resp.Users))
	order := make([]string, 0, len(resp.Users))
	for _, u := range resp.Users {
		if u == nil || u.Email == "" {
			continue
		}
		orig := p.OriginalEmailForInbound("", u.Email)
		cur, ok := merged[orig]
		if !ok {
			cur = &grpcpb.UserStat{Email: orig}
			merged[orig] = cur
			order = append(order, orig)
		}
		cur.Ips = append(cur.Ips, u.Ips...)
		if u.Traffic != nil {
			if cur.Traffic == nil {
				cur.Traffic = &grpcpb.TrafficUserStat{}
			}
			cur.Traffic.Uplink += u.Traffic.Uplink
			cur.Traffic.Downlink += u.Traffic.Downlink
		}
	}
	out := &grpcpb.GetUsersStatsResponse{Users: make([]*grpcpb.UserStat, 0, len(order))}
	for _, email := range order {
		out.Users = append(out.Users, merged[email])
	}
	return out, nil
}

func (s *statsProxy) GetAllOnlineUsers(ctx context.Context, _ *grpcpb.GetAllOnlineUsersRequest) (*grpcpb.GetAllOnlineUsersResponse, error) {
	statsBE, _, _, err := s.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := statsBE.GetAllOnlineUsers(ctx, &grpcpb.GetAllOnlineUsersRequest{})
	if err != nil {
		return nil, err
	}
	p := s.p.currentTable()
	seen := make(map[string]bool, len(resp.Users))
	out := make([]string, 0, len(resp.Users))
	for _, u := range resp.Users {
		orig := p.OriginalEmailForInbound("", u)
		if orig != "" && !seen[orig] {
			seen[orig] = true
			out = append(out, orig)
		}
	}
	return &grpcpb.GetAllOnlineUsersResponse{Users: out}, nil
}

func (s *statsProxy) QueryStats(ctx context.Context, req *grpcpb.QueryStatsRequest) (*grpcpb.QueryStatsResponse, error) {
	if IsPendingCounterKey(req.Pattern) {
		return &grpcpb.QueryStatsResponse{}, nil
	}
	statsBE, _, _, err := s.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := statsBE.QueryStats(ctx, req)
	if err != nil {
		return nil, err
	}

	p := s.p.currentTable()
	s.p.mu.Lock()
	defer s.p.mu.Unlock()

	// Detect Xray restart: if any previously seen raw counter dropped, reset cumulative tracking.
	restarted := false
	for _, st := range resp.Stat {
		if st == nil || IsPendingCounterKey(st.Name) {
			continue
		}
		if prev, ok := s.p.realRawLast[st.Name]; ok && st.Value < prev {
			restarted = true
			break
		}
	}
	if restarted {
		clear(s.p.realRawLast)
		clear(s.p.cumRaw)
		clear(s.p.cumRawAll)
		clear(s.p.cumExtra)
		clear(s.p.cumExtraByInbound)
		clear(s.p.lastReported)
	}

	var passthrough []*grpcpb.Stat
	realByEmail := make(map[string]*grpcpb.Stat)

	for _, st := range resp.Stat {
		if st == nil || IsPendingCounterKey(st.Name) {
			continue
		}
		s.p.realRawLast[st.Name] = st.Value

		if _, email, isUp, ok := parseShimUserStat(st.Name); ok {
			addToUserStat(realByEmail, email, isUp, st.Value)
			if req.Reset {
				s.p.cumRawAll[st.Name] += st.Value
			} else {
				s.p.cumRaw[st.Name] = st.Value
				s.p.cumRawAll[st.Name] = st.Value
			}
			continue
		}

		if email, isUp, ok := parsePlainUserStat(st.Name); ok {
			addToUserStat(realByEmail, email, isUp, st.Value)
			continue
		}
		passthrough = append(passthrough, st)
	}
	if req.Reset {
		clear(s.p.cumRaw)
		clear(s.p.cumExtra)
		clear(s.p.lastReported)
		for _, st := range resp.Stat {
			if st == nil || IsPendingCounterKey(st.Name) {
				continue
			}
			tag, email, isUp, ok := parseShimUserStat(st.Name)
			if !ok {
				continue
			}
			eff := p.Resolve(tag, email)
			key := FactorKey{Email: email, InboundTag: tag, RuleID: eff.RuleID, FactorPPM: eff.FactorPPM}
			var ex int64
			if isUp {
				ex, _ = s.p.factorer.Apply(key, st.Value, 0, false)
			} else {
				_, ex = s.p.factorer.Apply(key, 0, st.Value, false)
			}
			if ex > 0 {
				pk := pairKey{email: email, inboundTag: tag}
				pair := s.p.cumExtraByInbound[pk]
				if isUp {
					pair[0] += ex
				} else {
					pair[1] += ex
				}
				s.p.cumExtraByInbound[pk] = pair
			}
		}
		out := make([]*grpcpb.Stat, 0, len(passthrough)+len(realByEmail))
		out = append(out, passthrough...)
		for _, st := range realByEmail {
			out = append(out, st)
		}
		return &grpcpb.QueryStatsResponse{Stat: out}, nil
	}

	// Non-reset (modern 3x-ui GetTraffic): advance cumulative per-inbound extra
	// monotonically so counters never move backwards when rules toggle.
	type trackedPair struct {
		email     string
		isUp      bool
		shimNames []string
	}
	// Group all seen shim counters by (email, isUp) so toggling a rule off keeps cumExtra intact.
	byReal := make(map[string]*trackedPair)
	for statName := range s.p.realRawLast {
		if _, email, isUp, ok := parseShimUserStat(statName); ok {
			rn := userStatName(email, isUp)
			tp := byReal[rn]
			if tp == nil {
				tp = &trackedPair{email: email, isUp: isUp}
				byReal[rn] = tp
			}
			tp.shimNames = append(tp.shimNames, statName)
		}
	}

	for realName, tp := range byReal {
		for _, shimName := range tp.shimNames {
			tag, email, _, ok := parseShimUserStat(shimName)
			if !ok {
				continue
			}
			curVal := s.p.realRawLast[shimName]
			eff := p.Resolve(tag, email)
			key := FactorKey{Email: email, InboundTag: tag, RuleID: eff.RuleID, FactorPPM: eff.FactorPPM}
			if eff.FactorPPM <= FactorScale {
				key.FactorPPM = FactorScale
			}
			if ex := s.p.factorer.ApplyMonotonicDirection(key, curVal, tp.isUp); ex > 0 {
				s.p.cumExtra[realName] += ex
				pk := pairKey{email: email, inboundTag: tag}
				pair := s.p.cumExtraByInbound[pk]
				if tp.isUp {
					pair[0] += ex
				} else {
					pair[1] += ex
				}
				s.p.cumExtraByInbound[pk] = pair
			}
		}
	}

	out := make([]*grpcpb.Stat, 0, len(passthrough)+len(realByEmail))
	out = append(out, passthrough...)
	for _, st := range realByEmail {
		total := CapAdd(st.Value, s.p.cumExtra[st.Name])
		if prev := s.p.lastReported[st.Name]; total < prev {
			total = prev
		}
		s.p.lastReported[st.Name] = total
		out = append(out, &grpcpb.Stat{Name: st.Name, Value: total})
	}
	return &grpcpb.QueryStatsResponse{Stat: out}, nil
}

type handlerProxy struct {
	grpcpb.UnimplementedHandlerServiceServer
	p *Proxy
}

func (h *handlerProxy) AddInbound(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, handlerBE, _, err := h.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	if raw != nil && len(raw.Data) > 0 {
		p := h.p.currentTable()
		updated, err := grpcpb.RewriteAddInboundReqEmail(raw.Data, "", func(tag, email string) string {
			return p.RewriteEmailForInbound(tag, email)
		})
		if err == nil {
			raw = &grpcpb.RawBytes{Data: updated}
		}
	}
	return handlerBE.Passthrough(ctx, "AddInbound", raw)
}

func (h *handlerProxy) AlterInbound(ctx context.Context, req *grpcpb.AlterInboundRequest) (*grpcpb.AlterInboundResponse, error) {
	_, handlerBE, _, err := h.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	if req != nil && req.Operation != nil {
		p := h.p.currentTable()
		opType := req.Operation.TypeUrl
		if idx := strings.LastIndex(opType, "/"); idx >= 0 {
			opType = opType[idx+1:]
		}
		switch opType {
		case "AddUserOperation", "xray.app.proxyman.command.AddUserOperation":
			var origEmail, shimEmail string
			rewritten, changed, err := grpcpb.RewriteAddUserOpEmail(req.Operation.Value, func(email string) string {
				origEmail = email
				shimEmail = p.RewriteEmailForInbound(req.Tag, email)
				return shimEmail
			})
			if err != nil {
				return nil, err
			}
			if changed {
				// Remove any stale plain-email registration on this inbound before
				// inserting the shim-scoped email so a user is never registered twice.
				if origEmail != "" && shimEmail != origEmail {
					if remAny, err := grpcpb.EncodeRemoveUserAny(origEmail); err == nil {
						_, _ = handlerBE.AlterInbound(ctx, &grpcpb.AlterInboundRequest{Tag: req.Tag, Operation: remAny})
					}
				}
				anyOp, err := grpcpb.EncodeAnyRaw(req.Operation.TypeUrl, rewritten)
				if err != nil {
					return nil, err
				}
				req = &grpcpb.AlterInboundRequest{Tag: req.Tag, Operation: anyOp}
			}
		case "RemoveUserOperation", "xray.app.proxyman.command.RemoveUserOperation":
			var origEmail string
			_, _, err := grpcpb.RewriteRemoveUserOpEmail(req.Operation.Value, func(email string) string {
				origEmail = email
				return email
			})
			if err != nil {
				return nil, err
			}
			if origEmail != "" {
				// Always remove both the shim-scoped label and the plain email so live
				// deletion succeeds even if the inbound's factor toggled since AddUser.
				targets := []string{EncodeShimEmail(req.Tag, origEmail), origEmail}
				var resp *grpcpb.AlterInboundResponse
				var lastErr error
				removedAny := false
				for _, target := range targets {
					opAny, err := grpcpb.EncodeRemoveUserAny(target)
					if err != nil {
						return nil, err
					}
					r, err := handlerBE.AlterInbound(ctx, &grpcpb.AlterInboundRequest{Tag: req.Tag, Operation: opAny})
					if err == nil {
						resp = r
						removedAny = true
					} else if lastErr == nil {
						lastErr = err
					}
				}
				if removedAny {
					return resp, nil
				}
				if lastErr != nil {
					return nil, lastErr
				}
			}
		}
	}
	return handlerBE.AlterInbound(ctx, req)
}

func (h *handlerProxy) GetInboundUsers(ctx context.Context, req *grpcpb.GetInboundUserRequest) (*grpcpb.GetInboundUserResponse, error) {
	_, handlerBE, _, err := h.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	if req != nil && req.Email != "" {
		p := h.p.currentTable()
		req = &grpcpb.GetInboundUserRequest{
			Tag:   req.Tag,
			Email: p.RewriteEmailForInbound(req.Tag, req.Email),
		}
	}
	resp, err := handlerBE.GetInboundUsers(ctx, req)
	if err != nil {
		return nil, err
	}
	p := h.p.currentTable()
	updated, err := grpcpb.RewriteGetInboundUserResp(resp.Raw, func(email string) string {
		return p.OriginalEmailForInbound(req.Tag, email)
	})
	if err != nil {
		return nil, err
	}
	return &grpcpb.GetInboundUserResponse{Raw: updated}, nil
}

func (h *handlerProxy) GetInboundUsersCount(ctx context.Context, req *grpcpb.GetInboundUserRequest) (*grpcpb.GetInboundUsersCountResponse, error) {
	_, handlerBE, _, err := h.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return handlerBE.GetInboundUsersCount(ctx, req)
}

func (h *handlerProxy) Passthrough(method string, ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, handlerBE, _, err := h.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return handlerBE.Passthrough(ctx, method, raw)
}

type routerProxy struct {
	grpcpb.UnimplementedRoutingServiceServer
	p *Proxy
}

func (r *routerProxy) TestRoute(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, _, routerBE, err := r.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return routerBE.TestRoute(ctx, raw)
}

func (r *routerProxy) GetBalancerInfo(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, _, routerBE, err := r.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return routerBE.GetBalancerInfo(ctx, raw)
}

func (r *routerProxy) OverrideBalancerTarget(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, _, routerBE, err := r.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return routerBE.OverrideBalancerTarget(ctx, raw)
}

func (r *routerProxy) AddRule(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, _, routerBE, err := r.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return routerBE.AddRule(ctx, raw)
}

func (r *routerProxy) RemoveRule(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, _, routerBE, err := r.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return routerBE.RemoveRule(ctx, raw)
}

func (r *routerProxy) ListRule(ctx context.Context, raw *grpcpb.RawBytes) (*grpcpb.RawBytes, error) {
	_, _, routerBE, err := r.p.clients(ctx)
	if err != nil {
		return nil, err
	}
	return routerBE.ListRule(ctx, raw)
}

func (r *routerProxy) SubscribeRoutingStats(stream grpc.ServerStream) error {
	cc, err := r.p.ensureBackend(stream.Context())
	if err != nil {
		return status.Errorf(codes.Unavailable, "xray backend unavailable: %v", err)
	}
	return grpcpb.ProxyUnknownStream(stream, cc)
}

func statsUnary(fn func(context.Context, any) (any, error), _ bool) grpc.MethodHandler {
	return func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		return fn(ctx, dec)
	}
}

func handlerUnary(fn func(context.Context, any) (any, error)) grpc.MethodHandler {
	return func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		return fn(ctx, dec)
	}
}

func handlerPassthroughRaw(fn func(context.Context, *grpcpb.RawBytes) (*grpcpb.RawBytes, error)) grpc.MethodHandler {
	return func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		in := new(grpcpb.RawBytes)
		if err := dec(in); err != nil {
			return nil, err
		}
		return fn(ctx, in)
	}
}

func (p *Proxy) currentTable() *CompiledTable {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.table
}

func userStatName(email string, isUp bool) string {
	if isUp {
		return "user>>>" + email + uplinkCounterTail
	}
	return "user>>>" + email + downlinkCounterTail
}

func addToUserStat(byEmail map[string]*grpcpb.Stat, email string, isUp bool, delta int64) {
	if delta == 0 {
		return
	}
	suffix := ">>>traffic>>>downlink"
	if isUp {
		suffix = ">>>traffic>>>uplink"
	}
	name := "user>>>" + email + suffix
	cur, ok := byEmail[name]
	if !ok {
		cur = &grpcpb.Stat{Name: name}
		byEmail[name] = cur
	}
	cur.Value += delta
}

func parsePlainUserStat(name string) (email string, isUp bool, ok bool) {
	if !strings.HasPrefix(name, "user>>>") {
		return "", false, false
	}
	rest := strings.TrimPrefix(name, "user>>>")
	if strings.HasSuffix(rest, uplinkCounterTail) {
		return strings.TrimSuffix(rest, uplinkCounterTail), true, true
	}
	if strings.HasSuffix(rest, downlinkCounterTail) {
		return strings.TrimSuffix(rest, downlinkCounterTail), false, true
	}
	return "", false, false
}

func parseShimUserStat(name string) (tag, email string, isUp bool, ok bool) {
	plainEmail, up, valid := parsePlainUserStat(name)
	if !valid || !IsShimEmail(plainEmail) {
		return "", "", false, false
	}
	tag, validTag := DecodeShimEmailTag(plainEmail)
	if !validTag {
		return "", "", false, false
	}
	prefix := shimEmailPrefix + rawStdEncoding.EncodeToString([]byte(tag)) + "."
	return tag, strings.TrimPrefix(plainEmail, prefix), up, true
}

func isShimUserCounterName(name string) bool {
	_, _, _, ok := parseShimUserStat(name)
	return ok
}

// Keep sort imported cleanly.
var _ = sort.Strings
