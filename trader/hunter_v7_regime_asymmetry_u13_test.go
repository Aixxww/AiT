package trader

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U13 — Regime-direction asymmetry: counter-trend candidates may not open
// at market, regardless of tier (EXECUTABLE included).
// ============================================================================

func newU13TestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "u13_test.db"))
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// u13ExecutableLongCase builds a Run-2 CVCUSDT-shaped EXECUTABLE LONG candidate
// on range_expansion_event with configurable market regime, risk tags, stack,
// conditional stamp, and optional U12 LLM trigger.
func u13ExecutableLongCase(regime string, riskTags []string, stack string, stamped bool, trigger *kernel.DecisionTrigger) (*kernel.Context, *kernel.Decision) {
	zone := local.V7PriceZone{Lower: 99.0, Upper: 101.0}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", HasATR: true, ATRPct: 1.5, LastClose: 100.2, LastCloseTimeUnix: 1764289200,
	}
	tf5 := local.V7ExecutionTimeframeSummary{
		Timeframe: "5m", LastClose: 100.2, LastCloseTimeUnix: 1764289200,
	}
	cand := kernel.CandidateCoin{
		Symbol:              "CVCUSDT",
		Direction:           "LONG",
		V7SignalID:          "sig-u13-cvc",
		V7SetupType:         string(local.V7SetupRangeExpansion),
		V7SignalClass:       store.V7ClassImpulse,
		V7Stack:             stack,
		V7MarketRegime:      regime,
		V7ExecutionTier:     "EXECUTABLE",
		V7TierReason:        "range_expansion_ready_confirmed_continuation",
		V7ConditionalEntry:  stamped,
		V7TriggerPrice:      0,
		V7Confidence:        "B",
		V7LiquidityScore:    90,
		V7EntryZone:         zone,
		V7Invalidation:      local.V7InvalidationRule{Price: 97.5, Reason: "structural_stop"},
		V7Targets:           []local.V7Target{{Price: 106.5}, {Price: 108.0}},
		V7TP0Price:          103.0,
		V7TP1Price:          106.5,
		V7TP2Price:          108.0,
		V7RequiredConfirms:  []string{"live_price_in_entry_zone", "taker_flow_not_flipping_against_direction"},
		V7ReasonCodes:       []string{"range_expansion_event", "flow_taker_buy_strong"},
		V7RiskTags:          append([]string(nil), riskTags...),
		V7PriceContext:      &local.V7PriceContext{Last: 100.7, Change1h: 2.0, Change4h: 3.5},
		V7DerivativesCtx:    &local.V7DerivativesContext{TakerBuy15m: 0.62, OIChange1h: 2.0, OIChange4h: 4.0},
		V7ExecutionContext:  &local.V7ExecutionContext{DataQuality: "complete_for_execution", Timeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15}},
		V7ConfirmTimeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		V7ConfirmSummary:    &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
	}
	if stamped {
		cand.V7TriggerPrice = 101.0
	}
	dec := &kernel.Decision{
		Symbol:                    "CVCUSDT",
		Action:                    "open_long",
		Leverage:                  10,
		PositionSizeUSD:           50,
		Price:                     100.7,
		StopLoss:                  97.5,
		TakeProfit:                106.5,
		Confidence:                82,
		SelectedHunterV7SignalID:  cand.V7SignalID,
		SelectedHunterV7Setup:     cand.V7SetupType,
		SelectedHunterV7Tier:      "EXECUTABLE",
		HunterV7ConditionalEntry:  stamped,
		HunterV7TriggerPrice:      cand.V7TriggerPrice,
		HunterV7InvalidationPrice: 97.5,
		HunterV7TP0Price:          103.0,
		HunterV7TP1Price:          106.5,
		Trigger:                   trigger,
	}
	if stamped || trigger != nil {
		dec.Price = 101.0
	}
	return &kernel.Context{CallCount: 58, CandidateCoins: []kernel.CandidateCoin{cand}}, dec
}

