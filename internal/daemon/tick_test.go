package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/PdYrust/XuiFactor/internal/config"
	"github.com/PdYrust/XuiFactor/internal/engine"
	"github.com/PdYrust/XuiFactor/internal/policy"
	"github.com/PdYrust/XuiFactor/internal/store"
)

func TestTickAppliesFactorFive(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 150, 300)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 150, lastDown: 300})
}

func TestTickAppliesFactorOnePointTwoWithRemainders(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "1.2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}

	setCounters(t, h.dbPath, 1, 103, 204)
	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("first tick: %v", err)
	}
	if result.Baselined != 1 || result.Applied != 0 {
		t.Fatalf("first result = %#v, want one baseline and no apply", result)
	}
	assertCounters(t, h.dbPath, 1, 103, 204)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{
		lastUp:   103,
		lastDown: 204,
		remUp:    600000,
		remDown:  800000,
	})

	setCounters(t, h.dbPath, 1, 105, 205)
	result, err = h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("second applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 106, 206)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 106, lastDown: 206})
}

func TestTickFactorOneOnlyUpdatesBaseline(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "1"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setCounters(t, h.dbPath, 1, 125, 230)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Baselined != 1 || result.Applied != 0 {
		t.Fatalf("result = %#v, want one baseline and no apply", result)
	}
	assertCounters(t, h.dbPath, 1, 125, 230)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 125, lastDown: 230})
}

func TestDisabledRulesDoNotMutateCounters(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, err := h.engine.Disable(ctx, engine.RuleSelector{Email: "user@example.com"}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 0 {
		t.Fatalf("active clients = %d, want 0", result.ActiveClients)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
}

func TestPausedRulesDoNotMutateCounters(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, err := h.engine.Pause(ctx, engine.RuleSelector{Email: "user@example.com"}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 0 {
		t.Fatalf("active clients = %d, want 0", result.ActiveClients)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
}

func TestDisableKeepsPreviouslyFactoredResults(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	assertCounters(t, h.dbPath, 1, 150, 300)

	if _, err := h.engine.Disable(ctx, engine.RuleSelector{Email: "user@example.com"}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	setCounters(t, h.dbPath, 1, 160, 320)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick after disable: %v", err)
	}
	assertCounters(t, h.dbPath, 1, 160, 320)
}

func TestCounterDecreaseRebaselinesWithoutFactorWrite(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setRuleClientRemainders(t, h.dbPath, 1, 123, 456)
	setCounters(t, h.dbPath, 1, 90, 210)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Rebaselined != 1 || result.Applied != 0 {
		t.Fatalf("result = %#v, want one rebaseline and no apply", result)
	}
	assertCounters(t, h.dbPath, 1, 90, 210)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 90, lastDown: 210})
	if got := countEvents(t, h.dbPath, store.EventClientReset); got != 1 {
		t.Fatalf("reset events = %d, want 1", got)
	}
}

func TestMissingClientRowIsMarkedAndSkipped(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	deleteClientTraffic(t, h.dbPath, 1)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Reconciled != 1 || result.Missing != 0 {
		t.Fatalf("result = %#v, want one reconciliation and no target-loop missing", result)
	}
	if !ruleClientMissing(t, h.dbPath, 1) {
		t.Fatalf("expected missing_since to be set")
	}
	if got := countEvents(t, h.dbPath, store.EventClientMissing); got != 1 {
		t.Fatalf("missing events = %d, want 1", got)
	}
}

func TestDuplicateActiveTargetsFailSafely(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	insertDuplicateActiveTarget(t, h.dbPath)
	setCounters(t, h.dbPath, 1, 110, 220)

	_, err := h.runner.Tick(ctx)
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
}

func TestPersistentScopeAutoEnrollsNewClientOnTick(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "second@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 1 || result.Applied != 0 {
		t.Fatalf("result = %#v, want one enrollment and no apply", result)
	}
	assertCounters(t, h.dbPath, 2, 1000, 2000)
	assertRuleClient(t, h.dbPath, 2, ruleClientState{lastUp: 1000, lastDown: 2000})
	if !ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("expected scope rule client for traffic 2")
	}
	if got := countEvents(t, h.dbPath, store.EventScopeEnroll); got != 1 {
		t.Fatalf("scope enroll events = %d, want 1", got)
	}

	setCounters(t, h.dbPath, 2, 1010, 2020)
	result, err = h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 2, 1020, 2040)
}

func TestInboundScopeDoesNotEnrollDifferentInbound(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	insertTickTraffic(t, h.dbPath, 2, 2, 1, "second@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 0 {
		t.Fatalf("enrolled = %d, want 0", result.Enrolled)
	}
	if ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("different inbound client was enrolled")
	}
}

func TestExcludedClientReceivesNoFactorWhenInboundScopeMatches(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{
		{id: 1, inboundID: 1, email: "excluded@example.com", up: 100, down: 200},
		{id: 2, inboundID: 1, email: "active@example.com", up: 400, down: 500},
	})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "excluded@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	setCounters(t, h.dbPath, 2, 410, 520)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 1 || result.Applied != 1 {
		t.Fatalf("result = %#v, want one effective applied client", result)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	assertCounters(t, h.dbPath, 2, 420, 540)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 110, lastDown: 220})
	assertRuleClient(t, h.dbPath, 2, ruleClientState{lastUp: 420, lastDown: 540})
}

func TestExcludedClientReceivesNoFactorWhenGlobalScopeMatches(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "excluded@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "excluded@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 0 || result.Applied != 0 {
		t.Fatalf("result = %#v, want no effective factor clients", result)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 110, lastDown: 220})
}

func TestUnexcludeResumesFromCurrentBaselineWithoutRetroactiveFactor(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "user@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("excluded tick: %v", err)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 110, lastDown: 220})

	if _, err := h.engine.Unexclude(ctx, engine.ExcludeSelector{Email: "user@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("unexclude: %v", err)
	}
	setCounters(t, h.dbPath, 1, 120, 240)
	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick after unexclude: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 130, 260)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 130, lastDown: 260})
}

