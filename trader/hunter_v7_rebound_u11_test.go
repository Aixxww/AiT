package trader

import (
	"bytes"
	"encoding/base64"
	"encoding/gob"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U11 (P1-1) — Ladder rebound_pending pullback conditional entry tests
// ============================================================================

func u11Bar(open time.Time, tf time.Duration, o, h, l, c float64) datafetch.Kline {
	return datafetch.Kline{
		OpenTime:  open.UnixMilli(),
		CloseTime: open.Add(tf).UnixMilli() - 1,
		Open:      o,
		High:      h,
		Low:       l,
		Close:     c,
		Volume:    1000,
	}
}

// u11PullbackCase builds a realistic native alt_ladder_breakdown_short
// rebound_conditional candidate + decision (zone [100.0, 102.0], derived
// trigger = 100.0, ATR15m = 2.0 -> breakout band [99.30, 100.0],
// geometry invalidation = 103.5, LLM stop = 103.0 [tighter -> U9b rule!]).
func u11PullbackCase(lastPrice, llmSL, llmTP float64) (*kernel.Context, *kernel.Decision) {
	zone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", HasATR: true, ATRPct: 2.0, LastClose: 100.8, LastCloseTimeUnix: 1764289200,
	}
	tf5 := local.V7ExecutionTimeframeSummary{
		Timeframe: "5m", LastClose: 100.8, LastCloseTimeUnix: 1764289200,
	}
	missing := []local.V7ConfirmationCheck{
		{
			Code:      "5m_or_15m_close_below_trigger",
			Passed:    false,
			Actual:    100.8,
			Threshold: 100.0,
			Severity:  local.V7ConfirmReviewWait,
			Reason:    "short trigger has not cleared entry-zone lower bound on closed 5m/15m bar",
		},
	}
	if lastPrice < 99.30 {
		missing = append(missing, local.V7ConfirmationCheck{
			Code: "live_price_in_entry_zone", Passed: false, Actual: lastPrice, Threshold: 100.0, Severity: local.V7ConfirmReviewWait,
		})
	}
	cand := kernel.CandidateCoin{
		Symbol:              "ICNTUSDT",
		Direction:           "SHORT",
		V7SignalID:          "sig-u11-icnt",
		V7SetupType:         string(local.V7SetupAltLadderShort),
		V7SignalClass:       store.V7ClassImpulse,
		V7ExecutionTier:     "REVIEWABLE",
		V7TierReason:        kernel.HunterV7AltLadderShortReboundConditionalReason,
		V7ConditionalEntry:  true,
		V7ConditionalSource: store.LifecycleEntrySourceLadderReboundPullback,
		V7TriggerPrice:      100.0,
		V7RRReferencePrice:  100.0,
		V7Confidence:        "B",
		V7LiquidityScore:    90,
		V7EntryZone:         zone,
		V7Invalidation:      local.V7InvalidationRule{Price: 103.5, Reason: "alt_ladder_short_reclaim_stop"},
		V7Targets:           []local.V7Target{{Price: 94.0}, {Price: 90.0}},
		V7TP0Price:          99.4,
		V7TP1Price:          94.0,
		V7TP2Price:          90.0,
		V7RequiredConfirms:  []string{"live_price_in_entry_zone", "taker_buy_15m_lt_0_48", "5m_or_15m_close_below_trigger", "taker_flow_not_flipping_against_direction"},
		V7ReasonCodes:       []string{"alt_ladder_breakdown_short", "alt_ladder_downshift_mid", "alt_ladder_taker_sell", "alt_ladder_long_flush"},
		V7PriceContext:      &local.V7PriceContext{Last: lastPrice, Change1h: -3.2, Change4h: -9.0},
		V7DerivativesCtx:    &local.V7DerivativesContext{TakerBuy15m: 0.40, OIChange1h: -2.0, OIChange4h: -4.0},
		V7ExecutionContext:  &local.V7ExecutionContext{DataQuality: "complete_for_execution", Timeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15}},
		V7ConfirmTimeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		V7ConfirmSummary: &local.V7ConfirmationSummary{
			PassedHard:    true,
			PassedReview:  false,
			MissingReview: missing,
		},
	}
	dec := &kernel.Decision{
		Symbol:                    "ICNTUSDT",
		Action:                    "open_short",
		Leverage:                  10,
		PositionSizeUSD:           50,
		Price:                     100.0, // anchored at derived signal.trigger_price
		StopLoss:                  llmSL,
		TakeProfit:                llmTP,
		Confidence:                80,
		SelectedHunterV7SignalID:  cand.V7SignalID,
		SelectedHunterV7Setup:     cand.V7SetupType,
		SelectedHunterV7Tier:      "REVIEWABLE",
		HunterV7ConditionalEntry:  true,
		HunterV7ConditionalSource: store.LifecycleEntrySourceLadderReboundPullback,
		HunterV7TriggerPrice:      100.0,
		HunterV7InvalidationPrice: 103.5,
		HunterV7TP0Price:          99.4,
		HunterV7TP1Price:          94.0,
	}
	return &kernel.Context{CandidateCoins: []kernel.CandidateCoin{cand}}, dec
}

func TestU11_RegistrationGatingTighterInvalidationAndShadowMarkers(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("enabled_registers_pullback_pending_with_tighter_stop_and_markers", func(t *testing.T) {
		at, ft := p02Trader(t, "u11-reg-en", true, st, 100.2)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u11PullbackCase(99.10, 103.0, 95.0) // overshot below band, LLM stop 103.0 tighter than geom 103.5

		rec := &store.DecisionRecord{}
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		ok := at.runGuardedDecision(ctx, d, &act, rec, t0)
		if !ok {
			t.Fatalf("expected registration success, got act=%+v log=%v", act, rec.ExecutionLog)
		}
		if ft.opens != 0 {
			t.Fatalf("must NOT place market order at registration: opens=%d", ft.opens)
		}
		pending := at.pendingConditionalEntries()
		if len(pending) != 1 {
			t.Fatalf("expected 1 pending entry, got %d", len(pending))
		}
		p := pending[0]
		if p.TriggerMode != store.V7ConditionalModePullbackRejection ||
			p.ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback ||
			p.Trigger != 100.0 ||
			p.Invalidation != 103.0 { // tighter of geom 103.5 and LLM SL 103.0 (U9b rule)
			t.Fatalf("unexpected pending entry: %+v", p)
		}
		if !act.Success || !act.ConditionalPending ||
			act.BlockedReasonCode != store.V7BlockedReasonLadderReboundConditional ||
			act.ConditionalRerouteSource != store.LifecycleEntrySourceLadderReboundPullback {
			t.Fatalf("missing shadow accounting markers on DecisionAction: %+v", act)
		}
		rows, err := st.Decision().ListLifecycles("u11-reg-en", store.LifecycleStatusPendingEntry)
		if err != nil || len(rows) != 1 || rows[0].EntrySource != store.LifecycleEntrySourceLadderReboundPullback {
			t.Fatalf("unexpected lifecycle row: rows=%+v err=%v", rows, err)
		}
	})

	t.Run("disabled_fails_closed_never_opens_at_market", func(t *testing.T) {
		at, ft := p02Trader(t, "u11-reg-dis", false, st, 100.2)
		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		rec := &store.DecisionRecord{}
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		ok := at.runGuardedDecision(ctx, d, &act, rec, t0)
		if ok || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 || !strings.Contains(act.Error, "conditional_entry_disabled") {
			t.Fatalf("disabled must fail closed: ok=%v opens=%d pending=%d err=%q", ok, ft.opens, len(at.pendingConditionalEntries()), act.Error)
		}
	})

	t.Run("registration_still_blocks_additional_taker_confirmation_and_armed_breaker", func(t *testing.T) {
		// Additional taker confirmation failing -> blocked at registration.
		at, ft := p02Trader(t, "u11-reg-taker", true, st, 100.2)
		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		ctx.CandidateCoins[0].V7ConfirmSummary.MissingReview = append(ctx.CandidateCoins[0].V7ConfirmSummary.MissingReview, local.V7ConfirmationCheck{
			Code: "taker_buy_15m_lt_0_48", Passed: false, Actual: 0.55, Threshold: 0.48, Severity: local.V7ConfirmReviewWait,
		})
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0) || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("failing taker confirmation must block registration: act=%+v", act)
		}

		// Armed daily-loss breaker -> blocked at registration.
		atBrk, ftBrk := p02Trader(t, "u11-reg-brk", true, st, 100.2)
		atBrk.config.StrategyConfig.RiskControl.DailyLossBreaker = &store.DailyLossBreakerConfig{
			Mode: store.DailyLossBreakerArmed,
		}
		atBrk.dailyLoss.now = func() time.Time { return t0 }
		tripBreaker(t, atBrk)
		ctx2, d2 := u11PullbackCase(99.5, 103.0, 95.0)
		act2 := store.DecisionAction{Action: d2.Action, Symbol: d2.Symbol}
		if atBrk.runGuardedDecision(ctx2, d2, &act2, &store.DecisionRecord{}, t0) || ftBrk.opens != 0 || len(atBrk.pendingConditionalEntries()) != 0 {
			t.Fatalf("armed daily-loss breaker must block registration: act=%+v", act2)
		}
	})
}

