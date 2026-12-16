package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/PdYrust/XuiFactor/internal/config"
	"github.com/PdYrust/XuiFactor/internal/engine"
	"github.com/PdYrust/XuiFactor/internal/policy"
	"github.com/PdYrust/XuiFactor/internal/shim"
	"github.com/PdYrust/XuiFactor/internal/store"
)

type Runner struct {
	store *store.Store
	cfg   config.Config
	out   io.Writer
	err   io.Writer
	now   func() time.Time

	beforeCounterUpdate func(context.Context, *store.Tx, store.ActiveRuleClient, store.ClientTraffic) error
	lastTickError       string
	lastShimError       string
}

var ErrManagedPanel = errors.New("this panel is managed by a 3x-ui master: run XuiFactor on the master, or set factor_on_managed_node when the master does not factor these clients")

type TickResult struct {
	ActiveClients int
	Reconciled    int
	Enrolled      int
	EnrollSkipped int
	Applied       int
	Baselined     int
	Rebaselined   int
	Missing       int
	Deferred      int
}

func New(st *store.Store, cfg config.Config, out, err io.Writer) *Runner {
	if out == nil {
		out = io.Discard
	}
	if err == nil {
		err = io.Discard
	}
	return &Runner{
		store: st,
		cfg:   cfg,
		out:   out,
		err:   err,
		now:   time.Now,
	}
}

func NewWithClock(st *store.Store, cfg config.Config, out, err io.Writer, now func() time.Time) *Runner {
	r := New(st, cfg, out, err)
	if now != nil {
		r.now = now
	}
	return r
}

func (r TickResult) HasWork() bool {
	return r.Reconciled > 0 || r.Enrolled > 0 || r.EnrollSkipped > 0 || r.Applied > 0 || r.Baselined > 0 || r.Rebaselined > 0 || r.Missing > 0 || r.Deferred > 0
}

func (r TickResult) Summary() string {
	return fmt.Sprintf("active=%d reconciled=%d enrolled=%d enroll_skipped=%d applied=%d baselined=%d rebaselined=%d missing=%d deferred=%d",
		r.ActiveClients,
		r.Reconciled,
		r.Enrolled,
		r.EnrollSkipped,
		r.Applied,
		r.Baselined,
		r.Rebaselined,
		r.Missing,
		r.Deferred,
	)
}

func (r *Runner) Tick(ctx context.Context) (TickResult, error) {
	clock := r.now()
	now := clock.Unix()
	var result TickResult

	err := r.store.WithImmediateTx(ctx, func(tx *store.Tx) error {
		// Factoring on a node and again on its master would factor node
		// traffic twice, because the master adds the node's counter deltas.
		if !r.cfg.FactorOnManagedNode {
			role, err := tx.PanelRole(ctx, clock)
			if err != nil {
				return err
			}
			if role.Managed {
				return ErrManagedPanel
			}
		}

		reconciled, err := engine.ReconcileTx(ctx, tx, now, engine.ReconcileRequest{})
		if err != nil {
			return err
		}
		result.Reconciled = reconciled.Reconciled

		enrolled, skipped, err := r.reconcileScopes(ctx, tx, now)
		if err != nil {
			return err
		}
		result.Enrolled = enrolled
		result.EnrollSkipped = skipped

		targets, err := tx.ListActiveRuleClients(ctx)
		if err != nil {
			return err
		}
		excludes, err := tx.ListActiveExcludes(ctx)
		if err != nil {
			return err
		}
		overrides, err := tx.ListActiveOverrides(ctx)
		if err != nil {
			return err
		}

		byTraffic := make(map[int64][]store.ActiveRuleClient)
		trafficIDs := make([]int64, 0, len(targets))
		for _, target := range targets {
			if _, seen := byTraffic[target.Client.TrafficID]; !seen {
				trafficIDs = append(trafficIDs, target.Client.TrafficID)
			}
			byTraffic[target.Client.TrafficID] = append(byTraffic[target.Client.TrafficID], target)
		}
		sort.Slice(trafficIDs, func(i, j int) bool { return trafficIDs[i] < trafficIDs[j] })

		excludesByTraffic := groupExcludesByTraffic(excludes)
		overridesByTraffic := groupOverridesByTraffic(overrides)

		var allRefs map[int64][]store.ClientInboundRef
		var allSavedNodes map[store.RuleClientNodeKey]store.RuleClientNode
		var localInboundTags map[int64]string
		shimTable := activeShimTable(r.cfg)
		if len(trafficIDs) > 0 {
			allRefs, err = tx.ListAllClientInboundRefs(ctx)
			if err != nil {
				return err
			}
			allSavedNodes, err = tx.ListAllRuleClientNodes(ctx)
			if err != nil {
				return err
			}
			if shimTable != nil {
				localInboundTags, err = tx.ListLocalInboundTags(ctx)
				if err != nil {
					return err
				}
			}
		}

		for _, trafficID := range trafficIDs {
			step, err := r.tickClient(
				ctx,
				tx,
				byTraffic[trafficID],
				excludesByTraffic[trafficID],
				overridesByTraffic[trafficID],
				allRefs[trafficID],
				allSavedNodes,
				shimTable,
				localInboundTags,
				now,
			)
			if err != nil {
				return err
			}
			if step.Active {
				result.ActiveClients++
			}
			result.Applied += step.Applied
			result.Baselined += step.Baselined
			result.Rebaselined += step.Rebaselined
			result.Missing += step.Missing
			result.Deferred += step.Deferred
		}
		return nil
	})
	if err != nil {
		return TickResult{}, fmt.Errorf("tick aborted and transaction rolled back: %w", err)
	}
	r.runAutoCleanup(ctx, now)
	return result, nil
}

