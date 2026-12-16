package policy

import (
	"errors"
	"fmt"
	"sort"

	"github.com/PdYrust/XuiFactor/internal/store"
)

type SourceType string

const (
	SourceNone         SourceType = "none"
	SourceExclude      SourceType = "exclude"
	SourceUserOverride SourceType = "user_override"
	SourceSingleRule   SourceType = "single_rule"
	SourceInboundScope SourceType = "inbound_scope"
	SourceGlobalScope  SourceType = "global_scope"
	SourceSnapshot     SourceType = "snapshot_scope"
)

type Match struct {
	SourceType SourceType
	RuleID     int64
	InboundID  int64
	Email      string
	FactorPPM  int64
	Reason     string
}

type Candidate struct {
	Target     *store.ActiveRuleClient
	SourceType SourceType
	RuleID     int64
	TrafficID  int64
	InboundID  int64
	Email      string
	FactorPPM  int64
	Reason     string
}

const (
	MultiInboundSkip = "skip"
	MultiInboundMin  = "min"
	MultiInboundMax  = "max"
)

type HostInboundFactor struct {
	InboundID  int64
	SourceType SourceType
	RuleID     int64
	FactorPPM  int64
}

type MultiInboundConflict struct {
	NodeID    *int64
	Policy    string
	Inbounds  []HostInboundFactor
	Applied   int64
	Effective SourceType
}

type HostDecision struct {
	NodeID   *int64
	Inbounds []int64
	Decision Decision
}

type Decision struct {
	TrafficID    int64
	InboundID    int64
	Email        string
	SourceType   SourceType
	SourceRuleID int64
	FactorPPM    int64
	Target       *store.ActiveRuleClient
	Matched      []Match
	Reason       string
	Suppressed   []store.ActiveRuleClient
	Conflict     *MultiInboundConflict
}

var ErrAmbiguousEffectiveTarget = errors.New("ambiguous effective target")

const PrecedenceDescription = "exclude > override > single-user rule > inbound scope > global scope"

func ActiveRuleCandidates(targets []store.ActiveRuleClient) []Candidate {
	candidates := make([]Candidate, 0, len(targets))
	for _, target := range targets {
		target := target
		source, reason := classifyTarget(target)
		candidates = append(candidates, Candidate{
			Target:     &target,
			SourceType: source,
			RuleID:     target.Rule.ID,
			TrafficID:  target.Client.TrafficID,
			InboundID:  target.Client.InboundID,
			Email:      target.Client.Email,
			FactorPPM:  target.Rule.FactorPPM,
			Reason:     reason,
		})
	}
	return candidates
}

func ClientCandidates(client store.ClientTraffic, targets []store.ActiveRuleClient, excludes []store.ExcludePolicy, overrides []store.OverridePolicy) []Candidate {
	matchingTargets := make([]store.ActiveRuleClient, 0, 2)
	for _, target := range targets {
		if target.Client.TrafficID == client.ID && target.Client.Email == client.Email {
			matchingTargets = append(matchingTargets, target)
		}
	}

	candidates := ActiveRuleCandidates(matchingTargets)
	overrideCandidates := OverrideCandidatesForActiveTargets(overrides, matchingTargets)
	candidates = append(candidates, overrideCandidates...)
	excludeCandidates := ExcludeCandidatesForActiveTargets(excludes, matchingTargets)
	candidates = append(candidates, excludeCandidates...)

	if len(excludeCandidates) == 0 {
		for _, exclude := range excludes {
			if exactPolicyMatch(client, exclude.TrafficID, exclude.Email) {
				candidates = append(candidates, Candidate{
					SourceType: SourceExclude,
					RuleID:     exclude.ID,
					TrafficID:  exclude.TrafficID,
					InboundID:  exclude.InboundID,
					Email:      exclude.Email,
					FactorPPM:  0,
					Reason:     "exclude policy",
				})
				break
			}
		}
	}
	if len(overrideCandidates) == 0 {
		for _, override := range overrides {
			if exactPolicyMatch(client, override.TrafficID, override.Email) {
				candidates = append(candidates, Candidate{
					SourceType: SourceUserOverride,
					RuleID:     override.ID,
					TrafficID:  override.TrafficID,
					InboundID:  override.InboundID,
					Email:      override.Email,
					FactorPPM:  override.FactorPPM,
					Reason:     "user override policy without active rule target",
				})
				break
			}
		}
	}
	return candidates
}