func u13ExecutableShortCase(regime string, riskTags []string) (*kernel.Context, *kernel.Decision) {
	zone := local.V7PriceZone{Lower: 99.0, Upper: 101.0}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", HasATR: true, ATRPct: 1.5, LastClose: 100.4, LastCloseTimeUnix: 1764289200,
	}
	cand := kernel.CandidateCoin{
		Symbol:              "SHRTUSDT",
		Direction:           "SHORT",
		V7SignalID:          "sig-u13-shrt",
		V7SetupType:         string(local.V7SetupRangeExpansion),
		V7SignalClass:       store.V7ClassImpulse,
		V7MarketRegime:      regime,
		V7ExecutionTier:     "EXECUTABLE",
		V7TierReason:        "range_expansion_ready_confirmed_continuation",
		V7Confidence:        "B",
		V7LiquidityScore:    90,
		V7EntryZone:         zone,
		V7Invalidation:      local.V7InvalidationRule{Price: 102.8, Reason: "structural_stop"},
		V7Targets:           []local.V7Target{{Price: 95.0}},
		V7TP0Price:          98.0,
		V7TP1Price:          95.0,
		V7RequiredConfirms:  []string{"live_price_in_entry_zone"},
		V7ReasonCodes:       []string{"range_expansion_event"},
		V7RiskTags:          append([]string(nil), riskTags...),
		V7PriceContext:      &local.V7PriceContext{Last: 100.4},
		V7DerivativesCtx:    &local.V7DerivativesContext{TakerBuy15m: 0.38},
		V7ExecutionContext:  &local.V7ExecutionContext{DataQuality: "complete_for_execution", Timeframes: map[string]local.V7ExecutionTimeframeSummary{"15m": tf15}},
		V7ConfirmTimeframes: map[string]local.V7ExecutionTimeframeSummary{"15m": tf15},
		V7ConfirmSummary:    &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
	}
	dec := &kernel.Decision{
		Symbol:                    "SHRTUSDT",
		Action:                    "open_short",
		Leverage:                  10,
		PositionSizeUSD:           50,
		Price:                     100.4,
		StopLoss:                  102.8,
		TakeProfit:                95.0,
		Confidence:                82,
		SelectedHunterV7SignalID:  cand.V7SignalID,
		SelectedHunterV7Setup:     cand.V7SetupType,
		SelectedHunterV7Tier:      "EXECUTABLE",
		HunterV7InvalidationPrice: 102.8,
		HunterV7TP0Price:          98.0,
		HunterV7TP1Price:          95.0,
	}
	return &kernel.Context{CallCount: 59, CandidateCoins: []kernel.CandidateCoin{cand}}, dec
}

