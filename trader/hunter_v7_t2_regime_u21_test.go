package trader

import (
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U21 — T2 counter-trend candidates flow through U13 veto & exemptions
// ============================================================================

func u21T2TraderCase(t *testing.T, symbol, setup, direction, status, lifecycle string, regime local.V7MarketRegime, trigger *kernel.DecisionTrigger) (*kernel.Context, *kernel.Decision) {
	t.Helper()
	entry, stop, tp1, tp2 := 100.0, 97.5, 105.5, 108.0
	action := "open_long"
	if direction == "SHORT" {
		stop, tp1, tp2 = 102.5, 94.5, 92.0
		action = "open_short"
	}

	t2 := &local.V7T2Signal{
		Symbol:    symbol,
		SetupType: setup,
		Direction: direction,
		Status:    status,
		Score:     88,
		Trigger:   entry,
		Entry:     entry,
		Stop:      stop,
		Target1:   tp1,
		Target2:   tp2,
		ATR15mPct: 1.5,
		Reasons:   []string{"t2_u21_trader_fixture"},
	}
	sig := t2.ToV7SignalOutputWithLifecycle(regime, lifecycle)
	sig.SignalID = "u21|" + symbol + "|" + direction + "|" + setup
	sig.LiquidityScore = 90
	sig.QuoteVolume24h = 50_000_000
	sig.PriceCtx = &local.V7PriceContext{Last: entry, Change1h: 1.2, Change4h: 2.0}
	sig.DerivativesCtx = &local.V7DerivativesContext{TakerBuy15m: 0.60, OIChange1h: 2.0, OIChange4h: 4.0}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", HasATR: true, ATRPct: 1.5, LastClose: entry, LastCloseTimeUnix: 1764289200,
	}
	tf5 := local.V7ExecutionTimeframeSummary{
		Timeframe: "5m", LastClose: entry, LastCloseTimeUnix: 1764289200,
	}
	sig.ExecutionContext = &local.V7ExecutionContext{
		DataQuality: "complete_for_execution",
		Timeframes:  map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
	}
	sig.ConfirmTimeframes = map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15}

	geom := kernel.HunterV7ExecutionGeometry{
		MinRR:                     1.2,
		MinSLMovePct:              2.0,
		MaxTPMovePct:              6.0,
		T2MinRR:                   1.2,
		T2MinSLMovePct:            1.0,
		ConditionalEntryEnabled:   true,
	}
	cands := kernel.AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", geom)
	if len(cands) != 1 {
		t.Fatalf("AssembleHunterV7CandidateCoins returned %d candidates, want 1", len(cands))
	}
	cand := cands[0]
	if cand.V7ExecutionTier != "REVIEWABLE" {
		t.Fatalf("fixture sanity: %s %s %s tier=%q (%s), want REVIEWABLE",
			symbol, setup, lifecycle, cand.V7ExecutionTier, cand.V7TierReason)
	}

	dec := &kernel.Decision{
		Symbol:                    symbol,
		Action:                    action,
		Leverage:                  10,
		PositionSizeUSD:           50,
		Price:                     entry,
		StopLoss:                  stop,
		TakeProfit:                tp1,
		Confidence:                82,
		SelectedHunterV7SignalID:  cand.V7SignalID,
		SelectedHunterV7Setup:     cand.V7SetupType,
		SelectedHunterV7Tier:      cand.V7ExecutionTier,
		HunterV7ConditionalEntry:  cand.V7ConditionalEntry,
		HunterV7TriggerPrice:      cand.V7TriggerPrice,
		HunterV7InvalidationPrice: stop,
		HunterV7TP1Price:          tp1,
		Trigger:                   trigger,
	}
	return &kernel.Context{CallCount: 81, CandidateCoins: []kernel.CandidateCoin{cand}}, dec
}