func DecideClient(client store.ClientTraffic, candidates []Candidate) (Decision, error) {
	if len(candidates) == 0 {
		return Decision{
			TrafficID:  client.ID,
			InboundID:  client.InboundID,
			Email:      client.Email,
			SourceType: SourceNone,
			FactorPPM:  0,
			Reason:     "no active matching rule, scope, override, or exclude",
		}, nil
	}
	return decideOne(client.ID, candidates)
}

// NormalizeMultiInboundPolicy defaults empty policy names to skip.
func NormalizeMultiInboundPolicy(value string) string {
	switch value {
	case MultiInboundMin, MultiInboundMax:
		return value
	default:
		return MultiInboundSkip
	}
}

// GroupRefsByHost groups a client's inbound memberships into deterministic host
// scopes: local (nil NodeID) first, then remote nodes ordered by NodeID.
func GroupRefsByHost(refs []store.ClientInboundRef) []HostDecision {
	if len(refs) == 0 {
		return nil
	}
	var local []int64
	byNode := make(map[int64][]int64)
	var nodeIDs []int64
	for _, ref := range refs {
		if ref.NodeID == nil || *ref.NodeID <= 0 {
			local = append(local, ref.InboundID)
			continue
		}
		nid := *ref.NodeID
		if _, seen := byNode[nid]; !seen {
			nodeIDs = append(nodeIDs, nid)
		}
		byNode[nid] = append(byNode[nid], ref.InboundID)
	}
	sort.Slice(local, func(i, j int) bool { return local[i] < local[j] })
	sort.Slice(nodeIDs, func(i, j int) bool { return nodeIDs[i] < nodeIDs[j] })

	capacity := len(nodeIDs)
	if len(local) > 0 {
		capacity++
	}
	hosts := make([]HostDecision, 0, capacity)
	if len(local) > 0 {
		hosts = append(hosts, HostDecision{NodeID: nil, Inbounds: local})
	}
	for _, nid := range nodeIDs {
		inbs := byNode[nid]
		sort.Slice(inbs, func(i, j int) bool { return inbs[i] < inbs[j] })
		id := nid
		hosts = append(hosts, HostDecision{NodeID: &id, Inbounds: inbs})
	}
	return hosts
}

// DecideClientByHost evaluates a client's effective decision per physical host
// (local or node_id), isolating per-node factors and applying multiInboundPolicy
// when inbounds on the same host disagree.
func DecideClientByHost(client store.ClientTraffic, refs []store.ClientInboundRef, targets []store.ActiveRuleClient, excludes []store.ExcludePolicy, overrides []store.OverridePolicy, multiInboundPolicy string) ([]HostDecision, error) {
	hosts := GroupRefsByHost(refs)
	if len(hosts) == 0 {
		decision, err := DecideClient(client, ClientCandidates(client, targets, excludes, overrides))
		if err != nil {
			return nil, err
		}
		return []HostDecision{{NodeID: nil, Decision: decision}}, nil
	}
	policyMode := NormalizeMultiInboundPolicy(multiInboundPolicy)
	for i := range hosts {
		decision, err := decideHost(client, hosts[i].NodeID, hosts[i].Inbounds, targets, excludes, overrides, policyMode)
		if err != nil {
			return nil, err
		}
		hosts[i].Decision = decision
	}
	return hosts, nil
}

// DecideHostForInbounds evaluates one physical host's inbounds for a client.
func DecideHostForInbounds(client store.ClientTraffic, nodeID *int64, inboundIDs []int64, targets []store.ActiveRuleClient, excludes []store.ExcludePolicy, overrides []store.OverridePolicy, multiInboundPolicy string) (Decision, error) {
	if len(inboundIDs) == 0 {
		return Decision{
			TrafficID:  client.ID,
			InboundID:  client.InboundID,
			Email:      client.Email,
			SourceType: SourceNone,
			FactorPPM:  0,
			Reason:     "no active matching rule, scope, override, or exclude",
		}, nil
	}
	return decideHost(client, nodeID, inboundIDs, targets, excludes, overrides, NormalizeMultiInboundPolicy(multiInboundPolicy))
}