func TestU11_PullbackTriggerSemanticsOnSyntheticClosedBars(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 30, 0, time.UTC)
	base5m := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	st := newLifecycleStore(t)

	setupPending := func(t *testing.T, id string) (*AutoTrader, *[]kernel.Decision, *[]hunterV7PendingEntry) {
		t.Helper()
		at, _ := p02Trader(t, id, true, st, 100.9)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		var firedDecs []kernel.Decision
		var firedMeta []hunterV7PendingEntry
		at.conditional.execute = func(ctx *kernel.Context, d *kernel.Decision, side string, rec *store.DecisionAction) error {
			firedDecs = append(firedDecs, *d)
			firedMeta = append(firedMeta, hunterV7PendingEntry{Candidate: ctx.CandidateCoins[0], Side: side})
			return nil
		}
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "ICNTUSDT", Price: 100.9, Timestamp: time.Now()}
		}
		ctx, d := u11PullbackCase(99.4, 103.0, 95.0)
		if err := at.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("register: %v", err)
		}
		return at, &firedDecs, &firedMeta
	}

	t.Run("reentry_without_rejection_no_fire", func(t *testing.T) {
		at, fired, _ := setupPending(t, "u11-no-rej")
		bars5m := []datafetch.Kline{
			// Bar 1 (10:00-10:05): re-enters [100, 102], bullish close -> no rejection.
			u11Bar(base5m, 5*time.Minute, 99.4, 101.4, 99.3, 101.2),
			// Bar 2 (10:05-10:10): bearish hammer closing in upper half ((101.5-101.1)/1.5 = 0.267 < 0.50) -> no rejection.
			u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 101.4, 101.5, 100.0, 101.1),
			// Bar 3 (10:10-10:15): bearish bar closing above zone upper (102.2 > 102.0) -> no rejection.
			u11Bar(base5m.Add(10*time.Minute), 5*time.Minute, 102.8, 102.9, 102.0, 102.2),
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return bars5m
			}
			return nil
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(15*time.Minute + 5*time.Second))
		if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 1 {
			t.Fatalf("re-entry without rejection must NOT fire: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
		}
		if !at.pendingConditionalEntries()[0].ReentryObserved {
			t.Fatalf("expected ReentryObserved=true after zone re-entry")
		}
	})

	t.Run("rejection_without_reentry_no_fire", func(t *testing.T) {
		at, fired, _ := setupPending(t, "u11-no-reentry")
		bars5m := []datafetch.Kline{
			// Strictly below zone lower (High=99.8 < 100.0): bearish rejection shape, but NO re-entry!
			u11Bar(base5m, 5*time.Minute, 99.6, 99.8, 98.7, 98.8),
			u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 99.4, 99.9, 98.5, 98.6),
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return bars5m
			}
			return nil
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 1 {
			t.Fatalf("rejection without re-entry must NOT fire: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
		}
		if at.pendingConditionalEntries()[0].ReentryObserved {
			t.Fatalf("ReentryObserved must remain false when High < Lower")
		}
	})

	t.Run("forming_bar_never_fires_no_live_price_only_firing", func(t *testing.T) {
		at, fired, _ := setupPending(t, "u11-forming")
		bars5m := []datafetch.Kline{
			// Re-entry + rejection shape, but CloseTime is 10:04:59.999 and check runs at 10:04:30 -> still forming!
			u11Bar(base5m, 5*time.Minute, 100.9, 101.5, 100.1, 100.2),
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return bars5m
			}
			return nil
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(4*time.Minute + 30*time.Second))
		if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 1 {
			t.Fatalf("forming bar must NEVER fire: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
		}
	})

	t.Run("reentry_then_rejection_fires_at_rejection_bar_close", func(t *testing.T) {
		at, fired, meta := setupPending(t, "u11-reentry-then-rej")
		bar1 := u11Bar(base5m, 5*time.Minute, 99.4, 101.4, 99.3, 101.1)                      // 10:00-10:05: re-entry only (bullish, closes inside [100, 102])
		bar2 := u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 101.5, 101.8, 100.7, 100.9) // 10:05-10:10: rejection inside [100, 102] (zone_pos 45%)!
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{bar1, bar2}
			}
			return nil
		}

		// Check 1 (10:05:05): only bar1 closed -> re-entry observed, NO fire.
		at.checkHunterV7ConditionalEntries(base5m.Add(5*time.Minute + 5*time.Second))
		if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 1 || !at.pendingConditionalEntries()[0].ReentryObserved {
			t.Fatalf("after bar1: fired=%d pending=%d reentry=%v", len(*fired), len(at.pendingConditionalEntries()), at.pendingConditionalEntries()[0].ReentryObserved)
		}

		// Check 2 (10:09:30): bar2 still forming -> still NO fire.
		at.checkHunterV7ConditionalEntries(base5m.Add(9*time.Minute + 30*time.Second))
		if len(*fired) != 0 {
			t.Fatalf("bar2 forming at 10:09:30 must not fire")
		}

		// Check 3 (10:10:05): bar2 closed -> FIRES ONCE with closed-bar rejection evidence!
		at.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if len(*fired) != 1 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("expected fire at bar2 close: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
		}
		hasPassedPullbackEvidence := func(c *kernel.CandidateCoin) bool {
			if c == nil || c.V7ConfirmSummary == nil {
				return false
			}
			for _, ev := range c.V7ConfirmSummary.BarEvidence {
				if ev.Code == local.V7ConfirmPullbackRejection && ev.Passed && ev.ClosedOnly {
					return true
				}
			}
			return false
		}
		if len(*meta) != 1 || !hasPassedPullbackEvidence(&(*meta)[0].Candidate) {
			t.Fatalf("fire-time candidate must carry passed pullback rejection BarEvidence: %+v", (*meta)[0].Candidate.V7ConfirmSummary)
		}
	})

	// F2 Attack Point 1 regressions:
	// (a) 1m wick touch at 100.00 (closing 99.82) + 5m breakdown bar strictly outside [100, 102]
	//     must NOT set ReentryObserved and must NOT fire.
	// (b) Even after a genuine close-inside 1m bar sets ReentryObserved=true, a subsequent
	//     5m breakdown bar strictly outside [100, 102] must NOT fire.
	// (c) Far-below 5m bar (AP1 Note 2) must NOT fire and must NOT spuriously cancel the pending entry.
	t.Run("f2_ap1_wick_touch_sticky_flag_and_far_below_bar_never_fire_or_cancel", func(t *testing.T) {
		at, fired, _ := setupPending(t, "u11-f2-ap1")
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			switch tf {
			case "1m":
				return []datafetch.Kline{
					// 10:01-10:02: wick touches 100.00, closes 99.82 (outside zone).
					u11Bar(base5m.Add(time.Minute), time.Minute, 99.85, 100.00, 99.80, 99.82),
				}
			case "5m":
				return []datafetch.Kline{
					// 10:05-10:10: pure breakdown-continuation bar strictly below [100, 102].
					u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 99.80, 99.82, 99.55, 99.60),
					// 10:10-10:15: far-below breakdown bar (AP1 Note 2).
					u11Bar(base5m.Add(10*time.Minute), 5*time.Minute, 96.00, 96.10, 94.00, 94.20),
				}
			}
			return nil
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(15*time.Minute + 5*time.Second))
		p := at.pendingConditionalEntries()
		if len(*fired) != 0 || len(p) != 1 || p[0].ReentryObserved {
			t.Fatalf("AP1 exploit/Note2 must not fire, cancel, or latch ReentryObserved: fired=%d pending=%d reentry=%v",
				len(*fired), len(p), len(p) > 0 && p[0].ReentryObserved)
		}

		// Now feed a genuine close-inside 1m bar followed by another out-of-zone 5m breakdown bar.
		at2, fired2, _ := setupPending(t, "u11-f2-sticky")
		at2.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			switch tf {
			case "1m":
				return []datafetch.Kline{
					u11Bar(base5m.Add(time.Minute), time.Minute, 99.90, 100.60, 99.85, 100.40), // closes inside [100, 102]
				}
			case "5m":
				return []datafetch.Kline{
					u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 99.80, 99.82, 99.55, 99.60), // outside zone
				}
			}
			return nil
		}
		at2.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		p2 := at2.pendingConditionalEntries()
		if len(*fired2) != 0 || len(p2) != 1 || !p2[0].ReentryObserved {
			t.Fatalf("sticky ReentryObserved must NEVER fire an out-of-zone 5m bar: fired=%d pending=%d reentry=%v",
				len(*fired2), len(p2), len(p2) > 0 && p2[0].ReentryObserved)
		}
	})

	t.Run("invalidation_touched_first_cancels", func(t *testing.T) {
		// Same-bar collision with tighter LLM stop (103.0 < geom 103.5): stop wins -> cancel.
		at, fired, _ := setupPending(t, "u11-inval-same")
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{
					u11Bar(base5m, 5*time.Minute, 101.2, 103.0, 100.1, 100.3), // High hits tighter SL 103.0!
				}
			}
			return nil
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(5*time.Minute + 5*time.Second))
		if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("invalidation touch must cancel without firing: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
		}

		// Earlier 1m bar touches invalidation before 5m rejection bar closes -> cancel.
		at2, fired2, _ := setupPending(t, "u11-inval-1m")
		at2.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			switch tf {
			case "1m":
				return []datafetch.Kline{
					u11Bar(base5m.Add(2*time.Minute), time.Minute, 101.5, 103.1, 101.0, 101.2), // 10:02-10:03 hits 103.0
				}
			case "5m":
				return []datafetch.Kline{
					u11Bar(base5m, 5*time.Minute, 101.2, 102.8, 100.1, 100.3),
				}
			}
			return nil
		}
		at2.checkHunterV7ConditionalEntries(base5m.Add(5*time.Minute + 5*time.Second))
		if len(*fired2) != 0 || len(at2.pendingConditionalEntries()) != 0 {
			t.Fatalf("1m invalidation touch before 5m close must cancel: fired=%d pending=%d", len(*fired2), len(at2.pendingConditionalEntries()))
		}
	})

	t.Run("expiry_cancels", func(t *testing.T) {
		at, fired, _ := setupPending(t, "u11-expire")
		at.conditional.barsByTF = func(string, string) []datafetch.Kline { return nil }
		at.checkHunterV7ConditionalEntries(t0.Add(store.DefaultV7ConditionalEntryMaxPendingMinutes * time.Minute))
		if len(*fired) != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("expired entry must be cancelled: fired=%d pending=%d", len(*fired), len(at.pendingConditionalEntries()))
		}
	})

	// F7: Real SQLite persistence -> restorePendingConditionalEntries -> evaluate
	// proves ReentryObserved, bar cursors, and ArmedAt survive restarts (no fake
	// in-memory encodePendingEntry round-trip).
	t.Run("f7_sqlite_persist_restore_and_evaluate_preserves_pullback_state", func(t *testing.T) {
		at1, _, _ := setupPending(t, "u11-restart-real")
		bar1 := u11Bar(base5m, 5*time.Minute, 99.4, 101.4, 99.3, 101.1)                      // 10:00-10:05: close-inside re-entry
		bar2 := u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 101.5, 101.8, 100.7, 100.9) // 10:05-10:10: rejection inside zone
		at1.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{bar1}
			}
			return nil
		}
		// Cycle 1: bar1 closes -> mutates ReentryObserved & Last5mBarClose -> persisted to SQLite in same cycle.
		at1.checkHunterV7ConditionalEntries(base5m.Add(5*time.Minute + 5*time.Second))
		if len(at1.pendingConditionalEntries()) != 1 || !at1.pendingConditionalEntries()[0].ReentryObserved {
			t.Fatalf("expected ReentryObserved=true before restart")
		}

		// Simulate process restart with a brand-new AutoTrader sharing only the SQLite store.
		at2, _ := p02Trader(t, "u11-restart-real", true, st, 100.9)
		at2.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		var firedAfterRestart []kernel.Decision
		at2.conditional.execute = func(_ *kernel.Context, d *kernel.Decision, _ string, _ *store.DecisionAction) error {
			firedAfterRestart = append(firedAfterRestart, *d)
			return nil
		}
		at2.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "ICNTUSDT", Price: 100.9, Timestamp: time.Now()}
		}
		restartAt := base5m.Add(7 * time.Minute)
		at2.restorePendingConditionalEntries(restartAt)

		restored := at2.pendingConditionalEntries()
		if len(restored) != 1 {
			t.Fatalf("expected 1 restored pending entry, got %d", len(restored))
		}
		r := restored[0]
		if r.TriggerMode != store.V7ConditionalModePullbackRejection ||
			r.ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback ||
			!r.ReentryObserved ||
			r.Last5mBarClose != bar1.CloseTime ||
			!r.ArmedAt.Equal(t0) {
			t.Fatalf("SQLite restore lost pullback state or reset ArmedAt: got %+v (want ArmedAt=%v, Last5m=%d)", r, t0, bar1.CloseTime)
		}

		// Cycle 2 after restart: bar2 closes -> evaluates and fires!
		at2.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{bar1, bar2}
			}
			return nil
		}
		at2.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if len(firedAfterRestart) != 1 || len(at2.pendingConditionalEntries()) != 0 {
			t.Fatalf("expected restored entry to fire on bar2: fired=%d pending=%d", len(firedAfterRestart), len(at2.pendingConditionalEntries()))
		}
	})

	// F7: Decode an actual pre-U11 legacy-shaped gob payload (without any U11
	// fields) and verify restore + evaluation preserves close_through semantics.
	t.Run("f7_legacy_pre_u11_gob_payload_keeps_close_through_semantics", func(t *testing.T) {
		type legacyPersistedPendingEntry struct {
			Decision          kernel.Decision
			Candidate         kernel.CandidateCoin
			Side              string
			Trigger           float64
			Invalidation      float64
			CreatedAt         time.Time
			ExpiresAt         time.Time
			ReroutedFromGuard bool
			ReroutedBlockCode string
		}
		legCand := kernel.CandidateCoin{
			Symbol: "IGNUSDT", Direction: "LONG", V7SignalID: "ign-legacy",
			V7SetupType: "ignition_early_long", V7ExecutionTier: "REVIEWABLE",
			V7ConditionalEntry: true, V7TriggerPrice: 100.0,
		}
		legDec := kernel.Decision{
			Symbol: "IGNUSDT", Action: "open_long", Leverage: 5, PositionSizeUSD: 30,
			Price: 100.0, StopLoss: 99.0, TakeProfit: 101.8, Confidence: 80,
			SelectedHunterV7SignalID: "ign-legacy", HunterV7MinRR: 1.2,
			HunterV7MinStopPct: 0.5, HunterV7TriggerPrice: 100.0,
			HunterV7ConditionalEntry: true, HunterV7InvalidationPrice: 99.0,
		}
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(legacyPersistedPendingEntry{
			Decision: legDec, Candidate: legCand, Side: "long",
			Trigger: 100.0, Invalidation: 99.0,
			CreatedAt: t0, ExpiresAt: t0.Add(2 * time.Hour),
		}); err != nil {
			t.Fatalf("encode legacy gob: %v", err)
		}
		legacyB64 := base64.StdEncoding.EncodeToString(buf.Bytes())

		legStore := newLifecycleStore(t)
		if err := legStore.Decision().CreateLifecycle(&store.PositionLifecycle{
			TraderID: "u11-legacy-gob", Symbol: "IGNUSDT", Side: "long",
			Status: store.LifecycleStatusPendingEntry, SignalID: "ign-legacy",
			PlanEntryPrice: 100.0, PlanStopLoss: 99.0, PlanTakeProfit: 101.8,
			PlanSizeUSD: 30, Leverage: 5, PendingPayload: legacyB64,
			ExpiresAt: t0.Add(2 * time.Hour).UnixMilli(), CreatedAt: t0.UnixMilli(),
		}); err != nil {
			t.Fatalf("create legacy lifecycle row: %v", err)
		}

		at, _ := p02Trader(t, "u11-legacy-gob", true, legStore, 100.4)
		var firedLegacy []kernel.Decision
		at.conditional.execute = func(_ *kernel.Context, d *kernel.Decision, _ string, _ *store.DecisionAction) error {
			firedLegacy = append(firedLegacy, *d)
			return nil
		}
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "IGNUSDT", Price: 100.4, Timestamp: time.Now()}
		}
		restartAt := t0.Add(2 * time.Minute)
		at.restorePendingConditionalEntries(restartAt)
		restored := at.pendingConditionalEntries()
		if len(restored) != 1 || restored[0].TriggerMode != "" || restored[0].ConditionalSource != "" || !restored[0].ArmedAt.Equal(restartAt) {
			t.Fatalf("legacy pre-U11 payload must decode with TriggerMode=\"\" and ArmedAt=restartAt: %+v", restored)
		}
		// 1m close-through bar after restartAt fires under legacy close_through mode!
		barAfter := u11Bar(restartAt.Truncate(time.Minute).Add(time.Minute), time.Minute, 99.8, 100.5, 99.7, 100.3)
		at.conditional.bars = func(string) []datafetch.Kline { return []datafetch.Kline{barAfter} }
		at.checkHunterV7ConditionalEntries(restartAt.Truncate(time.Minute).Add(2*time.Minute + 5*time.Second))
		if len(firedLegacy) != 1 {
			t.Fatalf("legacy decoded entry must fire on 1m close-through, fired=%d", len(firedLegacy))
		}
	})
}

