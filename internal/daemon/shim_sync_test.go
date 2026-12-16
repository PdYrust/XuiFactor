package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/PdYrust/XuiFactor/internal/engine"
	"github.com/PdYrust/XuiFactor/internal/shim"
	"github.com/PdYrust/XuiFactor/internal/store"
)

func syncShimPolicy(ctx context.Context, st *store.Store, ps *shim.PolicyStore, _ any) (int64, error) {
	return SyncShimPolicy(ctx, st, ps, time.Unix(1700000000, 0))
}

func TestShimPolicySyncPublishesEffectiveFactorsPerInbound(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	h.addInbound(t, 2, nil)
	h.addInbound(t, 3, nil)
	h.addClient(t, 1, "ali@example.com", 0, 0, 0, "", 1, 2, 3)
	h.addClient(t, 2, "vip@example.com", 0, 0, 0, "", 1, 3)

	// inbound 1 -> scope 2x, inbound 2 -> scope 3x, inbound 3 -> no scope.
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("enable ib1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(2)}); err != nil {
		t.Fatalf("enable ib2: %v", err)
	}

	ps := shim.NewPolicyStore(t.TempDir() + "/shim-policy.json")
	gen, err := SyncShimPolicy(ctx, h.store, ps, h.clock)
	if err != nil {
		t.Fatalf("SyncShimPolicy: %v", err)
	}
	if gen != 1 {
		t.Fatalf("generation = %d, want 1", gen)
	}
	snap, err := ps.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if snap.PanelRole != "standalone" {
		t.Fatalf("panel_role = %q, want standalone", snap.PanelRole)
	}
	ib1 := snap.Inbounds["inbound-1"]
	if !ib1.HasScope || ib1.FactorPPM != 2_000_000 || ib1.RuleID == 0 {
		t.Fatalf("inbound-1 policy = %+v, want scope 2x", ib1)
	}
	if ib2 := snap.Inbounds["inbound-2"]; !ib2.HasScope || ib2.FactorPPM != 3_000_000 {
		t.Fatalf("inbound-2 policy = %+v, want scope 3x", ib2)
	}
	if ib3 := snap.Inbounds["inbound-3"]; ib3.HasScope {
		t.Fatalf("inbound-3 policy = %+v, want no scope", ib3)
	}

	// Single-user rule on vip (inbound 3) with 5x is published per client.
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "vip@example.com", InboundID: i64ptr(3), Factor: "5"}); err != nil {
		t.Fatalf("enable vip: %v", err)
	}
	gen2, err := SyncShimPolicy(ctx, h.store, ps, h.clock)
	if err != nil {
		t.Fatalf("SyncShimPolicy 2: %v", err)
	}
	if gen2 != 2 {
		t.Fatalf("generation = %d, want 2", gen2)
	}
	snap, _ = ps.Load()
	vip := snap.Clients["vip@example.com"]
	if !vip.HasSingleRule || vip.SinglePPM != 5_000_000 || vip.SingleInboundID != 3 {
		t.Fatalf("vip policy = %+v, want single 5x on inbound 3", vip)
	}
}

func TestShimPolicySyncPublishesExcludeAndOverrideAndGlobalScope(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	h.addInbound(t, 2, nil)
	h.addClient(t, 1, "ex@example.com", 0, 0, 0, "", 1, 2)
	h.addClient(t, 2, "ov@example.com", 0, 0, 0, "", 1, 2)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable global: %v", err)
	}
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "ex@example.com", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "ov@example.com", InboundID: i64ptr(2), Factor: "7"}); err != nil {
		t.Fatalf("override: %v", err)
	}

	ps := shim.NewPolicyStore(t.TempDir() + "/shim-policy.json")
	if _, err := SyncShimPolicy(ctx, h.store, ps, h.clock); err != nil {
		t.Fatalf("SyncShimPolicy: %v", err)
	}
	snap, err := ps.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if snap.Global == nil || !snap.Global.HasScope || snap.Global.FactorPPM != 2_000_000 {
		t.Fatalf("global = %+v, want scope 2x", snap.Global)
	}
	if ex := snap.Clients["ex@example.com"]; !ex.Excluded {
		t.Fatalf("ex policy = %+v, want excluded", ex)
	}
	if ov := snap.Clients["ov@example.com"]; !ov.HasOverride || ov.OverridePPM != 7_000_000 {
		t.Fatalf("ov policy = %+v, want override 7x", ov)
	}
}

func TestShimPolicySyncIsNoOpWhenUnchanged(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	h.addClient(t, 1, "ali@example.com", 0, 0, 0, "", 1)
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	ps := shim.NewPolicyStore(t.TempDir() + "/shim-policy.json")
	gen1, err := SyncShimPolicy(ctx, h.store, ps, h.clock)
	if err != nil {
		t.Fatal(err)
	}
	info1, err := ps.Stat()
	if err != nil {
		t.Fatal(err)
	}
	gen2, err := SyncShimPolicy(ctx, h.store, ps, h.clock)
	if err != nil {
		t.Fatal(err)
	}
	if gen1 != gen2 {
		t.Fatalf("unchanged policy republished: gen %d -> %d", gen1, gen2)
	}
	info2, err := ps.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !info1.ModTime().Equal(info2.ModTime()) {
		t.Fatalf("policy file was rewritten although nothing changed")
	}
}