func decideHost(client store.ClientTraffic, nodeID *int64, inboundIDs []int64, targets []store.ActiveRuleClient, excludes []store.ExcludePolicy, overrides []store.OverridePolicy, policyMode string) (Decision, error) {
	perInbound := make([]Decision, 0, len(inboundIDs))
	for _, inboundID := range inboundIDs {
		candidates := candidatesForInbound(client, inboundID, targets, excludes, overrides)
		decision, err := DecideClient(client, candidates)
		if err != nil {
			return Decision{}, err
		}
		decision.InboundID = inboundID
		perInbound = append(perInbound, decision)
	}

	first := perInbound[0]
	uniform := true
	var firstNonNilTarget *store.ActiveRuleClient
	for _, d := range perInbound {
		if d.Target != nil {
			firstNonNilTarget = d.Target
			break
		}
	}
	for i := 1; i < len(perInbound); i++ {
		sameTargetPresence := (perInbound[i].Target == nil) == (first.Target == nil) || first.SourceType == SourceUserOverride
		if perInbound[i].SourceType != first.SourceType || perInbound[i].FactorPPM != first.FactorPPM || !sameTargetPresence {
			uniform = false
			break
		}
	}
	if uniform {
		if first.Target == nil && firstNonNilTarget != nil && first.SourceType == SourceUserOverride {
			first.Target = firstNonNilTarget
		}
		// Merge suppressed targets across inbounds so every losing rule on this host refreshes.
		suppressed := make([]store.ActiveRuleClient, 0, len(first.Suppressed))
		seen := make(map[materializedTargetKey]struct{}, len(first.Suppressed))
		for _, d := range perInbound {
			for _, s := range d.Suppressed {
				key := materializedKey(&s)
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = struct{}{}
				suppressed = append(suppressed, s)
			}
		}
		first.Suppressed = suppressed
		return first, nil
	}

	conflict := &MultiInboundConflict{
		NodeID: nodeID,
		Policy: policyMode,
	}
	var allSuppressed []store.ActiveRuleClient
	seenSuppressed := make(map[materializedTargetKey]struct{})
	best := perInbound[0]
	for _, d := range perInbound {
		conflict.Inbounds = append(conflict.Inbounds, HostInboundFactor{
			InboundID:  d.InboundID,
			SourceType: d.SourceType,
			RuleID:     d.SourceRuleID,
			FactorPPM:  d.FactorPPM,
		})
		for _, s := range d.Suppressed {
			key := materializedKey(&s)
			if _, ok := seenSuppressed[key]; ok {
				continue
			}
			seenSuppressed[key] = struct{}{}
			allSuppressed = append(allSuppressed, s)
		}
		if d.Target != nil {
			key := materializedKey(d.Target)
			if _, ok := seenSuppressed[key]; !ok {
				seenSuppressed[key] = struct{}{}
				allSuppressed = append(allSuppressed, *d.Target)
			}
		}
		switch policyMode {
		case MultiInboundMax:
			if d.FactorPPM > best.FactorPPM || (d.FactorPPM == best.FactorPPM && d.Target != nil && best.Target == nil) {
				best = d
			}
		case MultiInboundMin:
			if best.FactorPPM == 0 && d.FactorPPM > 0 {
				// Unfactored inbound already won with effective factor 1 (0 extra).
			} else if d.FactorPPM == 0 {
				best = d
			} else if d.FactorPPM < best.FactorPPM {
				best = d
			}
		}
	}

	if policyMode == MultiInboundSkip || (policyMode == MultiInboundMin && best.FactorPPM == 0) {
		conflict.Applied = 0
		conflict.Effective = SourceNone
		return Decision{
			TrafficID:  client.ID,
			InboundID:  inboundIDs[0],
			Email:      client.Email,
			SourceType: SourceNone,
			FactorPPM:  0,
			Reason:     "multi-inbound factor conflict on same host",
			Suppressed: allSuppressed,
			Conflict:   conflict,
		}, nil
	}

	conflict.Applied = best.FactorPPM
	conflict.Effective = best.SourceType
	best.Suppressed = allSuppressed
	best.Conflict = conflict
	return best, nil
}

