package trader

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U15 — Decision-time live-price timing re-verification (Spec #1),
// fail-closed live quote enforcement, and fire-time consistency (Spec #4).
// ============================================================================

// u15RealRun2CVCShape builds the real Run-2 cycle 58 CVCUSDT LONG
// range_expansion_event geometry (EntryZone=[0.01744319, 0.01779877],
// structural Invalidation=0.017346, closed-bar LastClose=0.01770,
// Targets=[0.01841116, 0.01852595]), placed in trend_up so U13 counter-trend
// veto does not mask U15's live-price timing re-verification.
func u15RealRun2CVCShape(decisionPrice, stopLoss, takeProfit float64) (*kernel.Context, *kernel.Decision) {
	zone := local.V7PriceZone{Lower: 0.01744319391827448, Upper: 0.01779877156989443}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", CandleCount: 30, HasATR: true, ATRPct: 1.4, LastClose: 0.01770, LastCloseTimeUnix: 1764289200,
	}
	tf5 := local.V7ExecutionTimeframeSummary{
		Timeframe: "5m", CandleCount: 30, LastClose: 0.01770, LastCloseTimeUnix: 1764289200,
	}
	cand := kernel.CandidateCoin{
		Symbol:             "CVCUSDT",
		Direction:          "LONG",
		V7SignalID:         "sig-u15-cvc-cyc58",
		V7SetupType:        string(local.V7SetupRangeExpansion),
		V7SignalClass:      store.V7ClassImpulse,
		V7MarketRegime:     "trend_up",
		V7ExecutionTier:    "EXECUTABLE",
		V7TierReason:       "range_expansion_ready_confirmed_continuation",
		V7Confidence:       "B",
		V7LiquidityScore:   90,
		V7EntryZone:        zone,
		V7Invalidation:     local.V7InvalidationRule{Price: 0.017346, Reason: "execution_near_structure_stop_below_entry"},
		V7Targets:          []local.V7Target{{Price: 0.0184111553032399}, {Price: 0.01852595495492789}},
		V7TP0Price:         0.01805,
		V7TP1Price:         0.0184111553032399,
		V7RequiredConfirms: []string{"live_price_in_entry_zone", "taker_flow_not_flipping_against_direction"},
		V7ReasonCodes:      []string{"range_expansion_event", "flow_taker_buy_strong", "fresh_micro_confirmed", "fresh_rest_confirmed"},
		V7PriceContext:     &local.V7PriceContext{Last: 0.01770, Change1h: 1.72, Change4h: 1.72},
		V7DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: 0.62, OIChange1h: 2.0, OIChange4h: 4.0},
		V7ExecutionContext: &local.V7ExecutionContext{
			DataQuality: "complete_for_execution",
			Timeframes:  map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		},
		V7ConfirmTimeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		V7ConfirmSummary:    &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
	}
	dec := &kernel.Decision{
		Symbol:                    "CVCUSDT",
		Action:                    "open_long",
		Leverage:                  10,
		PositionSizeUSD:           50,
		Price:                     decisionPrice,
		StopLoss:                  stopLoss,
		TakeProfit:                takeProfit,
		Confidence:                82,
		SelectedHunterV7SignalID:  cand.V7SignalID,
		SelectedHunterV7Setup:     cand.V7SetupType,
		SelectedHunterV7Tier:      "EXECUTABLE",
		HunterV7InvalidationPrice: 0.017346,
		HunterV7TP0Price:          0.01805,
		HunterV7TP1Price:          0.0184111553032399,
	}
	return &kernel.Context{
		CallCount:      58,
		CandidateCoins: []kernel.CandidateCoin{cand},
		MarketDataMap: map[string]*market.Data{
			"CVCUSDT": {Symbol: "CVCUSDT", CurrentPrice: 0.01770},
		},
	}, dec
}

