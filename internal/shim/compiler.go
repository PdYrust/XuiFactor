package shim

import (
	"sort"
	"strings"
	"sync"
)

const FactorScale int64 = 1_000_000

type GlobalPolicy struct {
	HasScope       bool                      `json:"has_scope,omitempty"`
	RuleID         int64                     `json:"rule_id,omitempty"`
	FactorPPM      int64                     `json:"factor_ppm,omitempty"`
	ClientExclude  map[string]bool           `json:"client_exclude,omitempty"`
	ClientOverride map[string]OverridePolicy `json:"client_override,omitempty"`
	PendingUsers   []string                  `json:"pending_users,omitempty"`
}

type OverridePolicy struct {
	OverrideID int64 `json:"override_id"`
	FactorPPM  int64 `json:"factor_ppm"`
}

type InboundPolicy struct {
	InboundID      int64                     `json:"inbound_id"`
	Tag            string                    `json:"tag"`
	HasScope       bool                      `json:"has_scope,omitempty"`
	RuleID         int64                     `json:"rule_id,omitempty"`
	FactorPPM      int64                     `json:"factor_ppm,omitempty"`
	PendingTag     bool                      `json:"pending_tag,omitempty"`
	ClientExclude  map[string]bool           `json:"client_exclude,omitempty"`
	ClientOverride map[string]OverridePolicy `json:"client_override,omitempty"`
	PendingUsers   []string                  `json:"pending_users,omitempty"`
}

type ClientPolicy struct {
	Excluded        bool  `json:"excluded,omitempty"`
	HasOverride     bool  `json:"has_override,omitempty"`
	OverrideID      int64 `json:"override_id,omitempty"`
	OverridePPM     int64 `json:"override_ppm,omitempty"`
	HasSingleRule   bool  `json:"has_single_rule,omitempty"`
	SingleRuleID    int64 `json:"single_rule_id,omitempty"`
	SingleInboundID int64 `json:"single_inbound_id,omitempty"`
	SinglePPM       int64 `json:"single_ppm,omitempty"`
	PendingTag      bool  `json:"pending_tag,omitempty"`
}

type PolicySnapshot struct {
	Generation int64                    `json:"generation"`
	PanelRole  string                   `json:"panel_role,omitempty"`
	Global     *GlobalPolicy            `json:"global,omitempty"`
	Inbounds   map[string]InboundPolicy `json:"inbounds,omitempty"`
	Clients    map[string]ClientPolicy  `json:"clients,omitempty"`
}

type EffectiveFactor struct {
	FactorPPM    int64
	RuleID       int64
	UseShimEmail bool
	ShimEmail    string
	PendingTag   bool
}

type CompiledTable struct {
	generation     int64
	global         *GlobalPolicy
	byTag          map[string]InboundPolicy
	byInboundID    map[int64]InboundPolicy
	clients        map[string]ClientPolicy
	pendingTags    map[string]bool
	pendingUsers   map[string]map[string]bool // tag -> set of emails
	mu             sync.RWMutex
	shimToOriginal map[string]string
}

func Compile(snap PolicySnapshot) *CompiledTable {
	t := &CompiledTable{
		generation:     snap.Generation,
		global:         snap.Global,
		byTag:          make(map[string]InboundPolicy, len(snap.Inbounds)),
		byInboundID:    make(map[int64]InboundPolicy, len(snap.Inbounds)),
		clients:        make(map[string]ClientPolicy, len(snap.Clients)),
		pendingTags:    make(map[string]bool),
		pendingUsers:   make(map[string]map[string]bool),
		shimToOriginal: make(map[string]string),
	}
	for tag, ib := range snap.Inbounds {
		if tag == "" {
			continue
		}
		if ib.Tag == "" {
			ib.Tag = tag
		}
		t.byTag[tag] = ib
		if ib.InboundID > 0 {
			t.byInboundID[ib.InboundID] = ib
		}
		if ib.PendingTag {
			t.pendingTags[tag] = true
		}
		if len(ib.PendingUsers) > 0 {
			set := make(map[string]bool, len(ib.PendingUsers))
			for _, email := range ib.PendingUsers {
				set[email] = true
			}
			t.pendingUsers[tag] = set
		}
	}
	for email, cl := range snap.Clients {
		if email == "" {
			continue
		}
		t.clients[email] = cl
		if cl.PendingTag {
			t.pendingTags["*"] = true
		}
	}
	return t
}

func (t *CompiledTable) Generation() int64 {
	if t == nil {
		return 0
	}
	return t.generation
}

func (t *CompiledTable) PendingTags() map[string]bool {
	if t == nil || len(t.pendingTags) == 0 {
		return nil
	}
	out := make(map[string]bool, len(t.pendingTags))
	for k, v := range t.pendingTags {
		if v {
			out[k] = true
		}
	}
	return out
}