func TestUnexcludeBeforeAnyTickDoesNotFactorExcludedTraffic(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "user@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	if _, err := h.engine.Unexclude(ctx, engine.ExcludeSelector{Email: "user@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("unexclude: %v", err)
	}

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 0 {
		t.Fatalf("applied = %d, want 0 for traffic from the excluded period", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
}

func TestOverrideClientUsesOverrideFactorWhenInboundScopeMatches(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{
		{id: 1, inboundID: 1, email: "override@example.com", up: 100, down: 200},
		{id: 2, inboundID: 1, email: "scope@example.com", up: 400, down: 500},
	})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "override@example.com", InboundID: &inboundID, Factor: "1.2"}); err != nil {
		t.Fatalf("override: %v", err)
	}
	explain, err := h.engine.Explain(ctx, engine.ExplainRequest{Email: "override@example.com", InboundID: &inboundID})
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	if explain.Decision.SourceType != policy.SourceUserOverride || explain.Decision.FactorPPM != 1_200_000 {
		t.Fatalf("explain decision = %#v, want override before tick", explain.Decision)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	setCounters(t, h.dbPath, 2, 410, 520)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 2 || result.Applied != 2 {
		t.Fatalf("result = %#v, want two effective applied clients", result)
	}
	assertCounters(t, h.dbPath, 1, 112, 224)
	assertCounters(t, h.dbPath, 2, 420, 540)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 112, lastDown: 224})
	assertRuleClient(t, h.dbPath, 2, ruleClientState{lastUp: 420, lastDown: 540})
}

func TestOverrideClientUsesOverrideFactorWhenGlobalScopeMatches(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "override@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "override@example.com", InboundID: &inboundID, Factor: "1.2"}); err != nil {
		t.Fatalf("override: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 1 || result.Applied != 1 {
		t.Fatalf("result = %#v, want one override-applied client", result)
	}
	assertCounters(t, h.dbPath, 1, 112, 224)
}

func TestExcludeWinsOverOverride(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "policy@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "policy@example.com", InboundID: &inboundID, Factor: "1.2"}); err != nil {
		t.Fatalf("override: %v", err)
	}
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "policy@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 0 || result.Applied != 0 {
		t.Fatalf("result = %#v, want exclude to suppress override and scope", result)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 110, lastDown: 220})
}

func TestUpdatingOverrideRefreshesBaselineWithoutRetroactiveFactor(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "override@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "override@example.com", InboundID: &inboundID, Factor: "1.2"}); err != nil {
		t.Fatalf("override: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "override@example.com", InboundID: &inboundID, Factor: "1.5"}); err != nil {
		t.Fatalf("update override: %v", err)
	}
	setCounters(t, h.dbPath, 1, 120, 240)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick after update: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 125, 250)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 125, lastDown: 250})
}

func TestRemoveOverrideResumesScopeFromCurrentBaseline(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "override@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "override@example.com", InboundID: &inboundID, Factor: "1.2"}); err != nil {
		t.Fatalf("override: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("override tick: %v", err)
	}
	assertCounters(t, h.dbPath, 1, 112, 224)

	setCounters(t, h.dbPath, 1, 120, 240)
	if _, err := h.engine.RemoveOverride(ctx, engine.OverrideSelector{Email: "override@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("remove override: %v", err)
	}
	setCounters(t, h.dbPath, 1, 130, 260)
	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick after remove override: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 140, 280)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 140, lastDown: 280})
}

func TestLimitedOnlyScopeExcludesFutureUnlimitedClients(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "limited@example.com", up: 100, down: 200}})
	defer h.store.Close()
	setTickTotal(t, h.dbPath, 1, 100)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", LimitedOnly: true}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "unlimited@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 0 {
		t.Fatalf("enrolled = %d, want 0", result.Enrolled)
	}
	if ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("unlimited client was enrolled")
	}
}

func TestIncludeDisabledScopeEnrollsFutureDisabledClients(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "enabled@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", IncludeDisabledClients: true}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	insertTickTraffic(t, h.dbPath, 2, 1, 0, "disabled@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 1 {
		t.Fatalf("enrolled = %d, want 1", result.Enrolled)
	}
	if !ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("disabled client was not enrolled")
	}
}

func TestSnapshotScopeDoesNotAutoEnrollFutureClients(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", Once: true}); err != nil {
		t.Fatalf("enable all once: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "second@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 0 {
		t.Fatalf("enrolled = %d, want 0", result.Enrolled)
	}
	if ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("snapshot scope enrolled future client")
	}
}

func TestDisableAllStopsFutureScopeEnrollment(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	if _, err := h.engine.DisableAll(ctx, engine.BulkSelector{}); err != nil {
		t.Fatalf("disable all: %v", err)
	}
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "second@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 0 || result.ActiveClients != 0 {
		t.Fatalf("result = %#v, want no enrollment and no active clients", result)
	}
	if ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("disabled scope enrolled future client")
	}
}

func TestPauseAllStopsFutureScopeEnrollment(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	if _, err := h.engine.PauseAll(ctx, engine.BulkSelector{}); err != nil {
		t.Fatalf("pause all: %v", err)
	}
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "second@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 0 || result.ActiveClients != 0 {
		t.Fatalf("result = %#v, want no enrollment and no active clients", result)
	}
	if ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("paused scope enrolled future client")
	}
}

func TestResumeAllRefreshesScopeBaselinesAndEnrollment(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	if _, err := h.engine.PauseAll(ctx, engine.BulkSelector{}); err != nil {
		t.Fatalf("pause all: %v", err)
	}
	setCounters(t, h.dbPath, 1, 500, 600)
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "second@example.com", 1000, 2000, 0)
	if result, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("paused tick: %v", err)
	} else if result.Enrolled != 0 {
		t.Fatalf("paused tick enrolled = %d, want 0", result.Enrolled)
	}

	result, err := h.engine.ResumeAll(ctx, engine.BulkSelector{})
	if err != nil {
		t.Fatalf("resume all: %v", err)
	}
	if result.Changed != 1 {
		t.Fatalf("resume result = %#v, want changed 1", result)
	}
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 500, lastDown: 600})

	tickResult, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("resumed tick: %v", err)
	}
	if tickResult.Enrolled != 1 {
		t.Fatalf("enrolled = %d, want 1", tickResult.Enrolled)
	}
	if !ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("resumed scope did not enroll future client")
	}
	assertRuleClient(t, h.dbPath, 2, ruleClientState{lastUp: 1000, lastDown: 2000})
}

func TestAutoEnrolledClientDoesNotApplyOldTrafficRetroactively(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "5"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "late@example.com", 900, 1000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 1 || result.Applied != 0 {
		t.Fatalf("result = %#v, want one enrollment and no apply", result)
	}
	assertCounters(t, h.dbPath, 2, 900, 1000)
}