// TestU15_Spec1_RealRun2CVCShape_ClosedBarValidLivePriceInvalidated builds
// directly from the real Run-2 CVCUSDT LONG shape: closed-bar confirms are all
// valid at 0.01770, but live market price moves before execution.
func TestU15_Spec1_RealRun2CVCShape_ClosedBarValidLivePriceInvalidated(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 20, 25, 0, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("live_price_breaches_structural_invalidation_rejected", func(t *testing.T) {
		// LLM chose SL=0.01730 (slightly wider than structural invalidation
		// 0.017346 to clear the 2% floor). Closed bar was 0.01770 (valid), but
		// live orderbook already dropped to 0.01733 <= 0.017346!
		at, ft := p02Trader(t, "u15-cvc-inval", false, st, 0.01733)
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01730, 0.01831)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}

		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("CVC live price 0.01733 <= structural invalidation 0.017346 MUST be rejected, got act=%+v", act)
		}
		if ft.opens != 0 {
			t.Fatalf("expected 0 opens, got %d", ft.opens)
		}
		if act.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingInvalidated {
			t.Fatalf("BlockedReasonCode = %q, want %q (err=%s)", act.BlockedReasonCode, store.V7BlockedReasonLivePriceTimingInvalidated, act.Error)
		}
	})

	t.Run("live_price_outside_u10_effective_band_rejected", func(t *testing.T) {
		// Live orderbook surged to 0.01815, well beyond U10 effective upper
		// (0.017799 + 0.35*0.000248 = 0.017886).
		at, ft := p02Trader(t, "u15-cvc-band", false, st, 0.01815)
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01734, 0.01841)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}

		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("CVC live price 0.01815 outside U10 band MUST be rejected, got act=%+v", act)
		}
		if ft.opens != 0 || act.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingStale {
			t.Fatalf("want opens=0 and code=%q, got opens=%d code=%q err=%s",
				store.V7BlockedReasonLivePriceTimingStale, ft.opens, act.BlockedReasonCode, act.Error)
		}
	})

	t.Run("live_price_drift_exceeds_0_5pct_cap_rejected", func(t *testing.T) {
		// Live orderbook 0.01782 is inside U10 effective band (<= 0.017886),
		// but drifted +0.68% > 0.50% cap from decision price 0.01770.
		at, ft := p02Trader(t, "u15-cvc-drift", false, st, 0.01782)
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01734, 0.01841)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}

		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("CVC live price drift > 0.5%% MUST be rejected, got act=%+v", act)
		}
		if ft.opens != 0 || act.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingStale || !strings.Contains(act.Error, "drifted") {
			t.Fatalf("want live_price_timing_stale drift block, got opens=%d code=%q err=%s", ft.opens, act.BlockedReasonCode, act.Error)
		}
	})

	t.Run("live_price_rr_below_floor_rejected", func(t *testing.T) {
		// Live price 0.01775 is inside zone and within 0.5% drift (+0.28%),
		// SL = 0.01735 (risk = 0.00040), TP = 0.01815 (reward = 0.00040) ->
		// live RR = 1.00 < 1.20 floor (even though at 0.01768 RR was 1.42).
		at, ft := p02Trader(t, "u15-cvc-rr", false, st, 0.01775)
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01735, 0.01815)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}

		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("CVC live-price RR < 1.2 MUST be rejected, got act=%+v", act)
		}
		if ft.opens != 0 || act.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingStale || !strings.Contains(act.Error, "live-price RR") {
			t.Fatalf("want live_price_timing_stale RR block, got opens=%d code=%q err=%s", ft.opens, act.BlockedReasonCode, act.Error)
		}
	})

	t.Run("healthy_live_price_executes_open", func(t *testing.T) {
		stubCoinAnkMarketTransport(t, 0.01770)
		at, ft := p02Trader(t, "u15-cvc-ok", false, st, 0.01770)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 4.0
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01734, 0.01835)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}

		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("healthy live price must execute open, got act=%+v", act)
		}
		if ft.opens != 1 || act.BlockedReasonCode != "" {
			t.Fatalf("want opens=1 and empty BlockedReasonCode, got opens=%d code=%q", ft.opens, act.BlockedReasonCode)
		}
	})
}

type u15QuoteOutageTrader struct {
	*p02OrderBookFake
}

func (f *u15QuoteOutageTrader) GetMarketPrice(string) (float64, error) {
	return 0, fmt.Errorf("ticker outage")
}

// TestU15_Spec1_FailClosedWhenLivePriceUnavailable verifies that when live
// market price cannot be obtained (orderbook + ticker unavailable), market
// orders are rejected fail-closed with live_price_timing_stale — never falling
// back to closed-bar LastClose or LLM-reported decision.Price.
func TestU15_Spec1_FailClosedWhenLivePriceUnavailable(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 20, 25, 0, 0, time.UTC)
	st := newLifecycleStore(t)

	at, ft := p02Trader(t, "u15-outage", false, st, 0.01770)
	ob := at.trader.(*p02OrderBookFake)
	ob.bookErr = fmt.Errorf("orderbook unavailable")
	at.trader = &u15QuoteOutageTrader{p02OrderBookFake: ob}

	ctx, d := u15RealRun2CVCShape(0.01770, 0.01734, 0.01835)
	act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
	if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
		t.Fatalf("missing live market price MUST fail closed for market open, got act=%+v", act)
	}
	if ft.opens != 0 || act.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingStale {
		t.Fatalf("want opens=0 code=%q, got opens=%d code=%q err=%s",
			store.V7BlockedReasonLivePriceTimingStale, ft.opens, act.BlockedReasonCode, act.Error)
	}

	// Defense-in-depth: direct executeDecisionWithRecord also fails closed.
	actDirect := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
	if err := at.executeDecisionWithRecord(ctx, d, &actDirect); err == nil {
		t.Fatal("direct executeDecisionWithRecord must also fail closed when live quote is unavailable")
	}
	if actDirect.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingStale || ft.opens != 0 {
		t.Fatalf("direct executeDecisionWithRecord code=%q opens=%d", actDirect.BlockedReasonCode, ft.opens)
	}
}