func TestU13_CounterTrendExecutableDirectMarketOpenBlocked(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 4, 25, 0, 0, time.UTC)

	for _, condEnabled := range []bool{false, true} {
		name := "conditional_disabled"
		if condEnabled {
			name = "conditional_enabled"
		}
		t.Run("long_in_trend_down_"+name, func(t *testing.T) {
			st := newU13TestStore(t)
			at, ft := p02Trader(t, "u13-ct-long-"+name, condEnabled, st, 100.2)
			at.cycleNumber = 58
			at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
			ctx, d := u13ExecutableLongCase(string(local.V7RegimeTrendDown), []string{store.V7RiskTagRegimeAgainstDirection}, "", false, nil)

			act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
			rec := &store.DecisionRecord{}
			if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); ok {
				t.Fatalf("expected counter-trend EXECUTABLE direct market open to be blocked, got ok=true act=%+v", act)
			}
			if ft.opens != 0 {
				t.Fatalf("must NOT open at market: opens=%d", ft.opens)
			}
			if len(at.pendingConditionalEntries()) != 0 {
				t.Fatalf("direct market open without trigger must NOT auto-register pending entry: pending=%d", len(at.pendingConditionalEntries()))
			}
			if act.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
				t.Fatalf("BlockedReasonCode = %q, want %q", act.BlockedReasonCode, store.V7BlockedReasonCounterTrendMarketOpenForbidden)
			}
			if !strings.Contains(act.Error, store.V7BlockedReasonCounterTrendMarketOpenForbidden) {
				t.Fatalf("act.Error = %q, want %q", act.Error, store.V7BlockedReasonCounterTrendMarketOpenForbidden)
			}
			verdicts, err := st.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(58)
			if err != nil {
				t.Fatalf("QueryRegimeVetoVerdictsByCycle: %v", err)
			}
			if len(verdicts) != 1 || verdicts[0].Stage != store.V7RegimeVetoStageExecutionGuard ||
				verdicts[0].Reason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
				verdicts[0].Symbol != "CVCUSDT" || verdicts[0].ExecutionTier != "EXECUTABLE" {
				t.Fatalf("unexpected persisted veto verdicts: %+v", verdicts)
			}
		})
	}

	t.Run("short_in_trend_up_blocked", func(t *testing.T) {
		st := newU13TestStore(t)
		at, ft := p02Trader(t, "u13-ct-short", false, st, 100.4)
		at.cycleNumber = 59
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u13ExecutableShortCase(string(local.V7RegimeTrendUp), []string{store.V7RiskTagRegimeAgainstDirection})

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		rec := &store.DecisionRecord{}
		if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); ok {
			t.Fatalf("expected counter-trend SHORT direct market open to be blocked")
		}
		if ft.opens != 0 || act.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d blocked=%q err=%q", ft.opens, act.BlockedReasonCode, act.Error)
		}
	})

	t.Run("defense_in_depth_executeDecisionWithRecord_blocks_direct_market_open", func(t *testing.T) {
		st := newU13TestStore(t)
		at, ft := p02Trader(t, "u13-did", false, st, 100.2)
		at.cycleNumber = 60
		ctx, d := u13ExecutableLongCase(string(local.V7RegimeTrendDown), []string{store.V7RiskTagRegimeAgainstDirection}, "", false, nil)

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		err := at.executeDecisionWithRecord(ctx, d, &act)
		if err == nil || !strings.Contains(err.Error(), store.V7BlockedReasonCounterTrendMarketOpenForbidden) {
			t.Fatalf("expected defense-in-depth counter_trend_market_open_forbidden error, got %v", err)
		}
		if ft.opens != 0 || act.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d blocked=%q", ft.opens, act.BlockedReasonCode)
		}
		verdicts, qErr := st.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(60)
		if qErr != nil || len(verdicts) != 1 || verdicts[0].Stage != store.V7RegimeVetoStageExecutionOrder {
			t.Fatalf("expected 1 execution_order veto verdict, got %+v err=%v", verdicts, qErr)
		}
	})

	t.Run("spoofed_decision_conditional_flag_on_non_stamped_candidate_still_blocked", func(t *testing.T) {
		st := newU13TestStore(t)
		at, ft := p02Trader(t, "u13-spoof", true, st, 100.2)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u13ExecutableLongCase(string(local.V7RegimeTrendDown), []string{store.V7RiskTagRegimeAgainstDirection}, "", false, nil)
		d.HunterV7ConditionalEntry = true // candidate.V7ConditionalEntry is false!

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		rec := &store.DecisionRecord{}
		if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); ok {
			t.Fatalf("spoofed decision conditional flag must NOT bypass U13 guard")
		}
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 || act.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d pending=%d blocked=%q", ft.opens, len(at.pendingConditionalEntries()), act.BlockedReasonCode)
		}
	})
}

