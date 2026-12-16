package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/PdYrust/XuiFactor/internal/policy"
	"github.com/PdYrust/XuiFactor/internal/store"
)

const DefaultClientStatusLimit = 50

type ExplainRequest struct {
	Email              string
	InboundID          *int64
	MultiInboundPolicy string
}

type ExplainResult struct {
	Client     store.ClientTraffic
	HostNodeID *int64
	Decision   policy.Decision
	Baseline   *store.RuleClient
}

type EffectiveStatusRequest struct {
	InboundID          *int64
	MultiInboundPolicy string
}

type EffectiveStatusResult struct {
	Rules                    []store.Rule
	Excludes                 []store.ExcludePolicy
	Overrides                []store.OverridePolicy
	Scopes                   int
	EffectiveFactoredClients int
	ExcludedClients          int
	OverriddenClients        int
	AmbiguousClients         int
}

type ClientStatusRequest struct {
	InboundID          *int64
	Limit              int
	MultiInboundPolicy string
}

type ClientStatusResult struct {
	Clients   []ClientEffectiveDecision
	Truncated bool
	Limit     int
}

type ClientEffectiveDecision struct {
	Client   store.ClientTraffic
	Decision policy.Decision
}

func (s *Service) Explain(ctx context.Context, req ExplainRequest) (ExplainResult, error) {
	email, err := normalizeEmail(req.Email)
	if err != nil {
		return ExplainResult{}, err
	}
	if req.InboundID == nil {
		return ExplainResult{}, errors.New("inbound id is required")
	}

	var result ExplainResult
	err = s.store.WithReadTx(ctx, func(tx *store.Tx) error {
		client, err := tx.FindClient(ctx, email, req.InboundID)
		if err != nil {
			return describeSelectorError("find client", err)
		}
		targets, excludes, overrides, err := effectiveInputs(ctx, tx)
		if err != nil {
			return err
		}
		refs, err := tx.ListClientInboundRefs(ctx, client.Email)
		if err != nil {
			return err
		}
		var hostNodeID *int64
		if req.InboundID != nil {
			for _, ref := range refs {
				if ref.InboundID == *req.InboundID {
					hostNodeID = ref.NodeID
					break
				}
			}
		}
		decision, err := decideClientForHost(client, refs, hostNodeID, req.InboundID != nil, targets, excludes, overrides, req.MultiInboundPolicy)
		if err != nil {
			return err
		}
		result.Client = client
		result.HostNodeID = hostNodeID
		result.Decision = decision
		if decision.Target != nil {
			baseline := decision.Target.Client
			result.Baseline = &baseline
		}
		return nil
	})
	return result, err
}

func (s *Service) EffectiveStatus(ctx context.Context, req EffectiveStatusRequest) (EffectiveStatusResult, error) {
	rules, err := s.Status(ctx, false)
	if err != nil {
		return EffectiveStatusResult{}, err
	}
	excludes, err := s.Excludes(ctx, ExcludeListRequest{InboundID: req.InboundID})
	if err != nil {
		return EffectiveStatusResult{}, err
	}
	overrides, err := s.Overrides(ctx, OverrideListRequest{InboundID: req.InboundID})
	if err != nil {
		return EffectiveStatusResult{}, err
	}
	clients, err := s.ClientStatus(ctx, ClientStatusRequest{
		InboundID:          req.InboundID,
		MultiInboundPolicy: req.MultiInboundPolicy,
	})
	if err != nil {
		return EffectiveStatusResult{}, err
	}

	result := EffectiveStatusResult{
		Rules:     rules,
		Excludes:  excludes,
		Overrides: overrides,
	}
	for _, rule := range rules {
		if rule.Scope != nil && rule.State == store.StateActive && scopeMatchesInbound(rule.Scope, req.InboundID) {
			result.Scopes++
		}
	}
	for _, client := range clients.Clients {
		if isAmbiguousSkipped(client.Decision) {
			result.AmbiguousClients++
		}
		switch client.Decision.SourceType {
		case policy.SourceExclude:
			result.ExcludedClients++
		case policy.SourceUserOverride:
			if client.Decision.Target != nil {
				result.EffectiveFactoredClients++
			}
			result.OverriddenClients++
		case policy.SourceSingleRule, policy.SourceInboundScope, policy.SourceGlobalScope, policy.SourceSnapshot:
			if client.Decision.Target != nil {
				result.EffectiveFactoredClients++
			}
		}
	}
	return result, nil
}