func TestScopeAutoEnrollConflictIsSkippedSafely(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "conflict@example.com", 1000, 2000, 0)
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "conflict@example.com", Factor: "3"}); err != nil {
		t.Fatalf("enable single conflict target: %v", err)
	}

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.EnrollSkipped != 1 || result.Enrolled != 0 {
		t.Fatalf("result = %#v, want one skipped enrollment", result)
	}
	if ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("conflicting client was enrolled into scope")
	}
	if got := countEvents(t, h.dbPath, store.EventScopeSkip); got != 1 {
		t.Fatalf("scope skip events = %d, want 1", got)
	}
	assertCounters(t, h.dbPath, 2, 1000, 2000)

	result, err = h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if result.EnrollSkipped != 0 || result.HasWork() {
		t.Fatalf("second tick result = %#v, want no repeated skip", result)
	}
	if got := countEvents(t, h.dbPath, store.EventScopeSkip); got != 1 {
		t.Fatalf("scope skip events after second tick = %d, want 1", got)
	}
}

func TestConsolidatedClientDoesNotDoubleApplyOnNextTick(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", InboundID: &inboundID, Factor: "2"}); err != nil {
		t.Fatalf("enable single: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all consolidate: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 120, 240)
	if got := countActiveTargetsForTraffic(t, h.dbPath, 1); got != 1 {
		t.Fatalf("active targets = %d, want 1", got)
	}
}

func TestPersistentAutoEnrollWorksAfterConsolidation(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", InboundID: &inboundID, Factor: "2"}); err != nil {
		t.Fatalf("enable single: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all consolidate: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "future@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 1 {
		t.Fatalf("enrolled = %d, want 1", result.Enrolled)
	}
	if !ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("future client was not enrolled into consolidated scope")
	}
	assertRuleClient(t, h.dbPath, 2, ruleClientState{lastUp: 1000, lastDown: 2000})
}

func TestInboundScopeEffectiveDecisionWinsOverGlobalScope(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "5"}); err != nil {
		t.Fatalf("enable global scope: %v", err)
	}
	globalRuleID := scopeRuleID(t, h.dbPath)
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable inbound scope: %v", err)
	}
	inboundRuleID := scopeRuleIDForInbound(t, h.dbPath, inboundID)
	insertScopeRuleClient(t, h.dbPath, inboundRuleID, 1)
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.ActiveClients != 1 || result.Applied != 1 {
		t.Fatalf("result = %#v, want one effective applied client", result)
	}
	assertCounters(t, h.dbPath, 1, 120, 240)
	assertRuleClientForRule(t, h.dbPath, inboundRuleID, 1, ruleClientState{lastUp: 120, lastDown: 240})
	assertRuleClientForRule(t, h.dbPath, globalRuleID, 1, ruleClientState{lastUp: 120, lastDown: 240})

	db := openTickDB(t, h.dbPath)
	execTickSQL(t, db, `UPDATE xui_factor_rules SET state='disabled' WHERE id=?`, inboundRuleID)
	db.Close()
	setCounters(t, h.dbPath, 1, 130, 260)

	result, err = h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if result.ActiveClients != 1 || result.Applied != 1 {
		t.Fatalf("second result = %#v, want one global applied client", result)
	}
	assertCounters(t, h.dbPath, 1, 170, 340)
	assertRuleClientForRule(t, h.dbPath, globalRuleID, 1, ruleClientState{lastUp: 170, lastDown: 340})
}

func TestAutoCleanupRunsDuringTickWhenEnabled(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	deleteClientTraffic(t, h.dbPath, 1)
	setRuleClientMissingSince(t, h.dbPath, 1, 1_699_999_000)
	h.runner.cfg.AutoCleanup = true

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Reconciled != 1 || result.Missing != 0 {
		t.Fatalf("result = %#v, want one reconciliation and no target-loop missing", result)
	}
	if got := countRuleClients(t, h.dbPath); got != 0 {
		t.Fatalf("rule clients = %d, want 0", got)
	}
	if got := countEvents(t, h.dbPath, store.EventClientPruned); got != 1 {
		t.Fatalf("client prune events = %d, want 1", got)
	}
}

func TestAutoCleanupDoesNotRunWhenDisabled(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	deleteClientTraffic(t, h.dbPath, 1)
	setRuleClientMissingSince(t, h.dbPath, 1, 1_699_999_000)
	h.runner.cfg.AutoCleanup = false

	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if got := countRuleClients(t, h.dbPath); got != 1 {
		t.Fatalf("rule clients = %d, want 1", got)
	}
}

func TestInboundPointerDriftIsAdoptedAndKeepsApplying(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	updateTrafficIdentity(t, h.dbPath, 1, 2, "user@example.com", 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 1 || result.Missing != 0 {
		t.Fatalf("result = %#v, want applied 1 missing 0", result)
	}
	assertCounters(t, h.dbPath, 1, 150, 300)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 150, lastDown: 300})
	if got := ruleClientInboundID(t, h.dbPath, 1); got != 2 {
		t.Fatalf("rule client inbound = %d, want adopted 2", got)
	}
	if got := countEvents(t, h.dbPath, store.EventClientMissing); got != 0 {
		t.Fatalf("missing events = %d, want 0", got)
	}
}

func TestExcludePolicySurvivesInboundPointerDrift(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	driftedInbound := int64(2)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2"}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "user@example.com", InboundID: &inboundID}); err != nil {
		t.Fatalf("exclude: %v", err)
	}
	updateTrafficIdentity(t, h.dbPath, 1, driftedInbound, "user@example.com", 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("excluded tick: %v", err)
	}
	if result.Applied != 0 {
		t.Fatalf("result = %#v, want no applied factor while excluded", result)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	if got := ruleClientInboundID(t, h.dbPath, 1); got != driftedInbound {
		t.Fatalf("suppressed baseline inbound = %d, want adopted %d", got, driftedInbound)
	}

	if _, err := h.engine.Unexclude(ctx, engine.ExcludeSelector{Email: "user@example.com", InboundID: &driftedInbound}); err != nil {
		t.Fatalf("unexclude through membership: %v", err)
	}
	setCounters(t, h.dbPath, 1, 120, 240)
	result, err = h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("resumed tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("result = %#v, want factor applied after unexclude", result)
	}
	assertCounters(t, h.dbPath, 1, 130, 260)
}

