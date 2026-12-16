package shim

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/status"

	"github.com/PdYrust/XuiFactor/internal/shim/grpcpb"
)

type fakeXrayBackend struct {
	grpcpb.UnimplementedStatsServiceServer
	grpcpb.UnimplementedHandlerServiceServer
	grpcpb.UnimplementedRoutingServiceServer

	mu           sync.Mutex
	counters     map[string]int64
	online       map[string][]string
	inboundUsers map[string][]string
	addedUsers   map[string][]string
	removedUsers map[string][]string
	onAddInbound func(raw []byte)
}

func newFakeXrayBackend() *fakeXrayBackend {
	return &fakeXrayBackend{
		counters:     make(map[string]int64),
		online:       make(map[string][]string),
		inboundUsers: make(map[string][]string),
		addedUsers:   make(map[string][]string),
		removedUsers: make(map[string][]string),
	}
}

func (f *fakeXrayBackend) QueryStats(_ context.Context, req *grpcpb.QueryStatsRequest) (*grpcpb.QueryStatsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &grpcpb.QueryStatsResponse{}
	for name, val := range f.counters {
		if !grpcpb.MatchStatPattern(name, req.Pattern) {
			continue
		}
		if req.Reset {
			f.counters[name] = 0
		}
		resp.Stat = append(resp.Stat, &grpcpb.Stat{Name: name, Value: val})
	}
	return resp, nil
}

func (f *fakeXrayBackend) GetStats(_ context.Context, req *grpcpb.GetStatsRequest) (*grpcpb.GetStatsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	val, ok := f.counters[req.Name]
	if !ok {
		return nil, status.Error(codes.NotFound, req.Name+" not found")
	}
	if req.Reset {
		f.counters[req.Name] = 0
	}
	return &grpcpb.GetStatsResponse{Stat: &grpcpb.Stat{Name: req.Name, Value: val}}, nil
}

func (f *fakeXrayBackend) GetUsersStats(_ context.Context, req *grpcpb.GetUsersStatsRequest) (*grpcpb.GetUsersStatsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &grpcpb.GetUsersStatsResponse{}
	for key, ips := range f.online {
		if len(ips) == 0 {
			continue
		}
		u := &grpcpb.UserStat{Email: key}
		for _, ip := range ips {
			u.Ips = append(u.Ips, &grpcpb.OnlineIPEntry{Ip: ip, LastSeen: 1700000000})
		}
		if req.IncludeTraffic {
			u.Traffic = &grpcpb.TrafficUserStat{
				Uplink:   f.counters["user>>>"+key+">>>traffic>>>uplink"],
				Downlink: f.counters["user>>>"+key+">>>traffic>>>downlink"],
			}
		}
		resp.Users = append(resp.Users, u)
	}
	return resp, nil
}

func (f *fakeXrayBackend) GetAllOnlineUsers(_ context.Context, _ *grpcpb.GetAllOnlineUsersRequest) (*grpcpb.GetAllOnlineUsersResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var users []string
	for key, ips := range f.online {
		if len(ips) > 0 {
			users = append(users, key)
		}
	}
	return &grpcpb.GetAllOnlineUsersResponse{Users: users}, nil
}

func (f *fakeXrayBackend) AlterInbound(_ context.Context, req *grpcpb.AlterInboundRequest) (*grpcpb.AlterInboundResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if op := req.Operation; op != nil {
		switch {
		case strings.Contains(op.TypeUrl, "AddUserOperation"):
			var add grpcpb.AddUserOperation
			if err := add.UnmarshalWire(op.Value); err == nil && add.UserEmail != "" {
				f.addedUsers[req.Tag] = append(f.addedUsers[req.Tag], add.UserEmail)
				replaced := false
				for i, existing := range f.inboundUsers[req.Tag] {
					if existing == add.UserEmail {
						f.inboundUsers[req.Tag][i] = add.UserEmail
						replaced = true
						break
					}
				}
				if !replaced {
					f.inboundUsers[req.Tag] = append(f.inboundUsers[req.Tag], add.UserEmail)
				}
			}
		case strings.Contains(op.TypeUrl, "RemoveUserOperation"):
			var rem grpcpb.RemoveUserOperation
			if err := rem.UnmarshalWire(op.Value); err == nil && rem.Email != "" {
				f.removedUsers[req.Tag] = append(f.removedUsers[req.Tag], rem.Email)
			}
		}
	}
	return &grpcpb.AlterInboundResponse{}, nil
}

func (f *fakeXrayBackend) GetInboundUsers(_ context.Context, req *grpcpb.GetInboundUserRequest) (*grpcpb.GetInboundUserResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var raw []byte
	for _, email := range f.inboundUsers[req.Tag] {
		userWire := grpcpb.AppendUserEmailWire(nil, email)
		raw = grpcpb.AppendBytesFieldWire(raw, 1, userWire)
	}
	return &grpcpb.GetInboundUserResponse{Raw: raw}, nil
}

