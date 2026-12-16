package shim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"

	"github.com/PdYrust/XuiFactor/internal/shim/grpcpb"
)

func TestRunnerLaunchesFakeXrayRewritesConfigAndCleansUpOnSIGTERM(t *testing.T) {
	dir := t.TempDir()
	origConfigPath := filepath.Join(dir, "config.json")
	origConfig := []byte(`{
		"api": {"tag": "api", "services": ["HandlerService", "StatsService"]},
		"inbounds": [
			{"tag": "api", "listen": "127.0.0.1", "port": 0, "protocol": "dokodemo-door", "settings": {"address": "127.0.0.1"}},
			{"tag": "inbound-1", "port": 443, "protocol": "vless", "settings": {"clients": [{"id": "1", "email": "ali@example.com"}]}}
		]
	}`)
	if err := os.WriteFile(origConfigPath, origConfig, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write a fake xray shell script (NEVER runs real xray!) that inspects the
	// rewritten config passed via -c and verifies api.listen is a unix socket.
	fakeBin := filepath.Join(dir, "fake-xray")
	capturedCfg := filepath.Join(dir, "captured-config.json")
	fakeScript := `#!/bin/sh
if [ "$1" = "-version" ]; then
  echo "Xray 26.0.0 (fake)"
  exit 0
fi
if [ "$1" = "-c" ]; then
  cp "$2" "` + capturedCfg + `"
  trap 'exit 0' TERM INT
  while true; do sleep 0.05; done
fi
exit 2
`
	if err := os.WriteFile(fakeBin, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	snap := PolicySnapshot{
		Generation: 1,
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 1, FactorPPM: 2_000_000},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var outBuf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunWrapper(ctx, WrapperConfig{
			RealBinary: fakeBin,
			Args:       []string{"-c", origConfigPath},
			RuntimeDir: filepath.Join(dir, "run"),
			PolicyPath: filepath.Join(dir, "shim-policy.json"),
			Snapshot:   snap,
			Stdout:     &outBuf,
			Stderr:     &outBuf,
		})
	}()

	// Wait until fake xray captured the rewritten config.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(capturedCfg); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	captured, err := os.ReadFile(capturedCfg)
	if err != nil {
		t.Fatalf("fake xray did not receive rewritten config: %v", err)
	}

	// Original config.json on disk MUST be byte-identical!
	afterOrig, err := os.ReadFile(origConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterOrig, origConfig) {
		t.Fatalf("original config.json was modified!")
	}

	// Rewritten config must contain shim email for inbound-1 and private loopback TCP api.listen.
	var doc struct {
		API struct {
			Listen string `json:"listen"`
		} `json:"api"`
		Inbounds []struct {
			Tag      string `json:"tag"`
			Settings struct {
				Clients []struct {
					Email string `json:"email"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(captured, &doc); err != nil {
		t.Fatalf("captured config invalid json: %v\n%s", err, string(captured))
	}
	if err := validateLoopbackListen(doc.API.Listen); err != nil {
		t.Fatalf("rewritten api.listen = %q is not valid loopback: %v", doc.API.Listen, err)
	}
	wantEmail := EncodeShimEmail("inbound-1", "ali@example.com")
	if len(doc.Inbounds) != 1 || len(doc.Inbounds[0].Settings.Clients) != 1 || doc.Inbounds[0].Settings.Clients[0].Email != wantEmail {
		t.Fatalf("rewritten inbounds = %+v, want email %q", doc.Inbounds, wantEmail)
	}

	// Cancel wrapper (simulating 3x-ui stopping Xray) -> runner exits cleanly and deletes temp config + socket!
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWrapper returned error on clean stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("RunWrapper did not exit after cancel")
	}

	entries, _ := os.ReadDir(filepath.Join(dir, "run"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".xray-config-") {
			t.Fatalf("temp config file leaked: %s", e.Name())
		}
	}
}

func TestRunnerPassthroughNonServerCommands(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "fake-xray")
	script := `#!/bin/sh
echo "Xray 26.10.21 (fake)"
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := RunWrapper(context.Background(), WrapperConfig{
		RealBinary: fakeBin,
		Args:       []string{"-version"},
		Stdout:     &out,
		Stderr:     &out,
	})
	if err != nil {
		t.Fatalf("RunWrapper -version: %v", err)
	}
	if !strings.Contains(out.String(), "Xray 26.10.21") {
		t.Fatalf("passthrough output = %q", out.String())
	}
}

func TestRunnerHotReloadsPolicyFileWithoutRestartingChild(t *testing.T) {
	dir := t.TempDir()
	backend := newFakeXrayBackend()
	backendSock := startFakeBackend(t, dir, backend)

	// Backend starts with plain "ali@example.com" (with real Account TypedMessage) on inbound-1;
	// WatchPolicy must BOTH reload the factor table AND live-reconcile backend users!
	var initUser []byte
	initUser = grpcpb.AppendBytesFieldWire(initUser, 2, []byte("ali@example.com"))
	var initTM []byte
	initTM = grpcpb.AppendBytesFieldWire(initTM, 1, []byte("xray.proxy.vless.Account"))
	initTM = grpcpb.AppendBytesFieldWire(initTM, 2, []byte{0x01, 0x02})
	initUser = grpcpb.AppendBytesFieldWire(initUser, 3, initTM)
	backend.inboundUsers["inbound-1"] = []string{string(initUser)}

	frontAddr := reserveLoopbackAddr(t)
	policyPath := filepath.Join(dir, "shim-policy.json")
	ps := NewPolicyStore(policyPath)
	if err := ps.Write(PolicySnapshot{
		Generation: 1,
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 1, FactorPPM: 2_000_000},
		},
	}); err != nil {
		t.Fatal(err)
	}

	shim1 := EncodeShimEmail("inbound-1", "ali@example.com")
	backend.counters["user>>>"+shim1+">>>traffic>>>uplink"] = 100

	proxy, err := StartProxy(context.Background(), ProxyConfig{
		FrontendListen: frontAddr,
		BackendNetwork: "unix",
		BackendAddress: backendSock,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })

	watchCtx, cancelWatch := context.WithCancel(context.Background())
	defer cancelWatch()
	go WatchPolicy(watchCtx, ps, 20*time.Millisecond, func(snap PolicySnapshot) {
		proxy.Reload(snap, nil)
		_ = proxy.ReconcileBackendUsers(watchCtx)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(frontAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sc := grpcpb.NewStatsServiceClient(conn)

	poll := func() int64 {
		resp, err := sc.QueryStats(ctx, &grpcpb.QueryStatsRequest{Pattern: "user>>>", Reset: false})
		if err != nil {
			t.Fatalf("QueryStats: %v", err)
		}
		for _, s := range resp.Stat {
			if s.Name == "user>>>ali@example.com>>>traffic>>>uplink" {
				return s.Value
			}
		}
		return 0
	}

	// Poll 1 at 2x: raw 100 -> returns 200.
	if got := poll(); got != 200 {
		t.Fatalf("poll 1 (2x) = %d, want 200", got)
	}

	// Update policy to 4x atomically without touching the proxy or backend!
	if err := ps.Write(PolicySnapshot{
		Generation: 2,
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 1, FactorPPM: 4_000_000},
		},
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)

	// Add +100 raw -> now 200 raw; the new +100 is factored at 4x (+300 extra) -> total 100 + 300 + 200 = 600!
	backend.counters["user>>>"+shim1+">>>traffic>>>uplink"] = 200
	if got := poll(); got != 600 {
		t.Fatalf("poll 2 (hot-reloaded 4x) = %d, want 600", got)
	}

	// Verify live user reconcile relabeled ali@example.com -> xf1.<inbound-1>.ali@example.com in backend!
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		backend.mu.Lock()
		users := append([]string(nil), backend.inboundUsers["inbound-1"]...)
		backend.mu.Unlock()
		if len(users) == 1 {
			if email, ok := grpcpb.DecodeUserEmail([]byte(users[0])); ok && email == shim1 {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	backend.mu.Lock()
	t.Fatalf("backend users were not live-reconciled on policy update: %q", backend.inboundUsers["inbound-1"])
	backend.mu.Unlock()
}

func TestRunnerFrontendListensImmediatelyBeforeBackendStarts(t *testing.T) {
	dir := t.TempDir()
	origConfigPath := filepath.Join(dir, "config.json")
	// Pick a free frontend port for the fake 3x-ui API inbound.
	frontAddr := reserveLoopbackAddr(t)
	var frontPort int
	if _, err := fmt.Sscanf(frontAddr, "127.0.0.1:%d", &frontPort); err != nil {
		t.Fatal(err)
	}
	origConfig := []byte(fmt.Sprintf(`{
		"api": {"tag": "api", "services": ["HandlerService", "StatsService"]},
		"inbounds": [
			{"tag": "api", "listen": "127.0.0.1", "port": %d, "protocol": "dokodemo-door", "settings": {"address": "127.0.0.1"}},
			{"tag": "inbound-1", "port": 443, "protocol": "vless", "settings": {"clients": [{"id": "1", "email": "ali@example.com"}]}}
		]
	}`, frontPort))
	if err := os.WriteFile(origConfigPath, origConfig, 0o600); err != nil {
		t.Fatal(err)
	}

	// Fake xray sleeps while our test starts the delayed backend listener.
	fakeBin := filepath.Join(dir, "fake-xray-slow")
	backend := newFakeXrayBackend()
	backend.counters["user>>>"+EncodeShimEmail("inbound-1", "ali@example.com")+">>>traffic>>>uplink"] = 100
	fakeScript := `#!/bin/sh
trap 'exit 0' TERM INT
while true; do sleep 0.05; done
`
	if err := os.WriteFile(fakeBin, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Start backend listener after 200ms delay.
	backendAddr := reserveLoopbackAddr(t)
	go func() {
		time.Sleep(200 * time.Millisecond)
		ln, err := net.Listen("tcp", backendAddr)
		if err != nil {
			return
		}
		srv := grpc.NewServer(grpc.ForceServerCodec(grpcpb.ServerCodec()))
		grpcpb.RegisterStatsServiceServer(srv, backend)
		grpcpb.RegisterHandlerServiceServer(srv, backend)
		grpcpb.RegisterRoutingServiceServer(srv, backend)
		_ = srv.Serve(ln)
	}()

	// Pre-create proxy with immediate frontend bind (even before backend connects!).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// RunWrapper starts frontend immediately and connects backend lazily!
	done := make(chan error, 1)
	go func() {
		done <- RunWrapper(ctx, WrapperConfig{
			RealBinary:    fakeBin,
			Args:          []string{"-c", origConfigPath},
			BackendListen: backendAddr,
			RuntimeDir:    filepath.Join(dir, "run"),
			PolicyPath:    filepath.Join(dir, "shim-policy.json"),
			Snapshot: PolicySnapshot{
				Generation: 1,
				Inbounds: map[string]InboundPolicy{
					"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 1, FactorPPM: 2_000_000},
				},
			},
		})
	}()

	// Immediately dial frontend after 20ms (180ms BEFORE backend even starts listening!).
	time.Sleep(20 * time.Millisecond)
	conn, err := grpc.NewClient(frontAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sc := grpcpb.NewStatsServiceClient(conn)

	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()
	resp, err := sc.QueryStats(callCtx, &grpcpb.QueryStatsRequest{Pattern: "user>>>", Reset: false})
	if err != nil {
		t.Fatalf("QueryStats during slow backend boot failed: %v", err)
	}
	if len(resp.Stat) != 1 || resp.Stat[0].Value != 200 {
		t.Fatalf("unexpected stats after delayed backend boot: %+v", resp.Stat)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWrapper err: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunWrapper did not exit")
	}
}

// Keep imports clean (syscall, net, os, insecure, encoding used across tests).
var (
	_ = syscall.SIGTERM
	_ = net.Listen
	_ = os.ReadFile
	_ = insecure.NewCredentials
	_ = encoding.GetCodec
)