func (r *Runner) runAutoCleanup(ctx context.Context, now int64) {
	if !r.cfg.AutoCleanup {
		return
	}
	result, ran, err := r.store.AutoCleanup(ctx, store.CleanupOptions{
		Now:                   now,
		MissingClientGrace:    cleanupDurationSeconds(r.cfg.MissingClientGrace),
		DisabledRuleRetention: cleanupDurationSeconds(r.cfg.DisabledRuleRetention),
		AuditRetention:        cleanupDurationSeconds(r.cfg.AuditRetention),
	})
	if err != nil {
		fmt.Fprintf(r.err, "cleanup: error: %v\n", err)
		return
	}
	if ran && (result.MissingClientsPruned > 0 || result.DisabledRulesPruned > 0 || result.DisabledScopesPruned > 0 || result.InactiveExcludesPruned > 0 || result.InactiveOverridesPruned > 0 || result.AuditEventsPruned > 0) {
		fmt.Fprintf(r.out, "cleanup: missing_clients_pruned=%d disabled_rules_pruned=%d disabled_scopes_pruned=%d inactive_excludes_pruned=%d inactive_overrides_pruned=%d audit_events_pruned=%d vacuum_run=false\n",
			result.MissingClientsPruned,
			result.DisabledRulesPruned,
			result.DisabledScopesPruned,
			result.InactiveExcludesPruned,
			result.InactiveOverridesPruned,
			result.AuditEventsPruned,
		)
	}
}

func cleanupDurationSeconds(d time.Duration) int64 {
	seconds := int64(d / time.Second)
	if seconds <= 0 {
		return 1
	}
	return seconds
}

func groupExcludesByTraffic(excludes []store.ExcludePolicy) map[int64][]store.ExcludePolicy {
	out := make(map[int64][]store.ExcludePolicy)
	for _, ex := range excludes {
		out[ex.TrafficID] = append(out[ex.TrafficID], ex)
	}
	return out
}

func groupOverridesByTraffic(overrides []store.OverridePolicy) map[int64][]store.OverridePolicy {
	out := make(map[int64][]store.OverridePolicy)
	for _, ov := range overrides {
		out[ov.TrafficID] = append(out[ov.TrafficID], ov)
	}
	return out
}

func (r *Runner) reconcileScopes(ctx context.Context, tx *store.Tx, now int64) (int, int, error) {
	scopes, err := tx.ListActivePersistentScopes(ctx)
	if err != nil {
		return 0, 0, err
	}

	enrolled := 0
	skipped := 0
	for _, scope := range scopes {
		var scopeNodeID *int64
		if scope.InboundID != nil {
			scopeNodeID, err = tx.InboundHostNodeID(ctx, *scope.InboundID)
			if err != nil {
				return 0, 0, err
			}
		}
		clients, err := tx.ListClientCandidates(ctx, store.ClientFilter{
			InboundID:              scope.InboundID,
			LimitedOnly:            scope.LimitedOnly,
			IncludeDisabledClients: scope.IncludeDisabledClients,
		})
		if err != nil {
			return 0, 0, err
		}

		seen := make(map[int64]struct{}, len(clients))
		for _, client := range clients {
			if _, ok := seen[client.ID]; ok {
				message := fmt.Sprintf("traffic id %d skipped; duplicate candidate", client.ID)
				if err := tx.AddEvent(ctx, &scope.RuleID, store.EventScopeSkip, message, now); err != nil {
					return 0, 0, err
				}
				skipped++
				continue
			}
			seen[client.ID] = struct{}{}

			exists, err := tx.RuleClientExists(ctx, scope.RuleID, client.ID)
			if err != nil {
				return 0, 0, err
			}
			if exists {
				continue
			}

			conflict, err := tx.ConflictingRuleForScopeClient(ctx, client.ID, scope.InboundID, scopeNodeID, scope.RuleID, store.StateActive)
			if err != nil {
				return 0, 0, err
			}
			if conflict != nil {
				// The conflict persists across ticks; audit and count it once.
				message := fmt.Sprintf("traffic id %d skipped; active rule %d already targets it", client.ID, conflict.ID)
				recorded, err := tx.AddEventOnce(ctx, scope.RuleID, store.EventScopeSkip, message, now)
				if err != nil {
					return 0, 0, err
				}
				if recorded {
					skipped++
				}
				continue
			}

			if err := tx.CreateRuleClient(ctx, store.RuleClient{
				RuleID:    scope.RuleID,
				TrafficID: client.ID,
				InboundID: client.InboundID,
				Email:     client.Email,
				LastUp:    client.Up,
				LastDown:  client.Down,
				UpdatedAt: now,
			}); err != nil {
				return 0, 0, err
			}
			nodes, err := tx.SnapshotClientNodes(ctx, client.Email, now)
			if err != nil {
				return 0, 0, err
			}
			if err := tx.ReplaceRuleClientNodes(ctx, scope.RuleID, client.ID, nodes); err != nil {
				return 0, 0, err
			}
			message := fmt.Sprintf("traffic id %d auto-enrolled email=%s inbound=%d", client.ID, client.Email, client.InboundID)
			if err := tx.AddEvent(ctx, &scope.RuleID, store.EventScopeEnroll, message, now); err != nil {
				return 0, 0, err
			}
			enrolled++
		}
	}
	return enrolled, skipped, nil
}