func (f *fakeXrayBackend) AddInbound(_ context.Context, raw *grpcpb.RawMessage) (*grpcpb.RawMessage, error) {
	if f.onAddInbound != nil && raw != nil {
		f.onAddInbound(raw.Data)
	}
	return &grpcpb.RawMessage{}, nil
}

func (f *fakeXrayBackend) TestRoute(_ context.Context, raw *grpcpb.RawMessage) (*grpcpb.RawMessage, error) {
	return raw, nil
}

func startFakeBackend(t *testing.T, dir string, backend *fakeXrayBackend) string {
	t.Helper()
	sock := filepath.Join(dir, "backend.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix backend: %v", err)
	}
	srv := grpc.NewServer(grpc.ForceServerCodec(encoding.GetCodec(grpcpb.CodecName)))
	grpcpb.RegisterStatsServiceServer(srv, backend)
	grpcpb.RegisterHandlerServiceServer(srv, backend)
	grpcpb.RegisterRoutingServiceServer(srv, backend)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = ln.Close()
	})
	return sock
}

func reserveLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve tcp port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func dialTestFrontend(frontAddr string) (*grpc.ClientConn, error) {
	return grpc.NewClient(frontAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.CallContentSubtype(grpcpb.CodecName)),
	)
}

func createTestSymlink(target, link string) error {
	return os.Symlink(target, link)
}

