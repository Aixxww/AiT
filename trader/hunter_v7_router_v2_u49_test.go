package trader

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

func u49Ctx(setup string) *kernel.Context {
	return &kernel.Context{CandidateCoins: []kernel.CandidateCoin{{Symbol: "IGNUSDT", Direction: "LONG", V7SignalID: "ign-1",
		V7SetupType: setup, V7ExecutionTier: "REVIEWABLE", V7ConditionalEntry: true, V7TriggerPrice: 100}}}
}

// U49: under router v2 enforce, conditional registrations are
// capped by the class window (IMPULSE 75m / TRIGGER 30m) instead
// of the 120m config default; shadow leaves the window alone.
func TestU49ConditionalClassWindows(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		setup string
		mode  string
		want  time.Duration
	}{
		{"leader_momentum_long", "enforce", 75 * time.Minute},
		{"trend_breakout_long", "enforce", 30 * time.Minute},
		{"leader_momentum_long", "shadow", 120 * time.Minute},
		{"panic_reversal_long", "enforce", 120 * time.Minute},
	} {
		at, _, _ := condTrader(true)
		at.config.StrategyConfig.RiskControl.RouterV2Mode = tc.mode
		if err := at.registerHunterV7ConditionalEntry(u49Ctx(tc.setup), condDecision(), "long", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("%s/%s register: %v", tc.setup, tc.mode, err)
		}
		p := at.conditional.pending[pendingEntryKey("IGNUSDT", "long")]
		if p == nil {
			t.Fatalf("%s/%s: pending missing", tc.setup, tc.mode)
		}
		if got := p.ExpiresAt.Sub(p.CreatedAt); got != tc.want {
			t.Fatalf("%s/%s window = %v, want %v", tc.setup, tc.mode, got, tc.want)
		}
	}
}

// U49: a TRIGGER-class confirmation older than 90s cancels under
// enforce instead of firing a stale market entry; a fresh one
// fires (inside the +0.25R cap).
func TestU49TriggerMarketWindow(t *testing.T) {
	mkPending := func(at *AutoTrader) (*hunterV7PendingEntry, string) {
		p := &hunterV7PendingEntry{
			Decision:     *condDecision(),
			Candidate:    kernel.CandidateCoin{Symbol: "IGNUSDT", Direction: "LONG", V7SetupType: "trend_breakout_long"},
			Side:         "long",
			Trigger:      100,
			Invalidation: 99,
		}
		key := pendingEntryKey("IGNUSDT", "long")
		if at.conditional.pending == nil {
			at.conditional.pending = map[string]*hunterV7PendingEntry{}
		}
		at.conditional.pending[key] = p
		return p, key
	}
	bar := &datafetch.Kline{Close: 100.1}
	now := time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC)

	// Stale: confirmation closed 120s ago -> cancelled, no fire.
	at, _, _ := condTrader(true)
	at.config.StrategyConfig.RiskControl.RouterV2Mode = "enforce"
	p, key := mkPending(at)
	var fire []hunterV7PendingEntry
	closeMs := now.Add(-120 * time.Second).UnixMilli()
	if !at.resolveHunterV7ConfirmFire(p, key, "5m", bar, closeMs, now.UnixMilli(), &fire) {
		t.Fatalf("stale trigger fire must be resolved (cancelled)")
	}
	if len(fire) != 0 || len(at.conditional.pending) != 0 {
		t.Fatalf("stale trigger: fire=%d pending=%d, want 0/0", len(fire), len(at.conditional.pending))
	}

	// Fresh: closed 30s ago -> fires.
	at2, _, _ := condTrader(true)
	at2.config.StrategyConfig.RiskControl.RouterV2Mode = "enforce"
	p2, key2 := mkPending(at2)
	fire = nil
	closeMs = now.Add(-30 * time.Second).UnixMilli()
	if !at2.resolveHunterV7ConfirmFire(p2, key2, "5m", bar, closeMs, now.UnixMilli(), &fire) {
		t.Fatalf("fresh trigger fire must resolve")
	}
	if len(fire) != 1 {
		t.Fatalf("fresh trigger: fire=%d, want 1", len(fire))
	}

	// Shadow: the stale window does not apply.
	at3, _, _ := condTrader(true)
	at3.config.StrategyConfig.RiskControl.RouterV2Mode = "shadow"
	p3, key3 := mkPending(at3)
	fire = nil
	closeMs = now.Add(-120 * time.Second).UnixMilli()
	at3.resolveHunterV7ConfirmFire(p3, key3, "5m", bar, closeMs, now.UnixMilli(), &fire)
	if len(fire) != 1 {
		t.Fatalf("shadow stale trigger: fire=%d, want 1 (legacy behavior)", len(fire))
	}
}