func (t *CompiledTable) Resolve(inboundTag, email string) EffectiveFactor {
	if t == nil || email == "" {
		return EffectiveFactor{FactorPPM: FactorScale}
	}

	t.mu.RLock()
	if inboundTag != "" {
		if orig, ok := t.shimToOriginal[EncodeShimEmail(inboundTag, email)]; ok {
			email = orig
		}
	}
	t.mu.RUnlock()

	cl, hasClient := t.clients[email]
	if hasClient && cl.Excluded {
		return EffectiveFactor{FactorPPM: FactorScale}
	}

	if inboundTag == "" {
		return t.resolveWithoutTag(email, cl, hasClient)
	}

	ib, hasInbound := t.byTag[inboundTag]

	// Precedence mirrors policy/decision.go:
	// exclude > override > single-user rule > inbound scope > global scope.
	if hasInbound && ib.ClientExclude[email] {
		return EffectiveFactor{FactorPPM: FactorScale}
	}
	if hasInbound {
		if ov, ok := ib.ClientOverride[email]; ok && ov.FactorPPM > FactorScale {
			return t.makeEffective(inboundTag, email, ov.FactorPPM, ov.OverrideID, false)
		}
	}
	if hasClient && cl.HasOverride && cl.OverridePPM > FactorScale {
		return t.makeEffective(inboundTag, email, cl.OverridePPM, cl.OverrideID, false)
	}

	// Single-user rule (scoped to this inbound or unscoped) beats inbound and global scopes.
	if hasClient && cl.HasSingleRule && (!hasInbound || cl.SingleInboundID == 0 || cl.SingleInboundID == ib.InboundID) {
		if cl.SinglePPM > FactorScale {
			return t.makeEffective(inboundTag, email, cl.SinglePPM, cl.SingleRuleID, cl.PendingTag)
		}
		return EffectiveFactor{FactorPPM: FactorScale}
	}

	if hasInbound && ib.HasScope && ib.FactorPPM > FactorScale {
		return t.makeEffective(inboundTag, email, ib.FactorPPM, ib.RuleID, ib.PendingTag || t.hasPendingUser(inboundTag, email))
	}

	if t.global != nil {
		if t.global.ClientExclude[email] {
			return EffectiveFactor{FactorPPM: FactorScale}
		}
		if ov, ok := t.global.ClientOverride[email]; ok && ov.FactorPPM > FactorScale {
			return t.makeEffective(inboundTag, email, ov.FactorPPM, ov.OverrideID, false)
		}
		if t.global.HasScope && t.global.FactorPPM > FactorScale {
			return t.makeEffective(inboundTag, email, t.global.FactorPPM, t.global.RuleID, t.hasPendingUser("*", email))
		}
	}

	return EffectiveFactor{FactorPPM: FactorScale}
}

func (t *CompiledTable) resolveWithoutTag(email string, cl ClientPolicy, hasClient bool) EffectiveFactor {
	if !hasClient {
		return EffectiveFactor{FactorPPM: FactorScale}
	}
	if cl.HasSingleRule && cl.SinglePPM > FactorScale {
		return t.makeEffective("", email, cl.SinglePPM, cl.SingleRuleID, cl.PendingTag)
	}
	if cl.HasOverride && cl.OverridePPM > FactorScale {
		return t.makeEffective("", email, cl.OverridePPM, cl.OverrideID, false)
	}
	if t.global != nil && t.global.HasScope && t.global.FactorPPM > FactorScale && !t.global.ClientExclude[email] {
		if ov, ok := t.global.ClientOverride[email]; ok {
			if ov.FactorPPM > FactorScale {
				return t.makeEffective("", email, ov.FactorPPM, ov.OverrideID, false)
			}
			return EffectiveFactor{FactorPPM: FactorScale}
		}
		return t.makeEffective("", email, t.global.FactorPPM, t.global.RuleID, false)
	}
	return EffectiveFactor{FactorPPM: FactorScale}
}

func (t *CompiledTable) hasPendingUser(tag, email string) bool {
	if set, ok := t.pendingUsers[tag]; ok && set[email] {
		return true
	}
	if set, ok := t.pendingUsers["*"]; ok && set[email] {
		return true
	}
	return false
}

func (t *CompiledTable) makeEffective(inboundTag, email string, factorPPM, ruleID int64, pending bool) EffectiveFactor {
	if inboundTag == "" {
		return EffectiveFactor{
			FactorPPM:  factorPPM,
			RuleID:     ruleID,
			PendingTag: pending,
		}
	}
	shimEmail := EncodeShimEmail(inboundTag, email)
	t.mu.Lock()
	t.shimToOriginal[shimEmail] = email
	t.mu.Unlock()
	return EffectiveFactor{
		FactorPPM:    factorPPM,
		RuleID:       ruleID,
		UseShimEmail: true,
		ShimEmail:    shimEmail,
		PendingTag:   pending,
	}
}

// RewriteEmailForInbound returns the internal Xray email to pass to Xray for
// (inboundTag, email), or email unchanged if this pair is not factored (> 1x).
func (t *CompiledTable) RewriteEmailForInbound(inboundTag, email string) string {
	if inboundTag == "" || email == "" {
		return email
	}
	// Avoid double-prefixing if an already-encoded email is passed.
	if IsShimEmail(email) {
		if tag, ok := DecodeShimEmailTag(email); ok && tag == inboundTag {
			return email
		}
	}
	eff := t.Resolve(inboundTag, email)
	if eff.UseShimEmail && eff.ShimEmail != "" {
		return eff.ShimEmail
	}
	return email
}

// OriginalEmailForInbound recovers the real email from a shim email seen on inboundTag.
func (t *CompiledTable) OriginalEmailForInbound(inboundTag, email string) string {
	if !IsShimEmail(email) {
		return email
	}
	t.mu.RLock()
	if orig, ok := t.shimToOriginal[email]; ok {
		t.mu.RUnlock()
		return orig
	}
	t.mu.RUnlock()
	if tag, ok := DecodeShimEmailTag(email); ok && (inboundTag == "" || tag == inboundTag) {
		prefix := shimEmailPrefix + rawStdEncoding.EncodeToString([]byte(tag)) + "."
		return strings.TrimPrefix(email, prefix)
	}
	return email
}

func (t *CompiledTable) LookupOriginalEmail(shimEmail string) string {
	return t.OriginalEmailForInbound("", shimEmail)
}

// KnownTags returns the sorted list of inbound tags in the snapshot.
func (t *CompiledTable) KnownTags() []string {
	if t == nil {
		return nil
	}
	tags := make([]string, 0, len(t.byTag))
	for tag := range t.byTag {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	return tags
}
