package trader

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// U35 C5a/C5b' tests. Fixture: LONG conditional, trigger 100, invalidation 99
// (stop distance 1.0), registered at 10:00:30 via the standard path, then the
// pending entry's confirmation code is set directly (same package).

func bar5m(open time.Time, h, l, c float64) datafetch.Kline {
	return datafetch.Kline{OpenTime: open.UnixMilli(), CloseTime: open.Add(5*time.Minute).UnixMilli() - 1, High: h, Low: l, Close: c}
}

func registerConfirmEntry(t *testing.T, at *AutoTrader, code string, t0 time.Time) *hunterV7PendingEntry {
	t.Helper()
	if err := at.registerHunterV7ConditionalEntry(condCtx(), condDecision(), "long", &store.DecisionAction{}, t0); err != nil {
		t.Fatalf("register: %v", err)
	}
	p := at.conditional.pending[pendingEntryKey("IGNUSDT", "long")]
	if p == nil {
		t.Fatalf("pending entry missing after register")
	}
	p.LLMTriggerCode = code
	return p
}

// A confirm-type entry must NOT fire on a 1m close-through while the 5m
// confirmation bar is still forming, and MUST fire once that 5m bar has
// closed through the trigger (the ICNT defect: 1m firing silently downgraded
// the registered 5m/15m confirmation standard).
func TestU35ConfirmEntryWaitsForClosed5mBar(t *testing.T) {
	at, _, fired := condTrader(true)
	t0 := time.Date(2026, 11, 18, 10, 0, 30, 0, time.UTC)
	m := t0.Truncate(time.Minute) // 10:00
	registerConfirmEntry(t, at, "5m_or_15m_close_above_trigger", t0)

	oneMin := []datafetch.Kline{
		bar(m.Add(time.Minute), 100.3, 99.5, 100.2), // 1m closes through the trigger
		bar(m.Add(2*time.Minute), 100.4, 99.6, 100.3),
		bar(m.Add(3*time.Minute), 100.4, 99.7, 100.2),
		bar(m.Add(4*time.Minute), 100.5, 99.8, 100.4),
	}
	fiveMin := []datafetch.Kline{
		bar5m(m, 100.4, 99.5, 100.3), // closes through the trigger at 10:04:59.999, inside the 0.35 chase collar
	}
	at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
		if tf == "5m" {
			return fiveMin
		}
		return oneMin
	}
	at.conditional.bars = func(string) []datafetch.Kline { return oneMin }

	// Phase A: 10:03 — the 1m bars already crossed, the 5m bar is still forming.
	at.checkHunterV7ConditionalEntries(m.Add(3 * time.Minute))
	if len(*fired) != 0 {
		t.Fatalf("confirm-type entry fired on a 1m cross before the 5m close: fired=%d", len(*fired))
	}
	if len(at.pendingConditionalEntries()) != 1 {
		t.Fatalf("entry must still be pending before the 5m close")
	}

	// Phase B: 10:06 — the 5m bar has closed through the trigger.
	at.checkHunterV7ConditionalEntries(m.Add(6 * time.Minute))
	if len(*fired) != 1 {
		t.Fatalf("confirm-type entry must fire on the closed 5m cross: fired=%d", len(*fired))
	}
	if len(at.pendingConditionalEntries()) != 0 {
		t.Fatalf("entry must leave the pending map after firing")
	}
}

// A closed 5m bar that does NOT cross the trigger leaves the entry pending,
// even when 1m bars crossed repeatedly.
func TestU35ConfirmEntryNoCrossNoFire(t *testing.T) {
	at, _, fired := condTrader(true)
	t0 := time.Date(2026, 11, 18, 10, 0, 30, 0, time.UTC)
	m := t0.Truncate(time.Minute)
	registerConfirmEntry(t, at, "5m_or_15m_close_above_trigger", t0)
	oneMin := []datafetch.Kline{
		bar(m.Add(time.Minute), 100.3, 99.5, 100.2),
		bar(m.Add(2*time.Minute), 100.4, 99.6, 100.3),
		bar(m.Add(3*time.Minute), 100.2, 99.6, 99.9),
		bar(m.Add(4*time.Minute), 100.1, 99.7, 99.8),
	}
	fiveMin := []datafetch.Kline{bar5m(m, 100.4, 99.5, 99.8)} // closes below the trigger
	at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
		if tf == "5m" {
			return fiveMin
		}
		return oneMin
	}
	at.conditional.bars = func(string) []datafetch.Kline { return oneMin }
	at.checkHunterV7ConditionalEntries(m.Add(6 * time.Minute))
	if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 1 {
		t.Fatalf("no-cross 5m close must not fire: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
	}
}