func TestTickDoesNotApplyRuleReconciledDuringTick(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "disabled@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "disabled@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setTickEnable(t, h.dbPath, 1, 0)
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Reconciled != 1 || result.ActiveClients != 0 || result.Applied != 0 {
		t.Fatalf("result = %#v, want reconciled rule skipped before counter updates", result)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	if got := countTickRulesInState(t, h.dbPath, store.StateOrphaned); got != 1 {
		t.Fatalf("orphaned rules = %d, want 1", got)
	}
}

func TestSameEmailDifferentTrafficIDUsesFreshScopeBaseline(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "same@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "5", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	deleteClientTraffic(t, h.dbPath, 1)
	insertTickTraffic(t, h.dbPath, 2, 1, 1, "same@example.com", 1000, 2000, 0)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Enrolled != 1 || result.Missing != 1 || result.Applied != 0 {
		t.Fatalf("result = %#v, want enrolled 1 missing 1 applied 0", result)
	}
	if !ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("new traffic id was not enrolled")
	}
	assertRuleClient(t, h.dbPath, 2, ruleClientState{lastUp: 1000, lastDown: 2000})
	assertCounters(t, h.dbPath, 2, 1000, 2000)
}

func TestPersistentInboundScopeEnrollsAfterStaleClientPruned(t *testing.T) {
	ctx := context.Background()
	inboundID := int64(1)
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "old@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &inboundID}); err != nil {
		t.Fatalf("enable all: %v", err)
	}
	ruleID := scopeRuleID(t, h.dbPath)
	deleteClientTraffic(t, h.dbPath, 1)
	setRuleClientMissingSince(t, h.dbPath, 1, 1_699_999_000)
	h.runner.cfg.AutoCleanup = true
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("cleanup tick: %v", err)
	}
	if ruleClientExistsForRule(t, h.dbPath, ruleID, 1) {
		t.Fatalf("stale client was not pruned")
	}

	insertTickTraffic(t, h.dbPath, 2, 1, 1, "new@example.com", 500, 600, 0)
	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("enroll tick: %v", err)
	}
	if result.Enrolled != 1 {
		t.Fatalf("enrolled = %d, want 1", result.Enrolled)
	}
	if !ruleClientExistsForRule(t, h.dbPath, ruleID, 2) {
		t.Fatalf("new matching client was not enrolled")
	}
}

func TestCompareAndSwapRaceRollsBackTick(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	h.runner.beforeCounterUpdate = func(ctx context.Context, tx *store.Tx, _ store.ActiveRuleClient, current store.ClientTraffic) error {
		_, err := tx.ExecContext(ctx, `UPDATE client_traffics SET up = up + 1 WHERE id = ?`, current.ID)
		return err
	}

	_, err := h.runner.Tick(ctx)
	if !errors.Is(err, store.ErrRace) {
		t.Fatalf("expected race error, got %v", err)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 100, lastDown: 200})
}

func TestTickRaceRollsBackAlreadyAppliedTargets(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{
		{id: 1, inboundID: 1, email: "first@example.com", up: 100, down: 200},
		{id: 2, inboundID: 1, email: "second@example.com", up: 100, down: 200},
	})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "first@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable first: %v", err)
	}
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "second@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable second: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	setCounters(t, h.dbPath, 2, 110, 220)
	h.runner.beforeCounterUpdate = func(ctx context.Context, tx *store.Tx, _ store.ActiveRuleClient, current store.ClientTraffic) error {
		if current.ID != 2 {
			return nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE client_traffics SET up = up + 1 WHERE id = ?`, current.ID)
		return err
	}

	_, err := h.runner.Tick(ctx)
	if !errors.Is(err, store.ErrRace) {
		t.Fatalf("expected race error, got %v", err)
	}
	if !strings.Contains(err.Error(), "transaction rolled back") {
		t.Fatalf("expected rollback message, got %v", err)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)
	assertCounters(t, h.dbPath, 2, 110, 220)
	assertRuleClient(t, h.dbPath, 1, ruleClientState{lastUp: 100, lastDown: 200})
	assertRuleClient(t, h.dbPath, 2, ruleClientState{lastUp: 100, lastDown: 200})
}

func TestRunTickLogsRecoverableFailure(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	insertDuplicateActiveTarget(t, h.dbPath)

	var errOut bytes.Buffer
	h.runner.err = &errOut
	h.runner.runTick(ctx)

	output := errOut.String()
	if !strings.Contains(output, "tick: error") || !strings.Contains(output, "transaction rolled back") {
		t.Fatalf("expected recoverable tick error log, got %q", output)
	}
}

type tickHarness struct {
	runner *Runner
	engine *engine.Service
	store  *store.Store
	dbPath string
}

type testTraffic struct {
	id        int64
	inboundID int64
	email     string
	up        int64
	down      int64
}

type ruleClientState struct {
	lastUp   int64
	lastDown int64
	remUp    int64
	remDown  int64
}

func newTickHarness(t *testing.T, traffics []testTraffic) tickHarness {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTickSchema(t, dbPath)

	db := openTickDB(t, dbPath)
	for _, traffic := range traffics {
		execTickSQL(t, db, `
			INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
			VALUES(?, ?, 1, ?, ?, ?, 0, 0, 0, 0)
		`, traffic.id, traffic.inboundID, traffic.email, traffic.up, traffic.down)
		insertTickMembership(t, db, traffic.id, traffic.inboundID, traffic.email)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	cfg := config.Defaults()
	cfg.DatabasePath = dbPath
	cfg.BusyTimeout = time.Second
	cfg.PollInterval = time.Second

	st, err := store.Open(ctx, dbPath, cfg.BusyTimeout)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.EnsureReady(ctx); err != nil {
		t.Fatalf("ensure ready: %v", err)
	}
	now := func() time.Time { return time.Unix(1_700_000_000, 0) }
	return tickHarness{
		runner: NewWithClock(st, cfg, nil, nil, now),
		engine: engine.NewWithClock(st, now),
		store:  st,
		dbPath: dbPath,
	}
}

func createTickSchema(t *testing.T, dbPath string) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `CREATE TABLE inbounds (id INTEGER PRIMARY KEY)`)
	execTickSQL(t, db, `CREATE TABLE clients (
		id INTEGER PRIMARY KEY,
		email TEXT
	)`)
	execTickSQL(t, db, `CREATE TABLE client_inbounds (
		client_id INTEGER NOT NULL,
		inbound_id INTEGER NOT NULL
	)`)
	execTickSQL(t, db, `
		CREATE TABLE client_traffics (
			id INTEGER,
			inbound_id INTEGER,
			enable numeric,
			email TEXT UNIQUE,
			up INTEGER,
			down INTEGER,
			expiry_time INTEGER,
			total INTEGER,
			reset INTEGER,
			last_online INTEGER
		)
	`)
}

func TestTickRefusesOnPanelManagedByMaster(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	pushedAt := time.Unix(1_700_000_000, 0).Add(-time.Minute).UnixMilli()
	setMasterPush(t, h.dbPath, pushedAt)
	setCounters(t, h.dbPath, 1, 110, 220)

	if _, err := h.runner.Tick(ctx); !errors.Is(err, ErrManagedPanel) {
		t.Fatalf("tick on a managed panel = %v, want ErrManagedPanel", err)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)

	h.runner.cfg.FactorOnManagedNode = true
	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick with factor_on_managed_node: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("result = %#v, want one applied factor", result)
	}
	assertCounters(t, h.dbPath, 1, 120, 240)
}

func TestTickResumesWhenMasterStopsManagingPanel(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setMasterPush(t, h.dbPath, time.Unix(1_700_000_000, 0).Add(-25*time.Hour).UnixMilli())
	setCounters(t, h.dbPath, 1, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick after the master stopped pushing: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("result = %#v, want one applied factor", result)
	}
}

func TestRunTickLogsRepeatedErrorOnce(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	setMasterPush(t, h.dbPath, time.Unix(1_700_000_000, 0).UnixMilli())
	var out, errOut bytes.Buffer
	h.runner.out = &out
	h.runner.err = &errOut
	h.runner.runTick(ctx)
	h.runner.runTick(ctx)
	if got := strings.Count(errOut.String(), "tick: error"); got != 1 {
		t.Fatalf("logged %d tick errors, want 1: %q", got, errOut.String())
	}

	db := openTickDB(t, h.dbPath)
	execTickSQL(t, db, `DELETE FROM client_global_traffics`)
	db.Close()
	h.runner.runTick(ctx)
	if !strings.Contains(out.String(), "tick: recovered") {
		t.Fatalf("expected recovery log, got %q", out.String())
	}
}

func TestTickCapsFactoredCountersAtPanelTrafficMax(t *testing.T) {
	ctx := context.Background()
	const trafficMax = int64(9_000_000_000_000_000_000)

	h := newTickHarness(t, []testTraffic{
		{id: 1, inboundID: 1, email: "capped@example.com", up: trafficMax - 100, down: 50},
		{id: 2, inboundID: 1, email: "normal@example.com", up: 100, down: 200},
	})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "capped@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable capped: %v", err)
	}
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "normal@example.com", Factor: "5"}); err != nil {
		t.Fatalf("enable normal: %v", err)
	}

	setCounters(t, h.dbPath, 1, trafficMax-90, 60)
	setCounters(t, h.dbPath, 2, 110, 220)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 2 {
		t.Fatalf("applied = %d, want 2", result.Applied)
	}

	var up1, down1 int64
	db := openTickDB(t, h.dbPath)
	defer db.Close()
	if err := db.QueryRow(`SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&up1, &down1); err != nil {
		t.Fatalf("read capped counters: %v", err)
	}
	if up1 != trafficMax-75 || down1 != 75 {
		t.Fatalf("capped counters = up=%d down=%d, want up=%d down=75", up1, down1, trafficMax-75)
	}
	if up1+down1 > trafficMax {
		t.Fatalf("capped up+down = %d exceeds panel TrafficMax %d", up1+down1, trafficMax)
	}
	assertCounters(t, h.dbPath, 2, 150, 300)
}