func TestU11_FirePathFullGuardAndFirePriceRRFailureBlocksExecution(t *testing.T) {
	// executeDecisionWithRecord registers with time.Now(), so align synthetic
	// post-registration 5m bars to the current UTC 5m boundary.
	nowUTC := time.Now().UTC()
	t0 := nowUTC
	base5m := nowUTC.Truncate(5 * time.Minute)
	st := newLifecycleStore(t)

	// F3: Author's old zone_pos=15% fire test (100.30 on [100.0, 102.0]) MUST now be
	// VETOED at fire time by MinZonePosShort=40% with full market-path semantics!
	t.Run("f3_zone_pos_15pct_vetoed_at_fire_time_by_min_zone_pos_short", func(t *testing.T) {
		firePx := 100.30 // zone_pos = 15.0% < MinZonePosShort 40% on [100.0, 102.0]
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u11-fire-zpos-veto", true, st, firePx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "ICNTUSDT", Price: firePx, Timestamp: time.Now()}
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{
					u11Bar(base5m, 5*time.Minute, 99.5, 101.4, 99.4, 101.1),
					u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 101.1, 101.5, 100.1, firePx),
				}
			}
			return nil
		}
		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		if !at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0) {
			t.Fatalf("registration failed (MinZonePosShort must be deferred at registration)")
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("zone_pos 15%% (< 40%%) MUST be vetoed at fire time: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		cancelled, err := st.Decision().ListLifecycles("u11-fire-zpos-veto", store.LifecycleStatusEntryCancelled)
		if err != nil || len(cancelled) != 1 || !strings.Contains(cancelled[0].Note, "zone_pos") || !strings.Contains(cancelled[0].Note, "min 40%") {
			t.Fatalf("expected cancelled lifecycle noting MinZonePosShort veto, got %+v err=%v", cancelled, err)
		}
	})

	// F3: Positive fire test at a zone position the market path accepts
	// (zone [100.0, 100.8], firePx=100.40 -> zone_pos=50.0% >= 40%, drift 0.40% < 0.45% micro cap).
	t.Run("f3_valid_fire_at_market_accepted_zone_pos_executes_open", func(t *testing.T) {
		firePx := 100.40
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u11-fire-ok", true, st, firePx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "ICNTUSDT", Price: firePx, Timestamp: time.Now()}
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{
					u11Bar(base5m, 5*time.Minute, 99.5, 100.75, 99.4, 100.70),
					u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 100.70, 100.78, 100.35, firePx),
				}
			}
			return nil
		}
		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		ctx.CandidateCoins[0].V7EntryZone = local.V7PriceZone{Lower: 100.0, Upper: 100.8}
		if !at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0) {
			t.Fatalf("registration failed")
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if ft.opens != 1 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("expected 1 real exchange open at zone_pos=50%%: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		firedRows, err := st.Decision().ListLifecycles("u11-fire-ok", store.LifecycleStatusEntryFired)
		if err != nil || len(firedRows) != 1 || firedRows[0].EntrySource != store.LifecycleEntrySourceLadderReboundPullback {
			t.Fatalf("expected entry_fired lifecycle with ladder_rebound_pullback source, got %+v err=%v", firedRows, err)
		}
	})

	// Fire-price RR failure blocks execution at a valid in-zone confirming bar & zone_pos=45%.
	t.Run("fire_price_rr_failure_blocks_execution", func(t *testing.T) {
		firePx := 100.45
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u11-fire-rr-fail", true, st, firePx)
		// U39: MaxTP 3.5 → 6.0. Under the deleted feasibility raise,
		// the raised MinRR (1.8) silently lifted the effective TP
		// cap to (2.0+0.5)*1.8+0.25 = 4.75%, so the 3.93% TP
		// distance at the fire price passed the cap and the RR
		// check was the blocker. With honest caps, a 3.5% cap
		// rejects on take_profit_beyond_cap before RR is evaluated;
		// 6.0 (as in the sibling fire-ok case) keeps the RR check
		// as this subtest's subject.
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.config.StrategyConfig.RiskControl.MinRiskRewardRatio = 1.2
		at.config.StrategyConfig.RiskControl.MinStopLossPriceMovePct = 2.0
		at.config.StrategyConfig.RiskControl.GeometryRepair = "reject"
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "ICNTUSDT", Price: firePx, Timestamp: time.Now()}
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{
					u11Bar(base5m, 5*time.Minute, 99.5, 100.85, 99.4, 100.80),
					u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 100.80, 100.90, 100.40, firePx),
				}
			}
			return nil
		}
		// U39: SL 102.9 → 102.6 so registration passes on fee-net RR
		// at trigger 100.0: risk 2.60%, reward capped 3.50% ->
		// (3.50-0.15)/(2.60+0.15) = 1.218 >= 1.2. (102.9 gave 1.098 —
		// it only passed under the deleted gross-RR fiction.)
		ctx, d := u11PullbackCase(99.5, 102.6, 96.5)
		ctx.CandidateCoins[0].V7EntryZone = local.V7PriceZone{Lower: 100.0, Upper: 101.0}
		if !at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0) {
			t.Fatalf("expected registration to succeed at trigger 100.0")
		}
		// Raise fire-time RR requirement above the achievable
		// fee-net RR at 100.45 ((3.93-0.15)/(2.14+0.15) ≈ 1.65)
		// so the RR check is the blocker at fire time.
		at.config.StrategyConfig.RiskControl.MinRiskRewardRatio = 1.8
		at.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("fire-price RR failure MUST block execution: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		cancelled, err := st.Decision().ListLifecycles("u11-fire-rr-fail", store.LifecycleStatusEntryCancelled)
		if err != nil || len(cancelled) != 1 || !strings.Contains(strings.ToLower(cancelled[0].Note), "risk-reward") {
			t.Fatalf("expected cancelled lifecycle noting RR failure, got %+v err=%v", cancelled, err)
		}
	})

	// F2: Fire-time zone validation for pullback mode MUST use the ORIGINAL zone
	// [100.0, 101.0], NOT the U10 breakout tolerance band [99.30, 101.0].
	// Confirming bar closes inside [100.0, 101.0] at 100.45, while live fire price
	// slipped to 99.70 (inside U10 tolerance band, outside original zone) -> BLOCKS!
	t.Run("f2_fire_time_guard_enforces_original_entry_zone_not_u10_band", func(t *testing.T) {
		firePx := 99.70 // inside U10 band [99.30, 101.0], OUTSIDE original [100.0, 101.0]
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u11-fire-out-orig-zone", true, st, firePx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "ICNTUSDT", Price: firePx, Timestamp: time.Now()}
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{
					u11Bar(base5m, 5*time.Minute, 99.5, 100.85, 99.4, 100.80),
					u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 100.80, 100.90, 100.40, 100.45),
				}
			}
			return nil
		}
		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		ctx.CandidateCoins[0].V7EntryZone = local.V7PriceZone{Lower: 100.0, Upper: 101.0}
		if !at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0) {
			t.Fatalf("registration failed")
		}
		at.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("fire price outside ORIGINAL entry zone must block: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		cancelled, err := st.Decision().ListLifecycles("u11-fire-out-orig-zone", store.LifecycleStatusEntryCancelled)
		if err != nil || len(cancelled) != 1 || !strings.Contains(cancelled[0].Note, "live_price_in_entry_zone") {
			t.Fatalf("expected cancelled lifecycle noting live_price_in_entry_zone, got %+v err=%v", cancelled, err)
		}
	})

	// Fire-time armed daily-loss breaker blocks execution even after valid registration.
	t.Run("fire_time_armed_breaker_blocks_execution", func(t *testing.T) {
		firePx := 100.45
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u11-fire-brk", true, st, firePx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.config.StrategyConfig.RiskControl.DailyLossBreaker = &store.DailyLossBreakerConfig{
			Mode: store.DailyLossBreakerArmed,
		}
		at.dailyLoss.now = func() time.Time { return t0 }
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "ICNTUSDT", Price: firePx, Timestamp: time.Now()}
		}
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{
					u11Bar(base5m, 5*time.Minute, 99.5, 100.85, 99.4, 100.80),
					u11Bar(base5m.Add(5*time.Minute), 5*time.Minute, 100.80, 100.90, 100.40, firePx),
				}
			}
			return nil
		}
		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		ctx.CandidateCoins[0].V7EntryZone = local.V7PriceZone{Lower: 100.0, Upper: 101.0}
		if !at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0) {
			t.Fatalf("registration failed")
		}
		// Arm breaker AFTER registration, BEFORE fire.
		tripBreaker(t, at)
		at.checkHunterV7ConditionalEntries(base5m.Add(10*time.Minute + 5*time.Second))
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("armed breaker at fire time must block: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		if math.Abs(firePx-100.45) > 1e-9 {
			t.Fatalf("sanity")
		}
	})
}