type targetResult struct {
	Active      bool
	Applied     int
	Baselined   int
	Rebaselined int
	Missing     int
	Deferred    int
}

type hostRem struct {
	localUp   int64
	localDown int64
	nodeUp    map[int64]int64
	nodeDown  map[int64]int64
}

func newHostRem() hostRem {
	return hostRem{
		nodeUp:   make(map[int64]int64),
		nodeDown: make(map[int64]int64),
	}
}

func (r *Runner) tickClient(
	ctx context.Context,
	tx *store.Tx,
	targets []store.ActiveRuleClient,
	excludes []store.ExcludePolicy,
	overrides []store.OverridePolicy,
	refs []store.ClientInboundRef,
	allSavedNodes map[store.RuleClientNodeKey]store.RuleClientNode,
	shimTable *shim.CompiledTable,
	localInboundTags map[int64]string,
	now int64,
) (targetResult, error) {
	primary := targets[0]
	current, err := tx.LockClientTraffic(ctx, primary.Client.TrafficID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			var res targetResult
			for _, target := range targets {
				step, err := r.markMissing(ctx, tx, target, now)
				if err != nil {
					return targetResult{}, err
				}
				res.Missing += step.Missing
			}
			return res, nil
		case errors.Is(err, store.ErrLocked):
			return targetResult{Deferred: 1}, nil
		}
		return targetResult{}, err
	}

	validTargets := make([]store.ActiveRuleClient, 0, len(targets))
	var missingCount int
	for _, target := range targets {
		if current.Email != target.Client.Email {
			step, err := r.markMissing(ctx, tx, target, now)
			if err != nil {
				return targetResult{}, err
			}
			missingCount += step.Missing
			continue
		}
		if current.InboundID != target.Client.InboundID {
			if err := tx.AdoptRuleClientInbound(ctx, target.Client.RuleID, target.Client.TrafficID, current.InboundID, now); err != nil {
				return targetResult{}, err
			}
			target.Client.InboundID = current.InboundID
		}
		validTargets = append(validTargets, target)
	}
	if len(validTargets) == 0 {
		return targetResult{Missing: missingCount}, nil
	}

	returnedCount := 0
	for _, target := range validTargets {
		if target.Client.MissingAt == nil {
			continue
		}
		if err := tx.UpdateRuleClientBaseline(ctx, baseline(target, current, 0, 0, now)); err != nil {
			return targetResult{}, err
		}
		nodes, err := tx.SnapshotClientNodes(ctx, current.Email, now)
		if err != nil {
			return targetResult{}, err
		}
		if err := tx.ReplaceRuleClientNodes(ctx, target.Client.RuleID, target.Client.TrafficID, nodes); err != nil {
			return targetResult{}, err
		}
		message := fmt.Sprintf("traffic id %d returned; baseline refreshed", target.Client.TrafficID)
		if err := tx.AddEvent(ctx, &target.Rule.ID, store.EventClientReset, message, now); err != nil {
			return targetResult{}, err
		}
		returnedCount++
	}
	if returnedCount > 0 {
		return targetResult{Rebaselined: returnedCount, Missing: missingCount}, nil
	}

	// If every target only tracks factor 1 with no policy override, refresh baselines directly.
	if allTargetsFactorOne(validTargets) && len(overrides) == 0 {
		liveNodes, err := tx.ListNodeClientTraffics(ctx, current.Email)
		if err != nil {
			return targetResult{}, err
		}
		baselined := 0
		for _, target := range validTargets {
			if current.Up == target.Client.LastUp && current.Down == target.Client.LastDown && target.Client.RemUp == 0 && target.Client.RemDown == 0 {
				continue
			}
			if err := tx.UpdateRuleClientBaseline(ctx, baseline(target, current, 0, 0, now)); err != nil {
				return targetResult{}, err
			}
			if len(liveNodes) > 0 {
				nodes, err := tx.SnapshotClientNodes(ctx, current.Email, now)
				if err != nil {
					return targetResult{}, err
				}
				if err := tx.ReplaceRuleClientNodes(ctx, target.Client.RuleID, target.Client.TrafficID, nodes); err != nil {
					return targetResult{}, err
				}
			}
			baselined = 1
		}
		return targetResult{Baselined: baselined, Missing: missingCount}, nil
	}

	rawUpDelta, upDecreased, err := counterDelta(current.Up, validTargets[0].Client.LastUp)
	if err != nil {
		return targetResult{}, err
	}
	rawDownDelta, downDecreased, err := counterDelta(current.Down, validTargets[0].Client.LastDown)
	if err != nil {
		return targetResult{}, err
	}
	if upDecreased || downDecreased {
		return r.rebaselineClient(ctx, tx, validTargets, current, now)
	}

	liveNodes, err := tx.ListNodeClientTraffics(ctx, current.Email)
	if err != nil {
		return targetResult{}, err
	}

	policyMode := policy.NormalizeMultiInboundPolicy(r.cfg.MultiInboundPolicy)
	multiNode := len(liveNodes) > 0 || refsHaveRemoteNode(refs) || targetsHaveSavedNodes(validTargets, allSavedNodes)
	noNewTraffic := rawUpDelta == 0 && rawDownDelta == 0 && !multiNode

	var totalExtraUp, totalExtraDown int64
	remsByRule := make(map[int64]hostRem, len(validTargets))
	for _, target := range validTargets {
		remsByRule[target.Client.RuleID] = newHostRem()
	}
	var applyRule store.ActiveRuleClient
	var hasApplyRule bool

	if !multiNode {
		var localInbounds []int64
		for _, ref := range refs {
			if ref.NodeID == nil || *ref.NodeID <= 0 {
				localInbounds = append(localInbounds, ref.InboundID)
			}
		}
		if shimOwnsLocalHost(shimTable, localInboundTags, localInbounds, validTargets, current.Email) {
			// Local inbounds are factored directly by the live gRPC shim; keep
			// sidecar baselines synced without applying any duplicate extra bytes.
			return targetResult{Active: true, Baselined: 1, Missing: missingCount}, nil
		}
		decision, err := policy.DecideHostForInbounds(current, nil, localInbounds, validTargets, excludes, overrides, policyMode)
		if err != nil {
			if errors.Is(err, policy.ErrAmbiguousEffectiveTarget) {
				return targetResult{}, store.ConflictError("%v", err)
			}
			return targetResult{}, err
		}
		if decision.Conflict != nil {
			if err := recordMultiInboundConflict(ctx, tx, validTargets, current, decision.Conflict, now); err != nil {
				return targetResult{}, err
			}
		}
		if decision.Target == nil {
			totalExtraUp, totalExtraDown = 0, 0
		} else {
			owner := *decision.Target
			totalExtraUp, totalExtraDown, remsByRule[owner.Client.RuleID], err = computeHostExtra(rawUpDelta, rawDownDelta, owner.Client.RemUp, owner.Client.RemDown, decision.FactorPPM)
			if err != nil {
				return targetResult{}, err
			}
			applyRule = owner
			hasApplyRule = true
		}
	} else {
		var localInbounds []int64
		inboundsByNode := make(map[int64][]int64)
		nodeSet := make(map[int64]struct{})
		for _, ref := range refs {
			if ref.NodeID == nil || *ref.NodeID <= 0 {
				localInbounds = append(localInbounds, ref.InboundID)
				continue
			}
			nid := *ref.NodeID
			inboundsByNode[nid] = append(inboundsByNode[nid], ref.InboundID)
			nodeSet[nid] = struct{}{}
		}
		for nid := range liveNodes {
			nodeSet[nid] = struct{}{}
		}
		for _, target := range validTargets {
			for key, saved := range allSavedNodes {
				if saved.RuleID == target.Client.RuleID && saved.TrafficID == target.Client.TrafficID {
					nodeSet[key.NodeID] = struct{}{}
				}
			}
		}

		nodeIDs := make([]int64, 0, len(nodeSet))
		for nid := range nodeSet {
			nodeIDs = append(nodeIDs, nid)
		}
		sort.Slice(nodeIDs, func(i, j int) bool { return nodeIDs[i] < nodeIDs[j] })

		// Compute raw node deltas for each node first so we can cap sum(nodeDeltas) <= rawTotal.
		type nodeSlice struct {
			nodeID   int64
			deltaUp  int64
			deltaDn  int64
			owner    *store.ActiveRuleClient
			decision policy.Decision
		}
		slices := make([]nodeSlice, 0, len(nodeIDs))
		var sumNodeUp, sumNodeDown int64
		for _, nid := range nodeIDs {
			live, hasLive := liveNodes[nid]
			inbs := inboundsByNode[nid]
			decision, err := policy.DecideHostForInbounds(current, &nid, inbs, validTargets, excludes, overrides, policyMode)
			if err != nil {
				if errors.Is(err, policy.ErrAmbiguousEffectiveTarget) {
					return targetResult{}, store.ConflictError("%v", err)
				}
				return targetResult{}, err
			}
			if decision.Conflict != nil {
				if err := recordMultiInboundConflict(ctx, tx, validTargets, current, decision.Conflict, now); err != nil {
					return targetResult{}, err
				}
			}

			var dUp, dDn int64
			if hasLive && len(inbs) > 0 {
				if decision.Target != nil {
					key := store.RuleClientNodeKey{RuleID: decision.Target.Client.RuleID, TrafficID: current.ID, NodeID: nid}
					if saved, ok := allSavedNodes[key]; ok {
						dUp = counterStep(live.Up, saved.LastUp)
						dDn = counterStep(live.Down, saved.LastDown)
					} else {
						dUp = max(live.Up, 0)
						dDn = max(live.Down, 0)
					}
				} else {
					if saved, ok := findAnySavedNode(validTargets, allSavedNodes, nid); ok {
						dUp = counterStep(live.Up, saved.LastUp)
						dDn = counterStep(live.Down, saved.LastDown)
					} else {
						dUp = max(live.Up, 0)
						dDn = max(live.Down, 0)
					}
				}
			}
			sumNodeUp += dUp
			sumNodeDown += dDn
			slices = append(slices, nodeSlice{nodeID: nid, deltaUp: dUp, deltaDn: dDn, owner: decision.Target, decision: decision})
		}

		// Attribution safety cap: node deltas can never exceed the total client_traffics delta.
		if sumNodeUp > rawUpDelta {
			capped := scaleDeltasToTotal(slices, rawUpDelta, func(s nodeSlice) int64 { return s.deltaUp })
			for i := range slices {
				slices[i].deltaUp = capped[i]
			}
			sumNodeUp = rawUpDelta
		}
		if sumNodeDown > rawDownDelta {
			capped := scaleDeltasToTotal(slices, rawDownDelta, func(s nodeSlice) int64 { return s.deltaDn })
			for i := range slices {
				slices[i].deltaDn = capped[i]
			}
			sumNodeDown = rawDownDelta
		}

		// Factor each node slice using its winning rule.
		for _, s := range slices {
			if s.owner == nil || s.decision.FactorPPM <= engine.FactorScale {
				continue
			}
			owner := *s.owner
			key := store.RuleClientNodeKey{RuleID: owner.Client.RuleID, TrafficID: current.ID, NodeID: s.nodeID}
			saved := allSavedNodes[key]
			exUp, remUp, err := calculateExtra(s.deltaUp, s.decision.FactorPPM-engine.FactorScale, saved.RemUp)
			if err != nil {
				return targetResult{}, err
			}
			exDn, remDn, err := calculateExtra(s.deltaDn, s.decision.FactorPPM-engine.FactorScale, saved.RemDown)
			if err != nil {
				return targetResult{}, err
			}
			totalExtraUp += exUp
			totalExtraDown += exDn
			h := remsByRule[owner.Client.RuleID]
			h.nodeUp[s.nodeID] = remUp
			h.nodeDown[s.nodeID] = remDn
			remsByRule[owner.Client.RuleID] = h
			if !hasApplyRule {
				applyRule = owner
				hasApplyRule = true
			}
		}

		// If remote nodes had traffic, we already have an apply rule; if only local
		// traffic exists, the local block below decides whether shim owns it.

		// Factor local slice (remainder of client_traffics not attributed to any node).
		localDeltaUp := rawUpDelta - sumNodeUp
		localDeltaDown := rawDownDelta - sumNodeDown
		if shimOwnsLocalHost(shimTable, localInboundTags, localInbounds, validTargets, current.Email) {
			// Local inbounds are factored directly by the live gRPC shim; remote
			// nodes are still factored above via node_client_traffics.
		} else if len(localInbounds) > 0 || localDeltaUp > 0 || localDeltaDown > 0 {
			localDecision, err := policy.DecideHostForInbounds(current, nil, localInbounds, validTargets, excludes, overrides, policyMode)
			if err != nil {
				if errors.Is(err, policy.ErrAmbiguousEffectiveTarget) {
					return targetResult{}, store.ConflictError("%v", err)
				}
				return targetResult{}, err
			}
			if localDecision.Conflict != nil {
				if err := recordMultiInboundConflict(ctx, tx, validTargets, current, localDecision.Conflict, now); err != nil {
					return targetResult{}, err
				}
			}
			if localDecision.Target != nil && localDecision.FactorPPM > engine.FactorScale {
				owner := *localDecision.Target
				exUp, remUp, err := calculateExtra(localDeltaUp, localDecision.FactorPPM-engine.FactorScale, owner.Client.RemUp)
				if err != nil {
					return targetResult{}, err
				}
				exDn, remDn, err := calculateExtra(localDeltaDown, localDecision.FactorPPM-engine.FactorScale, owner.Client.RemDown)
				if err != nil {
					return targetResult{}, err
				}
				totalExtraUp += exUp
				totalExtraDown += exDn
				h := remsByRule[owner.Client.RuleID]
				h.localUp = remUp
				h.localDown = remDn
				remsByRule[owner.Client.RuleID] = h
				if !hasApplyRule {
					applyRule = owner
					hasApplyRule = true
				}
			}
		}
	}

	attachedNodeIDs := make(map[int64]bool)
	for _, ref := range refs {
		if ref.NodeID != nil && *ref.NodeID > 0 {
			attachedNodeIDs[*ref.NodeID] = true
		}
	}

	if noNewTraffic && !nodesNeedSync(validTargets, liveNodes, attachedNodeIDs, allSavedNodes) {
		return targetResult{Active: hasApplyRule, Missing: missingCount}, nil
	}

	newUp, newDown := capFactoredCounters(current.Up, current.Down, totalExtraUp, totalExtraDown)
	appliedUp := newUp - current.Up
	appliedDown := newDown - current.Down
	if hasApplyRule && r.beforeCounterUpdate != nil {
		if err := r.beforeCounterUpdate(ctx, tx, applyRule, current); err != nil {
			return targetResult{}, err
		}
	}

	applied := 0
	baselined := 0
	if appliedUp > 0 || appliedDown > 0 {
		ok, err := tx.UpdateClientCountersCAS(ctx, current, newUp, newDown)
		if err != nil {
			return targetResult{}, err
		}
		if !ok {
			return targetResult{}, store.ErrRace
		}
		applied = 1
	} else if hasApplyRule {
		baselined = 1
	}

	for _, target := range validTargets {
		rem := remsByRule[target.Client.RuleID]
		if err := tx.UpdateRuleClientBaseline(ctx, store.RuleClient{
			RuleID:    target.Client.RuleID,
			TrafficID: target.Client.TrafficID,
			LastUp:    newUp,
			LastDown:  newDown,
			RemUp:     rem.localUp,
			RemDown:   rem.localDown,
			UpdatedAt: now,
		}); err != nil {
			return targetResult{}, err
		}
		if multiNode {
			savedForTarget := make(map[int64]struct{})
			for key := range allSavedNodes {
				if key.RuleID == target.Client.RuleID && key.TrafficID == target.Client.TrafficID {
					savedForTarget[key.NodeID] = struct{}{}
				}
			}
			for nid := range savedForTarget {
				_, hasLive := liveNodes[nid]
				if !hasLive || !attachedNodeIDs[nid] {
					if err := tx.DeleteRuleClientNode(ctx, target.Client.RuleID, target.Client.TrafficID, nid); err != nil {
						return targetResult{}, err
					}
				}
			}
			for nid, live := range liveNodes {
				if !attachedNodeIDs[nid] {
					continue
				}
				if err := tx.UpsertRuleClientNode(ctx, store.RuleClientNode{
					RuleID:    target.Client.RuleID,
					TrafficID: target.Client.TrafficID,
					NodeID:    nid,
					LastUp:    live.Up,
					LastDown:  live.Down,
					RemUp:     rem.nodeUp[nid],
					RemDown:   rem.nodeDown[nid],
					UpdatedAt: now,
				}); err != nil {
					return targetResult{}, err
				}
			}
		}
	}

	if applied == 1 {
		ownerRuleID := primary.Rule.ID
		ownerInboundID := primary.Client.InboundID
		if hasApplyRule {
			ownerRuleID = applyRule.Rule.ID
			ownerInboundID = applyRule.Client.InboundID
		}
		message := fmt.Sprintf("traffic id %d inbound %d email %s extra_up=%d extra_down=%d", current.ID, ownerInboundID, current.Email, appliedUp, appliedDown)
		if err := tx.AddEvent(ctx, &ownerRuleID, store.EventTrafficApply, message, now); err != nil {
			return targetResult{}, err
		}
		return targetResult{Active: true, Applied: 1, Missing: missingCount}, nil
	}
	return targetResult{Active: hasApplyRule, Baselined: baselined, Missing: missingCount}, nil
}