// TestU21_StampedT2CounterTrendDirectMarketOpenBlocked verifies that T2 signals
// stamped by ToV7SignalOutputWithLifecycle (TRIGGERED & ARMED, LONG in trend_down
// and SHORT in trend_up) are vetoed on direct market open by the existing U13
// guard with counter_trend_market_open_forbidden and persisted verdict records.
func TestU21_StampedT2CounterTrendDirectMarketOpenBlocked(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)

	cases := []struct {
		name      string
		symbol    string
		setup     string
		dir       string
		status    string
		lifecycle string
		regime    local.V7MarketRegime
	}{
		{"t2_ignition_triggered_long_trend_down", "THEUSDT", "ignition_early_long", "LONG", "WATCH", "TRIGGERED", local.V7RegimeTrendDown},
		{"t2_momentum_triggered_long_trend_down", "LABUSDT", "momentum_continuation_long", "LONG", "WATCH", "TRIGGERED", local.V7RegimeTrendDown},
		{"t2_momentum_armed_long_trend_down", "ELSAUSDT", "momentum_continuation_long", "LONG", "ARMED", "ARMED", local.V7RegimeTrendDown},
		{"t2_momentum_triggered_short_trend_up", "BLURUSDT", "momentum_continuation_short", "SHORT", "WATCH", "TRIGGERED", local.V7RegimeTrendUp},
	}

	for _, tc := range cases {
		for _, condEnabled := range []bool{false, true} {
			sub := tc.name + "_cond_off"
			if condEnabled {
				sub = tc.name + "_cond_on"
			}
			t.Run(sub, func(t *testing.T) {
				stubCoinAnkMarketTransport(t, 100.0)
				st := newU13TestStore(t)
				at, ft := p02Trader(t, "u21-"+sub, condEnabled, st, 100.0)
				at.cycleNumber = 81
				at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

				ctx, d := u21T2TraderCase(t, tc.symbol, tc.setup, tc.dir, tc.status, tc.lifecycle, tc.regime, nil)
				act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
				rec := &store.DecisionRecord{}
				if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); ok {
					t.Fatalf("expected direct market open on stamped T2 counter-trend candidate to be vetoed, got ok=true")
				}
				if ft.opens != 0 {
					t.Fatalf("expected 0 market opens, got %d", ft.opens)
				}
				if act.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
					t.Fatalf("BlockedReasonCode = %q, want %q (err=%q)",
						act.BlockedReasonCode, store.V7BlockedReasonCounterTrendMarketOpenForbidden, act.Error)
				}
				if !strings.Contains(act.Error, store.V7RiskTagRegimeAgainstDirection) ||
					!strings.Contains(act.Error, store.V7BlockedReasonCounterTrendMarketOpenForbidden) {
					t.Fatalf("unexpected error text: %q", act.Error)
				}
				verdicts, err := st.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(81)
				if err != nil || len(verdicts) != 1 {
					t.Fatalf("expected 1 persisted execution_guard veto verdict, got %+v err=%v", verdicts, err)
				}
				if verdicts[0].Stack != local.V7StackT2 ||
					verdicts[0].Stage != store.V7RegimeVetoStageExecutionGuard ||
					verdicts[0].Reason != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
					t.Fatalf("unexpected persisted T2 veto verdict: %+v", verdicts[0])
				}
			})
		}
	}
}