func TestCapFactoredCounters(t *testing.T) {
	const max = int64(9_000_000_000_000_000_000)
	cases := []struct {
		name                               string
		curUp, curDown, extraUp, extraDown int64
		wantUp, wantDown                   int64
	}{
		{"below the cap", 100, 200, 50, 80, 150, 280},
		{"upload fills the remaining room", max - 100, 50, 400, 0, max - 50, 50},
		{"download fills the remaining room", max - 100, 50, 0, 400, max - 100, 100},
		{"both directions split the remaining room proportionally", max - 100, 50, 60, 400, max - 94, 94},
		{"already at the cap", max, 0, 10, 10, max, 0},
		{"oversized extra cannot overflow", max - 10, 5, max, max, max - 8, 8},
		{"no extra traffic", 10, 20, 0, 0, 10, 20},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, down := capFactoredCounters(tc.curUp, tc.curDown, tc.extraUp, tc.extraDown)
			if up != tc.wantUp || down != tc.wantDown {
				t.Fatalf("capFactoredCounters(%d, %d, %d, %d) = (%d, %d), want (%d, %d)",
					tc.curUp, tc.curDown, tc.extraUp, tc.extraDown, up, down, tc.wantUp, tc.wantDown)
			}
			if up < tc.curUp || down < tc.curDown {
				t.Fatalf("counters decreased: up %d -> %d, down %d -> %d", tc.curUp, up, tc.curDown, down)
			}
			if up+down > max {
				t.Fatalf("up+down = %d exceeds the cap %d", up+down, max)
			}
		})
	}
}

func TestTickDefersDuringSQLitePanelMaintenance(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{{id: 1, inboundID: 1, email: "user@example.com", up: 100, down: 200}})
	defer h.store.Close()

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)

	lockFile, err := os.OpenFile(h.dbPath+".maintenance-lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("create maintenance lock: %v", err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("acquire exclusive maintenance lock: %v", err)
	}

	if _, err := h.runner.Tick(ctx); !errors.Is(err, store.ErrPanelMaintenance) {
		t.Fatalf("tick during SQLite maintenance = %v, want ErrPanelMaintenance", err)
	}
	assertCounters(t, h.dbPath, 1, 110, 220)

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("release exclusive maintenance lock: %v", err)
	}

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick after SQLite maintenance: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("result = %#v, want deferred delta applied after maintenance", result)
	}
	assertCounters(t, h.dbPath, 1, 120, 240)
}