func computeHostExtra(rawUp, rawDown, remUp, remDown, factorPPM int64) (int64, int64, hostRem, error) {
	h := newHostRem()
	if factorPPM <= engine.FactorScale {
		return 0, 0, h, nil
	}
	factorExtra := factorPPM - engine.FactorScale
	exUp, newRemUp, err := calculateExtra(rawUp, factorExtra, remUp)
	if err != nil {
		return 0, 0, h, err
	}
	exDn, newRemDn, err := calculateExtra(rawDown, factorExtra, remDown)
	if err != nil {
		return 0, 0, h, err
	}
	h.localUp = newRemUp
	h.localDown = newRemDn
	return exUp, exDn, h, nil
}

func recordMultiInboundConflict(ctx context.Context, tx *store.Tx, targets []store.ActiveRuleClient, current store.ClientTraffic, conflict *policy.MultiInboundConflict, now int64) error {
	host := "local"
	if conflict.NodeID != nil {
		host = fmt.Sprintf("node:%d", *conflict.NodeID)
	}
	parts := make([]string, 0, len(conflict.Inbounds))
	for _, ib := range conflict.Inbounds {
		if ib.FactorPPM <= 0 {
			parts = append(parts, fmt.Sprintf("inbound=%d(factor=1)", ib.InboundID))
		} else {
			parts = append(parts, fmt.Sprintf("inbound=%d(factor=%s)", ib.InboundID, engine.FormatFactor(ib.FactorPPM)))
		}
	}
	message := fmt.Sprintf("traffic id %d inbound %d email %s skipped; multi-inbound conflict on %s (%s, policy=%s)",
		current.ID, conflict.Inbounds[0].InboundID, current.Email, host, strings.Join(parts, " "), conflict.Policy)
	_, err := tx.AddEventOnce(ctx, targets[0].Rule.ID, store.EventScopeSkip, message, now)
	return err
}