// TestU11_F1_UnhydratedOrPaddedSignalIDNeverOpensAtMarket reproduces review
// Check +B / Finding 1:
// (a) A decision carrying candidate conditional flags but NOT hydrated
//
//	(decision.HunterV7ConditionalEntry=false) MUST fail closed and NEVER
//	waive guards or execute a market order.
//
// (b) A whitespace-padded SelectedHunterV7SignalID hydrated via the same
//
//	normalization path routes cleanly to conditional registration, 0 market orders.
func TestU11_F1_UnhydratedOrPaddedSignalIDNeverOpensAtMarket(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("unhydrated_decision_fails_closed_zero_market_orders", func(t *testing.T) {
		at, ft := p02Trader(t, "u11-f1-unhyd", true, st, 99.85)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u11PullbackCase(99.85, 103.0, 94.0)
		// Reproduce Check +B: padded ID caused hydration miss -> decision flags zero!
		d.SelectedHunterV7SignalID = "sig-u11-icnt "
		d.Price = 99.85
		d.HunterV7ConditionalEntry = false
		d.HunterV7ConditionalSource = ""
		d.HunterV7TriggerPrice = 0

		// Candidate flags alone must NEVER waive any guard helper.
		cand := &ctx.CandidateCoins[0]
		if hunterV7IsLadderReboundConditional(cand, d) {
			t.Fatalf("hunterV7IsLadderReboundConditional must be false when decision is unhydrated")
		}
		if hunterV7PullbackRegistrationDeferredConfirm(cand, d, "5m_or_15m_close_below_trigger", 99.85) {
			t.Fatalf("deferred confirms must not waive when decision is unhydrated")
		}
		if err := validateHunterV7EntryZone(cand, d, 99.85); err == nil {
			t.Fatalf("validateHunterV7EntryZone must not waive when decision is unhydrated")
		}

		rec := &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		ok := at.runGuardedDecision(ctx, d, rec, &store.DecisionRecord{}, t0)
		if ok || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("unhydrated rebound decision MUST fail closed with 0 market orders: ok=%v opens=%d pending=%d err=%s",
				ok, ft.opens, len(at.pendingConditionalEntries()), rec.Error)
		}
		if !strings.Contains(rec.Error, "signal_contract_mismatch") {
			t.Fatalf("expected signal_contract_mismatch error, got %q", rec.Error)
		}
	})

	t.Run("padded_signal_id_hydrated_routes_to_conditional_never_market", func(t *testing.T) {
		at, ft := p02Trader(t, "u11-f1-padded", true, st, 99.85)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u11PullbackCase(99.85, 103.0, 94.0)
		// Reproduce Check +B with whitespace-padded SelectedHunterV7SignalID through kernel hydration.
		rawDecs := []kernel.Decision{{
			Symbol:                   "ICNTUSDT",
			Action:                   "open_short",
			Leverage:                 5,
			PositionSizeUSD:          50,
			Price:                    100.0,
			StopLoss:                 103.0,
			TakeProfit:               94.0,
			Confidence:               80,
			SelectedHunterV7SignalID: " sig-u11-icnt ",
			SelectedHunterV7Setup:    "alt_ladder_breakdown_short",
			SelectedHunterV7Tier:     "REVIEWABLE",
		}}
		kernel.HydrateHunterV7DecisionExecutionPlans(rawDecs, ctx.CandidateCoins)
		if rawDecs[0].SelectedHunterV7SignalID != "sig-u11-icnt" ||
			!rawDecs[0].HunterV7ConditionalEntry ||
			rawDecs[0].HunterV7ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback {
			t.Fatalf("padded ID must hydrate conditional fields: %+v", rawDecs[0])
		}
		*d = rawDecs[0]
		rec := &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if !at.runGuardedDecision(ctx, d, rec, &store.DecisionRecord{}, t0) {
			t.Fatalf("hydrated padded ID should register pending conditional: err=%s", rec.Error)
		}
		if ft.opens != 0 || !rec.ConditionalPending || len(at.pendingConditionalEntries()) != 1 {
			t.Fatalf("must register conditional with 0 market orders: opens=%d condPend=%v pending=%d",
				ft.opens, rec.ConditionalPending, len(at.pendingConditionalEntries()))
		}
	})
}