func TestProxyEndToEndSameHostMultiInboundDifferentFactors(t *testing.T) {
	dir := t.TempDir()
	backend := newFakeXrayBackend()
	backendSock := startFakeBackend(t, dir, backend)

	snap := PolicySnapshot{
		Generation: 1,
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 1, FactorPPM: 2_000_000}, // 2x
			"inbound-2": {InboundID: 2, Tag: "inbound-2", HasScope: true, RuleID: 2, FactorPPM: 3_000_000}, // 3x
			// inbound-3 has NO factor (1x).
		},
	}

	frontAddr := reserveLoopbackAddr(t)
	shimEmail1 := EncodeShimEmail("inbound-1", "ali@example.com")
	shimEmail2 := EncodeShimEmail("inbound-2", "ali@example.com")

	// Seed fake Xray counters:
	// inbound-1 (2x): 100 up / 200 down -> extra +100 up / +200 down
	// inbound-2 (3x): 50 up  / 60 down  -> extra +100 up / +120 down
	// inbound-3 (1x): 300 up / 400 down -> extra +0 up   / +0 down
	backend.counters["user>>>"+shimEmail1+">>>traffic>>>uplink"] = 100
	backend.counters["user>>>"+shimEmail1+">>>traffic>>>downlink"] = 200
	backend.counters["user>>>"+shimEmail2+">>>traffic>>>uplink"] = 50
	backend.counters["user>>>"+shimEmail2+">>>traffic>>>downlink"] = 60
	backend.counters["user>>>ali@example.com>>>traffic>>>uplink"] = 300
	backend.counters["user>>>ali@example.com>>>traffic>>>downlink"] = 400
	backend.counters["inbound>>>inbound-1>>>traffic>>>uplink"] = 999
	backend.online[shimEmail1] = []string{"1.2.3.4"}
	backend.inboundUsers["inbound-1"] = []string{shimEmail1, "plain@example.com"}

	proxy, err := StartProxy(context.Background(), ProxyConfig{
		FrontendListen: frontAddr,
		BackendNetwork: "unix",
		BackendAddress: backendSock,
		Snapshot:       snap,
	})
	if err != nil {
		t.Fatalf("StartProxy: %v", err)
	}
	t.Cleanup(func() { _ = proxy.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(frontAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.CallContentSubtype(grpcpb.CodecName)),
	)
	if err != nil {
		t.Fatalf("dial frontend: %v", err)
	}
	defer conn.Close()

	statsClient := grpcpb.NewStatsServiceClient(conn)
	handlerClient := grpcpb.NewHandlerServiceClient(conn)

	// 1. Hot AddUser / RemoveUser on inbound-1 rewrites emails transparently.
	addAny, err := grpcpb.EncodeAddUserAny("ali@example.com", 0)
	if err != nil {
		t.Fatalf("EncodeAddUserAny: %v", err)
	}
	if _, err := handlerClient.AlterInbound(ctx, &grpcpb.AlterInboundRequest{Tag: "inbound-1", Operation: addAny}); err != nil {
		t.Fatalf("AlterInbound AddUser: %v", err)
	}
	remAny, err := grpcpb.EncodeRemoveUserAny("ali@example.com")
	if err != nil {
		t.Fatalf("EncodeRemoveUserAny: %v", err)
	}
	if _, err := handlerClient.AlterInbound(ctx, &grpcpb.AlterInboundRequest{Tag: "inbound-1", Operation: remAny}); err != nil {
		t.Fatalf("AlterInbound RemoveUser: %v", err)
	}

	backend.mu.Lock()
	if got := backend.addedUsers["inbound-1"]; len(got) != 1 || got[0] != shimEmail1 {
		t.Fatalf("backend addedUsers[inbound-1] = %q, want [%q]", got, shimEmail1)
	}
	if got := backend.removedUsers["inbound-1"]; len(got) != 1 || got[0] != shimEmail1 {
		t.Fatalf("backend removedUsers[inbound-1] = %q, want [%q]", got, shimEmail1)
	}
	backend.mu.Unlock()

	// GetInboundUsers strips shim email back to real email!
	usersInb, err := handlerClient.GetInboundUsers(ctx, &grpcpb.GetInboundUserRequest{Tag: "inbound-1"})
	if err != nil {
		t.Fatalf("GetInboundUsers: %v", err)
	}
	emails := grpcpb.DecodeInboundUserEmails(usersInb.Raw)
	if len(emails) != 2 || emails[0] != "ali@example.com" || emails[1] != "plain@example.com" {
		t.Fatalf("GetInboundUsers emails = %q, want [ali@example.com plain@example.com]", emails)
	}

	// GetUsersStats strips shim email back to real email!
	usersResp, err := statsClient.GetUsersStats(ctx, &grpcpb.GetUsersStatsRequest{})
	if err != nil {
		t.Fatalf("GetUsersStats: %v", err)
	}
	if len(usersResp.Users) != 1 || usersResp.Users[0].Email != "ali@example.com" {
		t.Fatalf("GetUsersStats = %+v, want [ali@example.com]", usersResp.Users)
	}

	// 2. Reset=true QueryStats: delivers raw stats immediately (450 up, 660 down) and queues exact extra (+200 up, +320 down).
	resp, err := statsClient.QueryStats(ctx, &grpcpb.QueryStatsRequest{Pattern: ">>>", Reset: true})
	if err != nil {
		t.Fatalf("QueryStats(reset=true): %v", err)
	}
	gotStats := make(map[string]int64)
	for _, s := range resp.Stat {
		gotStats[s.Name] = s.Value
	}
	if gotStats["user>>>ali@example.com>>>traffic>>>uplink"] != 450 {
		t.Fatalf("reset=true uplink = %d, want 450", gotStats["user>>>ali@example.com>>>traffic>>>uplink"])
	}
	if gotStats["user>>>ali@example.com>>>traffic>>>downlink"] != 660 {
		t.Fatalf("reset=true downlink = %d, want 660", gotStats["user>>>ali@example.com>>>traffic>>>downlink"])
	}
	if gotStats["inbound>>>inbound-1>>>traffic>>>uplink"] != 999 {
		t.Fatalf("inbound stat = %d, want 999", gotStats["inbound>>>inbound-1>>>traffic>>>uplink"])
	}
	for name := range gotStats {
		if IsShimEmail(name) || IsPendingCounterKey(name) {
			t.Fatalf("leaked internal stat to 3x-ui: %q", name)
		}
	}

	// Verify per-inbound raw + extra breakdown is exact:
	// inbound-1 (2x): 100 raw -> +100 extra
	// inbound-2 (3x): 50 raw  -> +100 extra
	// inbound-3 (1x): 300 raw -> +0 extra
	totals := proxy.SnapshotInboundTotals()
	byTag := make(map[string]InboundTotal)
	for _, tot := range totals {
		byTag[tot.InboundTag] = tot
	}
	if t1 := byTag["inbound-1"]; t1.RawUp != 100 || t1.RawDown != 200 || t1.ExtraUp != 100 || t1.ExtraDown != 200 {
		t.Fatalf("inbound-1 totals = %+v, want raw=(100,200) extra=(100,200)", t1)
	}
	if t2 := byTag["inbound-2"]; t2.RawUp != 50 || t2.RawDown != 60 || t2.ExtraUp != 100 || t2.ExtraDown != 120 {
		t.Fatalf("inbound-2 totals = %+v, want raw=(50,60) extra=(100,120)", t2)
	}
}