func allTargetsFactorOne(targets []store.ActiveRuleClient) bool {
	for _, t := range targets {
		if t.Rule.FactorPPM != engine.FactorScale {
			return false
		}
	}
	return true
}

func refsHaveRemoteNode(refs []store.ClientInboundRef) bool {
	for _, ref := range refs {
		if ref.NodeID != nil && *ref.NodeID > 0 {
			return true
		}
	}
	return false
}

func targetsHaveSavedNodes(targets []store.ActiveRuleClient, all map[store.RuleClientNodeKey]store.RuleClientNode) bool {
	if len(all) == 0 {
		return false
	}
	for _, t := range targets {
		for key := range all {
			if key.RuleID == t.Client.RuleID && key.TrafficID == t.Client.TrafficID {
				return true
			}
		}
	}
	return false
}

func nodesNeedSync(targets []store.ActiveRuleClient, liveNodes map[int64]store.NodeClientTraffic, attachedNodeIDs map[int64]bool, all map[store.RuleClientNodeKey]store.RuleClientNode) bool {
	for _, t := range targets {
		savedCount := 0
		for key, saved := range all {
			if key.RuleID != t.Client.RuleID || key.TrafficID != t.Client.TrafficID {
				continue
			}
			savedCount++
			live, hasLive := liveNodes[key.NodeID]
			if !hasLive || !attachedNodeIDs[key.NodeID] || live.Up != saved.LastUp || live.Down != saved.LastDown {
				return true
			}
		}
		for nid := range liveNodes {
			if !attachedNodeIDs[nid] {
				continue
			}
			if _, ok := all[store.RuleClientNodeKey{RuleID: t.Client.RuleID, TrafficID: t.Client.TrafficID, NodeID: nid}]; !ok {
				return true
			}
		}
		if savedCount > 0 && len(liveNodes) == 0 {
			return true
		}
	}
	return false
}

