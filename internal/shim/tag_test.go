package shim

import "testing"

func TestEncodeShimEmailIsInjectiveAndSafe(t *testing.T) {
	cases := []struct {
		tag   string
		email string
	}{
		{"inbound-443", "ali@example.com"},
		{"inbound-8443", "ali@example.com"},
		{"a..b", "c"},
		{"a", "b..c"},
		{"in:1->2#3", "user+tag@sub.example.com"},
		{"نود-۱", "کاربر@example.com"},
	}

	seen := make(map[string]struct{}, len(cases))
	for _, tc := range cases {
		got := EncodeShimEmail(tc.tag, tc.email)
		if !IsShimEmail(got) {
			t.Fatalf("EncodeShimEmail(%q, %q) = %q, want shim prefix", tc.tag, tc.email, got)
		}
		if containsColon(got) {
			t.Fatalf("EncodeShimEmail(%q, %q) = %q must not contain ':' (masque rejects it)", tc.tag, tc.email, got)
		}
		decodedTag, ok := DecodeShimEmailTag(got)
		if !ok || decodedTag != tc.tag {
			t.Fatalf("DecodeShimEmailTag(%q) = (%q, %v), want (%q, true)", got, decodedTag, ok, tc.tag)
		}
		if _, dup := seen[got]; dup {
			t.Fatalf("collision on %q for (%q, %q)", got, tc.tag, tc.email)
		}
		seen[got] = struct{}{}
	}
}

func containsColon(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			return true
		}
	}
	return false
}