func TestU13_CounterTrendExecutableViaConditionalPaths(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 4, 25, 0, 0, time.UTC)

	t.Run("u12_llm_trigger_enabled_registers_and_fires_through_full_guard", func(t *testing.T) {
		st := newU13TestStore(t)
		firePx := 101.0 // at rawUpper (inside zone [99, 101], 0% drift from trigger 101.0)
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u13-u12-en", true, st, firePx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u13ExecutableLongCase(
			string(local.V7RegimeTrendDown),
			[]string{store.V7RiskTagRegimeAgainstDirection},
			"",
			false,
			&kernel.DecisionTrigger{
				TriggerPrice:      101.0, // at rawUpper (valid Situation (a) edge; live=100.2 <= 101.0)
				RequiredClose:     "5m_or_15m_close_above_trigger",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_long",
			},
		)

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		rec := &store.DecisionRecord{}
		if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); !ok {
			t.Fatalf("expected U12 conditional registration on counter-trend EXECUTABLE, got act=%+v log=%v", act, rec.ExecutionLog)
		}
		if ft.opens != 0 {
			t.Fatalf("conditional registration must NOT market-open: opens=%d", ft.opens)
		}
		if !act.ConditionalPending || act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerConditional {
			t.Fatalf("unexpected registration action: %+v", act)
		}
		if len(at.pendingConditionalEntries()) != 1 {
			t.Fatalf("expected 1 pending entry, got %d", len(at.pendingConditionalEntries()))
		}

		// Now simulate a completed 5m candle closing through trigger 101.0: conditional fire must execute!
		tFire := t0.Add(5 * time.Minute)
		at.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				u11Bar(t0.Add(30*time.Second), time.Minute, 100.5, 101.2, 100.4, firePx),
				u11Bar(t0.Add(2*time.Minute), time.Minute, 100.8, 101.1, 100.5, 100.9),
				u11Bar(t0.Add(3*time.Minute), time.Minute, 100.9, 101.15, 100.6, 101.0),
				u11Bar(t0.Add(4*time.Minute), time.Minute, 101.0, 101.2, 100.7, firePx),
			}
		}
		at.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{
				u11Bar(t0, 5*time.Minute, 100.5, 101.2, 100.4, firePx),
			}
		}
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "CVCUSDT", Price: firePx, Timestamp: time.Now()}
		}
		at.isRunning = true
		at.checkHunterV7ConditionalEntries(tFire)
		if ft.opens != 1 {
			t.Fatalf("expected firing conditional entry on counter-trend candidate to execute (opens=1), got opens=%d", ft.opens)
		}
		if len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("expected 0 pending entries after fire, got %d", len(at.pendingConditionalEntries()))
		}
	})

	t.Run("u12_llm_trigger_disabled_fails_closed_with_u13_reason", func(t *testing.T) {
		st := newU13TestStore(t)
		at, ft := p02Trader(t, "u13-u12-dis", false, st, 100.2)
		at.cycleNumber = 61
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u13ExecutableLongCase(
			string(local.V7RegimeTrendDown),
			[]string{store.V7RiskTagRegimeAgainstDirection},
			"",
			false,
			&kernel.DecisionTrigger{
				TriggerPrice:      101.0,
				RequiredClose:     "5m_or_15m_close_above_trigger",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_long",
			},
		)

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		rec := &store.DecisionRecord{}
		if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); ok {
			t.Fatalf("expected disabled conditional entry on counter-trend candidate to fail closed")
		}
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("must fail closed with 0 opens and 0 pending: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		if act.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("BlockedReasonCode = %q, want %q", act.BlockedReasonCode, store.V7BlockedReasonCounterTrendMarketOpenForbidden)
		}
		verdicts, err := st.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(61)
		if err != nil || len(verdicts) != 1 || verdicts[0].Reason != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("expected 1 persisted veto verdict, got %+v err=%v", verdicts, err)
		}
	})

	t.Run("stamped_162_conditional_enabled_registers_and_disabled_fails_closed", func(t *testing.T) {
		// Enabled -> registers pending entry, 0 market opens.
		stOn := newU13TestStore(t)
		atOn, ftOn := p02Trader(t, "u13-162-on", true, stOn, 100.2)
		atOn.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxOn, dOn := u13ExecutableLongCase(string(local.V7RegimeTrendDown), []string{store.V7RiskTagRegimeAgainstDirection}, "", true, nil)
		actOn := store.DecisionAction{Action: dOn.Action, Symbol: dOn.Symbol}
		if ok := atOn.runGuardedDecision(ctxOn, dOn, &actOn, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected stamped conditional registration to succeed when enabled, got %+v", actOn)
		}
		if ftOn.opens != 0 || !actOn.ConditionalPending || len(atOn.pendingConditionalEntries()) != 1 {
			t.Fatalf("opens=%d pending=%d act=%+v", ftOn.opens, len(atOn.pendingConditionalEntries()), actOn)
		}

		// Disabled -> fail-closed with counter_trend_market_open_forbidden.
		stOff := newU13TestStore(t)
		atOff, ftOff := p02Trader(t, "u13-162-off", false, stOff, 100.2)
		atOff.cycleNumber = 62
		atOff.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxOff, dOff := u13ExecutableLongCase(string(local.V7RegimeTrendDown), []string{store.V7RiskTagRegimeAgainstDirection}, "", true, nil)
		actOff := store.DecisionAction{Action: dOff.Action, Symbol: dOff.Symbol}
		if ok := atOff.runGuardedDecision(ctxOff, dOff, &actOff, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("expected stamped conditional to fail closed when disabled")
		}
		if ftOff.opens != 0 || len(atOff.pendingConditionalEntries()) != 0 ||
			actOff.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d pending=%d blocked=%q err=%q", ftOff.opens, len(atOff.pendingConditionalEntries()), actOff.BlockedReasonCode, actOff.Error)
		}
		verdicts, err := stOff.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(62)
		if err != nil || len(verdicts) != 1 {
			t.Fatalf("expected 1 persisted veto verdict for disabled stamped path, got %+v err=%v", verdicts, err)
		}
	})

	t.Run("u9_p02_reroute_enabled_registers_and_disabled_fails_closed", func(t *testing.T) {
		buildRerouteCase := func() (*kernel.Context, *kernel.Decision) {
			ctx, d := u13ExecutableLongCase(string(local.V7RegimeTrendDown), []string{store.V7RiskTagRegimeAgainstDirection}, "", false, nil)
			c := &ctx.CandidateCoins[0]
			c.V7RequiredConfirms = []string{"live_price_in_entry_zone", "5m_or_15m_close_above_trigger"}
			c.V7ConfirmSummary = &local.V7ConfirmationSummary{
				PassedHard:    true,
				PassedReview:  false,
				MissingReview: []local.V7ConfirmationCheck{{Code: "5m_or_15m_close_above_trigger", Passed: false}},
			}
			return ctx, d
		}

		// Enabled -> reroutes into conditional entry!
		stOn := newU13TestStore(t)
		atOn, ftOn := p02Trader(t, "u13-u9-on", true, stOn, 100.2)
		atOn.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxOn, dOn := buildRerouteCase()
		actOn := store.DecisionAction{Action: dOn.Action, Symbol: dOn.Symbol}
		if ok := atOn.runGuardedDecision(ctxOn, dOn, &actOn, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected U9 P0-2 reroute to succeed when enabled, got %+v", actOn)
		}
		if ftOn.opens != 0 || !actOn.ConditionalPending || actOn.BlockedReasonCode != store.V7BlockedReasonReroutedConditionalEntry {
			t.Fatalf("opens=%d act=%+v", ftOn.opens, actOn)
		}

		// Disabled -> fail-closed with counter_trend_market_open_forbidden!
		stOff := newU13TestStore(t)
		atOff, ftOff := p02Trader(t, "u13-u9-off", false, stOff, 100.2)
		atOff.cycleNumber = 63
		atOff.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxOff, dOff := buildRerouteCase()
		actOff := store.DecisionAction{Action: dOff.Action, Symbol: dOff.Symbol}
		if ok := atOff.runGuardedDecision(ctxOff, dOff, &actOff, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("expected U9 P0-2 reroute on counter-trend candidate to fail closed when disabled")
		}
		if ftOff.opens != 0 || len(atOff.pendingConditionalEntries()) != 0 ||
			actOff.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d pending=%d blocked=%q err=%q", ftOff.opens, len(atOff.pendingConditionalEntries()), actOff.BlockedReasonCode, actOff.Error)
		}
		verdicts, err := stOff.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(63)
		if err != nil || len(verdicts) != 1 {
			t.Fatalf("expected 1 persisted veto verdict for disabled U9 reroute, got %+v err=%v", verdicts, err)
		}
	})

	t.Run("u11_pullback_mode_enabled_registers_and_disabled_fails_closed", func(t *testing.T) {
		buildPullbackCase := func() (*kernel.Context, *kernel.Decision) {
			ctx, d := u12NonStampedShortCase(
				99.5, // overshot below rawLower 100.0 within U10 band
				[]local.V7ConfirmationCheck{
					{Code: "live_price_in_entry_zone", Passed: false},
					{Code: "5m_or_15m_close_below_trigger", Passed: false},
				},
				nil,
			)
			c := &ctx.CandidateCoins[0]
			c.V7MarketRegime = string(local.V7RegimeTrendUp)
			c.V7RiskTags = []string{store.V7RiskTagRegimeAgainstDirection}
			c.V7ConditionalEntry = true
			c.V7ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
			c.V7TriggerPrice = 100.0
			d.HunterV7ConditionalEntry = true
			d.HunterV7ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
			d.HunterV7TriggerPrice = 100.0
			return ctx, d
		}

		// Enabled -> registers U11 pullback pending entry.
		stOn := newU13TestStore(t)
		atOn, ftOn := p02Trader(t, "u13-u11-on", true, stOn, 99.5)
		atOn.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxOn, dOn := buildPullbackCase()
		actOn := store.DecisionAction{Action: dOn.Action, Symbol: dOn.Symbol}
		if ok := atOn.runGuardedDecision(ctxOn, dOn, &actOn, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected U11 pullback registration on counter-trend candidate when enabled, got %+v", actOn)
		}
		if ftOn.opens != 0 || !actOn.ConditionalPending || actOn.BlockedReasonCode != store.V7BlockedReasonLadderReboundConditional {
			t.Fatalf("opens=%d act=%+v", ftOn.opens, actOn)
		}

		// Disabled -> fail-closed with counter_trend_market_open_forbidden.
		stOff := newU13TestStore(t)
		atOff, ftOff := p02Trader(t, "u13-u11-off", false, stOff, 99.5)
		atOff.cycleNumber = 64
		atOff.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxOff, dOff := buildPullbackCase()
		actOff := store.DecisionAction{Action: dOff.Action, Symbol: dOff.Symbol}
		if ok := atOff.runGuardedDecision(ctxOff, dOff, &actOff, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("expected U11 pullback on counter-trend candidate to fail closed when disabled")
		}
		if ftOff.opens != 0 || len(atOff.pendingConditionalEntries()) != 0 ||
			actOff.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d pending=%d blocked=%q err=%q", ftOff.opens, len(atOff.pendingConditionalEntries()), actOff.BlockedReasonCode, actOff.Error)
		}
	})
}