func findAnySavedNode(targets []store.ActiveRuleClient, all map[store.RuleClientNodeKey]store.RuleClientNode, nodeID int64) (store.RuleClientNode, bool) {
	for _, t := range targets {
		if saved, ok := all[store.RuleClientNodeKey{RuleID: t.Client.RuleID, TrafficID: t.Client.TrafficID, NodeID: nodeID}]; ok {
			return saved, true
		}
	}
	return store.RuleClientNode{}, false
}

func counterStep(current, last int64) int64 {
	if current < 0 {
		return 0
	}
	if current < last {
		return current
	}
	return current - last
}

func scaleDeltasToTotal[T any](items []T, total int64, get func(T) int64) []int64 {
	out := make([]int64, len(items))
	if total <= 0 {
		return out
	}
	var sum int64
	for _, item := range items {
		v := get(item)
		if v > 0 {
			sum += v
		}
	}
	if sum <= 0 {
		return out
	}
	var assigned int64
	for i, item := range items {
		v := get(item)
		if v <= 0 {
			continue
		}
		share := int64(new(big.Int).Quo(
			new(big.Int).Mul(big.NewInt(total), big.NewInt(v)),
			big.NewInt(sum),
		).Int64())
		out[i] = share
		assigned += share
	}
	rem := total - assigned
	for i := range out {
		if rem <= 0 {
			break
		}
		if get(items[i]) > 0 {
			out[i]++
			rem--
		}
	}
	return out
}