// TestU11_F9_PendingSymbolsPinnedAndUnpinnedAcrossLifecycle verifies F9:
// active pending conditional symbols are pinned into the detail set on
// registration and restart restore, and unpinned on expiry/cancel/fire.
func TestU11_F9_PendingSymbolsPinnedAndUnpinnedAcrossLifecycle(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	at, _ := p02Trader(t, "u11-f9-pin", true, st, 100.45)
	at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	var lastOwner string
	var lastPinned []string
	at.conditional.pinHook = func(owner string, symbols []string) {
		lastOwner = owner
		lastPinned = append([]string(nil), symbols...)
	}

	ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
	if err := at.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0); err != nil {
		t.Fatalf("register: %v", err)
	}
	if lastOwner != "conditional:u11-f9-pin" || len(lastPinned) != 1 || lastPinned[0] != "ICNTUSDT" {
		t.Fatalf("expected ICNTUSDT pinned on register, got owner=%q syms=%v", lastOwner, lastPinned)
	}

	// Restore on a fresh trader re-pins ICNTUSDT.
	at2, _ := p02Trader(t, "u11-f9-pin", true, st, 100.45)
	var restoredPinned []string
	at2.conditional.pinHook = func(_ string, symbols []string) {
		restoredPinned = append([]string(nil), symbols...)
	}
	at2.restorePendingConditionalEntries(t0.Add(time.Minute))
	if len(restoredPinned) != 1 || restoredPinned[0] != "ICNTUSDT" {
		t.Fatalf("expected ICNTUSDT pinned after restore, got %v", restoredPinned)
	}

	// Expiry clears the pin.
	at2.conditional.barsByTF = func(string, string) []datafetch.Kline { return nil }
	at2.checkHunterV7ConditionalEntries(t0.Add(store.DefaultV7ConditionalEntryMaxPendingMinutes * time.Minute))
	if len(restoredPinned) != 0 {
		t.Fatalf("expected pins cleared after expiry, got %v", restoredPinned)
	}
}

// TestU11_F10_PendingMarginAccountingAndFailClosed verifies F10:
// (a) Registration accounts pending entries' initial margin (PositionSizeUSD / Leverage)
//
//	against max_margin_usage.
//
// (b) Registration fails closed (margin_usage_data_unavailable) when balance figures
//
//	cannot be fetched or are incomplete — never silently skips.
//
// (c) Open-path enforceMaxMarginUsage also counts pending entries' initial margin.
func TestU11_F10_PendingMarginAccountingAndFailClosed(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	// Equity=1000, Available=500 -> Used=500 (50%), MaxMarginUsage=0.70 (limit=700).
	at, ft := p02Trader(t, "u11-f10-margin", true, st, 100.0)
	at.config.StrategyConfig.RiskControl.MaxPositions = 3
	at.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
	at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	at.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 10.0
	ft.balance = map[string]interface{}{
		"availableBalance":   500.0,
		"totalEquity":        1000.0,
		"totalWalletBalance": 1000.0,
	}

	// Pending #1 (REVIEWABLE -> 0.50x Stage-C sizing): LLM PositionSizeUSD=3000 ->
	// post-sizing 1500, Leverage=10 -> initial margin 150 -> (500+150)/1000 = 65% <= 70% -> PASS.
	ctx1, d1 := u11PullbackCase(99.5, 103.0, 95.0)
	d1.PositionSizeUSD = 3000
	d1.Leverage = 10
	if err := at.registerHunterV7ConditionalEntry(ctx1, d1, "short", &store.DecisionAction{}, t0); err != nil {
		t.Fatalf("pending #1 (65%% margin) should register: %v", err)
	}
	if got := at.pendingConditionalInitialMargin(); math.Abs(got-150.0) > 1e-6 {
		t.Fatalf("pending #1 stored effective initial margin want 150.0, got %.4f", got)
	}

	// Open-path enforceMaxMarginUsage must also include pending #1's 150 margin:
	// new 1000/10=100 -> (500+150+100)/1000 = 75% > 70% -> REJECT!
	if err := at.enforceMaxMarginUsage(ft.balance, 1000, 10); err == nil || !strings.Contains(err.Error(), marginUsageExceededCode) {
		t.Fatalf("enforceMaxMarginUsage must include pending margin: got %v", err)
	}

	// Pending #2 (different symbol, REVIEWABLE -> 0.50x): LLM PositionSizeUSD=2000 ->
	// post-sizing 1000, Leverage=10 -> initial margin 100 ->
	// (500 used + 150 pending + 100 new) / 1000 = 75% > 70% -> REJECTED!
	ctx2, d2 := u11PullbackCase(99.5, 103.0, 95.0)
	ctx2.CandidateCoins[0].Symbol = "ALT2USDT"
	ctx2.CandidateCoins[0].V7SignalID = "sig-u11-alt2"
	d2.Symbol = "ALT2USDT"
	d2.SelectedHunterV7SignalID = "sig-u11-alt2"
	d2.PositionSizeUSD = 2000
	d2.Leverage = 10
	err := at.registerHunterV7ConditionalEntry(ctx2, d2, "short", &store.DecisionAction{}, t0)
	if err == nil || !strings.Contains(err.Error(), marginUsageExceededCode) {
		t.Fatalf("pending #2 exceeding max_margin_usage with pending margin must reject: got %v", err)
	}
	if len(at.pendingConditionalEntries()) != 1 {
		t.Fatalf("rejected pending #2 must not be stored: pending=%d", len(at.pendingConditionalEntries()))
	}

	// Fail closed when GetBalance() errors or returns missing equity figures (no silent skip).
	atFail, _ := p02Trader(t, "u11-f10-fail", true, st, 100.0)
	atFail.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
	atFail.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	atFail.trader = &contextTestTrader{balanceErr: errors.New("exchange timeout")}
	ctx3, d3 := u11PullbackCase(99.5, 103.0, 95.0)
	err = atFail.registerHunterV7ConditionalEntry(ctx3, d3, "short", &store.DecisionAction{}, t0)
	if err == nil || !strings.Contains(err.Error(), marginUsageDataUnavailableCode) {
		t.Fatalf("balance error must fail closed with margin_usage_data_unavailable, got %v", err)
	}

	atFail.trader = &contextTestTrader{balance: map[string]interface{}{}} // missing equity
	err = atFail.registerHunterV7ConditionalEntry(ctx3, d3, "short", &store.DecisionAction{}, t0)
	if err == nil || !strings.Contains(err.Error(), marginUsageDataUnavailableCode) {
		t.Fatalf("missing equity figures must fail closed with margin_usage_data_unavailable, got %v", err)
	}
}

type u11cMaxLevTrader struct {
	Trader
	maxLev map[string]int
}