func newNodeTickHarness(t *testing.T) (tickHarness, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	db := openTickDB(t, dbPath)
	execTickSQL(t, db, `CREATE TABLE inbounds (id INTEGER PRIMARY KEY, node_id INTEGER)`)
	execTickSQL(t, db, `CREATE TABLE clients (id INTEGER PRIMARY KEY, email TEXT)`)
	execTickSQL(t, db, `CREATE TABLE client_inbounds (client_id INTEGER NOT NULL, inbound_id INTEGER NOT NULL, PRIMARY KEY(client_id, inbound_id))`)
	execTickSQL(t, db, `CREATE TABLE client_traffics (
		id INTEGER PRIMARY KEY,
		inbound_id INTEGER,
		enable numeric,
		email TEXT UNIQUE,
		up INTEGER,
		down INTEGER,
		expiry_time INTEGER,
		total INTEGER,
		reset INTEGER,
		last_online INTEGER
	)`)
	execTickSQL(t, db, `CREATE TABLE node_client_traffics (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		node_id INTEGER NOT NULL,
		email TEXT NOT NULL,
		up INTEGER NOT NULL DEFAULT 0,
		down INTEGER NOT NULL DEFAULT 0,
		UNIQUE(node_id, email)
	)`)
	execTickSQL(t, db, `INSERT INTO inbounds(id, node_id) VALUES(1, NULL), (2, NULL), (10, 1), (20, 2)`)
	execTickSQL(t, db, `INSERT INTO clients(id, email) VALUES(1, 'ali@example.com')`)
	execTickSQL(t, db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(1, 1), (1, 10), (1, 20)`)
	execTickSQL(t, db, `INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		VALUES(1, 10, 1, 'ali@example.com', 1000, 1000, 0, 0, 0, 0)`)
	execTickSQL(t, db, `INSERT INTO node_client_traffics(node_id, email, up, down) VALUES(1, 'ali@example.com', 300, 400), (2, 'ali@example.com', 200, 100)`)

	cfg := config.Defaults()
	cfg.DatabasePath = dbPath
	cfg.BusyTimeout = time.Second
	cfg.PollInterval = time.Second
	cfg.AutoCleanup = false

	st, err := store.Open(ctx, dbPath, cfg.BusyTimeout)
	if err != nil {
		db.Close()
		t.Fatalf("open store: %v", err)
	}
	if err := st.EnsureReady(ctx); err != nil {
		st.Close()
		db.Close()
		t.Fatalf("ensure ready: %v", err)
	}
	now := func() time.Time { return time.Unix(1_700_000_000, 0) }
	return tickHarness{
		runner: NewWithClock(st, cfg, nil, nil, now),
		engine: engine.NewWithClock(st, now),
		store:  st,
		dbPath: dbPath,
	}, db
}

func TestTickAppliesPerNodeFactorsIndependentlyForSharedEmail(t *testing.T) {
	ctx := context.Background()
	h, db := newNodeTickHarness(t)
	defer db.Close()
	defer h.store.Close()

	// Local inbound 1: no factor. Node 1 (inbound 10): factor 2. Node 2 (inbound 20): factor 3.
	ib10, ib20 := int64(10), int64(20)
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &ib10}); err != nil {
		t.Fatalf("enable node 1 scope: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: &ib20}); err != nil {
		t.Fatalf("enable node 2 scope: %v", err)
	}

	// New traffic: +50/+50 on local, +100/+200 on node 1, +10/+20 on node 2.
	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 400, down = 600 WHERE node_id = 1 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 210, down = 120 WHERE node_id = 2 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE client_traffics SET up = 1160, down = 1270 WHERE id = 1`)

	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1", result.Applied)
	}
	// Expected extra: node 1 (+100/+200) + node 2 (+20/+40) + local (0/0) = (+120/+240).
	assertCounters(t, h.dbPath, 1, 1280, 1510)

	// Next tick: only local (+10/+10) and node 1 (+20/+20) move; node 2 stays idle.
	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 420, down = 620 WHERE node_id = 1 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE client_traffics SET up = 1310, down = 1540 WHERE id = 1`)
	result, err = h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("second applied = %d, want 1", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 1330, 1560)
}

func TestTickAppliesFactorOnlyToFactoredNodeWhenOtherNodeHasNoScope(t *testing.T) {
	ctx := context.Background()
	h, db := newNodeTickHarness(t)
	defer db.Close()
	defer h.store.Close()

	// Only Node 1 (inbound 10) has a factor scope; Node 2 (inbound 20) has none.
	ib10 := int64(10)
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &ib10}); err != nil {
		t.Fatalf("enable node 1 scope: %v", err)
	}

	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 400, down = 600 WHERE node_id = 1 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 700, down = 700 WHERE node_id = 2 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE client_traffics SET up = 1600, down = 1800 WHERE id = 1`)

	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	// Only node 1 delta (+100/+200) gets factored (+100/+200 extra); node 2 (+500/+600) stays untouched.
	assertCounters(t, h.dbPath, 1, 1700, 2000)
}