// TestU15_Spec1_ConditionalRegistrationLiveInvalidationBlocked verifies that
// conditional registrations (#162 stamped, U9 P0-2 reroute, U12 LLM-trigger)
// reject with live_price_timing_invalidated when live exchange price has
// already breached tighter invalidation after prompt snapshot build.
func TestU15_Spec1_ConditionalRegistrationLiveInvalidationBlocked(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 20, 25, 0, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("stamped_162_live_invalidated_refused", func(t *testing.T) {
		// Stamped LONG: trigger=100, invalidation=99, live exchange crashed to 98.5 <= 99!
		at, ft := p02Trader(t, "u15-cond-162", true, st, 98.5)
		cand := kernel.CandidateCoin{
			Symbol:             "IGNUSDT",
			Direction:          "LONG",
			V7SignalID:         "ign-u15",
			V7SetupType:        "ignition_early_long",
			V7ExecutionTier:    "REVIEWABLE",
			V7ConditionalEntry: true,
			V7TriggerPrice:     100,
			V7Invalidation:     local.V7InvalidationRule{Price: 99},
			V7PriceContext:     &local.V7PriceContext{Last: 99.6},
		}
		d := &kernel.Decision{
			Symbol: "IGNUSDT", Action: "open_long", Leverage: 5, PositionSizeUSD: 30,
			Price: 100, StopLoss: 99, TakeProfit: 101.8, Confidence: 80,
			SelectedHunterV7SignalID: "ign-u15", HunterV7MinRR: 1.2, HunterV7MinStopPct: 0.5,
			HunterV7TriggerPrice: 100, HunterV7ConditionalEntry: true, HunterV7InvalidationPrice: 99,
		}
		ctx := &kernel.Context{CandidateCoins: []kernel.CandidateCoin{cand}}
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("live-invalidated #162 conditional must be refused, got act=%+v", act)
		}
		if act.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingInvalidated || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("want live_price_timing_invalidated 0 opens/pending, got code=%q opens=%d pending=%d err=%s",
				act.BlockedReasonCode, ft.opens, len(at.pendingConditionalEntries()), act.Error)
		}
	})

	t.Run("u12_llm_trigger_live_exchange_invalidated_after_prompt_refused", func(t *testing.T) {
		// Snapshot price was 101.0 (valid), trigger=100.0, inval=103.0, but live
		// exchange surged to 103.5 >= 103.0 during LLM inference!
		at, ft := p02Trader(t, "u15-cond-u12", true, st, 103.5)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			101.0,
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
			&kernel.DecisionTrigger{
				TriggerPrice:      100.0,
				RequiredClose:     "5m_or_15m_close_below_trigger",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_short",
			},
		)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("U12 conditional must refuse when live exchange breached invalidation, got act=%+v", act)
		}
		if act.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingInvalidated || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("want live_price_timing_invalidated 0 opens/pending, got code=%q opens=%d pending=%d err=%s",
				act.BlockedReasonCode, ft.opens, len(at.pendingConditionalEntries()), act.Error)
		}
	})
}