// TestU21_StampedT2DualConditionalMarkExemptionParity verifies that stamped T2
// counter-trend candidates behave identically to native on conditional exemptions:
//   - Dual conditional marks (decision.HunterV7ConditionalEntry && candidate.V7ConditionalEntry)
//     on a T2 WATCH passthrough candidate: exempt from market-open veto -> registers
//     pending conditional entry when enabled, fails closed with counter_trend_market_open_forbidden when disabled.
//   - Spoofed decision.HunterV7ConditionalEntry=true on a non-stamped T2 TRIGGERED
//     candidate (candidate.V7ConditionalEntry=false) is NOT exempt and is blocked by U13 guard.
//   - U12 LLM-trigger conditional expression on a stamped T2 TRIGGERED candidate
//     registers when enabled, passes fire-time guard (fromConditionalFire=true), and
//     fails closed with counter_trend_market_open_forbidden when disabled.
func TestU21_StampedT2DualConditionalMarkExemptionParity(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)

	t.Run("dual_conditional_marks_watch_passthrough_enabled_and_disabled", func(t *testing.T) {
		stubCoinAnkMarketTransport(t, 100.0)
		// Enabled: registers pending conditional entry (0 market opens, 0 veto verdicts).
		stOn := newU13TestStore(t)
		atOn, ftOn := p02Trader(t, "u21-dual-on", true, stOn, 99.6)
		atOn.cycleNumber = 82
		atOn.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

		ctxOn, dOn := u21T2TraderCase(t, "PONSUSDT", "ignition_early_long", "LONG", "WATCH", "WATCH", local.V7RegimeTrendDown, nil)
		if !ctxOn.CandidateCoins[0].V7ConditionalEntry || !dOn.HunterV7ConditionalEntry {
			t.Fatalf("expected dual conditional marks on T2 WATCH passthrough, got cand=%v dec=%v",
				ctxOn.CandidateCoins[0].V7ConditionalEntry, dOn.HunterV7ConditionalEntry)
		}
		// Direct U13 guard call must exempt when BOTH conditional marks are set.
		if outcome := atOn.evaluateHunterV7ExecutionGuard(ctxOn, dOn); outcome.Err != nil {
			t.Fatalf("dual-marked T2 conditional candidate should pass guard exemption, got err=%v", outcome.Err)
		}
		actOn := store.DecisionAction{Action: dOn.Action, Symbol: dOn.Symbol}
		if ok := atOn.runGuardedDecision(ctxOn, dOn, &actOn, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected dual-marked T2 conditional registration to succeed, got act=%+v", actOn)
		}
		if ftOn.opens != 0 || len(atOn.pendingConditionalEntries()) != 1 {
			t.Fatalf("expected 0 market opens and 1 pending entry, got opens=%d pending=%d",
				ftOn.opens, len(atOn.pendingConditionalEntries()))
		}
		if verdicts, _ := stOn.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(82); len(verdicts) != 0 {
			t.Fatalf("expected 0 veto verdicts when conditional enabled, got %+v", verdicts)
		}

		// Disabled: fails closed with counter_trend_market_open_forbidden + persisted verdict.
		stOff := newU13TestStore(t)
		atOff, ftOff := p02Trader(t, "u21-dual-off", false, stOff, 99.6)
		atOff.cycleNumber = 83
		atOff.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

		ctxOff, dOff := u21T2TraderCase(t, "PONSUSDT", "ignition_early_long", "LONG", "WATCH", "WATCH", local.V7RegimeTrendDown, nil)
		actOff := store.DecisionAction{Action: dOff.Action, Symbol: dOff.Symbol}
		if ok := atOff.runGuardedDecision(ctxOff, dOff, &actOff, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("expected stamped T2 conditional candidate to fail closed when conditional disabled")
		}
		if ftOff.opens != 0 || len(atOff.pendingConditionalEntries()) != 0 ||
			actOff.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d pending=%d blocked=%q err=%q",
				ftOff.opens, len(atOff.pendingConditionalEntries()), actOff.BlockedReasonCode, actOff.Error)
		}
		if verdicts, _ := stOff.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(83); len(verdicts) != 1 {
			t.Fatalf("expected 1 persisted veto verdict when conditional disabled, got %+v", verdicts)
		}
	})

	t.Run("spoofed_decision_conditional_flag_on_non_stamped_t2_blocked", func(t *testing.T) {
		stubCoinAnkMarketTransport(t, 100.0)
		st := newU13TestStore(t)
		at, _ := p02Trader(t, "u21-spoof", true, st, 100.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

		ctx, d := u21T2TraderCase(t, "THEUSDT", "ignition_early_long", "LONG", "WATCH", "TRIGGERED", local.V7RegimeTrendDown, nil)
		if ctx.CandidateCoins[0].V7ConditionalEntry {
			t.Fatal("fixture sanity: TRIGGERED candidate must not be conditional-stamped")
		}
		// Spoof decision flag without candidate.V7ConditionalEntry.
		d.HunterV7ConditionalEntry = true
		outcome := at.evaluateHunterV7ExecutionGuard(ctx, d)
		if outcome.Err == nil || outcome.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("spoofed decision.HunterV7ConditionalEntry must NOT bypass U13 veto; got err=%v code=%q",
				outcome.Err, outcome.BlockedReasonCode)
		}
	})

	t.Run("u12_llm_trigger_on_stamped_t2_registers_fires_and_disabled_vetoes", func(t *testing.T) {
		stubCoinAnkMarketTransport(t, 100.0)
		trig := &kernel.DecisionTrigger{
			RequiredClose:     "5m_or_15m_close_above_trigger",
			TriggerPrice:      100.4,
			ExpiresInBars:     3,
			ActionIfTriggered: "open_long",
		}

		stOn := newU13TestStore(t)
		atOn, ftOn := p02Trader(t, "u21-u12-on", true, stOn, 100.0)
		atOn.cycleNumber = 84
		atOn.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

		ctxOn, dOn := u21T2TraderCase(t, "HAEDALUSDT", "ignition_early_long", "LONG", "WATCH", "TRIGGERED", local.V7RegimeTrendDown, trig)
		dOn.Price = 100.4
		actOn := store.DecisionAction{Action: dOn.Action, Symbol: dOn.Symbol}
		if ok := atOn.runGuardedDecision(ctxOn, dOn, &actOn, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected U12 LLM-trigger on stamped T2 counter-trend candidate to register, got act=%+v", actOn)
		}
		if ftOn.opens != 0 || len(atOn.pendingConditionalEntries()) != 1 {
			t.Fatalf("expected 0 market opens and 1 pending conditional, got opens=%d pending=%d",
				ftOn.opens, len(atOn.pendingConditionalEntries()))
		}
		// Fire-time guard (fromConditionalFire=true) must allow execution at trigger price.
		if err := atOn.validateHunterV7ExecutionGuardAtFirePrice(ctxOn, dOn, 100.4); err != nil {
			t.Fatalf("fire-time guard must allow firing U12 conditional on stamped T2 candidate, got %v", err)
		}

		// Disabled: fails closed with counter_trend_market_open_forbidden.
		stOff := newU13TestStore(t)
		atOff, ftOff := p02Trader(t, "u21-u12-off", false, stOff, 100.0)
		atOff.cycleNumber = 85
		atOff.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

		ctxOff, dOff := u21T2TraderCase(t, "HAEDALUSDT", "ignition_early_long", "LONG", "WATCH", "TRIGGERED", local.V7RegimeTrendDown, trig)
		dOff.Price = 100.4
		actOff := store.DecisionAction{Action: dOff.Action, Symbol: dOff.Symbol}
		if ok := atOff.runGuardedDecision(ctxOff, dOff, &actOff, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("expected U12 trigger on stamped T2 candidate to fail closed when disabled")
		}
		if ftOff.opens != 0 || actOff.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("opens=%d blocked=%q err=%q", ftOff.opens, actOff.BlockedReasonCode, actOff.Error)
		}
	})
}