func (m *u11cMaxLevTrader) GetMaxLeverage(symbol string) (int, error) {
	if lev, ok := m.maxLev[symbol]; ok {
		return lev, nil
	}
	return 0, nil
}

// TestU11c_N1_EffectiveSizingAndExchangeLeverageCapInMarginGate verifies N1:
//  1. Re-review concrete sequence: totalEquity=1000, usedMargin=550 (55%),
//     availableBalance=450, MaxMarginUsage=0.70; REVIEWABLE U9 P0-2 reroute with
//     LLM PositionSizeUSD=900, Leverage=5 MUST register with post-sizing
//     PositionSizeUSD=450 and stored pending margin=90 USD (64% <= 70%), not 180.
//     Fire-time guard must not double-halve 450 -> 225.
//  2. Exchange leverage cap 5x with decision Leverage=10 reserves
//     PositionSizeUSD / 5 (not / 10), blocking when /5 exceeds MaxMarginUsage
//     and storing effective Leverage=5 when it passes.
//  3. Low-liquidity cap, position value ratio, affordability auto-reduction,
//     and single-trade loss limit all reduce the checked & stored pending margin.
func TestU11c_N1_EffectiveSizingAndExchangeLeverageCapInMarginGate(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("p02_reviewable_reroute_registers_with_90usd_effective_margin_not_180", func(t *testing.T) {
		shape := p02LiveShapes()[0] // BLESSUSDT REVIEWABLE IMPULSE short
		at, ft := p02Trader(t, "u11c-n1-p02", true, st, shape.decisionPx)
		at.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
		at.config.StrategyConfig.RiskControl.AltcoinMaxPositionValueRatio = 1.0
		at.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 6.0
		ft.balance = map[string]interface{}{
			"availableBalance":   450.0,
			"totalEquity":        1000.0,
			"totalWalletBalance": 1000.0,
		}

		ctx, d := p02BuildCase(shape)
		d.PositionSizeUSD = 900
		d.Leverage = 5
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		rec := &store.DecisionRecord{}
		if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); !ok {
			t.Fatalf("REVIEWABLE P0-2 reroute (post-sizing 450/5=90 USD -> 64%% <= 70%%) MUST register, got err=%s", act.Error)
		}
		if act.BlockedReasonCode != store.V7BlockedReasonReroutedConditionalEntry || !act.ConditionalPending {
			t.Fatalf("expected P0-2 conditional reroute, got %+v", act)
		}
		pending := at.pendingConditionalEntries()
		if len(pending) != 1 {
			t.Fatalf("expected 1 pending entry, got %d", len(pending))
		}
		if math.Abs(pending[0].Decision.PositionSizeUSD-450.0) > 1e-6 {
			t.Fatalf("stored pending PositionSizeUSD want 450.0, got %.4f", pending[0].Decision.PositionSizeUSD)
		}
		if pending[0].Decision.Leverage != 5 {
			t.Fatalf("stored pending Leverage want 5, got %d", pending[0].Decision.Leverage)
		}
		if got := at.pendingConditionalInitialMargin(); math.Abs(got-90.0) > 1e-6 {
			t.Fatalf("stored pending initial margin want 90.0 (not 180.0), got %.4f", got)
		}

		// enforceMaxMarginUsage must see 90 USD pending margin (not 180):
		// +50 USD margin -> (550 + 90 + 50)/1000 = 69% <= 70% -> PASS.
		if err := at.enforceMaxMarginUsage(ft.balance, 250, 5); err != nil {
			t.Fatalf("expected 69%% projected margin usage to pass with 90 USD pending margin, got %v", err)
		}
		// +70 USD margin -> (550 + 90 + 70)/1000 = 71% > 70% -> REJECT.
		if err := at.enforceMaxMarginUsage(ft.balance, 350, 5); err == nil || !strings.Contains(err.Error(), marginUsageExceededCode) {
			t.Fatalf("expected 71%% projected margin usage to reject, got %v", err)
		}

		// Fire-time guard must NOT double-halve stored PositionSizeUSD (450 -> 225).
		fireDec := pending[0].Decision
		fireCand := pending[0].Candidate
		fireCand.V7ConfirmTimeframes = map[string]local.V7ExecutionTimeframeSummary{
			"5m": {Timeframe: "5m", LastClose: shape.zone.Lower * 0.999, LastCloseTimeUnix: 1764289500},
		}
		fireCand.V7PriceContext = &local.V7PriceContext{Last: shape.decisionPx}
		if err := at.validateHunterV7ExecutionGuardAtFirePrice(&kernel.Context{CandidateCoins: []kernel.CandidateCoin{fireCand}}, &fireDec, shape.decisionPx); err != nil {
			t.Fatalf("fire-time guard should pass: %v", err)
		}
		if math.Abs(fireDec.PositionSizeUSD-450.0) > 1e-6 {
			t.Fatalf("fire-time guard must not double-halve REVIEWABLE PositionSizeUSD: want 450.0, got %.4f", fireDec.PositionSizeUSD)
		}
	})

	t.Run("exchange_leverage_cap_5x_reserves_size_div_5_not_div_10", func(t *testing.T) {
		// Case A: used=620, equity=1000, MaxMarginUsage=0.70 (80 USD headroom).
		// EXECUTABLE setup with PositionSizeUSD=500, decision Leverage=10, exchange cap 5x:
		// actual margin = 500/5 = 100 (72% > 70%) -> MUST REJECT (not falsely pass at 500/10=50 -> 67%).
		atBlock, ftBlock := p02Trader(t, "u11c-n1-lev-block", true, st, 100.0)
		atBlock.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
		atBlock.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		atBlock.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 10.0
		ftBlock.balance = map[string]interface{}{
			"availableBalance":   380.0,
			"totalEquity":        1000.0,
			"totalWalletBalance": 1000.0,
		}
		atBlock.trader = &u11cMaxLevTrader{Trader: atBlock.trader, maxLev: map[string]int{"ICNTUSDT": 5}}

		ctxA, dA := u11PullbackCase(99.5, 103.0, 95.0)
		ctxA.CandidateCoins[0].V7ExecutionTier = "EXECUTABLE"
		dA.SelectedHunterV7Tier = "EXECUTABLE"
		dA.PositionSizeUSD = 500
		dA.Leverage = 10
		err := atBlock.registerHunterV7ConditionalEntry(ctxA, dA, "short", &store.DecisionAction{}, t0)
		if err == nil || !strings.Contains(err.Error(), marginUsageExceededCode) {
			t.Fatalf("exchange-capped 5x leverage (500/5=100 -> 72%% > 70%%) must reject, got %v", err)
		}
		if len(atBlock.pendingConditionalEntries()) != 0 {
			t.Fatalf("rejected entry must not be stored")
		}

		// Case B: used=550, equity=1000, MaxMarginUsage=0.70 (150 USD headroom).
		// Registers with effective Leverage=5 and stored pending margin = 500/5 = 100 (not 50).
		atPass, ftPass := p02Trader(t, "u11c-n1-lev-pass", true, st, 100.0)
		atPass.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
		atPass.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		atPass.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 10.0
		ftPass.balance = map[string]interface{}{
			"availableBalance":   450.0,
			"totalEquity":        1000.0,
			"totalWalletBalance": 1000.0,
		}
		atPass.trader = &u11cMaxLevTrader{Trader: atPass.trader, maxLev: map[string]int{"ICNTUSDT": 5}}

		ctxB, dB := u11PullbackCase(99.5, 103.0, 95.0)
		ctxB.CandidateCoins[0].V7ExecutionTier = "EXECUTABLE"
		dB.SelectedHunterV7Tier = "EXECUTABLE"
		dB.PositionSizeUSD = 500
		dB.Leverage = 10
		if err := atPass.registerHunterV7ConditionalEntry(ctxB, dB, "short", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("exchange-capped 5x leverage within headroom (550+100=65%% <= 70%%) should register: %v", err)
		}
		pending := atPass.pendingConditionalEntries()
		if len(pending) != 1 || pending[0].Decision.Leverage != 5 {
			t.Fatalf("stored pending Leverage want 5, got %+v", pending)
		}
		if got := atPass.pendingConditionalInitialMargin(); math.Abs(got-100.0) > 1e-6 {
			t.Fatalf("stored pending initial margin want 100.0 (500/5, not 50), got %.4f", got)
		}
	})

	t.Run("low_liquidity_ratio_affordability_and_loss_limit_reduce_pending_margin", func(t *testing.T) {
		// Low-liquidity coin: V7QuoteVolume24h=4_000_000 -> cap = 4e6 * 0.000005 = 20 USD.
		// LLM asks for 900 at 5x (pre-cap margin 180 USD), equity=1000, used=680 (68%),
		// MaxMarginUsage=0.70 (only 20 USD headroom). With low-liq cap -> 20/5 = 4 USD
		// -> (680 + 4)/1000 = 68.4% <= 70% -> PASS and reserves 4 USD, not 180 USD!
		at, ft := p02Trader(t, "u11c-n1-lowliq", true, st, 100.0)
		at.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ft.balance = map[string]interface{}{
			"availableBalance":   320.0,
			"totalEquity":        1000.0,
			"totalWalletBalance": 1000.0,
		}
		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		ctx.CandidateCoins[0].V7ExecutionTier = "EXECUTABLE"
		ctx.CandidateCoins[0].V7QuoteVolume24h = 4_000_000 // caps to 20 USD
		d.SelectedHunterV7Tier = "EXECUTABLE"
		d.PositionSizeUSD = 900
		d.Leverage = 5
		if err := at.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("low-liquidity capped registration should pass at 68.4%%: %v", err)
		}
		if got := at.pendingConditionalInitialMargin(); math.Abs(got-4.0) > 1e-6 {
			t.Fatalf("low-liquidity stored pending margin want 4.0 (20/5), got %.4f", got)
		}

		// Position value ratio + single-trade loss limit:
		// equity=1000, used=600 (60%), available=400, MaxMarginUsage=0.70 (100 headroom).
		// MaxSingleTradeLossPct=1.5% -> max loss 15 USD; SL distance 3% -> max size = 500 USD.
		// AltcoinMaxPositionValueRatio=0.8 -> caps 2000 -> 800; loss limit further caps 800 -> 500.
		// At Leverage=10 -> margin 50 USD -> (600+50)/1000 = 65% <= 70% -> PASS with 50 USD margin.
		at2, ft2 := p02Trader(t, "u11c-n1-losslim", true, st, 100.0)
		at2.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
		at2.config.StrategyConfig.RiskControl.AltcoinMaxPositionValueRatio = 0.8
		at2.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 1.5
		at2.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ft2.balance = map[string]interface{}{
			"availableBalance":   400.0,
			"totalEquity":        1000.0,
			"totalWalletBalance": 1000.0,
		}
		ctx2, d2 := u11PullbackCase(99.5, 103.0, 95.0)
		ctx2.CandidateCoins[0].V7ExecutionTier = "EXECUTABLE"
		d2.SelectedHunterV7Tier = "EXECUTABLE"
		d2.PositionSizeUSD = 2000
		d2.Leverage = 10
		if err := at2.registerHunterV7ConditionalEntry(ctx2, d2, "short", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("loss-limit reduced registration should pass at 65%%: %v", err)
		}
		if got := at2.pendingConditionalInitialMargin(); math.Abs(got-50.0) > 1e-6 {
			t.Fatalf("loss-limit stored pending margin want 50.0 (500/10), got %.4f", got)
		}

		// Affordability auto-reduction:
		// totalInitialMargin=500 (50%), equity=1000, availableBalance=40, MaxMarginUsage=0.70.
		// Leverage=5 -> marginFactor = 1.01/5 + 0.001 = 0.203 -> maxAffordable = 40/0.203 = 197.044 -> *0.98 = 193.103.
		// Margin = 193.103 / 5 = 38.62 USD -> (500+38.62)/1000 = 53.9% <= 70% (vs raw 2000/5=400 -> 90% REJECT!).
		at3, ft3 := p02Trader(t, "u11c-n1-afford", true, st, 100.0)
		at3.config.StrategyConfig.RiskControl.MaxMarginUsage = 0.70
		at3.config.StrategyConfig.RiskControl.AltcoinMaxPositionValueRatio = 5.0
		at3.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 50.0
		at3.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ft3.balance = map[string]interface{}{
			"availableBalance":   40.0,
			"totalEquity":        1000.0,
			"totalInitialMargin": 500.0,
		}
		ctx3, d3 := u11PullbackCase(99.5, 103.0, 95.0)
		ctx3.CandidateCoins[0].V7ExecutionTier = "EXECUTABLE"
		d3.SelectedHunterV7Tier = "EXECUTABLE"
		d3.PositionSizeUSD = 2000
		d3.Leverage = 5
		if err := at3.registerHunterV7ConditionalEntry(ctx3, d3, "short", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("affordability auto-reduced registration should pass: %v", err)
		}
		wantSize := (40.0 / (1.01/5.0 + 0.001)) * 0.98
		wantMargin := wantSize / 5.0
		if got := at3.pendingConditionalInitialMargin(); math.Abs(got-wantMargin) > 1e-4 {
			t.Fatalf("affordability stored pending margin want %.4f, got %.4f", wantMargin, got)
		}
	})
}