// TestU15_Spec4_FireTimeConsistencyMarketAndConditional tests the 4 fire-time
// consistency close-out gaps (Spec #4):
//  1. refreshHunterV7OpenPreflight fails closed when live orderbook/ticker quote is unavailable.
//  2. validateHunterV7LiveOpenGuard blocks tighter structural invalidation breach at live orderbook finalPrice.
//  3. validateHunterV7LiveOpenGuard enforces U10 effective band even when RequiredConfirms omits live_price_in_entry_zone.
//  4. executeHunterV7PendingEntry fails closed on firePrice==0 for U11 ladder_rebound_pullback (parity with U12b F7).
func TestU15_Spec4_FireTimeConsistencyMarketAndConditional(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 20, 25, 0, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("preflight_fails_closed_on_live_quote_unavailable", func(t *testing.T) {
		at, _ := p02Trader(t, "u15-ft-outage", false, st, 0.01770)
		ob := at.trader.(*p02OrderBookFake)
		ob.bookErr = fmt.Errorf("book down")
		at.trader = &u15QuoteOutageTrader{p02OrderBookFake: ob}
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01734, 0.01835)

		_, _, err := at.refreshHunterV7OpenPreflight(ctx, d, 0.01770, 0.01770, "long")
		if err == nil || !strings.Contains(err.Error(), store.V7BlockedReasonLivePriceTimingStale) {
			t.Fatalf("expected preflight fail-closed with %s, got %v", store.V7BlockedReasonLivePriceTimingStale, err)
		}
	})

	t.Run("live_open_guard_blocks_tighter_structural_invalidation_at_orderbook_price", func(t *testing.T) {
		at, _ := p02Trader(t, "u15-ft-inval", false, st, 0.01733)
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01730, 0.01835)
		// Remove live_price_in_entry_zone to isolate the invalidation check.
		ctx.CandidateCoins[0].V7RequiredConfirms = nil
		err := at.validateHunterV7LiveOpenGuard(ctx, d, "long", 0.01733, 0.01770)
		if err == nil || !strings.Contains(err.Error(), store.V7BlockedReasonLivePriceTimingInvalidated) {
			t.Fatalf("expected fire-time tighter invalidation block (%s), got %v", store.V7BlockedReasonLivePriceTimingInvalidated, err)
		}
	})

	t.Run("live_open_guard_enforces_u10_band_even_without_live_price_in_entry_zone_confirm", func(t *testing.T) {
		at, _ := p02Trader(t, "u15-ft-band", false, st, 0.01815)
		ctx, d := u15RealRun2CVCShape(0.01770, 0.01734, 0.01841)
		ctx.CandidateCoins[0].V7RequiredConfirms = nil // omit live_price_in_entry_zone
		err := at.validateHunterV7LiveOpenGuard(ctx, d, "long", 0.01815, 0.01770)
		if err == nil || !strings.Contains(err.Error(), store.V7BlockedReasonLivePriceTimingStale) {
			t.Fatalf("expected fire-time U10 band block (%s), got %v", store.V7BlockedReasonLivePriceTimingStale, err)
		}
	})

	t.Run("u11_pullback_zero_fire_price_fails_closed_parity_with_u12b_f7", func(t *testing.T) {
		at, ft := p02Trader(t, "u15-ft-u11-zero", true, st, 100.90)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.isRunning = true
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot { return nil }

		cand := kernel.CandidateCoin{
			Symbol:              "LABUSDT",
			Direction:           "SHORT",
			V7SignalID:          "sig-u15-u11-zero",
			V7SetupType:         string(local.V7SetupAltLadderShort),
			V7ExecutionTier:     "REVIEWABLE",
			V7ConditionalEntry:  true,
			V7ConditionalSource: store.LifecycleEntrySourceLadderReboundPullback,
			V7EntryZone:         local.V7PriceZone{Lower: 100.0, Upper: 102.0},
			V7Invalidation:      local.V7InvalidationRule{Price: 103.0},
		}
		d := kernel.Decision{
			Symbol: "LABUSDT", Action: "open_short", Leverage: 5, PositionSizeUSD: 50,
			Price: 100.0, StopLoss: 103.0, TakeProfit: 95.0, Confidence: 80,
			SelectedHunterV7SignalID: cand.V7SignalID,
			HunterV7ConditionalEntry: true, HunterV7ConditionalSource: store.LifecycleEntrySourceLadderReboundPullback,
		}
		p := &hunterV7PendingEntry{
			Decision:          d,
			Candidate:         cand,
			Side:              "short",
			Trigger:           100.0,
			Invalidation:      103.0,
			CreatedAt:         t0,
			ExpiresAt:         t0.Add(30 * time.Minute),
			ConditionalSource: store.LifecycleEntrySourceLadderReboundPullback,
			TriggerMode:       store.V7ConditionalModePullbackRejection,
			FiredBarClose:     0,
		}
		at.persistPendingEntry(p)
		at.executeHunterV7PendingEntry(p)
		if ft.opens != 0 {
			t.Fatalf("U11 pullback firePrice==0 must fail closed, got opens=%d", ft.opens)
		}
		cancelled, err := st.Decision().ListLifecycles("u15-ft-u11-zero", store.LifecycleStatusEntryCancelled)
		if err != nil || len(cancelled) != 1 || !strings.Contains(cancelled[0].Note, "missing live fire price") {
			t.Fatalf("expected cancelled lifecycle noting missing live fire price, got %+v err=%v", cancelled, err)
		}
	})
}
