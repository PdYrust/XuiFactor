package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/PdYrust/XuiFactor/internal/config"
	"github.com/PdYrust/XuiFactor/internal/engine"
	"github.com/PdYrust/XuiFactor/internal/shim"
	"github.com/PdYrust/XuiFactor/internal/store"
)

// BuildShimPolicySnapshot derives the local-host per-inbound factoring policy
// snapshot from the active rules, scopes, excludes, and overrides in tx.
func BuildShimPolicySnapshot(ctx context.Context, tx *store.Tx, role store.PanelRole) (shim.PolicySnapshot, error) {
	snap := shim.PolicySnapshot{
		PanelRole: role.Name(),
		Inbounds:  make(map[string]shim.InboundPolicy),
		Clients:   make(map[string]shim.ClientPolicy),
	}

	localTags, err := tx.ListLocalInboundTags(ctx)
	if err != nil {
		return shim.PolicySnapshot{}, err
	}
	tagByInboundID := make(map[int64]string, len(localTags))
	for id, tag := range localTags {
		tagByInboundID[id] = tag
		snap.Inbounds[tag] = shim.InboundPolicy{
			InboundID: id,
			Tag:       tag,
		}
	}

	activeClients, err := tx.ListActiveRuleClients(ctx)
	if err != nil {
		return shim.PolicySnapshot{}, err
	}

	for _, rc := range activeClients {
		if rc.Rule.Scope == nil {
			if rc.Client.Email == "" {
				continue
			}
			cl := snap.Clients[rc.Client.Email]
			cl.HasSingleRule = true
			cl.SingleRuleID = rc.Rule.ID
			cl.SingleInboundID = rc.Rule.InboundID
			cl.SinglePPM = rc.Rule.FactorPPM
			snap.Clients[rc.Client.Email] = cl
			continue
		}
		if rc.Rule.Scope.Once {
			if rc.Rule.FactorPPM <= engine.FactorScale {
				continue
			}
			if rc.Rule.Scope.InboundID == nil {
				cl := snap.Clients[rc.Client.Email]
				if !cl.HasSingleRule {
					cl.HasSingleRule = true
					cl.SingleRuleID = rc.Rule.ID
					cl.SingleInboundID = rc.Client.InboundID
					cl.SinglePPM = rc.Rule.FactorPPM
					cl.PendingTag = true
					snap.Clients[rc.Client.Email] = cl
				}
				continue
			}
			tag, ok := tagByInboundID[*rc.Rule.Scope.InboundID]
			if !ok {
				continue
			}
			ib := snap.Inbounds[tag]
			if !ib.HasScope {
				ib.HasScope = true
				ib.RuleID = rc.Rule.ID
				ib.FactorPPM = rc.Rule.FactorPPM
				ib.PendingTag = true
				snap.Inbounds[tag] = ib
			}
			continue
		}
		if rc.Rule.Scope.InboundID == nil {
			if snap.Global == nil {
				snap.Global = &shim.GlobalPolicy{
					HasScope:  true,
					RuleID:    rc.Rule.ID,
					FactorPPM: rc.Rule.FactorPPM,
				}
			}
			continue
		}
		ibID := *rc.Rule.Scope.InboundID
		tag, ok := tagByInboundID[ibID]
		if !ok {
			continue
		}
		ib := snap.Inbounds[tag]
		if !ib.HasScope {
			ib.HasScope = true
			ib.RuleID = rc.Rule.ID
			ib.FactorPPM = rc.Rule.FactorPPM
			snap.Inbounds[tag] = ib
		}
	}

	excludes, err := tx.ListActiveExcludes(ctx)
	if err != nil {
		return shim.PolicySnapshot{}, err
	}
	for _, ex := range excludes {
		if ex.Email == "" {
			continue
		}
		cl := snap.Clients[ex.Email]
		cl.Excluded = true
		snap.Clients[ex.Email] = cl
	}

	overrides, err := tx.ListActiveOverrides(ctx)
	if err != nil {
		return shim.PolicySnapshot{}, err
	}
	for _, ov := range overrides {
		if ov.Email == "" {
			continue
		}
		cl := snap.Clients[ov.Email]
		cl.HasOverride = true
		cl.OverrideID = ov.ID
		cl.OverridePPM = ov.FactorPPM
		snap.Clients[ov.Email] = cl
	}

	return snap, nil
}

// SyncShimPolicy builds the current local policy snapshot from st and writes it
// atomically to ps only when its semantic content changed, preserving mtime on
// idle ticks.
func SyncShimPolicy(ctx context.Context, st *store.Store, ps *shim.PolicyStore, now time.Time) (int64, error) {
	prev, _ := ps.Load()

	var next shim.PolicySnapshot
	err := st.WithReadTx(ctx, func(tx *store.Tx) error {
		role, err := tx.PanelRole(ctx, now)
		if err != nil {
			return err
		}
		var buildErr error
		next, buildErr = BuildShimPolicySnapshot(ctx, tx, role)
		return buildErr
	})
	if err != nil {
		return prev.Generation, err
	}

	if policySnapshotsEqual(prev, next) {
		return prev.Generation, nil
	}
	next.Generation = prev.Generation + 1
	if err := ps.Write(next); err != nil {
		return prev.Generation, err
	}
	return next.Generation, nil
}

func policySnapshotsEqual(a, b shim.PolicySnapshot) bool {
	a.Generation = 0
	b.Generation = 0
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ab) == string(bb)
}

// activeShimTable returns the compiled shim policy table when the shim policy
// file is present and active on this host. When present, local factoring for
// inbounds managed by the shim is skipped in tickClient to prevent double factoring.
func activeShimTable(cfg config.Config) *shim.CompiledTable {
	if !cfg.ShimEnabled {
		return nil
	}
	path := cfg.ShimPolicyPath
	if path == "" {
		path = config.DefaultShimPolicyPath
	}
	snap, err := shim.NewPolicyStore(path).Load()
	if err != nil || snap.Generation == 0 {
		return nil
	}
	return shim.Compile(snap)
}

// shimOwnsLocalHost reports whether the active shim already factors every
// active (>1x) local inbound for this client (meaning tick.go must not apply
// extra bytes locally, only advance local baselines).
func shimOwnsLocalHost(table *shim.CompiledTable, localTags map[int64]string, localInbounds []int64, targets []store.ActiveRuleClient, email string) bool {
	if table == nil || len(localInbounds) == 0 {
		return false
	}
	for _, ibID := range localInbounds {
		tag, ok := localTags[ibID]
		if !ok {
			continue
		}
		eff := table.Resolve(tag, email)
		if eff.FactorPPM > engine.FactorScale {
			return true
		}
	}
	return false
}