func TestProxyMonotonicNonResetMatchesModern3xUI(t *testing.T) {
	dir := t.TempDir()
	backend := newFakeXrayBackend()
	backendSock := startFakeBackend(t, dir, backend)

	snap := PolicySnapshot{
		Generation: 1,
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 1, FactorPPM: 2_000_000}, // 2x
			"inbound-2": {InboundID: 2, Tag: "inbound-2", HasScope: true, RuleID: 2, FactorPPM: 3_000_000}, // 3x
		},
	}

	frontAddr := reserveLoopbackAddr(t)
	shim1 := EncodeShimEmail("inbound-1", "ali@example.com")
	shim2 := EncodeShimEmail("inbound-2", "ali@example.com")

	// Pre-existing traffic before enabling factoring: 500 up / 500 down on plain ali.
	backend.counters["user>>>ali@example.com>>>traffic>>>uplink"] = 500
	backend.counters["user>>>ali@example.com>>>traffic>>>downlink"] = 500

	proxy, err := StartProxy(context.Background(), ProxyConfig{
		FrontendListen: frontAddr,
		BackendNetwork: "unix",
		BackendAddress: backendSock,
		Snapshot:       snap,
	})
	if err != nil {
		t.Fatalf("StartProxy: %v", err)
	}
	t.Cleanup(func() { _ = proxy.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(frontAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.CallContentSubtype(grpcpb.CodecName)),
	)
	if err != nil {
		t.Fatalf("dial frontend: %v", err)
	}
	defer conn.Close()
	statsClient := grpcpb.NewStatsServiceClient(conn)

	pollUser := func() (up, down int64) {
		resp, err := statsClient.QueryStats(ctx, &grpcpb.QueryStatsRequest{Pattern: "user>>>", Reset: false})
		if err != nil {
			t.Fatalf("QueryStats(reset=false): %v", err)
		}
		for _, s := range resp.Stat {
			if s.Name == "user>>>ali@example.com>>>traffic>>>uplink" {
				up = s.Value
			}
			if s.Name == "user>>>ali@example.com>>>traffic>>>downlink" {
				down = s.Value
			}
		}
		return up, down
	}

	// Poll 1 (3x-ui baseline pass): 500/500.
	if up, dn := pollUser(); up != 500 || dn != 500 {
		t.Fatalf("poll 1 = (%d, %d), want (500, 500)", up, dn)
	}

	// Traffic on inbound-1 (2x): +100/+200 -> raw 600/700, returned 700/900 (delta +200/+400).
	backend.counters["user>>>"+shim1+">>>traffic>>>uplink"] = 100
	backend.counters["user>>>"+shim1+">>>traffic>>>downlink"] = 200
	if up, dn := pollUser(); up != 700 || dn != 900 {
		t.Fatalf("poll 2 (ib1 2x) = (%d, %d), want (700, 900)", up, dn)
	}

	// Traffic on inbound-2 (3x): +50/+60 -> raw 650/760, returned 850/1080 (delta +150/+180).
	backend.counters["user>>>"+shim2+">>>traffic>>>uplink"] = 50
	backend.counters["user>>>"+shim2+">>>traffic>>>downlink"] = 60
	if up, dn := pollUser(); up != 850 || dn != 1080 {
		t.Fatalf("poll 3 (ib2 3x) = (%d, %d), want (850, 1080)", up, dn)
	}

	// Hot-disable factoring: policy switches to empty -> counters MUST NOT drop backwards!
	emptySnap := PolicySnapshot{Generation: 2}
	proxy.Reload(emptySnap, nil)
	if up, dn := pollUser(); up != 850 || dn != 1080 {
		t.Fatalf("poll 4 (disabled) = (%d, %d), want monotonic (850, 1080)", up, dn)
	}

	// Subsequent unfactored traffic (+30/+40 on plain ali): delta MUST be exact 1x (+30/+40)!
	backend.counters["user>>>ali@example.com>>>traffic>>>uplink"] = 530
	backend.counters["user>>>ali@example.com>>>traffic>>>downlink"] = 540
	if up, dn := pollUser(); up != 880 || dn != 1120 {
		t.Fatalf("poll 5 (post-disable 1x) = (%d, %d), want (880, 1120)", up, dn)
	}

	// Xray restart: raw counters drop -> proxy resets cumulative extra cleanly.
	backend.counters["user>>>ali@example.com>>>traffic>>>uplink"] = 20
	backend.counters["user>>>ali@example.com>>>traffic>>>downlink"] = 30
	delete(backend.counters, "user>>>"+shim1+">>>traffic>>>uplink")
	delete(backend.counters, "user>>>"+shim1+">>>traffic>>>downlink")
	delete(backend.counters, "user>>>"+shim2+">>>traffic>>>uplink")
	delete(backend.counters, "user>>>"+shim2+">>>traffic>>>downlink")
	if up, dn := pollUser(); up != 20 || dn != 30 {
		t.Fatalf("poll 6 (post xray restart) = (%d, %d), want (20, 30)", up, dn)
	}
}
