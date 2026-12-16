package store

import "errors"

const (
	StateActive   = "active"
	StatePaused   = "paused"
	StateDisabled = "disabled"
	StateMerged   = "merged"
	StateOrphaned = "orphaned"

	EventRuleEnabled     = "rule_enabled"
	EventRuleDisabled    = "rule_disabled"
	EventRulePaused      = "rule_paused"
	EventRuleResumed     = "rule_resumed"
	EventRuleMerged      = "rule_consolidated"
	EventRuleReconcile   = "rule_reconciled"
	EventClientAdopted   = "client_adopted_into_scope"
	EventClientRelinked  = "client_relinked"
	EventRuleSkip        = "rule_skipped_not_compatible"
	EventTrafficApply    = "traffic_applied"
	EventClientReset     = "client_rebaseline"
	EventClientMissing   = "client_missing"
	EventClientPruned    = "client_tracking_pruned"
	EventScopeEnroll     = "scope_auto_enroll"
	EventScopeSkip       = "scope_auto_enroll_skipped"
	EventCleanup         = "cleanup"
	EventExcludeEnable   = "exclude_enabled"
	EventExcludeDisable  = "exclude_disabled"
	EventOverrideEnable  = "override_enabled"
	EventOverrideUpdate  = "override_updated"
	EventOverrideDisable = "override_disabled"
)

// Mirrors 3x-ui's TrafficMax cap so SQLite up + down never overflows int64 to REAL.
const TrafficMax = int64(9_000_000_000_000_000_000)

var (
	ErrNotFound         = errors.New("not found")
	ErrAmbiguous        = errors.New("ambiguous match")
	ErrConflict         = errors.New("conflict")
	ErrSchema           = errors.New("schema validation failed")
	ErrRace             = errors.New("compare-and-swap update failed")
	ErrLocked           = errors.New("row is locked by another writer")
	ErrPanelMaintenance = errors.New("panel database maintenance is in progress")
)

type ClientTraffic struct {
	ID        int64
	InboundID int64
	Enable    int64
	Email     string
	Up        int64
	Down      int64
	Total     int64
}

type ClientInboundRef struct {
	InboundID int64
	NodeID    *int64
}

type NodeClientTraffic struct {
	NodeID int64
	Up     int64
	Down   int64
}

type RuleClientNode struct {
	RuleID    int64
	TrafficID int64
	NodeID    int64
	LastUp    int64
	LastDown  int64
	RemUp     int64
	RemDown   int64
	UpdatedAt int64
}

type Rule struct {
	ID                   int64
	Name                 string
	InboundID            int64
	Email                string
	FactorPPM            int64
	State                string
	CreatedAt            int64
	UpdatedAt            int64
	ActivatedAt          *int64
	PausedAt             *int64
	DisabledAt           *int64
	ClientCount          int64
	EffectiveClientCount int64
	Scope                *Scope
}

func (r Rule) ScopeInboundID() *int64 {
	if r.Scope != nil {
		return r.Scope.InboundID
	}
	if r.InboundID > 0 {
		v := r.InboundID
		return &v
	}
	return nil
}

type Scope struct {
	RuleID                 int64
	InboundID              *int64
	LimitedOnly            bool
	IncludeDisabledClients bool
	Once                   bool
	CreatedAt              int64
	UpdatedAt              int64
	Rule                   Rule
}

type RuleClient struct {
	RuleID    int64
	TrafficID int64
	InboundID int64
	Email     string
	LastUp    int64
	LastDown  int64
	RemUp     int64
	RemDown   int64
	MissingAt *int64
	UpdatedAt int64
}

type ActiveRuleClient struct {
	Rule   Rule
	Client RuleClient
}

type ExcludePolicy struct {
	ID          int64
	TrafficID   int64
	InboundID   int64
	Email       string
	State       string
	Note        string
	CreatedAt   int64
	UpdatedAt   int64
	ActivatedAt *int64
	DisabledAt  *int64
}

type ExcludeCounts struct {
	Active   int
	Inactive int
}

type OverridePolicy struct {
	ID          int64
	TrafficID   int64
	InboundID   int64
	Email       string
	FactorPPM   int64
	State       string
	Note        string
	CreatedAt   int64
	UpdatedAt   int64
	ActivatedAt *int64
	DisabledAt  *int64
}

type OverrideCounts struct {
	Active   int
	Inactive int
}

type Event struct {
	ID        int64
	RuleID    *int64
	PolicyID  *int64
	EventType string
	Message   string
	CreatedAt int64
	Email     string
	InboundID *int64
}

type EventFilter struct {
	Limit     int
	EventType string
	Email     string
	InboundID *int64
	RuleID    *int64
	PolicyID  *int64
	Since     *int64
}

type TrafficImpact struct {
	ExtraBytes    int64
	Applications  int
	LastAppliedAt *int64
}

type ClientFilter struct {
	InboundID              *int64
	LimitedOnly            bool
	IncludeDisabledClients bool
}

type ClientListFilter struct {
	InboundID *int64
	Limit     int
}

type CleanupOptions struct {
	Now                   int64
	MissingClientGrace    int64
	DisabledRuleRetention int64
	AuditRetention        int64
	DryRun                bool
}

type CleanupResult struct {
	MissingClientsMarked    int
	MissingClientsPruned    int
	DisabledRulesPruned     int
	DisabledScopesPruned    int
	InactiveExcludesPruned  int
	InactiveOverridesPruned int
	AuditEventsPruned       int
	VacuumRun               bool
	DryRun                  bool
}
