package shim

import "testing"

func TestCompilerResolvesSameHostMultiInboundWithDifferentFactors(t *testing.T) {
	snap := PolicySnapshot{
		Generation: 1,
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 10, FactorPPM: 2_000_000},
			"inbound-2": {InboundID: 2, Tag: "inbound-2", HasScope: true, RuleID: 11, FactorPPM: 3_000_000},
			"inbound-3": {InboundID: 3, Tag: "inbound-3", HasScope: false},
			"inbound-4": {InboundID: 4, Tag: "inbound-4", HasScope: true, RuleID: 12, FactorPPM: 4_000_000, PendingTag: true},
		},
		Clients: map[string]ClientPolicy{
			"vip@example.com": {
				HasSingleRule: true,
				SingleRuleID:  20,
				SinglePPM:     5_000_000,
			},
			"excluded@example.com": {
				Excluded: true,
			},
			"inb-excluded@example.com": {},
		},
	}
	ib2 := snap.Inbounds["inbound-2"]
	ib2.ClientExclude = map[string]bool{"inb-excluded@example.com": true}
	snap.Inbounds["inbound-2"] = ib2
	ib1 := snap.Inbounds["inbound-1"]
	ib1.ClientOverride = map[string]OverridePolicy{
		"special@example.com": {OverrideID: 30, FactorPPM: 1_500_000},
	}
	snap.Inbounds["inbound-1"] = ib1

	table := Compile(snap)

	// ali is on inbound-1 (2x), inbound-2 (3x), inbound-3 (1x), inbound-4 (4x) on the SAME server:
	// each inbound gets its OWN exact factor with zero conflict!
	aliCases := []struct {
		tag      string
		wantPPM  int64
		wantRule int64
		wantShim bool
	}{
		{"inbound-1", 2_000_000, 10, true},
		{"inbound-2", 3_000_000, 11, true},
		{"inbound-3", FactorScale, 0, false},
		{"inbound-4", 4_000_000, 12, true},
	}
	for _, tc := range aliCases {
		eff := table.Resolve(tc.tag, "ali@example.com")
		if eff.FactorPPM != tc.wantPPM || eff.RuleID != tc.wantRule || eff.UseShimEmail != tc.wantShim {
			t.Fatalf("Resolve(%q, ali) = %+v, want ppm=%d rule=%d shim=%v", tc.tag, eff, tc.wantPPM, tc.wantRule, tc.wantShim)
		}
		if tc.wantShim && eff.ShimEmail == "" {
			t.Fatalf("expected shim email for (%q, ali)", tc.tag)
		}
		if tc.wantShim && table.LookupOriginalEmail(eff.ShimEmail) != "ali@example.com" {
			t.Fatalf("LookupOriginalEmail(%q) = %q, want ali@example.com", eff.ShimEmail, table.LookupOriginalEmail(eff.ShimEmail))
		}
	}

	// Single-user rule (5x) beats inbound scope (2x).
	eff := table.Resolve("inbound-1", "vip@example.com")
	if eff.FactorPPM != 5_000_000 || eff.RuleID != 20 || !eff.UseShimEmail {
		t.Fatalf("vip on inbound-1 = %+v, want 5x rule 20", eff)
	}

	// Client-level exclude beats everything (passthrough 1x).
	eff = table.Resolve("inbound-2", "excluded@example.com")
	if eff.FactorPPM != FactorScale || eff.UseShimEmail {
		t.Fatalf("excluded on inbound-2 = %+v, want passthrough 1x", eff)
	}

	// Inbound-specific exclude beats inbound scope (passthrough 1x).
	eff = table.Resolve("inbound-2", "inb-excluded@example.com")
	if eff.FactorPPM != FactorScale || eff.UseShimEmail {
		t.Fatalf("inb-excluded on inbound-2 = %+v, want passthrough 1x", eff)
	}

	// Inbound-specific override (1.5x) beats inbound scope (2x).
	eff = table.Resolve("inbound-1", "special@example.com")
	if eff.FactorPPM != 1_500_000 || eff.RuleID != 30 || !eff.UseShimEmail {
		t.Fatalf("special on inbound-1 = %+v, want 1.5x override 30", eff)
	}

	// Global scope applies to an inbound without its own scope (inbound-3).
	snap.Global = &GlobalPolicy{HasScope: true, RuleID: 99, FactorPPM: 2_500_000}
	table = Compile(snap)
	eff = table.Resolve("inbound-3", "ali@example.com")
	if eff.FactorPPM != 2_500_000 || eff.RuleID != 99 || !eff.UseShimEmail {
		t.Fatalf("global scope on inbound-3 = %+v, want 2.5x rule 99", eff)
	}

	// Pending inbound tags are tracked so unseen inbounds trigger immediate sync.
	pending := table.PendingTags()
	if len(pending) != 1 || !pending["inbound-4"] {
		t.Fatalf("PendingTags() = %v, want only inbound-4", pending)
	}
}