func TestTickSkipsMultiInboundConflictOnSameHostByDefaultAndHonorsMinMax(t *testing.T) {
	ctx := context.Background()
	h := newTickHarness(t, []testTraffic{
		{id: 1, inboundID: 1, email: "reza@example.com", up: 100, down: 200},
		{id: 2, inboundID: 1, email: "ali@example.com", up: 100, down: 200},
	})
	defer h.store.Close()

	// Attach ali to inbound 2 on the same local host (no factor scope on inbound 2).
	db := openTickDB(t, h.dbPath)
	execTickSQL(t, db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(2, 2)`)
	db.Close()

	ib1 := int64(1)
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &ib1}); err != nil {
		t.Fatalf("enable inbound 1 scope: %v", err)
	}
	setCounters(t, h.dbPath, 1, 110, 220)
	setCounters(t, h.dbPath, 2, 110, 220)

	// Default policy (skip): single-inbound reza gets 2x; multi-inbound ali is protected from wrong factoring.
	result, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick skip: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("applied = %d, want 1 (reza only)", result.Applied)
	}
	assertCounters(t, h.dbPath, 1, 120, 240)
	assertCounters(t, h.dbPath, 2, 110, 220)
	if got := countEvents(t, h.dbPath, store.EventScopeSkip); got != 1 {
		t.Fatalf("conflict skip events = %d, want 1", got)
	}

	// Switching to max applies factor 2 to ali on subsequent traffic (+10/+10 delta -> +10/+10 extra -> 130/240).
	h.runner.cfg.MultiInboundPolicy = config.MultiInboundMax
	setCounters(t, h.dbPath, 2, 120, 230)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick max: %v", err)
	}
	assertCounters(t, h.dbPath, 2, 130, 240)

	// Switching to min protects ali because inbound 2 has no factor.
	h.runner.cfg.MultiInboundPolicy = config.MultiInboundMin
	setCounters(t, h.dbPath, 2, 140, 260)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick min: %v", err)
	}
	assertCounters(t, h.dbPath, 2, 140, 260)
}

func TestTickHandlesNewNodeAndNodeReset(t *testing.T) {
	ctx := context.Background()
	h, db := newNodeTickHarness(t)
	defer db.Close()
	defer h.store.Close()

	// Node 1 starts without a node_client_traffics row; traffic appears after enrollment.
	execTickSQL(t, db, `DELETE FROM node_client_traffics WHERE node_id = 1`)
	execTickSQL(t, db, `DELETE FROM client_inbounds WHERE inbound_id IN (1, 20)`)
	ib10 := int64(10)
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &ib10}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}

	execTickSQL(t, db, `INSERT INTO node_client_traffics(node_id, email, up, down) VALUES(1, 'ali@example.com', 100, 200)`)
	execTickSQL(t, db, `UPDATE client_traffics SET up = 1100, down = 1200 WHERE id = 1`)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick new node: %v", err)
	}
	assertCounters(t, h.dbPath, 1, 1200, 1400)

	// Node 1 resets while local advances slightly; delta restarts from the post-reset value.
	execTickSQL(t, db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(1, 1)`)
	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 50, down = 100 WHERE node_id = 1 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE client_traffics SET up = 1350, down = 1600 WHERE id = 1`)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick after node reset: %v", err)
	}
	// Node 1 post-reset delta is 50/100 (extra +50/+100); local delta is 100/100 (unfactored).
	assertCounters(t, h.dbPath, 1, 1400, 1700)
}

func TestTickGlobalScopeOverriddenByInboundScopeOnOneNodeOnly(t *testing.T) {
	ctx := context.Background()
	h, db := newNodeTickHarness(t)
	defer db.Close()
	defer h.store.Close()

	// Global scope factor 5, Node 1 scope factor 2. ali is on Node 1 and Node 2.
	execTickSQL(t, db, `DELETE FROM client_inbounds WHERE inbound_id = 1`)
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "5"}); err != nil {
		t.Fatalf("enable global: %v", err)
	}
	ib10 := int64(10)
	// Manually materialize inbound scope 10 alongside global scope to test per-node precedence.
	now := int64(1_700_000_000)
	res, err := db.Exec(`INSERT INTO xui_factor_rules(name, inbound_id, email, factor_ppm, state, created_at, updated_at, activated_at)
		VALUES('', 10, '', 2000000, 'active', ?, ?, ?)`, now, now, now)
	if err != nil {
		t.Fatalf("insert inbound scope rule: %v", err)
	}
	ruleID, _ := res.LastInsertId()
	execTickSQL(t, db, `INSERT INTO xui_factor_scopes(rule_id, inbound_id, limited_only, include_disabled_clients, once, created_at, updated_at)
		VALUES(?, 10, 0, 0, 0, ?, ?)`, ruleID, now, now)
	execTickSQL(t, db, `INSERT INTO xui_factor_rule_clients(rule_id, traffic_id, inbound_id, email, last_up, last_down, rem_up, rem_down, updated_at)
		VALUES(?, 1, 10, 'ali@example.com', 1000, 1000, 0, 0, ?)`, ruleID, now)
	execTickSQL(t, db, `INSERT INTO xui_factor_rule_client_nodes(rule_id, traffic_id, node_id, last_up, last_down, rem_up, rem_down, updated_at)
		VALUES(?, 1, 1, 300, 400, 0, 0, ?)`, ruleID, now)
	_ = ib10

	// Node 1 moves +100/+200 (factor 2 -> extra +100/+200); Node 2 moves +10/+20 (factor 5 -> extra +40/+80).
	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 400, down = 600 WHERE node_id = 1 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE node_client_traffics SET up = 210, down = 120 WHERE node_id = 2 AND email = 'ali@example.com'`)
	execTickSQL(t, db, `UPDATE client_traffics SET up = 1110, down = 1220 WHERE id = 1`)

	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	assertCounters(t, h.dbPath, 1, 1250, 1500)
}

// setMasterPush records client usage pushed by a master, as the panel stores it
// on a node.
func setMasterPush(t *testing.T, dbPath string, updatedAtMillis int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `CREATE TABLE IF NOT EXISTS client_global_traffics (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		master_guid TEXT NOT NULL,
		email TEXT NOT NULL,
		up INTEGER,
		down INTEGER,
		updated_at INTEGER
	)`)
	execTickSQL(t, db, `DELETE FROM client_global_traffics`)
	execTickSQL(t, db, `INSERT INTO client_global_traffics(master_guid, email, up, down, updated_at)
		VALUES('master', 'user@example.com', 0, 0, ?)`, updatedAtMillis)
}

func setCounters(t *testing.T, dbPath string, id, up, down int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `UPDATE client_traffics SET up=?, down=? WHERE id=?`, up, down, id)
}

func assertCounters(t *testing.T, dbPath string, id, wantUp, wantDown int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var up, down int64
	if err := db.QueryRow(`SELECT up, down FROM client_traffics WHERE id=?`, id).Scan(&up, &down); err != nil {
		t.Fatalf("read counters: %v", err)
	}
	if up != wantUp || down != wantDown {
		t.Fatalf("counters = up:%d down:%d, want up:%d down:%d", up, down, wantUp, wantDown)
	}
}

func assertRuleClient(t *testing.T, dbPath string, trafficID int64, want ruleClientState) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var got ruleClientState
	if err := db.QueryRow(`
		SELECT last_up, last_down, rem_up, rem_down
		FROM xui_factor_rule_clients
		WHERE traffic_id=?
	`, trafficID).Scan(&got.lastUp, &got.lastDown, &got.remUp, &got.remDown); err != nil {
		t.Fatalf("read rule client: %v", err)
	}
	if got != want {
		t.Fatalf("rule client = %#v, want %#v", got, want)
	}
}

func assertRuleClientForRule(t *testing.T, dbPath string, ruleID, trafficID int64, want ruleClientState) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var got ruleClientState
	if err := db.QueryRow(`
		SELECT last_up, last_down, rem_up, rem_down
		FROM xui_factor_rule_clients
		WHERE rule_id=? AND traffic_id=?
	`, ruleID, trafficID).Scan(&got.lastUp, &got.lastDown, &got.remUp, &got.remDown); err != nil {
		t.Fatalf("read rule client: %v", err)
	}
	if got != want {
		t.Fatalf("rule client = %#v, want %#v", got, want)
	}
}

func setRuleClientRemainders(t *testing.T, dbPath string, trafficID, remUp, remDown int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `UPDATE xui_factor_rule_clients SET rem_up=?, rem_down=? WHERE traffic_id=?`, remUp, remDown, trafficID)
}