func TestScenarioSingleHostShimPreventsDoubleFactoringAndResolvesExactPerInbound(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil) // will get 2x
	h.addInbound(t, 2, nil) // will get 3x
	h.addInbound(t, 3, nil) // stays 1x

	// One email "ali@example.com" on ALL 3 inbounds of the SAME single server!
	h.addClient(t, 1, "ali@example.com", 0, 0, 0, "", 1, 2, 3)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("enable ib1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(2)}); err != nil {
		t.Fatalf("enable ib2: %v", err)
	}

	// Wire up active shim policy file!
	ps := shim.NewPolicyStore(t.TempDir() + "/shim-policy.json")
	gen, err := SyncShimPolicy(ctx, h.store, ps, h.clock)
	if err != nil {
		t.Fatalf("SyncShimPolicy: %v", err)
	}
	if _, err := ps.Load(); err != nil {
		t.Fatalf("load policy: %v", err)
	}
	if gen != 1 {
		t.Fatalf("gen = %d, want 1", gen)
	}
	h.runner.cfg.ShimEnabled = true
	h.runner.cfg.ShimPolicyPath = ps.Path

	// 1. Simulate traffic arriving through Xray with Shim active:
	//    - inbound-1 (2x): 100 up, 200 down -> shim adds +100 up, +200 down
	//    - inbound-2 (3x): 50 up,  60 down  -> shim adds +100 up, +120 down
	//    - inbound-3 (1x): 300 up, 400 down -> shim adds   +0 up,   +0 down
	//    Total seen by 3x-ui in client_traffics:
	//      raw  = (450, 660)
	//      extra = (200, 320)
	//      total = (650, 980)
	h.setTotal(t, 1, 650, 980)

	// Tick MUST NOT double-factor local traffic while shim is active!
	res, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if res.Applied != 0 {
		t.Fatalf("tick 1 applied = %d, want 0 (shim already factored local inbounds)", res.Applied)
	}
	h.assertTotal(t, 1, 650, 980)

	// Second idle tick: still untouched (no double factoring)!
	res2, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if res2.Applied != 0 {
		t.Fatalf("tick 2 applied = %d, want 0", res2.Applied)
	}
	h.assertTotal(t, 1, 650, 980)

	// 2. Now simulate operator disabling the shim (fallback to sidecar mode):
	//    ali has conflicting local inbounds (2x, 3x, 1x) -> default multi_inbound_policy=skip
	//    protects ali (+50/+60 raw => +50/+60 exact 1x, NO double factoring)!
	h.runner.cfg.ShimEnabled = false
	h.setTotal(t, 1, 700, 1040)
	res3, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("fallback tick: %v", err)
	}
	if res3.Applied != 0 {
		t.Fatalf("fallback tick applied = %d, want 0 under skip", res3.Applied)
	}
	h.assertTotal(t, 1, 700, 1040)
}

func TestScenarioMasterAndNodeWithLocalShimFactorsBothIndependently(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 1, nil)        // local Master inbound 1 (2x, factored by local shim)
	h.addInbound(t, 2, nil)        // local Master inbound 2 (3x, factored by local shim)
	h.addInbound(t, 10, i64ptr(1)) // remote Node 1 inbound 10 (4x, factored by Master tick)

	h.addClient(t, 1, "ali@example.com", 0, 0, 0, "", 1, 2, 10)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("enable local ib1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(2)}); err != nil {
		t.Fatalf("enable local ib2: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "4", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node1 ib10: %v", err)
	}

	ps := shim.NewPolicyStore(t.TempDir() + "/shim-policy.json")
	if _, err := SyncShimPolicy(ctx, h.store, ps, h.clock); err != nil {
		t.Fatalf("SyncShimPolicy: %v", err)
	}
	h.runner.cfg.ShimEnabled = true
	h.runner.cfg.ShimPolicyPath = ps.Path

	// Tick 1: baseline (0, 0) on master and node 1.
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("baseline tick: %v", err)
	}

	// Traffic arrives:
	//   local ib1 (2x): 100/100 -> shim adds +100/+100 => factored local = 200/200
	//   local ib2 (3x): 50/50   -> shim adds +100/+100 => factored local = 150/150
	//   node 1 ib10 (4x): 80/40 -> node_client_traffics = (80, 40)
	//   Total client_traffics seen by 3x-ui = local_factored (350, 350) + node1_raw (80, 40) = (430, 390).
	h.setTotal(t, 1, 430, 390)
	h.setNode(t, 1, "ali@example.com", 80, 40)

	// Tick 2:
	//   - Local slice is owned by shim -> NO duplicate factoring on local (350, 350)!
	//   - Node 1 slice (80, 40) @ 4x -> extra (+240, +120) => new total = (670, 510)!
	res, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if res.Applied != 1 {
		t.Fatalf("tick 2 applied = %d, want 1 (for remote node 1)", res.Applied)
	}
	h.assertTotal(t, 1, 670, 510)
}