func TestU13_TrendAlignedNeutralAndAbsentMarkerUnchanged(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 4, 25, 0, 0, time.UTC)

	cases := []struct {
		name      string
		buildCase func() (*kernel.Context, *kernel.Decision)
		price     float64
	}{
		{
			name: "trend_aligned_long_in_trend_up",
			buildCase: func() (*kernel.Context, *kernel.Decision) {
				return u13ExecutableLongCase(string(local.V7RegimeTrendUp), nil, "", false, nil)
			},
			price: 100.7,
		},
		{
			name: "trend_aligned_short_in_trend_down",
			buildCase: func() (*kernel.Context, *kernel.Decision) {
				return u13ExecutableShortCase(string(local.V7RegimeTrendDown), nil)
			},
			price: 100.4,
		},
		{
			name: "regime_neutral_long_in_range",
			buildCase: func() (*kernel.Context, *kernel.Decision) {
				return u13ExecutableLongCase(string(local.V7RegimeRange), nil, "", false, nil)
			},
			price: 100.7,
		},
		{
			name: "absent_marker_empty_regime_treated_as_non_counter_trend",
			buildCase: func() (*kernel.Context, *kernel.Decision) {
				return u13ExecutableLongCase("", nil, "", false, nil)
			},
			price: 100.7,
		},
		{
			name: "t2_stack_without_marker_treated_as_non_counter_trend",
			buildCase: func() (*kernel.Context, *kernel.Decision) {
				return u13ExecutableLongCase(string(local.V7RegimeTrendDown), []string{"t2_triggered"}, local.V7StackT2, false, nil)
			},
			price: 100.7,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubCoinAnkMarketTransport(t, tc.price)
			st := newU13TestStore(t)
			at, ft := p02Trader(t, "u13-"+tc.name, false, st, tc.price)
			at.cycleNumber = 70
			at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
			ctx, d := tc.buildCase()

			act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
			rec := &store.DecisionRecord{}
			if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); !ok {
				t.Fatalf("expected direct market open to succeed unchanged, got act=%+v log=%v", act, rec.ExecutionLog)
			}
			if ft.opens != 1 {
				t.Fatalf("expected 1 market open, got %d", ft.opens)
			}
			if act.BlockedReasonCode != "" {
				t.Fatalf("unexpected BlockedReasonCode = %q", act.BlockedReasonCode)
			}
			verdicts, err := st.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(70)
			if err != nil || len(verdicts) != 0 {
				t.Fatalf("expected 0 regime veto verdicts for non-CT open, got %+v err=%v", verdicts, err)
			}
		})
	}
}