func (r *Runner) rebaselineClient(ctx context.Context, tx *store.Tx, targets []store.ActiveRuleClient, current store.ClientTraffic, now int64) (targetResult, error) {
	nodes, err := tx.SnapshotClientNodes(ctx, current.Email, now)
	if err != nil {
		return targetResult{}, err
	}
	for _, target := range targets {
		if err := tx.UpdateRuleClientBaseline(ctx, baseline(target, current, 0, 0, now)); err != nil {
			return targetResult{}, err
		}
		if err := tx.ReplaceRuleClientNodes(ctx, target.Client.RuleID, target.Client.TrafficID, nodes); err != nil {
			return targetResult{}, err
		}
	}
	message := fmt.Sprintf("traffic id %d counters decreased; baseline refreshed", current.ID)
	if err := tx.AddEvent(ctx, &targets[0].Rule.ID, store.EventClientReset, message, now); err != nil {
		return targetResult{}, err
	}
	return targetResult{Rebaselined: 1}, nil
}

func (r *Runner) markMissing(ctx context.Context, tx *store.Tx, target store.ActiveRuleClient, now int64) (targetResult, error) {
	if err := tx.MarkRuleClientMissing(ctx, target.Client.RuleID, target.Client.TrafficID, now); err != nil {
		return targetResult{}, err
	}
	if target.Client.MissingAt == nil {
		message := fmt.Sprintf("traffic id %d is missing or no longer matches rule target", target.Client.TrafficID)
		if err := tx.AddEvent(ctx, &target.Rule.ID, store.EventClientMissing, message, now); err != nil {
			return targetResult{}, err
		}
	}
	return targetResult{Missing: 1}, nil
}

