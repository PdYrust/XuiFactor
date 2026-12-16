package shim

import "testing"

func TestFactorerExactFractionalRemainderAcrossSmallPolls(t *testing.T) {
	f := NewFactorer()
	key := FactorKey{Email: "ali@example.com", InboundTag: "inbound-1", RuleID: 1, FactorPPM: 1_250_000} // 1.25x

	// 1000 polls of 1 byte each at 1.25x => exact total 1250 (1000 raw + 250 extra), zero drift.
	var totalUp, totalDown int64
	for i := 0; i < 1000; i++ {
		exUp, exDown := f.Apply(key, 1, 1, false)
		totalUp += 1 + exUp
		totalDown += 1 + exDown
	}
	if totalUp != 1250 || totalDown != 1250 {
		t.Fatalf("1000 x 1B @ 1.25x = (%d, %d), want (1250, 1250)", totalUp, totalDown)
	}

	// Resetting remainder starts clean.
	f.ResetEmail("ali@example.com")
	exUp, exDown := f.Apply(key, 1, 1, false)
	if exUp != 0 || exDown != 0 {
		t.Fatalf("after reset, 1B @ 1.25x extra = (%d, %d), want (0, 0)", exUp, exDown)
	}
}

func TestFactorerNonResetMonotonicAndRestartDetection(t *testing.T) {
	f := NewFactorer()
	key := FactorKey{Email: "ali@example.com", InboundTag: "inbound-1", RuleID: 1, FactorPPM: 2_000_000} // 2.0x

	// Non-reset GetStats: counter grows 0 -> 100 -> 150.
	if up, dn := f.ApplyMonotonic(key, 100, 200); up != 100 || dn != 200 {
		t.Fatalf("first monotonic 100/200 @ 2x extra = (%d, %d), want (100, 200)", up, dn)
	}
	if up, dn := f.ApplyMonotonic(key, 150, 250); up != 50 || dn != 50 {
		t.Fatalf("second monotonic +50/+50 @ 2x extra = (%d, %d), want (50, 50)", up, dn)
	}
	// Counter decreased (Xray restarted): 150 -> 40 => treat 40 as fresh delta.
	if up, dn := f.ApplyMonotonic(key, 40, 10); up != 40 || dn != 10 {
		t.Fatalf("post-restart 40/10 @ 2x extra = (%d, %d), want (40, 10)", up, dn)
	}
}

func TestFactorerCapsNearMaxInt64WithoutOverflow(t *testing.T) {
	f := NewFactorer()
	key := FactorKey{Email: "ali@example.com", InboundTag: "inbound-1", RuleID: 1, FactorPPM: 3_000_000}

	const huge int64 = 9_000_000_000_000_000_000
	exUp, exDown := f.Apply(key, 1000, 1000, false)
	newUp := CapAdd(huge, exUp)
	newDown := CapAdd(huge, exDown)
	if newUp < huge || newDown < huge {
		t.Fatalf("CapAdd overflowed: (%d, %d)", newUp, newDown)
	}
	// Raw near MaxInt64 must not wrap negative.
	const nearMax int64 = 9_200_000_000_000_000_000
	exUp, _ = f.Apply(key, 100_000_000_000_000_000, 0, false)
	if got := CapAdd(nearMax, exUp); got < nearMax {
		t.Fatalf("CapAdd near MaxInt64 wrapped: %d", got)
	}
}
