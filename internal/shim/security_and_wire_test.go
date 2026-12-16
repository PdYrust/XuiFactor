package shim

import (
	"bytes"
	"encoding/json"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/PdYrust/XuiFactor/internal/shim/grpcpb"
)

func TestWireRewriteHelpersPreserveCredentialsAndUnrelatedFields(t *testing.T) {
	// Build a serialized User containing an opaque credential blob in field 3 (account TypedMessage)
	// plus field 1 (level=7) and field 2 (email="ali@example.com").
	credPayload := []byte{0xde, 0xad, 0xbe, 0xef, 0x01, 0x02, 0x03}
	var accountMsg []byte
	accountMsg = grpcpb.AppendBytesFieldWire(accountMsg, 1, []byte("xray.proxy.vless.Account"))
	accountMsg = grpcpb.AppendBytesFieldWire(accountMsg, 2, credPayload)

	var userWire []byte
	userWire = grpcpb.AppendVarintFieldWire(userWire, 1, 7)
	userWire = grpcpb.AppendBytesFieldWire(userWire, 2, []byte("ali@example.com"))
	userWire = grpcpb.AppendBytesFieldWire(userWire, 3, accountMsg)

	// AddUserOperation wraps User in field 1.
	addOp := grpcpb.AppendBytesFieldWire(nil, 1, userWire)
	rewritten, changed, err := grpcpb.RewriteAddUserOpEmail(addOp, func(email string) string {
		return EncodeShimEmail("in-1", email)
	})
	if err != nil || !changed {
		t.Fatalf("RewriteAddUserOpEmail = (changed=%v, err=%v)", changed, err)
	}
	var parsedAdd grpcpb.AddUserOperation
	if err := parsedAdd.UnmarshalWire(rewritten); err != nil {
		t.Fatalf("UnmarshalWire AddUserOperation: %v", err)
	}
	if want := EncodeShimEmail("in-1", "ali@example.com"); parsedAdd.UserEmail != want {
		t.Fatalf("UserEmail = %q, want %q", parsedAdd.UserEmail, want)
	}
	// Credential bytes inside field 3 must be byte-for-byte preserved!
	if !bytes.Contains(parsedAdd.UserRaw, credPayload) {
		t.Fatalf("credential payload was corrupted during email rewrite")
	}

	// RemoveUserOperation rewrites field 1 cleanly.
	remOp := grpcpb.AppendBytesFieldWire(nil, 1, []byte("ali@example.com"))
	remRewritten, remChanged, err := grpcpb.RewriteRemoveUserOpEmail(remOp, func(email string) string {
		return EncodeShimEmail("in-1", email)
	})
	if err != nil || !remChanged {
		t.Fatalf("RewriteRemoveUserOpEmail = (changed=%v, err=%v)", remChanged, err)
	}
	var parsedRem grpcpb.RemoveUserOperation
	if err := parsedRem.UnmarshalWire(remRewritten); err != nil {
		t.Fatalf("UnmarshalWire RemoveUserOperation: %v", err)
	}
	if want := EncodeShimEmail("in-1", "ali@example.com"); parsedRem.Email != want {
		t.Fatalf("RemoveUserOperation.Email = %q, want %q", parsedRem.Email, want)
	}

	// AddInboundRequest per Xray-core/app/proxyman/config.proto:
	// field 1: InboundHandlerConfig -> field 1: tag, field 3: proxy_settings (TypedMessage)
	// -> field 1: type, field 2: server config -> field 1 (or 3 for shadowsocks_2022): repeated User.
	for _, tc := range []struct {
		name      string
		typeName  string
		usersSlot uint64
	}{
		{"vless", "xray.proxy.vless.inbound.Config", 1},
		{"shadowsocks_2022", "xray.proxy.shadowsocks_2022.MultiUserServerConfig", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverCfg := grpcpb.AppendBytesFieldWire(nil, protowire.Number(tc.usersSlot), userWire)
			typedMsg := grpcpb.AppendBytesFieldWire(nil, 1, []byte(tc.typeName))
			typedMsg = grpcpb.AppendBytesFieldWire(typedMsg, 2, serverCfg)
			handlerCfg := grpcpb.AppendBytesFieldWire(nil, 1, []byte("in-1"))
			handlerCfg = grpcpb.AppendBytesFieldWire(handlerCfg, 3, typedMsg)
			addInbReq := grpcpb.AppendBytesFieldWire(nil, 1, handlerCfg)

			addInbRewritten, err := grpcpb.RewriteAddInboundReqEmail(addInbReq, "", func(tag, email string) string {
				return EncodeShimEmail(tag, email)
			})
			if err != nil {
				t.Fatalf("RewriteAddInboundReqEmail: %v", err)
			}
			if !bytes.Contains(addInbRewritten, []byte(EncodeShimEmail("in-1", "ali@example.com"))) {
				t.Fatalf("%s AddInboundRequest did not rewrite client email", tc.name)
			}
			if !bytes.Contains(addInbRewritten, credPayload) {
				t.Fatalf("%s AddInboundRequest corrupted credential payload", tc.name)
			}
		})
	}
}