// Stop-first still wins on the finer timeframe: a 1m invalidation touch
// before the confirmation close cancels the entry.
func TestU35ConfirmEntryInvalidationBeforeConfirmCancels(t *testing.T) {
	at, _, fired := condTrader(true)
	t0 := time.Date(2026, 11, 18, 10, 0, 30, 0, time.UTC)
	m := t0.Truncate(time.Minute)
	registerConfirmEntry(t, at, "5m_or_15m_close_above_trigger", t0)
	oneMin := []datafetch.Kline{
		bar(m.Add(time.Minute), 100.1, 99.5, 99.9),
		bar(m.Add(2*time.Minute), 100.0, 98.9, 99.2), // touches invalidation 99
		bar(m.Add(3*time.Minute), 100.3, 99.4, 100.2),
		bar(m.Add(4*time.Minute), 100.5, 99.8, 100.4),
	}
	fiveMin := []datafetch.Kline{bar5m(m, 100.5, 98.9, 100.4)} // would cross — too late
	at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
		if tf == "5m" {
			return fiveMin
		}
		return oneMin
	}
	at.conditional.bars = func(string) []datafetch.Kline { return oneMin }
	at.checkHunterV7ConditionalEntries(m.Add(6 * time.Minute))
	if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 0 {
		t.Fatalf("invalidation before the confirmation close must cancel: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
	}
}

// Chase collar: the confirmation close lands more than 35% of the stop
// distance (1.0) past the trigger (100) — cancel instead of chasing.
func TestU35ConfirmEntryChaseCollarCancels(t *testing.T) {
	at, _, fired := condTrader(true)
	t0 := time.Date(2026, 11, 18, 10, 0, 30, 0, time.UTC)
	m := t0.Truncate(time.Minute)
	registerConfirmEntry(t, at, "5m_or_15m_close_above_trigger", t0)
	oneMin := []datafetch.Kline{
		bar(m.Add(time.Minute), 100.2, 99.5, 100.1),
		bar(m.Add(2*time.Minute), 100.3, 99.6, 100.2),
		bar(m.Add(3*time.Minute), 100.4, 99.7, 100.3),
		bar(m.Add(4*time.Minute), 100.6, 99.8, 100.5),
	}
	fiveMin := []datafetch.Kline{bar5m(m, 100.6, 99.5, 100.5)} // 0.5 past trigger > 0.35 collar
	at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
		if tf == "5m" {
			return fiveMin
		}
		return oneMin
	}
	at.conditional.bars = func(string) []datafetch.Kline { return oneMin }
	at.checkHunterV7ConditionalEntries(m.Add(6 * time.Minute))
	if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 0 {
		t.Fatalf("chase collar must cancel the fire: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
	}
}

// U41 regression: with a 2% stop the legacy chase collar allows a
// close up to 0.70% past the trigger, but the micro-refresh drift cap
// is 0.45% — the AKE (0.497%), H (0.55%) and LIGHT (0.583%) fires all
// passed the collar and then died at the drift gate. The unified
// limit must cancel them at the collar instead, while a close inside
// the cap (0.40%) still fires.
func TestU41ConfirmEntryUnifiedChaseLimit(t *testing.T) {
	cases := []struct {
		name      string
		close     float64
		wantFired bool
	}{
		{"ake_0.497", 100.497, false},
		{"h_0.55", 100.55, false},
		{"light_0.583", 100.583, false},
		{"inside_cap_0.40", 100.40, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at, _, fired := condTrader(true)
			t0 := time.Date(2026, 11, 18, 10, 0, 30, 0, time.UTC)
			m := t0.Truncate(time.Minute)
			p := registerConfirmEntry(t, at, "5m_or_15m_close_above_trigger", t0)
			p.Invalidation = 98 // widen the stop to 2.0: collar alone would allow 0.70%
			p.Decision.HunterV7MaxDriftPct = 0.45
			oneMin := []datafetch.Kline{
				bar(m.Add(time.Minute), 100.2, 99.5, 100.1),
				bar(m.Add(2*time.Minute), 100.3, 99.6, 100.2),
				bar(m.Add(3*time.Minute), 100.4, 99.7, 100.3),
				bar(m.Add(4*time.Minute), 100.6, 99.8, 100.5),
			}
			fiveMin := []datafetch.Kline{bar5m(m, tc.close+0.1, 99.5, tc.close)}
			at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
				if tf == "5m" {
					return fiveMin
				}
				return oneMin
			}
			at.conditional.bars = func(string) []datafetch.Kline { return oneMin }
			at.checkHunterV7ConditionalEntries(m.Add(6 * time.Minute))
			if tc.wantFired {
				if len(*fired) != 1 || len(at.pendingConditionalEntries()) != 0 {
					t.Fatalf("close %.3f inside the unified limit must fire: fired=%d pending=%d", tc.close, len(*fired), len(at.pendingConditionalEntries()))
				}
			} else {
				if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 0 {
					t.Fatalf("close %.3f beyond the unified limit must be collar-cancelled: fired=%d pending=%d", tc.close, len(*fired), len(at.pendingConditionalEntries()))
				}
			}
		})
	}
}