func baseline(target store.ActiveRuleClient, current store.ClientTraffic, remUp, remDown, now int64) store.RuleClient {
	return store.RuleClient{
		RuleID:    target.Client.RuleID,
		TrafficID: target.Client.TrafficID,
		LastUp:    current.Up,
		LastDown:  current.Down,
		RemUp:     remUp,
		RemDown:   remDown,
		UpdatedAt: now,
	}
}

func calculateExtra(delta, factorExtra, remainder int64) (int64, int64, error) {
	if delta < 0 || factorExtra < 0 || remainder < 0 {
		return 0, 0, errors.New("invalid factor input")
	}
	value := new(big.Int).Mul(big.NewInt(delta), big.NewInt(factorExtra))
	value.Add(value, big.NewInt(remainder))

	scale := big.NewInt(engine.FactorScale)
	quotient := new(big.Int)
	modulo := new(big.Int)
	quotient.QuoRem(value, scale, modulo)
	if !quotient.IsInt64() {
		return 0, 0, errors.New("factor result overflow")
	}
	return quotient.Int64(), modulo.Int64(), nil
}

func counterDelta(current, last int64) (int64, bool, error) {
	if current < 0 || last < 0 {
		return 0, false, errors.New("counter value is negative")
	}
	if current < last {
		return 0, true, nil
	}
	return current - last, false, nil
}

func capFactoredCounters(curUp, curDown, extraUp, extraDown int64) (int64, int64) {
	if curUp < 0 || curDown < 0 || curUp >= store.TrafficMax || curDown >= store.TrafficMax {
		return curUp, curDown
	}
	headroom := store.TrafficMax - curUp - curDown
	if headroom <= 0 {
		return curUp, curDown
	}
	if extraUp <= 0 && extraDown <= 0 {
		return curUp, curDown
	}
	if extraUp <= 0 {
		return curUp, clampAdd(curDown, extraDown, store.TrafficMax-curUp)
	}
	if extraDown <= 0 {
		return clampAdd(curUp, extraUp, store.TrafficMax-curDown), curDown
	}

	totalExtra := new(big.Int).Add(big.NewInt(extraUp), big.NewInt(extraDown))
	if totalExtra.Cmp(big.NewInt(headroom)) <= 0 {
		return curUp + extraUp, curDown + extraDown
	}
	scaledUp := new(big.Int).Mul(big.NewInt(headroom), big.NewInt(extraUp))
	addUp := new(big.Int).Quo(scaledUp, totalExtra).Int64()
	addDown := headroom - addUp
	return curUp + addUp, curDown + addDown
}

func clampAdd(current, delta, limit int64) int64 {
	if delta <= 0 || current >= limit {
		return current
	}
	if current > limit-delta {
		return limit
	}
	return current + delta
}