func TestProxyAddInboundAndLiveAddRemoveUser(t *testing.T) {
	dir := t.TempDir()
	backend := newFakeXrayBackend()
	backendSock := startFakeBackend(t, dir, backend)
	frontAddr := reserveLoopbackAddr(t)

	var capturedAdd []byte
	backend.onAddInbound = func(raw []byte) {
		capturedAdd = append([]byte(nil), raw...)
	}

	proxy, err := StartProxy(t.Context(), ProxyConfig{
		FrontendListen: frontAddr,
		BackendNetwork: "unix",
		BackendAddress: backendSock,
		Snapshot: PolicySnapshot{
			Generation: 1,
			Inbounds: map[string]InboundPolicy{
				"in-1": {InboundID: 1, Tag: "in-1", HasScope: true, RuleID: 1, FactorPPM: 2_000_000},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })

	conn, err := dialTestFrontend(frontAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	userWire := grpcpb.AppendBytesFieldWire(nil, 2, []byte("ali@example.com"))
	serverCfg := grpcpb.AppendBytesFieldWire(nil, 1, userWire)
	typedMsg := grpcpb.AppendBytesFieldWire(nil, 1, []byte("xray.proxy.vless.inbound.Config"))
	typedMsg = grpcpb.AppendBytesFieldWire(typedMsg, 2, serverCfg)
	handlerCfg := grpcpb.AppendBytesFieldWire(nil, 1, []byte("in-1"))
	handlerCfg = grpcpb.AppendBytesFieldWire(handlerCfg, 3, typedMsg)
	addInbReq := grpcpb.AppendBytesFieldWire(nil, 1, handlerCfg)

	hc := grpcpb.NewHandlerServiceClient(conn)
	if _, err := hc.Passthrough(t.Context(), "AddInbound", &grpcpb.RawBytes{Data: addInbReq}); err != nil {
		t.Fatalf("AddInbound: %v", err)
	}
	if !bytes.Contains(capturedAdd, []byte(EncodeShimEmail("in-1", "ali@example.com"))) {
		t.Fatalf("backend AddInbound did not receive shim email; raw=%x", capturedAdd)
	}

	// Live RemoveUser after factor was turned OFF (policy gen 2) must STILL remove
	// the shim-registered email in Xray so no orphaned active user stays connected!
	proxy.Reload(PolicySnapshot{Generation: 2}, nil)
	remAny, err := grpcpb.EncodeRemoveUserAny("ali@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hc.AlterInbound(t.Context(), &grpcpb.AlterInboundRequest{Tag: "in-1", Operation: remAny}); err != nil {
		t.Fatalf("AlterInbound RemoveUser: %v", err)
	}
	backend.mu.Lock()
	removed := append([]string(nil), backend.removedUsers["in-1"]...)
	backend.mu.Unlock()
	wantShim := EncodeShimEmail("in-1", "ali@example.com")
	foundShim := false
	for _, e := range removed {
		if e == wantShim {
			foundShim = true
		}
	}
	if !foundShim {
		t.Fatalf("RemoveUser did not remove shim email %q; removed=%q", wantShim, removed)
	}
}

func TestConfigRejectsOversizedOrInvalidInputs(t *testing.T) {
	if _, err := RewriteConfig(nil, PolicySnapshot{}, "127.0.0.1:10085"); err == nil {
		t.Fatalf("expected error on empty config")
	}
	if _, err := RewriteConfig([]byte(`{"api":{"tag":"api"}}`), PolicySnapshot{}, "0.0.0.0:10085"); err == nil {
		t.Fatalf("expected error on non-loopback backend listen address")
	}
	if _, err := RewriteConfig([]byte(`{"api":{"tag":"api"}}`), PolicySnapshot{}, "/run/x.sock"); err == nil {
		t.Fatalf("expected error on unix socket path instead of loopback tcp")
	}
	big := bytes.Repeat([]byte("a"), maxConfigBytes+1)
	if _, err := RewriteConfig(big, PolicySnapshot{}, "127.0.0.1:10085"); err == nil {
		t.Fatalf("expected error on oversized config")
	}
	if _, err := RewriteConfig([]byte(`{}`), PolicySnapshot{}, "127.0.0.1:10085"); err != ErrNoAPISection {
		t.Fatalf("expected ErrNoAPISection when api section is missing, got %v", err)
	}
	if _, err := RewriteConfig([]byte(`{"api":null,"inbounds":null}`), PolicySnapshot{}, "127.0.0.1:10085"); err != ErrNoAPISection {
		t.Fatalf("expected ErrNoAPISection when api is null, got %v", err)
	}
}

func TestPolicyStoreRejectsSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := dir + "/real.json"
	if err := json.Unmarshal([]byte(`{"Generation":1}`), &PolicySnapshot{}); err != nil {
		t.Fatal(err)
	}
	if err := NewPolicyStore(real).Write(PolicySnapshot{Generation: 1}); err != nil {
		t.Fatal(err)
	}
	link := dir + "/link.json"
	if err := createTestSymlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPolicyStore(link).Load(); err == nil {
		t.Fatalf("expected PolicyStore.Load to refuse symlink")
	}
}