func (s *Service) ClientStatus(ctx context.Context, req ClientStatusRequest) (ClientStatusResult, error) {
	limit := req.Limit
	if limit < 0 {
		return ClientStatusResult{}, errors.New("client status limit must not be negative")
	}
	var result ClientStatusResult
	result.Limit = limit
	err := s.store.WithReadTx(ctx, func(tx *store.Tx) error {
		clients, truncated, err := tx.ListClientTraffics(ctx, store.ClientListFilter{
			InboundID: req.InboundID,
			Limit:     limit,
		})
		if err != nil {
			return err
		}
		targets, excludes, overrides, err := effectiveInputs(ctx, tx)
		if err != nil {
			return err
		}
		allRefs, err := tx.ListAllClientInboundRefs(ctx)
		if err != nil {
			return err
		}
		result.Truncated = truncated
		result.Clients = make([]ClientEffectiveDecision, 0, len(clients))
		for _, client := range clients {
			refs := allRefs[client.ID]
			var hostNodeID *int64
			filterByHost := req.InboundID != nil
			if filterByHost {
				for _, ref := range refs {
					if ref.InboundID == *req.InboundID {
						hostNodeID = ref.NodeID
						break
					}
				}
			}
			decision, err := decideClientForHost(client, refs, hostNodeID, filterByHost, targets, excludes, overrides, req.MultiInboundPolicy)
			if err != nil {
				return err
			}
			result.Clients = append(result.Clients, ClientEffectiveDecision{
				Client:   client,
				Decision: decision,
			})
		}
		return nil
	})
	return result, err
}

func decideClientForHost(client store.ClientTraffic, refs []store.ClientInboundRef, hostNodeID *int64, filterByHost bool, targets []store.ActiveRuleClient, excludes []store.ExcludePolicy, overrides []store.OverridePolicy, multiInboundPolicy string) (policy.Decision, error) {
	validTargets := validTargetsForClient(client, targets)
	if len(validTargets) == 0 && len(excludes) == 0 && len(overrides) == 0 {
		return policy.Decision{
			TrafficID:  client.ID,
			InboundID:  client.InboundID,
			Email:      client.Email,
			SourceType: policy.SourceNone,
			FactorPPM:  0,
			Reason:     "no active matching rule, scope, override, or exclude",
		}, nil
	}
	hosts, err := policy.DecideClientByHost(client, refs, validTargets, excludes, overrides, multiInboundPolicy)
	if err != nil {
		return policy.Decision{}, err
	}
	if filterByHost {
		for _, h := range hosts {
			if sameHostNode(h.NodeID, hostNodeID) {
				return h.Decision, nil
			}
		}
	}
	for _, h := range hosts {
		if isAmbiguousSkipped(h.Decision) {
			return h.Decision, nil
		}
	}
	for _, h := range hosts {
		if h.Decision.Target != nil {
			return h.Decision, nil
		}
	}
	return hosts[0].Decision, nil
}