// TestU11c_N2_StopAndRestartCancelClearPinsAndLockSerializesInterleaving verifies N2:
//
//	(a) AutoTrader.Stop() clears this trader's owner-scoped pins (without affecting other owners).
//	(b) restorePendingConditionalEntries syncs/clears pins on all zero-rearmed paths:
//	    len(rows)==0, expired while stopped, disabled, position already open, and decode error.
//	(c) Register-vs-expire interleaving is serialized under at.conditional.mu so neither
//	    dead-pin leaks nor live-pin drops can occur.
func TestU11c_N2_StopAndRestartCancelClearPinsAndLockSerializesInterleaving(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 30, 0, time.UTC)

	t.Run("stop_with_pending_clears_owner_scoped_pins", func(t *testing.T) {
		st := newLifecycleStore(t)
		at, _ := p02Trader(t, "u11c-n2-stop", true, st, 100.45)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.stopMonitorCh = make(chan struct{})

		pinsByOwner := map[string][]string{
			"conditional:other-trader": {"ETHUSDT"},
		}
		var mu sync.Mutex
		at.conditional.pinHook = func(owner string, symbols []string) {
			mu.Lock()
			defer mu.Unlock()
			if len(symbols) == 0 {
				delete(pinsByOwner, owner)
			} else {
				pinsByOwner[owner] = append([]string(nil), symbols...)
			}
		}

		ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
		if err := at.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("register: %v", err)
		}
		mu.Lock()
		gotBefore := append([]string(nil), pinsByOwner["conditional:u11c-n2-stop"]...)
		mu.Unlock()
		if len(gotBefore) != 1 || gotBefore[0] != "ICNTUSDT" {
			t.Fatalf("expected ICNTUSDT pinned before Stop(), got %v", gotBefore)
		}

		at.Stop()

		mu.Lock()
		gotAfter, exists := pinsByOwner["conditional:u11c-n2-stop"]
		otherPins := append([]string(nil), pinsByOwner["conditional:other-trader"]...)
		mu.Unlock()
		if exists || len(gotAfter) != 0 {
			t.Fatalf("Stop() must clear this trader's owner-scoped pins, got exists=%v syms=%v", exists, gotAfter)
		}
		if len(otherPins) != 1 || otherPins[0] != "ETHUSDT" {
			t.Fatalf("Stop() must not touch another trader's owner-scoped pins, got %v", otherPins)
		}
	})

	t.Run("restart_all_cancelled_or_empty_clears_stale_pins", func(t *testing.T) {
		cases := []struct {
			name  string
			setup func(t *testing.T, st *store.Store, traderID string) (enabled bool, restartAt time.Time, openPos bool)
		}{
			{
				name: "zero_persisted_rows",
				setup: func(t *testing.T, _ *store.Store, _ string) (bool, time.Time, bool) {
					return true, t0.Add(time.Minute), false
				},
			},
			{
				name: "all_rows_expired_while_stopped",
				setup: func(t *testing.T, st *store.Store, traderID string) (bool, time.Time, bool) {
					at1, _ := p02Trader(t, traderID, true, st, 100.45)
					at1.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
					ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
					if err := at1.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0); err != nil {
						t.Fatalf("seed register: %v", err)
					}
					return true, t0.Add(store.DefaultV7ConditionalEntryMaxPendingMinutes*time.Minute + time.Minute), false
				},
			},
			{
				name: "all_rows_cancelled_because_disabled",
				setup: func(t *testing.T, st *store.Store, traderID string) (bool, time.Time, bool) {
					at1, _ := p02Trader(t, traderID, true, st, 100.45)
					at1.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
					ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
					if err := at1.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0); err != nil {
						t.Fatalf("seed register: %v", err)
					}
					return false, t0.Add(time.Minute), false
				},
			},
			{
				name: "all_rows_cancelled_because_position_already_open",
				setup: func(t *testing.T, st *store.Store, traderID string) (bool, time.Time, bool) {
					at1, _ := p02Trader(t, traderID, true, st, 100.45)
					at1.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
					ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
					if err := at1.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0); err != nil {
						t.Fatalf("seed register: %v", err)
					}
					return true, t0.Add(time.Minute), true
				},
			},
			{
				name: "all_rows_cancelled_because_decode_error",
				setup: func(t *testing.T, st *store.Store, traderID string) (bool, time.Time, bool) {
					if err := st.Decision().CreateLifecycle(&store.PositionLifecycle{
						TraderID:       traderID,
						Symbol:         "ICNTUSDT",
						Side:           "short",
						Status:         store.LifecycleStatusPendingEntry,
						PendingPayload: "!!!not-valid-base64-gob!!!",
						CreatedAt:      t0.UnixMilli(),
						ExpiresAt:      t0.Add(time.Hour).UnixMilli(),
					}); err != nil {
						t.Fatalf("seed corrupt row: %v", err)
					}
					return true, t0.Add(time.Minute), false
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				st := newLifecycleStore(t)
				traderID := "u11c-n2-" + tc.name
				enabled, restartAt, openPos := tc.setup(t, st, traderID)

				at2, ft2 := p02Trader(t, traderID, enabled, st, 100.45)
				if openPos {
					ft2.live = []map[string]interface{}{{"symbol": "ICNTUSDT", "side": "short", "positionAmt": -1.0}}
				}
				// Seed a stale pre-restart pin for this owner and verify restore clears it.
				pinned := []string{"ICNTUSDT"}
				syncCalls := 0
				at2.conditional.pinHook = func(_ string, symbols []string) {
					syncCalls++
					pinned = append([]string(nil), symbols...)
				}

				at2.restorePendingConditionalEntries(restartAt)
				if syncCalls == 0 {
					t.Fatalf("restorePendingConditionalEntries must call syncPendingDetailPins even when 0 rows re-arm")
				}
				if len(at2.pendingConditionalEntries()) != 0 {
					t.Fatalf("expected 0 live pending entries, got %d", len(at2.pendingConditionalEntries()))
				}
				if len(pinned) != 0 {
					t.Fatalf("trader with 0 live pending entries must hold 0 pins, got %v", pinned)
				}
			})
		}
	})

	t.Run("deterministic_register_vs_expire_interleaving_never_drops_live_or_leaks_dead_pin", func(t *testing.T) {
		st := newLifecycleStore(t)

		// Scenario 1 (live-pin drop check):
		// BARUSDT is about to expire on the monitor tick. While the monitor tick is
		// inside syncPendingDetailPins, a concurrent registration of FOOUSDT starts.
		// Because at.conditional.mu is held across snapshot + sync, FOOUSDT MUST wait
		// until the monitor finishes writing [] and then write ["FOOUSDT"] last.
		at1, _ := p02Trader(t, "u11c-n2-interleave-1", true, st, 100.45)
		at1.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at1.config.StrategyConfig.RiskControl.MaxPositions = 3
		at1.conditional.barsByTF = func(string, string) []datafetch.Kline { return nil }

		ctxBar, dBar := u11PullbackCase(99.5, 103.0, 95.0)
		ctxBar.CandidateCoins[0].Symbol = "BARUSDT"
		ctxBar.CandidateCoins[0].V7SignalID = "sig-bar"
		dBar.Symbol = "BARUSDT"
		dBar.SelectedHunterV7SignalID = "sig-bar"
		if err := at1.registerHunterV7ConditionalEntry(ctxBar, dBar, "short", &store.DecisionAction{}, t0); err != nil {
			t.Fatalf("register BAR: %v", err)
		}

		ctxFoo, dFoo := u11PullbackCase(99.5, 103.0, 95.0)
		ctxFoo.CandidateCoins[0].Symbol = "FOOUSDT"
		ctxFoo.CandidateCoins[0].V7SignalID = "sig-foo"
		dFoo.Symbol = "FOOUSDT"
		dFoo.SelectedHunterV7SignalID = "sig-foo"

		var pinMu sync.Mutex
		var currentPins []string
		monitorInHook := make(chan struct{})
		releaseMonitor := make(chan struct{})
		firstSync := true
		at1.conditional.pinHook = func(_ string, symbols []string) {
			isMonitor := false
			pinMu.Lock()
			if firstSync {
				firstSync = false
				isMonitor = true
			}
			pinMu.Unlock()
			if isMonitor {
				close(monitorInHook)
				<-releaseMonitor
			}
			pinMu.Lock()
			currentPins = append([]string(nil), symbols...)
			pinMu.Unlock()
		}

		monitorDone := make(chan struct{})
		go func() {
			defer close(monitorDone)
			at1.checkHunterV7ConditionalEntries(t0.Add(store.DefaultV7ConditionalEntryMaxPendingMinutes * time.Minute))
		}()

		<-monitorInHook // Monitor is now mid-syncPendingDetailPins holding at.conditional.mu.
		regDone := make(chan error, 1)
		go func() {
			regDone <- at1.registerHunterV7ConditionalEntry(ctxFoo, dFoo, "short", &store.DecisionAction{}, t0.Add(store.DefaultV7ConditionalEntryMaxPendingMinutes*time.Minute))
		}()

		// Prove registration cannot overtake monitor's pin write while monitor is inside pinHook.
		select {
		case err := <-regDone:
			t.Fatalf("registration overtook monitor mid-sync (TOCTOU race!): err=%v", err)
		case <-time.After(25 * time.Millisecond):
		}

		close(releaseMonitor)
		<-monitorDone
		if err := <-regDone; err != nil {
			t.Fatalf("register FOO: %v", err)
		}
		pinMu.Lock()
		gotPins1 := append([]string(nil), currentPins...)
		pinMu.Unlock()
		if len(gotPins1) != 1 || gotPins1[0] != "FOOUSDT" {
			t.Fatalf("live pin FOOUSDT must not be dropped by concurrent expiry: got %v", gotPins1)
		}

		// Scenario 2 (dead-pin leak check):
		// FOOUSDT registration pauses mid-sync; concurrent monitor tick starts to expire
		// FOOUSDT. Monitor MUST wait for registration to finish writing ["FOOUSDT"],
		// then expire FOOUSDT and write [] last.
		at2, _ := p02Trader(t, "u11c-n2-interleave-2", true, st, 100.45)
		at2.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at2.conditional.barsByTF = func(string, string) []datafetch.Kline { return nil }

		var pinMu2 sync.Mutex
		var currentPins2 []string
		regInHook := make(chan struct{})
		releaseReg := make(chan struct{})
		firstSync2 := true
		at2.conditional.pinHook = func(_ string, symbols []string) {
			isReg := false
			pinMu2.Lock()
			if firstSync2 {
				firstSync2 = false
				isReg = true
			}
			pinMu2.Unlock()
			if isReg {
				close(regInHook)
				<-releaseReg
			}
			pinMu2.Lock()
			currentPins2 = append([]string(nil), symbols...)
			pinMu2.Unlock()
		}

		regDone2 := make(chan error, 1)
		go func() {
			regDone2 <- at2.registerHunterV7ConditionalEntry(ctxFoo, dFoo, "short", &store.DecisionAction{}, t0)
		}()

		<-regInHook // Registration is mid-syncPendingDetailPins holding at.conditional.mu.
		monitorDone2 := make(chan struct{})
		go func() {
			defer close(monitorDone2)
			at2.checkHunterV7ConditionalEntries(t0.Add(store.DefaultV7ConditionalEntryMaxPendingMinutes * time.Minute))
		}()

		select {
		case <-monitorDone2:
			t.Fatalf("monitor overtook registration mid-sync (TOCTOU race!)")
		case <-time.After(25 * time.Millisecond):
		}

		close(releaseReg)
		if err := <-regDone2; err != nil {
			t.Fatalf("register FOO: %v", err)
		}
		<-monitorDone2

		pinMu2.Lock()
		gotPins2 := append([]string(nil), currentPins2...)
		pinMu2.Unlock()
		if len(at2.pendingConditionalEntries()) != 0 {
			t.Fatalf("expected FOOUSDT expired, got %d pending", len(at2.pendingConditionalEntries()))
		}
		if len(gotPins2) != 0 {
			t.Fatalf("dead pin FOOUSDT must not leak after concurrent expiry: got %v", gotPins2)
		}
	})

	t.Run("concurrent_register_and_expire_race_free_invariant", func(t *testing.T) {
		st := newLifecycleStore(t)
		at, _ := p02Trader(t, "u11c-n2-race", true, st, 100.45)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.config.StrategyConfig.RiskControl.MaxPositions = 3
		at.config.StrategyConfig.RiskControl.MaxMarginUsage = 0 // focus purely on F9 pin lock safety
		at.trader = &contextTestTrader{
			balance: map[string]interface{}{
				"availableBalance":   1000.0,
				"totalEquity":        1000.0,
				"totalWalletBalance": 1000.0,
			},
		}
		at.conditional.barsByTF = func(string, string) []datafetch.Kline { return nil }

		var pinMu sync.Mutex
		var lastPins []string
		at.conditional.pinHook = func(_ string, symbols []string) {
			pinMu.Lock()
			lastPins = append([]string(nil), symbols...)
			pinMu.Unlock()
		}

		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			idx := i
			wg.Add(2)
			go func() {
				defer wg.Done()
				sym := "SYM" + string(rune('A'+idx)) + "USDT"
				ctx, d := u11PullbackCase(99.5, 103.0, 95.0)
				ctx.CandidateCoins[0].Symbol = sym
				ctx.CandidateCoins[0].V7SignalID = "sig-" + sym
				d.Symbol = sym
				d.SelectedHunterV7SignalID = "sig-" + sym
				_ = at.registerHunterV7ConditionalEntry(ctx, d, "short", &store.DecisionAction{}, t0.Add(time.Duration(idx)*time.Minute))
			}()
			go func() {
				defer wg.Done()
				at.checkHunterV7ConditionalEntries(t0.Add(store.DefaultV7ConditionalEntryMaxPendingMinutes*time.Minute + time.Duration(idx)*time.Minute))
			}()
		}
		wg.Wait()

		// Final invariant: pinned symbols must exactly equal live pending symbols.
		at.conditional.mu.Lock()
		wantPins := at.pendingSymbolListLocked()
		at.conditional.mu.Unlock()
		pinMu.Lock()
		gotPins := append([]string(nil), lastPins...)
		pinMu.Unlock()
		if strings.Join(gotPins, ",") != strings.Join(wantPins, ",") {
			t.Fatalf("pin mismatch after concurrent register/expire: got %v want %v", gotPins, wantPins)
		}
	})
}
