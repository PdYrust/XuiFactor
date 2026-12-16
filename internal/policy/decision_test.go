package policy

import (
	"errors"
	"testing"

	"github.com/PdYrust/XuiFactor/internal/store"
)

func TestDecideReturnsOneResultPerClient(t *testing.T) {
	decisions, err := Decide([]Candidate{
		candidate(1, 10, SourceGlobalScope, 2_000_000),
		candidate(2, 20, SourceGlobalScope, 3_000_000),
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if len(decisions) != 2 {
		t.Fatalf("decisions = %d, want 2", len(decisions))
	}
	for _, decision := range decisions {
		if len(decision.Matched) != 1 || decision.Target == nil {
			t.Fatalf("decision = %#v, want one matched target", decision)
		}
	}
}

func TestInboundScopeWinsOverGlobalScope(t *testing.T) {
	decisions, err := Decide([]Candidate{
		candidate(1, 10, SourceGlobalScope, 5_000_000),
		candidate(1, 20, SourceInboundScope, 2_000_000),
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions = %d, want 1", len(decisions))
	}
	decision := decisions[0]
	if decision.SourceType != SourceInboundScope || decision.SourceRuleID != 20 || decision.FactorPPM != 2_000_000 {
		t.Fatalf("decision = %#v, want inbound scope rule 20", decision)
	}
	if len(decision.Matched) != 2 || len(decision.Suppressed) != 1 {
		t.Fatalf("decision = %#v, want matched and suppressed global source", decision)
	}
}

func TestFutureExcludeAndOverridePrecedenceCanBeRepresented(t *testing.T) {
	decisions, err := Decide([]Candidate{
		candidate(1, 10, SourceGlobalScope, 5_000_000),
		candidate(1, 20, SourceInboundScope, 3_000_000),
		candidate(1, 30, SourceUserOverride, 2_000_000),
		noTargetCandidate(1, 40, SourceExclude, 0),
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions = %d, want 1", len(decisions))
	}
	decision := decisions[0]
	if decision.SourceType != SourceExclude || decision.FactorPPM != 0 {
		t.Fatalf("decision = %#v, want exclude source with no factor", decision)
	}
	if decision.Target != nil {
		t.Fatalf("decision target = %#v, want no materialized target for exclude", decision.Target)
	}
	if len(decision.Matched) != 4 {
		t.Fatalf("matched = %d, want 4", len(decision.Matched))
	}
}

func TestExcludePolicyCandidatesHaveHighestPrecedence(t *testing.T) {
	target := candidate(1, 10, SourceInboundScope, 2_000_000)
	decisions, err := Decide(append([]Candidate{target}, ExcludeCandidatesForActiveTargets([]store.ExcludePolicy{
		{ID: 99, TrafficID: 1, InboundID: 1, Email: "user@example.com", State: store.StateActive},
	}, []store.ActiveRuleClient{*target.Target})...))
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions = %d, want 1", len(decisions))
	}
	decision := decisions[0]
	if decision.SourceType != SourceExclude || decision.SourceRuleID != 99 || decision.Target != nil {
		t.Fatalf("decision = %#v, want exclude policy", decision)
	}
	if len(decision.Suppressed) != 1 {
		t.Fatalf("suppressed = %d, want one rule target", len(decision.Suppressed))
	}
}

func TestExcludePolicyUsesFullClientIdentity(t *testing.T) {
	target := candidate(1, 10, SourceInboundScope, 2_000_000)
	candidates := ExcludeCandidatesForActiveTargets([]store.ExcludePolicy{
		{ID: 99, TrafficID: 1, InboundID: 1, Email: "other@example.com", State: store.StateActive},
		{ID: 100, TrafficID: 2, InboundID: 1, Email: "user@example.com", State: store.StateActive},
	}, []store.ActiveRuleClient{*target.Target})
	if len(candidates) != 0 {
		t.Fatalf("candidates = %#v, want no identity mismatch candidates", candidates)
	}
}

func TestOverridePolicyWinsOverInboundScope(t *testing.T) {
	target := candidate(1, 10, SourceInboundScope, 2_000_000)
	decisions, err := Decide(append([]Candidate{target}, OverrideCandidatesForActiveTargets([]store.OverridePolicy{
		{ID: 77, TrafficID: 1, InboundID: 1, Email: "user@example.com", FactorPPM: 1_200_000, State: store.StateActive},
	}, []store.ActiveRuleClient{*target.Target})...))
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions = %d, want 1", len(decisions))
	}
	decision := decisions[0]
	if decision.SourceType != SourceUserOverride || decision.SourceRuleID != 77 || decision.FactorPPM != 1_200_000 {
		t.Fatalf("decision = %#v, want override policy", decision)
	}
	if decision.Target == nil || decision.Target.Rule.FactorPPM != 1_200_000 {
		t.Fatalf("decision target = %#v, want override factor target", decision.Target)
	}
	if len(decision.Suppressed) != 0 {
		t.Fatalf("suppressed = %d, want no duplicate suppression for shared materialized target", len(decision.Suppressed))
	}
}

func TestExcludeWinsOverOverride(t *testing.T) {
	target := candidate(1, 10, SourceInboundScope, 2_000_000)
	candidates := []Candidate{target}
	candidates = append(candidates, OverrideCandidatesForActiveTargets([]store.OverridePolicy{
		{ID: 77, TrafficID: 1, InboundID: 1, Email: "user@example.com", FactorPPM: 1_200_000, State: store.StateActive},
	}, []store.ActiveRuleClient{*target.Target})...)
	candidates = append(candidates, ExcludeCandidatesForActiveTargets([]store.ExcludePolicy{
		{ID: 88, TrafficID: 1, InboundID: 1, Email: "user@example.com", State: store.StateActive},
	}, []store.ActiveRuleClient{*target.Target})...)
	decisions, err := Decide(candidates)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	decision := decisions[0]
	if decision.SourceType != SourceExclude || decision.Target != nil || decision.FactorPPM != 0 {
		t.Fatalf("decision = %#v, want exclude no-factor decision", decision)
	}
	if len(decision.Suppressed) != 1 {
		t.Fatalf("suppressed = %d, want one materialized target", len(decision.Suppressed))
	}
}

func TestOverridePolicyUsesFullClientIdentity(t *testing.T) {
	target := candidate(1, 10, SourceInboundScope, 2_000_000)
	candidates := OverrideCandidatesForActiveTargets([]store.OverridePolicy{
		{ID: 77, TrafficID: 1, InboundID: 1, Email: "other@example.com", FactorPPM: 1_200_000, State: store.StateActive},
		{ID: 78, TrafficID: 2, InboundID: 1, Email: "user@example.com", FactorPPM: 1_200_000, State: store.StateActive},
	}, []store.ActiveRuleClient{*target.Target})
	if len(candidates) != 0 {
		t.Fatalf("candidates = %#v, want no identity mismatch candidates", candidates)
	}
}

func TestAmbiguousSamePrecedenceTargetsFailSafely(t *testing.T) {
	_, err := Decide([]Candidate{
		candidate(1, 10, SourceInboundScope, 2_000_000),
		candidate(1, 20, SourceInboundScope, 3_000_000),
	})
	if !errors.Is(err, ErrAmbiguousEffectiveTarget) {
		t.Fatalf("expected ambiguous effective target error, got %v", err)
	}
}

func candidate(trafficID, ruleID int64, source SourceType, factorPPM int64) Candidate {
	target := store.ActiveRuleClient{
		Rule: store.Rule{
			ID:        ruleID,
			FactorPPM: factorPPM,
		},
		Client: store.RuleClient{
			RuleID:    ruleID,
			TrafficID: trafficID,
			InboundID: 1,
			Email:     "user@example.com",
		},
	}
	return Candidate{
		Target:     &target,
		SourceType: source,
		RuleID:     ruleID,
		TrafficID:  trafficID,
		InboundID:  1,
		Email:      "user@example.com",
		FactorPPM:  factorPPM,
		Reason:     string(source),
	}
}

func noTargetCandidate(trafficID, ruleID int64, source SourceType, factorPPM int64) Candidate {
	return Candidate{
		SourceType: source,
		RuleID:     ruleID,
		TrafficID:  trafficID,
		InboundID:  1,
		Email:      "user@example.com",
		FactorPPM:  factorPPM,
		Reason:     string(source),
	}
}

func TestDecideClientByHostSeparatesDistinctNodesAndDetectsSameHostConflicts(t *testing.T) {
	node1 := int64(1)
	node2 := int64(2)
	inbound10 := int64(10)
	inbound20 := int64(20)
	client := store.ClientTraffic{ID: 1, InboundID: 10, Email: "ali@example.com", Enable: 1}
	refs := []store.ClientInboundRef{
		{InboundID: 1, NodeID: nil},
		{InboundID: 10, NodeID: &node1},
		{InboundID: 20, NodeID: &node2},
	}
	targets := []store.ActiveRuleClient{
		{
			Rule: store.Rule{
				ID: 10, InboundID: 10, FactorPPM: 2_000_000, State: store.StateActive,
				Scope: &store.Scope{RuleID: 10, InboundID: &inbound10},
			},
			Client: store.RuleClient{RuleID: 10, TrafficID: 1, InboundID: 10, Email: "ali@example.com"},
		},
		{
			Rule: store.Rule{
				ID: 20, InboundID: 20, FactorPPM: 3_000_000, State: store.StateActive,
				Scope: &store.Scope{RuleID: 20, InboundID: &inbound20},
			},
			Client: store.RuleClient{RuleID: 20, TrafficID: 1, InboundID: 20, Email: "ali@example.com"},
		},
	}

	byHost, err := DecideClientByHost(client, refs, targets, nil, nil, MultiInboundSkip)
	if err != nil {
		t.Fatalf("decide by host: %v", err)
	}
	if len(byHost) != 3 {
		t.Fatalf("hosts = %d, want 3 (local, node 1, node 2)", len(byHost))
	}
	if byHost[0].NodeID != nil || byHost[0].Decision.SourceType != SourceNone {
		t.Fatalf("local host = %#v, want SourceNone", byHost[0])
	}
	if byHost[1].NodeID == nil || *byHost[1].NodeID != 1 || byHost[1].Decision.FactorPPM != 2_000_000 || byHost[1].Decision.SourceRuleID != 10 {
		t.Fatalf("node 1 host = %#v, want rule 10 factor 2", byHost[1])
	}
	if byHost[2].NodeID == nil || *byHost[2].NodeID != 2 || byHost[2].Decision.FactorPPM != 3_000_000 || byHost[2].Decision.SourceRuleID != 20 {
		t.Fatalf("node 2 host = %#v, want rule 20 factor 3", byHost[2])
	}

	// Now put two inbounds with different factors on the SAME host (node 1):
	// inbound 10 has factor 2, inbound 11 has no factor.
	sameHostRefs := []store.ClientInboundRef{
		{InboundID: 10, NodeID: &node1},
		{InboundID: 11, NodeID: &node1},
	}
	skipped, err := DecideClientByHost(client, sameHostRefs, targets[:1], nil, nil, MultiInboundSkip)
	if err != nil {
		t.Fatalf("decide same host skip: %v", err)
	}
	if len(skipped) != 1 || skipped[0].Decision.Conflict == nil {
		t.Fatalf("expected multi-inbound conflict on node 1, got %#v", skipped)
	}
	if skipped[0].Decision.FactorPPM != 0 || skipped[0].Decision.Target != nil || len(skipped[0].Decision.Suppressed) != 1 {
		t.Fatalf("skip decision = %#v, want no active factor and suppressed baseline refresh", skipped[0].Decision)
	}
	if len(skipped[0].Decision.Conflict.Inbounds) != 2 || skipped[0].Decision.Conflict.Inbounds[0].FactorPPM != 2_000_000 || skipped[0].Decision.Conflict.Inbounds[1].FactorPPM != 0 {
		t.Fatalf("conflict details = %#v", skipped[0].Decision.Conflict)
	}

	// Under max policy, the highest factor wins.
	maxed, err := DecideClientByHost(client, sameHostRefs, targets[:1], nil, nil, MultiInboundMax)
	if err != nil {
		t.Fatalf("decide same host max: %v", err)
	}
	if maxed[0].Decision.FactorPPM != 2_000_000 || maxed[0].Decision.Target == nil || maxed[0].Decision.Conflict == nil {
		t.Fatalf("max decision = %#v, want factor 2", maxed[0].Decision)
	}

	// Under min policy, an unfactored inbound (factor 1) beats a factored one.
	minned, err := DecideClientByHost(client, sameHostRefs, targets[:1], nil, nil, MultiInboundMin)
	if err != nil {
		t.Fatalf("decide same host min: %v", err)
	}
	if minned[0].Decision.FactorPPM != 0 || minned[0].Decision.Target != nil {
		t.Fatalf("min decision = %#v, want no factor when one inbound has none", minned[0].Decision)
	}

	// An explicit override resolves the ambiguity consistently across both inbounds.
	overrides := []store.OverridePolicy{{ID: 99, TrafficID: 1, InboundID: 10, Email: "ali@example.com", FactorPPM: 1_500_000, State: store.StateActive}}
	overridden, err := DecideClientByHost(client, sameHostRefs, targets[:1], nil, overrides, MultiInboundSkip)
	if err != nil {
		t.Fatalf("decide same host override: %v", err)
	}
	if overridden[0].Decision.Conflict != nil || overridden[0].Decision.SourceType != SourceUserOverride || overridden[0].Decision.FactorPPM != 1_500_000 {
		t.Fatalf("override decision = %#v, want unambiguous 1.5 override", overridden[0].Decision)
	}
}
