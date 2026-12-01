package kernel

import "testing"

// U30: V7 record cycle stamps must come from the trader-owned,
// DB-seeded decision-cycle provider when one is installed; the
// engine-local per-process counter (which resets on restart) is only
// a fallback.

func TestU30RecordCycleProviderWins(t *testing.T) {
	e := &StrategyEngine{}
	e.SetV7CycleNumberProvider(func() int { return 128 })
	if got := e.v7RecordCycle(41); got != 128 {
		t.Fatalf("provider must win over fallback: got %d, want 128", got)
	}
}

func TestU30RecordCycleProviderZeroFallsBack(t *testing.T) {
	e := &StrategyEngine{}
	e.SetV7CycleNumberProvider(func() int { return 0 })
	if got := e.v7RecordCycle(41); got != 41 {
		t.Fatalf("non-positive provider value must fall back: got %d, want 41", got)
	}
}

func TestU30RecordCycleNoProviderFallsBack(t *testing.T) {
	e := &StrategyEngine{}
	if got := e.v7RecordCycle(7); got != 7 {
		t.Fatalf("no provider must fall back: got %d, want 7", got)
	}
}

func TestU30RecordCycleNilEngineFallsBack(t *testing.T) {
	var e *StrategyEngine
	if got := e.v7RecordCycle(3); got != 3 {
		t.Fatalf("nil engine must fall back: got %d, want 3", got)
	}
}