// TestU21_T2AlignedEmptyAndNonDirectionalUnchanged confirms that T2 signals that
// are trend-aligned, have empty regime, or run in non-directional regimes
// (panic_dump) are NOT stamped and still open at market unchanged.
func TestU21_T2AlignedEmptyAndNonDirectionalUnchanged(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		symbol string
		setup  string
		dir    string
		regime local.V7MarketRegime
	}{
		{"aligned_long_trend_up", "ALONGUSDT", "momentum_continuation_long", "LONG", local.V7RegimeTrendUp},
		{"aligned_short_trend_down", "ASHORTUSDT", "momentum_continuation_short", "SHORT", local.V7RegimeTrendDown},
		{"empty_regime_long", "EMPTYUSDT", "momentum_continuation_long", "LONG", ""},
		{"panic_dump_long", "PANICUSDT", "momentum_continuation_long", "LONG", local.V7RegimePanicDump},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubCoinAnkMarketTransport(t, 100.0)
			st := newU13TestStore(t)
			at, ft := p02Trader(t, "u21-"+tc.name, false, st, 100.0)
			at.cycleNumber = 86
			at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

			ctx, d := u21T2TraderCase(t, tc.symbol, tc.setup, tc.dir, "ARMED", "ARMED", tc.regime, nil)
			act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
			rec := &store.DecisionRecord{}
			if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); !ok {
				t.Fatalf("expected direct market open to succeed unchanged, got act=%+v log=%v", act, rec.ExecutionLog)
			}
			if ft.opens != 1 || act.BlockedReasonCode != "" {
				t.Fatalf("opens=%d blocked=%q", ft.opens, act.BlockedReasonCode)
			}
			if verdicts, err := st.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(86); err != nil || len(verdicts) != 0 {
				t.Fatalf("expected 0 veto verdicts, got %+v err=%v", verdicts, err)
			}
		})
	}
}