func candidatesForInbound(client store.ClientTraffic, inboundID int64, targets []store.ActiveRuleClient, excludes []store.ExcludePolicy, overrides []store.OverridePolicy) []Candidate {
	matchingTargets := make([]store.ActiveRuleClient, 0, 2)
	for _, target := range targets {
		if target.Client.TrafficID != client.ID || target.Client.Email != client.Email {
			continue
		}
		if !targetMatchesInbound(target, inboundID) {
			continue
		}
		matchingTargets = append(matchingTargets, target)
	}

	candidates := ActiveRuleCandidates(matchingTargets)
	candidates = append(candidates, OverrideCandidatesForActiveTargets(overrides, matchingTargets)...)
	candidates = append(candidates, ExcludeCandidatesForActiveTargets(excludes, matchingTargets)...)

	if len(candidates) == 0 {
		return ClientCandidates(client, nil, excludes, overrides)
	}
	hasExclude := false
	hasOverride := false
	for _, c := range candidates {
		if c.SourceType == SourceExclude {
			hasExclude = true
		}
		if c.SourceType == SourceUserOverride {
			hasOverride = true
		}
	}
	if !hasExclude {
		for _, exclude := range excludes {
			if exactPolicyMatch(client, exclude.TrafficID, exclude.Email) {
				candidates = append(candidates, Candidate{
					SourceType: SourceExclude,
					RuleID:     exclude.ID,
					TrafficID:  exclude.TrafficID,
					InboundID:  exclude.InboundID,
					Email:      exclude.Email,
					FactorPPM:  0,
					Reason:     "exclude policy",
				})
				break
			}
		}
	}
	if !hasOverride {
		for _, override := range overrides {
			if exactPolicyMatch(client, override.TrafficID, override.Email) {
				candidates = append(candidates, Candidate{
					SourceType: SourceUserOverride,
					RuleID:     override.ID,
					TrafficID:  override.TrafficID,
					InboundID:  override.InboundID,
					Email:      override.Email,
					FactorPPM:  override.FactorPPM,
					Reason:     "user override policy without active rule target",
				})
				break
			}
		}
	}
	return candidates
}

func targetMatchesInbound(target store.ActiveRuleClient, inboundID int64) bool {
	if target.Rule.Scope != nil {
		if target.Rule.Scope.InboundID == nil {
			return true
		}
		return *target.Rule.Scope.InboundID == inboundID
	}
	if target.Rule.InboundID > 0 {
		return target.Rule.InboundID == inboundID
	}
	return true
}

func ExcludeCandidatesForActiveTargets(excludes []store.ExcludePolicy, targets []store.ActiveRuleClient) []Candidate {
	type targetKey struct {
		trafficID int64
		email     string
	}
	targetKeys := make(map[targetKey]struct{}, len(targets))
	for _, target := range targets {
		targetKeys[targetKey{
			trafficID: target.Client.TrafficID,
			email:     target.Client.Email,
		}] = struct{}{}
	}

	candidates := make([]Candidate, 0, len(excludes))
	for _, exclude := range excludes {
		key := targetKey{
			trafficID: exclude.TrafficID,
			email:     exclude.Email,
		}
		if _, ok := targetKeys[key]; !ok {
			continue
		}
		candidates = append(candidates, Candidate{
			SourceType: SourceExclude,
			RuleID:     exclude.ID,
			TrafficID:  exclude.TrafficID,
			InboundID:  exclude.InboundID,
			Email:      exclude.Email,
			FactorPPM:  0,
			Reason:     "exclude policy",
		})
	}
	return candidates
}

func OverrideCandidatesForActiveTargets(overrides []store.OverridePolicy, targets []store.ActiveRuleClient) []Candidate {
	type targetKey struct {
		trafficID int64
		email     string
	}
	targetsByKey := make(map[targetKey]store.ActiveRuleClient, len(targets))
	for _, target := range targets {
		targetsByKey[targetKey{
			trafficID: target.Client.TrafficID,
			email:     target.Client.Email,
		}] = target
	}

	candidates := make([]Candidate, 0, len(overrides))
	for _, override := range overrides {
		key := targetKey{
			trafficID: override.TrafficID,
			email:     override.Email,
		}
		target, ok := targetsByKey[key]
		if !ok {
			continue
		}
		target.Rule.FactorPPM = override.FactorPPM
		candidates = append(candidates, Candidate{
			Target:     &target,
			SourceType: SourceUserOverride,
			RuleID:     override.ID,
			TrafficID:  override.TrafficID,
			InboundID:  override.InboundID,
			Email:      override.Email,
			FactorPPM:  override.FactorPPM,
			Reason:     "user override policy",
		})
	}
	return candidates
}