// Entries without a closed-bar confirmation code keep the legacy 1m
// close-through semantics unchanged.
func TestU35PlainEntryStillFiresOn1m(t *testing.T) {
	at, _, fired := condTrader(true)
	t0 := time.Date(2026, 11, 18, 10, 0, 30, 0, time.UTC)
	m := t0.Truncate(time.Minute)
	registerConfirmEntry(t, at, "", t0)
	at.conditional.bars = func(string) []datafetch.Kline {
		return []datafetch.Kline{
			bar(m.Add(time.Minute), 100.2, 99.5, 99.9),
			bar(m.Add(2*time.Minute), 100.6, 99.7, 100.3), // closes through -> fire
		}
	}
	at.checkHunterV7ConditionalEntries(m.Add(3 * time.Minute))
	if len(*fired) != 1 {
		t.Fatalf("plain entry must still fire on a 1m close-through: fired=%d", len(*fired))
	}
}

// C5b': the tag is applied on a volatility-normalized vertical move and the
// sizing policy halves the position; below-threshold and counter-direction
// moves are untouched; the ATR-missing fallback threshold is 10%.
func TestU35VerticalExtensionCap(t *testing.T) {
	at, _, _ := condTrader(true)
	mk := func(side string, pc *local.V7PriceContext) (*hunterV7PendingEntry, *kernel.CandidateCoin) {
		p := &hunterV7PendingEntry{Side: side}
		p.Decision.Symbol = "IGNUSDT"
		return p, &kernel.CandidateCoin{Symbol: "IGNUSDT", V7PriceContext: pc}
	}
	// ICNT-like: +13% in 60m, ATR1h 3% of price -> threshold max(8, 9) = 9 -> capped.
	p, cand := mk("long", &local.V7PriceContext{Last: 100, Change1h: 13, ATR1h: 3})
	at.applyHunterV7VerticalExtensionCap(p, cand)
	if !containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		t.Fatalf("vertical move must be tagged: %v", cand.V7RiskTags)
	}
	d := &kernel.Decision{Symbol: "IGNUSDT", PositionSizeUSD: 100}
	applyHunterV7RiskSizingPolicy(cand, d, false)
	if d.PositionSizeUSD != 50 {
		t.Fatalf("c5b tag must halve the size: got %.2f", d.PositionSizeUSD)
	}
	// Below the 8% floor: no tag.
	p, cand = mk("long", &local.V7PriceContext{Last: 100, Change1h: 7, ATR1h: 1})
	at.applyHunterV7VerticalExtensionCap(p, cand)
	if containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		t.Fatalf("sub-threshold move must not be tagged")
	}
	// Calm ATR raises the bar: +10% with ATR 5% -> threshold 15 -> no tag.
	p, cand = mk("long", &local.V7PriceContext{Last: 100, Change1h: 10, ATR1h: 5})
	at.applyHunterV7VerticalExtensionCap(p, cand)
	if containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		t.Fatalf("move within 3x ATR must not be tagged")
	}
	// Short side: a -13% drop is the vertical move; a +13% rise is not.
	p, cand = mk("short", &local.V7PriceContext{Last: 100, Change1h: -13, ATR1h: 3})
	at.applyHunterV7VerticalExtensionCap(p, cand)
	if !containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		t.Fatalf("short-side vertical drop must be tagged")
	}
	p, cand = mk("short", &local.V7PriceContext{Last: 100, Change1h: 13, ATR1h: 3})
	at.applyHunterV7VerticalExtensionCap(p, cand)
	if containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		t.Fatalf("counter-direction move must not be tagged")
	}
	// ATR missing: fallback threshold 10%.
	p, cand = mk("long", &local.V7PriceContext{Last: 100, Change1h: 9})
	at.applyHunterV7VerticalExtensionCap(p, cand)
	if containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		t.Fatalf("9%% without ATR must stay under the 10%% fallback")
	}
	p, cand = mk("long", &local.V7PriceContext{Last: 100, Change1h: 11})
	at.applyHunterV7VerticalExtensionCap(p, cand)
	if !containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		t.Fatalf("11%% without ATR must exceed the 10%% fallback")
	}
}

// hunterV7ConfirmTF vocabulary coverage.
func TestU35ConfirmTFVocabulary(t *testing.T) {
	for _, code := range []string{
		"5m_or_15m_close_above_trigger", "5m_or_15m_close_below_trigger",
		"5m_or_15m_close_through_breakout_level", "5m_or_15m_close_above_entry_zone",
	} {
		if tf, ok := hunterV7ConfirmTF(code); !ok || tf != "5m" {
			t.Fatalf("code %s must map to 5m confirmation, got %q/%v", code, tf, ok)
		}
	}
	for _, code := range []string{"", "live_price_in_entry_zone", "5m_or_15m_pullback_rejection_confirmed", "taker_flow_not_flipping_against_direction"} {
		if _, ok := hunterV7ConfirmTF(code); ok {
			t.Fatalf("code %q must keep legacy semantics", code)
		}
	}
}