func setRuleClientMissingSince(t *testing.T, dbPath string, trafficID, missingSince int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `UPDATE xui_factor_rule_clients SET missing_since=? WHERE traffic_id=?`, missingSince, trafficID)
}

func deleteClientTraffic(t *testing.T, dbPath string, trafficID int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `DELETE FROM client_traffics WHERE id=?`, trafficID)
}

func updateTrafficIdentity(t *testing.T, dbPath string, trafficID, inboundID int64, email string, up, down int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `
		UPDATE client_traffics
		SET inbound_id=?, email=?, up=?, down=?
		WHERE id=?
	`, inboundID, email, up, down, trafficID)
	execTickSQL(t, db, `UPDATE clients SET email=? WHERE id=?`, email, trafficID)
	execTickSQL(t, db, `DELETE FROM client_inbounds WHERE client_id=?`, trafficID)
	execTickSQL(t, db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(?, ?)`, trafficID, inboundID)
}

func insertTickMembership(t *testing.T, db *sql.DB, clientID, inboundID int64, email string) {
	t.Helper()
	execTickSQL(t, db, `INSERT INTO clients(id, email) VALUES(?, ?)`, clientID, email)
	execTickSQL(t, db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(?, ?)`, clientID, inboundID)
}

func insertTickTraffic(t *testing.T, dbPath string, id, inboundID, enable int64, email string, up, down, total int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `
		INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		VALUES(?, ?, ?, ?, ?, ?, 0, ?, 0, 0)
	`, id, inboundID, enable, email, up, down, total)
	insertTickMembership(t, db, id, inboundID, email)
}

func setTickTotal(t *testing.T, dbPath string, trafficID, total int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `UPDATE client_traffics SET total=? WHERE id=?`, total, trafficID)
}

func setTickEnable(t *testing.T, dbPath string, trafficID, enable int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	execTickSQL(t, db, `UPDATE client_traffics SET enable=? WHERE id=?`, enable, trafficID)
}

func scopeRuleID(t *testing.T, dbPath string) int64 {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var ruleID int64
	if err := db.QueryRow(`SELECT rule_id FROM xui_factor_scopes ORDER BY rule_id LIMIT 1`).Scan(&ruleID); err != nil {
		t.Fatalf("read scope rule id: %v", err)
	}
	return ruleID
}

func scopeRuleIDForInbound(t *testing.T, dbPath string, inboundID int64) int64 {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var ruleID int64
	if err := db.QueryRow(`SELECT rule_id FROM xui_factor_scopes WHERE inbound_id=? ORDER BY rule_id LIMIT 1`, inboundID).Scan(&ruleID); err != nil {
		t.Fatalf("read inbound scope rule id: %v", err)
	}
	return ruleID
}

func insertScopeRuleClient(t *testing.T, dbPath string, ruleID, trafficID int64) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	now := int64(1_700_000_000)
	execTickSQL(t, db, `
		INSERT INTO xui_factor_rule_clients(
			rule_id, traffic_id, inbound_id, email,
			last_up, last_down,
			rem_up, rem_down, missing_since, updated_at
		)
		SELECT ?, id, inbound_id, email, up, down, 0, 0, NULL, ?
		FROM client_traffics
		WHERE id=?
	`, ruleID, now, trafficID)
}

func ruleClientExistsForRule(t *testing.T, dbPath string, ruleID, trafficID int64) bool {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var exists int
	err := db.QueryRow(`
		SELECT 1
		FROM xui_factor_rule_clients
		WHERE rule_id=? AND traffic_id=?
		LIMIT 1
	`, ruleID, trafficID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		t.Fatalf("read rule client existence: %v", err)
	}
	return true
}

func ruleClientMissing(t *testing.T, dbPath string, trafficID int64) bool {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var missing sql.NullInt64
	if err := db.QueryRow(`SELECT missing_since FROM xui_factor_rule_clients WHERE traffic_id=?`, trafficID).Scan(&missing); err != nil {
		t.Fatalf("read missing_since: %v", err)
	}
	return missing.Valid
}

func ruleClientInboundID(t *testing.T, dbPath string, trafficID int64) int64 {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var inboundID int64
	if err := db.QueryRow(`SELECT inbound_id FROM xui_factor_rule_clients WHERE traffic_id=?`, trafficID).Scan(&inboundID); err != nil {
		t.Fatalf("read rule client inbound: %v", err)
	}
	return inboundID
}

func countEvents(t *testing.T, dbPath, eventType string) int {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM xui_factor_events WHERE event_type=?`, eventType).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return count
}

func countRuleClients(t *testing.T, dbPath string) int {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM xui_factor_rule_clients`).Scan(&count); err != nil {
		t.Fatalf("count rule clients: %v", err)
	}
	return count
}

func countActiveTargetsForTraffic(t *testing.T, dbPath string, trafficID int64) int {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var count int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		FROM xui_factor_rule_clients rc
		INNER JOIN xui_factor_rules r ON r.id = rc.rule_id
		WHERE rc.traffic_id=? AND r.state=?
	`, trafficID, store.StateActive).Scan(&count); err != nil {
		t.Fatalf("count active targets: %v", err)
	}
	return count
}

func countTickRulesInState(t *testing.T, dbPath, state string) int {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM xui_factor_rules WHERE state=?`, state).Scan(&count); err != nil {
		t.Fatalf("count rules in state: %v", err)
	}
	return count
}

func insertDuplicateActiveTarget(t *testing.T, dbPath string) {
	t.Helper()
	db := openTickDB(t, dbPath)
	defer db.Close()
	now := int64(1_700_000_000)
	result, err := db.Exec(`
		INSERT INTO xui_factor_rules(name, inbound_id, email, factor_ppm, state, created_at, updated_at, activated_at)
		VALUES('', 1, 'user@example.com', 5000000, 'active', ?, ?, ?)
	`, now, now, now)
	if err != nil {
		t.Fatalf("insert duplicate rule: %v", err)
	}
	ruleID, err := result.LastInsertId()
	if err != nil {
		t.Fatalf("duplicate rule id: %v", err)
	}
	execTickSQL(t, db, `
		INSERT INTO xui_factor_rule_clients(rule_id, traffic_id, inbound_id, email, last_up, last_down, updated_at)
		VALUES(?, 1, 1, 'user@example.com', 100, 200, ?)
	`, ruleID, now)
}

func openTickDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	return db
}

func execTickSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec SQL: %v", err)
	}
}
