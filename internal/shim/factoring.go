package shim

import (
	"math"
	"math/big"
	"sync"
)

type FactorKey struct {
	Email      string
	InboundTag string
	RuleID     int64
	FactorPPM  int64
}

type remState struct {
	ruleID    int64
	factorPPM int64
	remUp     int64
	remDown   int64
}

type pairKey struct {
	email      string
	inboundTag string
}

type monotonicState struct {
	last int64
}

// Factorer applies exact PPM-scaled fractional remainders per (email, inboundTag)
// and guards additions against int64 overflow.
type Factorer struct {
	mu            sync.Mutex
	rems          map[pairKey]remState
	monotonicUp   map[pairKey]monotonicState
	monotonicDown map[pairKey]monotonicState
}

func NewFactorer() *Factorer {
	return &Factorer{
		rems:          make(map[pairKey]remState),
		monotonicUp:   make(map[pairKey]monotonicState),
		monotonicDown: make(map[pairKey]monotonicState),
	}
}

func (f *Factorer) Apply(key FactorKey, rawUp, rawDown int64, _ bool) (extraUp, extraDown int64) {
	f.mu.Lock()
	defer f.mu.Unlock()

	pk := pairKey{email: key.Email, inboundTag: key.InboundTag}
	st, ok := f.rems[pk]
	if !ok || st.ruleID != key.RuleID || st.factorPPM != key.FactorPPM {
		st = remState{ruleID: key.RuleID, factorPPM: key.FactorPPM}
	}
	var exUp, exDn int64
	exUp, st.remUp = calcExtra(rawUp, key.FactorPPM-FactorScale, st.remUp)
	exDn, st.remDown = calcExtra(rawDown, key.FactorPPM-FactorScale, st.remDown)
	f.rems[pk] = st
	return exUp, exDn
}

// ApplyMonotonicDirection advances the monotonic raw cursor for one direction
// (uplink or downlink) and returns incremental extra bytes at key.FactorPPM.
func (f *Factorer) ApplyMonotonicDirection(key FactorKey, cur int64, isUp bool) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()

	pk := pairKey{email: key.Email, inboundTag: key.InboundTag}
	cursors := f.monotonicDown
	if isUp {
		cursors = f.monotonicUp
	}
	st, ok := cursors[pk]
	if !ok || cur < st.last {
		st = monotonicState{}
	}
	delta := cur - st.last
	st.last = cur
	cursors[pk] = st
	if key.FactorPPM <= FactorScale || delta <= 0 {
		return 0
	}
	rst := f.rems[pk]
	if rst.ruleID != key.RuleID || rst.factorPPM != key.FactorPPM {
		rst = remState{ruleID: key.RuleID, factorPPM: key.FactorPPM}
	}
	var ex int64
	if isUp {
		ex, rst.remUp = calcExtra(delta, key.FactorPPM-FactorScale, rst.remUp)
	} else {
		ex, rst.remDown = calcExtra(delta, key.FactorPPM-FactorScale, rst.remDown)
	}
	f.rems[pk] = rst
	return ex
}

// ApplyMonotonicDelta advances independent uplink and downlink monotonic cursors.
func (f *Factorer) ApplyMonotonicDelta(key FactorKey, curUp, curDown int64) (extraUp, extraDown int64) {
	return f.ApplyMonotonicDirection(key, curUp, true), f.ApplyMonotonicDirection(key, curDown, false)
}

// ApplyMonotonic is a convenience wrapper over ApplyMonotonicDelta for unit tests.
func (f *Factorer) ApplyMonotonic(key FactorKey, curUp, curDown int64) (extraUp, extraDown int64) {
	return f.ApplyMonotonicDelta(key, curUp, curDown)
}

// ResetEmail clears stored remainders for an email across all inbounds.
func (f *Factorer) ResetEmail(email string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.rems {
		if k.email == email {
			delete(f.rems, k)
		}
	}
	for k := range f.monotonicUp {
		if k.email == email {
			delete(f.monotonicUp, k)
		}
	}
	for k := range f.monotonicDown {
		if k.email == email {
			delete(f.monotonicDown, k)
		}
	}
}

// SnapshotRemainders exports non-zero remainders for persistence across restarts.
func (f *Factorer) SnapshotRemainders() map[FactorKey][2]int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[FactorKey][2]int64, len(f.rems))
	for k, st := range f.rems {
		if st.remUp != 0 || st.remDown != 0 {
			out[FactorKey{Email: k.email, InboundTag: k.inboundTag, RuleID: st.ruleID, FactorPPM: st.factorPPM}] = [2]int64{st.remUp, st.remDown}
		}
	}
	return out
}

// RestoreRemainders loads previously saved remainders.
func (f *Factorer) RestoreRemainders(saved map[FactorKey][2]int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, r := range saved {
		f.rems[pairKey{email: k.Email, inboundTag: k.InboundTag}] = remState{
			ruleID:    k.RuleID,
			factorPPM: k.FactorPPM,
			remUp:     r[0],
			remDown:   r[1],
		}
	}
}

func calcExtra(rawDelta, factorExtra, rem int64) (extra, newRem int64) {
	if rawDelta <= 0 || factorExtra <= 0 {
		return 0, rem
	}
	num := new(big.Int).Mul(big.NewInt(rawDelta), big.NewInt(factorExtra))
	num.Add(num, big.NewInt(rem))
	den := big.NewInt(FactorScale)
	quo, mod := new(big.Int).QuoRem(num, den, new(big.Int))
	if quo.IsInt64() {
		extra = quo.Int64()
	} else {
		extra = math.MaxInt64
	}
	if mod.IsInt64() {
		newRem = mod.Int64()
	}
	if extra < 0 {
		extra = 0
	}
	return extra, newRem
}

// CapAdd adds delta to base without signed int64 overflow, saturating below MaxInt64.
func CapAdd(base, delta int64) int64 {
	if delta <= 0 {
		return base
	}
	// Stay strictly below MaxInt64 (SQLite INTEGER max is 9223372036854775807).
	const maxSafe = math.MaxInt64 - 1
	if base >= maxSafe {
		return maxSafe
	}
	if base > maxSafe-delta {
		return maxSafe
	}
	return base + delta
}