func exactPolicyMatch(client store.ClientTraffic, trafficID int64, email string) bool {
	return client.ID == trafficID && client.Email == email
}

func Decide(candidates []Candidate) ([]Decision, error) {
	groups := make(map[int64][]Candidate)
	for _, candidate := range candidates {
		groups[candidate.TrafficID] = append(groups[candidate.TrafficID], candidate)
	}

	trafficIDs := make([]int64, 0, len(groups))
	for trafficID := range groups {
		trafficIDs = append(trafficIDs, trafficID)
	}
	sort.Slice(trafficIDs, func(i, j int) bool { return trafficIDs[i] < trafficIDs[j] })

	decisions := make([]Decision, 0, len(trafficIDs))
	for _, trafficID := range trafficIDs {
		decision, err := decideOne(trafficID, groups[trafficID])
		if err != nil {
			return nil, err
		}
		decisions = append(decisions, decision)
	}
	return decisions, nil
}

func decideOne(trafficID int64, candidates []Candidate) (Decision, error) {
	sort.SliceStable(candidates, func(i, j int) bool {
		left := precedence(candidates[i].SourceType)
		right := precedence(candidates[j].SourceType)
		if left != right {
			return left > right
		}
		return candidates[i].RuleID < candidates[j].RuleID
	})

	winner := candidates[0]
	if len(candidates) > 1 && precedence(candidates[0].SourceType) == precedence(candidates[1].SourceType) {
		return Decision{}, fmt.Errorf("%w: traffic id %d has multiple %s candidates", ErrAmbiguousEffectiveTarget, trafficID, candidates[0].SourceType)
	}

	matches := make([]Match, 0, len(candidates))
	suppressed := make([]store.ActiveRuleClient, 0, len(candidates)-1)
	suppressedKeys := make(map[materializedTargetKey]struct{}, len(candidates)-1)
	for i, candidate := range candidates {
		matches = append(matches, Match{
			SourceType: candidate.SourceType,
			RuleID:     candidate.RuleID,
			InboundID:  candidate.InboundID,
			Email:      candidate.Email,
			FactorPPM:  candidate.FactorPPM,
			Reason:     candidate.Reason,
		})
		if i > 0 && candidate.Target != nil && !sameMaterializedTarget(winner.Target, candidate.Target) {
			key := materializedKey(candidate.Target)
			if _, ok := suppressedKeys[key]; ok {
				continue
			}
			suppressedKeys[key] = struct{}{}
			suppressed = append(suppressed, *candidate.Target)
		}
	}

	return Decision{
		TrafficID:    winner.TrafficID,
		InboundID:    winner.InboundID,
		Email:        winner.Email,
		SourceType:   winner.SourceType,
		SourceRuleID: winner.RuleID,
		FactorPPM:    winner.FactorPPM,
		Target:       winner.Target,
		Matched:      matches,
		Reason:       winner.Reason,
		Suppressed:   suppressed,
	}, nil
}

type materializedTargetKey struct {
	ruleID    int64
	trafficID int64
}

func sameMaterializedTarget(left, right *store.ActiveRuleClient) bool {
	if left == nil || right == nil {
		return false
	}
	return materializedKey(left) == materializedKey(right)
}

func materializedKey(target *store.ActiveRuleClient) materializedTargetKey {
	return materializedTargetKey{
		ruleID:    target.Client.RuleID,
		trafficID: target.Client.TrafficID,
	}
}

func classifyTarget(target store.ActiveRuleClient) (SourceType, string) {
	scope := target.Rule.Scope
	if scope == nil {
		return SourceSingleRule, "single-user rule"
	}
	if scope.Once {
		return SourceSnapshot, "snapshot scope"
	}
	if scope.InboundID != nil {
		return SourceInboundScope, "inbound persistent scope"
	}
	return SourceGlobalScope, "global persistent scope"
}

func precedence(source SourceType) int {
	switch source {
	case SourceExclude:
		return 100
	case SourceUserOverride:
		return 90
	case SourceSingleRule:
		return 80
	case SourceInboundScope:
		return 70
	case SourceSnapshot:
		return 65
	case SourceGlobalScope:
		return 60
	default:
		return 0
	}
}