func sameHostNode(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func isAmbiguousSkipped(decision policy.Decision) bool {
	if decision.Conflict == nil {
		return false
	}
	return decision.SourceType == policy.SourceNone
}

func effectiveInputs(ctx context.Context, tx *store.Tx) ([]store.ActiveRuleClient, []store.ExcludePolicy, []store.OverridePolicy, error) {
	for _, table := range []string{"xui_factor_rules", "xui_factor_rule_clients", "xui_factor_scopes"} {
		exists, err := tx.TableExists(ctx, table)
		if err != nil {
			return nil, nil, nil, err
		}
		if !exists {
			return nil, nil, nil, nil
		}
	}
	targets, err := tx.ListActiveRuleClients(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	var excludes []store.ExcludePolicy
	excludesReady, err := tx.TableExists(ctx, "xui_factor_excludes")
	if err != nil {
		return nil, nil, nil, err
	}
	if excludesReady {
		excludes, err = tx.ListActiveExcludes(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	var overrides []store.OverridePolicy
	overridesReady, err := tx.TableExists(ctx, "xui_factor_overrides")
	if err != nil {
		return nil, nil, nil, err
	}
	if overridesReady {
		overrides, err = tx.ListActiveOverrides(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return targets, excludes, overrides, nil
}

func decideLoadedClient(client store.ClientTraffic, targets []store.ActiveRuleClient, excludes []store.ExcludePolicy, overrides []store.OverridePolicy) (policy.Decision, error) {
	validTargets := validTargetsForClient(client, targets)
	candidates := policy.ClientCandidates(client, validTargets, excludes, overrides)
	decision, err := policy.DecideClient(client, candidates)
	if err != nil {
		if errors.Is(err, policy.ErrAmbiguousEffectiveTarget) {
			return policy.Decision{}, store.ConflictError("%v", err)
		}
		return policy.Decision{}, err
	}
	return decision, nil
}

func validTargetsForClient(client store.ClientTraffic, targets []store.ActiveRuleClient) []store.ActiveRuleClient {
	valid := make([]store.ActiveRuleClient, 0, 2)
	for _, target := range targets {
		if target.Client.TrafficID != client.ID || target.Client.Email != client.Email {
			continue
		}
		if target.Client.MissingAt != nil {
			continue
		}
		if !targetAllowsClient(target, client) {
			continue
		}
		valid = append(valid, target)
	}
	return valid
}

func targetAllowsClient(target store.ActiveRuleClient, client store.ClientTraffic) bool {
	if target.Rule.Scope == nil {
		return client.Enable == 1
	}
	return target.Rule.Scope.IncludeDisabledClients || client.Enable == 1
}

func scopeMatchesInbound(scope *store.Scope, inboundID *int64) bool {
	if inboundID == nil {
		return true
	}
	if scope.InboundID == nil {
		return true
	}
	return *scope.InboundID == *inboundID
}

func ExplainResultText(result ExplainResult) string {
	if result.Decision.Conflict != nil {
		host := "local"
		if result.Decision.Conflict.NodeID != nil {
			host = fmt.Sprintf("node %d", *result.Decision.Conflict.NodeID)
		}
		parts := make([]string, 0, len(result.Decision.Conflict.Inbounds))
		for _, ib := range result.Decision.Conflict.Inbounds {
			if ib.FactorPPM <= 0 {
				parts = append(parts, fmt.Sprintf("inbound %d (factor 1)", ib.InboundID))
			} else {
				parts = append(parts, fmt.Sprintf("inbound %d (factor %s)", ib.InboundID, FormatFactor(ib.FactorPPM)))
			}
		}
		detail := strings.Join(parts, ", ")
		if result.Decision.SourceType == policy.SourceNone {
			return fmt.Sprintf("multi-inbound conflict on %s (%s); skipped under multi_inbound_policy=%s", host, detail, result.Decision.Conflict.Policy)
		}
		return fmt.Sprintf("multi-inbound conflict on %s (%s); using factor %s under multi_inbound_policy=%s", host, detail, FormatFactor(result.Decision.FactorPPM), result.Decision.Conflict.Policy)
	}
	hostPrefix := ""
	if result.HostNodeID != nil {
		hostPrefix = fmt.Sprintf(" on node %d", *result.HostNodeID)
	}
	switch result.Decision.SourceType {
	case policy.SourceExclude:
		return "future traffic is not factored while exclude is active"
	case policy.SourceUserOverride:
		if result.Decision.Target == nil {
			return "override is active but no active rule or scope currently targets this client"
		}
		return fmt.Sprintf("future traffic%s uses factor %s", hostPrefix, FormatFactor(result.Decision.FactorPPM))
	case policy.SourceSingleRule, policy.SourceInboundScope, policy.SourceGlobalScope, policy.SourceSnapshot:
		return fmt.Sprintf("future traffic%s uses factor %s", hostPrefix, FormatFactor(result.Decision.FactorPPM))
	default:
		return "no active matching rule, scope, override, or exclude"
	}
}
