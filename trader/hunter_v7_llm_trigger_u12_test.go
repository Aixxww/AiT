package trader

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U12 (P1-3) — LLM-chosen conditional trigger consumption tests
// ============================================================================

// u12NonStampedShortCase builds a non-stamped (V7ConditionalEntry=false)
// REVIEWABLE alt_ladder_breakdown_short candidate with zone [100.0, 102.0],
// ATR15m = 2.0 (U10 effective band = [99.30, 102.0]), invalidation = 103.5,
// and an open_short decision carrying the provided trigger object.
func u12NonStampedShortCase(lastPrice float64, missing []local.V7ConfirmationCheck, trigger *kernel.DecisionTrigger) (*kernel.Context, *kernel.Decision) {
	zone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", HasATR: true, ATRPct: 2.0, LastClose: 100.8, LastCloseTimeUnix: 1764289200,
	}
	tf5 := local.V7ExecutionTimeframeSummary{
		Timeframe: "5m", LastClose: 100.8, LastCloseTimeUnix: 1764289200,
	}
	cand := kernel.CandidateCoin{
		Symbol:              "PONSUSDT",
		Direction:           "SHORT",
		V7SignalID:          "sig-u12-pons",
		V7SetupType:         string(local.V7SetupAltLadderShort),
		V7SignalClass:       store.V7ClassImpulse,
		V7ExecutionTier:     "REVIEWABLE",
		V7TierReason:        "confirmation_passthrough_5m_or_15m_close_below_trigger",
		V7ConditionalEntry:  false, // non-stamped!
		V7ConditionalSource: "",
		V7TriggerPrice:      0, // native signal has empty trigger_price (U10 derives 100.0)
		V7Confidence:        "B",
		V7LiquidityScore:    90,
		V7EntryZone:         zone,
		V7Invalidation:      local.V7InvalidationRule{Price: 103.5, Reason: "alt_ladder_short_reclaim_stop"},
		V7Targets:           []local.V7Target{{Price: 94.0}, {Price: 90.0}},
		V7TP0Price:          99.4,
		V7TP1Price:          94.0,
		V7TP2Price:          90.0,
		V7RequiredConfirms:  []string{"live_price_in_entry_zone", "taker_buy_15m_lt_0_48", "5m_or_15m_close_below_trigger", "taker_flow_not_flipping_against_direction"},
		V7ReasonCodes:       []string{"alt_ladder_breakdown_short", "alt_ladder_downshift_mid"},
		V7PriceContext:      &local.V7PriceContext{Last: lastPrice, Change1h: -3.2, Change4h: -9.0},
		V7DerivativesCtx:    &local.V7DerivativesContext{TakerBuy15m: 0.40, OIChange1h: -2.0, OIChange4h: -4.0},
		V7ExecutionContext:  &local.V7ExecutionContext{DataQuality: "complete_for_execution", Timeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15}},
		V7ConfirmTimeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		V7ConfirmSummary: &local.V7ConfirmationSummary{
			PassedHard:    true,
			PassedReview:  len(missing) == 0,
			MissingReview: missing,
		},
	}
	dec := &kernel.Decision{
		Symbol:                    "PONSUSDT",
		Action:                    "open_short",
		Leverage:                  10,
		PositionSizeUSD:           50,
		Price:                     100.0,
		StopLoss:                  103.0, // tighter than geom 103.5 -> U9b rule
		TakeProfit:                95.0,
		Confidence:                80,
		SelectedHunterV7SignalID:  cand.V7SignalID,
		SelectedHunterV7Setup:     cand.V7SetupType,
		SelectedHunterV7Tier:      "REVIEWABLE",
		HunterV7ConditionalEntry:  false,
		HunterV7InvalidationPrice: 103.5,
		HunterV7TP0Price:          99.4,
		HunterV7TP1Price:          94.0,
		Trigger:                   trigger,
	}
	return &kernel.Context{CandidateCoins: []kernel.CandidateCoin{cand}}, dec
}

func TestU12_LLMTriggerConditional_RegistrationAndMarkers(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("situation_a_closed_bar_confirm_registers_with_u12_marker_and_expires_in_bars", func(t *testing.T) {
		at, ft := p02Trader(t, "u12-sit-a", true, st, 101.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			101.0, // inside zone, zone_pos = 50% >= MinZonePosShort 40%
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
			&kernel.DecisionTrigger{
				TriggerPrice:      100.0,
				RequiredClose:     "5m_or_15m_close_below_trigger",
				ExpiresInBars:     6, // 6 * 5m = 30m < 120m default
				ActionIfTriggered: "open_short",
			},
		)

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		rec := &store.DecisionRecord{}
		if ok := at.runGuardedDecision(ctx, d, &act, rec, t0); !ok {
			t.Fatalf("expected U12 registration success, got act=%+v log=%v", act, rec.ExecutionLog)
		}
		if ft.opens != 0 {
			t.Fatalf("must NOT open at market on conditional registration: opens=%d", ft.opens)
		}
		if !act.ConditionalPending || !act.Success {
			t.Fatalf("expected ConditionalPending=true Success=true, got %+v", act)
		}
		if act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerConditional {
			t.Fatalf("BlockedReasonCode = %q, want %q", act.BlockedReasonCode, store.V7BlockedReasonLLMTriggerConditional)
		}
		if act.ConditionalRerouteSource != store.LifecycleEntrySourceLLMTriggerConditional {
			t.Fatalf("ConditionalRerouteSource = %q, want %q", act.ConditionalRerouteSource, store.LifecycleEntrySourceLLMTriggerConditional)
		}
		// Distinct from #162, U9 reroute, and U11 ladder rebound markers.
		if act.ConditionalRerouteSource == store.LifecycleEntrySourceGuardConfirmReroute ||
			act.ConditionalRerouteSource == store.LifecycleEntrySourceLadderReboundPullback ||
			act.ConditionalRerouteSource == "" {
			t.Fatalf("U12 source marker %q must be distinct from #162/U9/U11", act.ConditionalRerouteSource)
		}

		pending := at.pendingConditionalEntries()
		if len(pending) != 1 {
			t.Fatalf("expected 1 pending entry, got %d", len(pending))
		}
		p := pending[0]
		if p.ConditionalSource != store.LifecycleEntrySourceLLMTriggerConditional ||
			p.LLMTriggerCode != "5m_or_15m_close_below_trigger" ||
			p.TriggerMode != "" ||
			p.Trigger != 100.0 ||
			p.Invalidation != 103.0 {
			t.Fatalf("unexpected pending entry: %+v", p)
		}
		if gotDur := p.ExpiresAt.Sub(p.CreatedAt); gotDur != 30*time.Minute {
			t.Fatalf("ExpiresInBars=6 should cap expiry at 30m, got %v", gotDur)
		}

		rows, err := st.Decision().ListLifecycles("u12-sit-a", store.LifecycleStatusPendingEntry)
		if err != nil || len(rows) != 1 {
			t.Fatalf("persisted lifecycle rows=%d err=%v", len(rows), err)
		}
		if rows[0].EntrySource != store.LifecycleEntrySourceLLMTriggerConditional {
			t.Fatalf("persisted EntrySource = %q, want %q", rows[0].EntrySource, store.LifecycleEntrySourceLLMTriggerConditional)
		}
	})

	t.Run("situation_a_empty_trigger_price_derives_from_u10", func(t *testing.T) {
		at, ft := p02Trader(t, "u12-u10-derive", true, st, 101.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			101.0,
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
			&kernel.DecisionTrigger{
				TriggerPrice:      0, // empty -> U10 derives 100.0 (raw Lower)
				RequiredClose:     "5m_or_15m_close_below_trigger",
				ExpiresInBars:     4,
				ActionIfTriggered: "open_short",
			},
		)

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected U10-derived registration success, got act=%+v", act)
		}
		if ft.opens != 0 {
			t.Fatalf("must not open at market: opens=%d", ft.opens)
		}
		pending := at.pendingConditionalEntries()
		if len(pending) != 1 || pending[0].Trigger != 100.0 {
			t.Fatalf("expected U10 derived trigger=100.0, got %+v", pending)
		}
	})

	t.Run("situation_b_temporary_out_of_zone_overshoot_uses_pullback_mode_and_u12_marker", func(t *testing.T) {
		at, ft := p02Trader(t, "u12-sit-b-pullback", true, st, 99.5)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			99.5, // overshot below Lower (100.0), within U10 outer bound [99.293, 100.0)
			[]local.V7ConfirmationCheck{
				{Code: "live_price_in_entry_zone", Passed: false},
				{Code: "5m_or_15m_close_below_trigger", Passed: false},
			},
			&kernel.DecisionTrigger{
				TriggerPrice:      100.0,
				RequiredClose:     local.V7ConfirmPullbackRejection,
				ExpiresInBars:     8,
				ActionIfTriggered: "open_short",
			},
		)

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected situation (b) pullback registration success, got act=%+v", act)
		}
		if ft.opens != 0 {
			t.Fatalf("must not open at market: opens=%d", ft.opens)
		}
		pending := at.pendingConditionalEntries()
		if len(pending) != 1 ||
			pending[0].TriggerMode != store.V7ConditionalModePullbackRejection ||
			pending[0].ConditionalSource != store.LifecycleEntrySourceLLMTriggerConditional {
			t.Fatalf("expected pullback mode with U12 source marker, got %+v", pending)
		}
	})

	t.Run("situation_b_live_price_in_entry_zone_in_zone_registers_close_through", func(t *testing.T) {
		at, ft := p02Trader(t, "u12-sit-b-inzone", true, st, 101.6)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			101.6, // inside original [100.0, 102.0], zone_pos = 80% >= MinZonePosShort 40%
			[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
			&kernel.DecisionTrigger{
				TriggerPrice:      101.0, // inside original [100.0, 102.0], zone_pos = 50% >= 40%, <= live 101.6
				RequiredClose:     "live_price_in_entry_zone",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_short",
			},
		)
		d.Price = 101.0
		d.StopLoss = 104.0
		d.TakeProfit = 95.5
		ctx.CandidateCoins[0].V7Invalidation.Price = 105.0
		d.HunterV7InvalidationPrice = 105.0

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected situation (b) in-zone close-through registration success, got act=%+v", act)
		}
		if ft.opens != 0 {
			t.Fatalf("must not open at market: opens=%d", ft.opens)
		}
		pending := at.pendingConditionalEntries()
		if len(pending) != 1 || pending[0].TriggerMode != "" || pending[0].LLMTriggerCode != "live_price_in_entry_zone" {
			t.Fatalf("unexpected pending entry: %+v", pending)
		}
	})

	t.Run("passing_guard_still_honors_trigger_never_opens_at_market", func(t *testing.T) {
		// Even when scan-time V7ConfirmSummary had PassedReview=true (no missing
		// confirms), attaching a valid P1-3 trigger MUST register conditionally
		// rather than ignoring the trigger and opening at market.
		at, ft := p02Trader(t, "u12-honor-trig", true, st, 101.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			101.0,
			nil, // guard would have passed market open if trigger were ignored!
			&kernel.DecisionTrigger{
				TriggerPrice:      100.0,
				RequiredClose:     "5m_or_15m_close_below_trigger",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_short",
			},
		)

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected conditional registration, got act=%+v", act)
		}
		if ft.opens != 0 {
			t.Fatalf("open with trigger MUST NOT ignore trigger into a market open: opens=%d", ft.opens)
		}
		if len(at.pendingConditionalEntries()) != 1 {
			t.Fatalf("expected 1 pending entry, got %d", len(at.pendingConditionalEntries()))
		}
	})
}

func TestU12_LLMTriggerConditional_HardBlocksAndDisabledAndInvalidRefused(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	validTrigger := func() *kernel.DecisionTrigger {
		return &kernel.DecisionTrigger{
			TriggerPrice:      100.0,
			RequiredClose:     "5m_or_15m_close_below_trigger",
			ExpiresInBars:     6,
			ActionIfTriggered: "open_short",
		}
	}

	t.Run("switch_disabled_not_registered_and_never_market_opened", func(t *testing.T) {
		at, ft := p02Trader(t, "u12-disabled", false, st, 101.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(101.0, nil, validTrigger())

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("expected blocked outcome when v7_conditional_entry.enabled=false")
		}
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("disabled switch must neither register nor market-open: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		if act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerConditionalDisabled {
			t.Fatalf("BlockedReasonCode = %q, want %q", act.BlockedReasonCode, store.V7BlockedReasonLLMTriggerConditionalDisabled)
		}
	})

	hardBlockCases := []struct {
		name   string
		mutate func(ctx *kernel.Context, d *kernel.Decision)
	}{
		{
			name: "wait_only_risk_tag",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7RiskTags = append(ctx.CandidateCoins[0].V7RiskTags, "do_not_open_until_confirmed")
			},
		},
		{
			name: "reject_only_risk_tag",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7RiskTags = append(ctx.CandidateCoins[0].V7RiskTags, "risk_filtered")
			},
		},
		{
			name: "wait_only_reason_code",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7ReasonCodes = append(ctx.CandidateCoins[0].V7ReasonCodes, "watch_only_no_direct_open")
			},
		},
		{
			name: "watch_tier",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7ExecutionTier = "WATCH"
			},
		},
		{
			name: "missing_hard_confirmation",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7ConfirmSummary.PassedHard = false
				ctx.CandidateCoins[0].V7ConfirmSummary.MissingHard = []local.V7ConfirmationCheck{{Code: "taker_buy_15m_lt_0_48", Passed: false}}
			},
		},
		{
			name: "coexisting_second_missing_taker_confirmation",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7ConfirmSummary.MissingReview = append(ctx.CandidateCoins[0].V7ConfirmSummary.MissingReview,
					local.V7ConfirmationCheck{Code: "taker_buy_15m_lt_0_48", Passed: false})
			},
		},
		{
			name: "htf_against_trend_family",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7RiskTags = append(ctx.CandidateCoins[0].V7RiskTags, "htf_against_direction")
			},
		},
		{
			name: "risk_tag_combo_high_vol_stop_tightened",
			mutate: func(ctx *kernel.Context, _ *kernel.Decision) {
				ctx.CandidateCoins[0].V7RiskTags = append(ctx.CandidateCoins[0].V7RiskTags, "high_volatility", "execution_stop_tightened")
			},
		},
	}

	for _, tc := range hardBlockCases {
		t.Run("hard_block_"+tc.name, func(t *testing.T) {
			at, ft := p02Trader(t, "u12-hb-"+tc.name, true, st, 101.0)
			at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
			ctx, d := u12NonStampedShortCase(
				101.0,
				[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
				validTrigger(),
			)
			tc.mutate(ctx, d)

			act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
			if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
				t.Fatalf("%s: expected hard block refusal", tc.name)
			}
			if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
				t.Fatalf("%s: must neither register nor market-open: opens=%d pending=%d", tc.name, ft.opens, len(at.pendingConditionalEntries()))
			}
			if act.Error == "" {
				t.Fatalf("%s: expected non-empty blocked error on DecisionAction", tc.name)
			}
		})
	}

	invalidTriggerCases := []struct {
		name    string
		trigger *kernel.DecisionTrigger
		price   float64
	}{
		{
			name:    "trigger_price_beyond_u10_breakout_band",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 98.5, RequiredClose: "5m_or_15m_close_below_trigger", ExpiresInBars: 6}, // band lower = 99.30
			price:   98.5,
		},
		{
			name:    "trigger_price_wrong_side_above_zone",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 102.5, RequiredClose: "5m_or_15m_close_below_trigger", ExpiresInBars: 6}, // zone upper = 102.0
			price:   102.5,
		},
		{
			name:    "trigger_price_wrong_side_beyond_stop",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 104.0, RequiredClose: "5m_or_15m_close_below_trigger", ExpiresInBars: 6}, // stop = 103.0
			price:   104.0,
		},
		{
			name:    "non_p13_required_close_taker_code",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: "taker_buy_15m_lt_0_48", ExpiresInBars: 6},
			price:   100.0,
		},
		{
			name:    "wrong_direction_closed_bar_code",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: "5m_or_15m_close_above_trigger", ExpiresInBars: 6}, // LONG code on SHORT
			price:   100.0,
		},
		{
			name:    "empty_required_close",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: "", ExpiresInBars: 6},
			price:   100.0,
		},
		{
			name:    "conflicting_action_if_triggered",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: "5m_or_15m_close_below_trigger", ActionIfTriggered: "open_long"},
			price:   100.0,
		},
		{
			name:    "negative_expires_in_bars",
			trigger: &kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: "5m_or_15m_close_below_trigger", ExpiresInBars: -2},
			price:   100.0,
		},
	}

	for _, tc := range invalidTriggerCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			at, ft := p02Trader(t, "u12-inv-"+tc.name, true, st, 101.0)
			at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
			ctx, d := u12NonStampedShortCase(
				101.0,
				[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
				tc.trigger,
			)
			d.Price = tc.price

			act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
			if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
				t.Fatalf("%s: expected invalid trigger refusal", tc.name)
			}
			if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
				t.Fatalf("%s: must neither register nor market-open: opens=%d pending=%d", tc.name, ft.opens, len(at.pendingConditionalEntries()))
			}
			if act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid {
				t.Fatalf("%s: BlockedReasonCode = %q, want %q", tc.name, act.BlockedReasonCode, store.V7BlockedReasonLLMTriggerInvalid)
			}
		})
	}

	t.Run("daily_loss_breaker_armed_blocks_registration", func(t *testing.T) {
		at, ft := p02Trader(t, "u12-breaker", true, st, 101.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.config.StrategyConfig.RiskControl.DailyLossBreaker = &store.DailyLossBreakerConfig{
			Mode: store.DailyLossBreakerArmed,
		}
		at.dailyLoss.now = func() time.Time { return t0 }
		tripBreaker(t, at)

		ctx, d := u12NonStampedShortCase(
			101.0,
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
			validTrigger(),
		)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("armed daily-loss breaker must block U12 registration")
		}
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("armed breaker must neither register nor open: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		if !strings.Contains(act.Error, "daily_loss_breaker") {
			t.Fatalf("expected daily_loss_breaker in error, got %q", act.Error)
		}
	})

	t.Run("open_malformed_trigger_json_fails_closed_u8_interplay", func(t *testing.T) {
		var d kernel.Decision
		raw := `{"symbol":"PONSUSDT","action":"open_short","leverage":10,"position_size_usd":50,"price":100.0,"stop_loss":103.0,"take_profit":95.0,"confidence":80,"trigger":{"trigger_price":100.0,"required_close":100.0,"expires_in_bars":6}}`
		if err := json.Unmarshal([]byte(raw), &d); err == nil {
			t.Fatalf("open_short with numeric trigger.required_close must fail closed at parse time")
		}
	})

	t.Run("open_without_trigger_keeps_market_path_unchanged", func(t *testing.T) {
		stubCoinAnkMarketTransport(t, 101.0)
		at, ft := p02Trader(t, "u12-market-unchanged", true, st, 101.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(101.0, nil, nil)
		d.Price = 101.0 // within 0.5% of live 101.0
		// U39: SL 103.0 → 103.1 (2.08% at 101). The shared fixture's
		// 103.0 sits 1.98% from 101 and only passed via the deleted
		// preflight stop-widening.
		d.StopLoss = 103.1

		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("expected market open without trigger to succeed, got act=%+v", act)
		}
		if ft.opens != 1 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("open without trigger must execute at market (opens=1, pending=0), got opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
	})
}

func TestU12_LLMTriggerConditional_EndToEndFireGuardRRInvalidationAndRestart(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("close_through_fires_through_full_guard_and_recomputes_rr", func(t *testing.T) {
		firePx := 99.90
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u12-fire-ok", true, st, firePx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.isRunning = true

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
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("registration failed: %+v", act)
		}

		// Completed 5m candle closes below trigger 100.0 (at 99.90, within U10 band [99.30, 102.0] and 0.5% drift).
		tFire := t0.Add(5 * time.Minute)
		at.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				u11Bar(t0.Add(30*time.Second), time.Minute, 100.2, 100.4, 99.8, firePx),
				u11Bar(t0.Add(90*time.Second), time.Minute, 100.1, 100.3, 99.85, 100.0),
				u11Bar(t0.Add(150*time.Second), time.Minute, 100.0, 100.2, 99.82, 99.95),
				u11Bar(t0.Add(210*time.Second), time.Minute, 99.95, 100.1, 99.80, firePx),
			}
		}
		at.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{
				u11Bar(t0.Add(-30*time.Second), 5*time.Minute, 100.2, 100.4, 99.8, firePx),
			}
		}
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "PONSUSDT", Price: firePx, Timestamp: time.Now()}
		}

		at.checkHunterV7ConditionalEntries(tFire)
		if ft.opens != 1 {
			t.Fatalf("expected 1 executed open after valid close-through fire, got opens=%d", ft.opens)
		}
		if len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("pending entry should be removed after fire")
		}
		fired, err := st.Decision().ListLifecycles("u12-fire-ok", store.LifecycleStatusEntryFired)
		if err != nil || len(fired) != 1 || fired[0].EntrySource != store.LifecycleEntrySourceLLMTriggerConditional {
			t.Fatalf("expected fired lifecycle with U12 source marker, got rows=%+v err=%v", fired, err)
		}
	})

	t.Run("invalidation_touched_first_cancels_before_fire", func(t *testing.T) {
		at, ft := p02Trader(t, "u12-inval-first", true, st, 99.90)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.isRunning = true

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
		if ok := at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("registration failed")
		}

		// Candle touches tighter invalidation (103.0) AND closes below 100.0 -> stop-first cancels!
		tCheck := t0.Add(2 * time.Minute)
		at.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				u11Bar(t0.Add(30*time.Second), time.Minute, 101.0, 103.1, 99.7, 99.8),
			}
		}
		at.checkHunterV7ConditionalEntries(tCheck)
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("invalidation-first must cancel without opening: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
	})

	t.Run("fire_time_rr_failure_blocks_execution", func(t *testing.T) {
		// U39 fee-net registration math at trigger 100.0: SL=102.10,
		// TP=97.00 -> risk 2.10%, reward 3.00% -> fee-net RR =
		// (3.00-0.15)/(2.10+0.15) = 1.267 >= 1.2 (passes registration).
		// At fire price 99.60 (0.40% drift < 0.45% micro cap): risk
		// widens to 2.51% while reward shrinks to 2.61% -> fee-net RR
		// = (2.61-0.15)/(2.51+0.15) = 0.925 < 1.20 (blocked at fire!).
		// (The old SL=102.05/TP=97.50 pair passed registration only
		// under the deleted gross-RR + stop-buffer fiction.)
		firePx := 99.60
		stubCoinAnkMarketTransport(t, firePx)
		at, ft := p02Trader(t, "u12-fire-rr-fail", true, st, firePx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 3.50
		at.config.StrategyConfig.RiskControl.GeometryRepair = "reject"
		at.isRunning = true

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
		d.StopLoss = 102.10
		d.TakeProfit = 97.00

		if ok := at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("registration at trigger 100.0 (fee-net RR=1.267) should succeed")
		}

		tFire := t0.Add(5 * time.Minute)
		at.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				u11Bar(t0.Add(30*time.Second), time.Minute, 100.1, 100.2, 99.50, firePx),
				u11Bar(t0.Add(90*time.Second), time.Minute, 99.9, 100.1, 99.55, 99.80),
				u11Bar(t0.Add(150*time.Second), time.Minute, 99.8, 100.0, 99.52, 99.70),
				u11Bar(t0.Add(210*time.Second), time.Minute, 99.7, 99.9, 99.50, firePx),
			}
		}
		at.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{
				u11Bar(t0.Add(-30*time.Second), 5*time.Minute, 100.1, 100.2, 99.50, firePx),
			}
		}
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "PONSUSDT", Price: firePx, Timestamp: time.Now()}
		}
		at.checkHunterV7ConditionalEntries(tFire)
		if ft.opens != 0 {
			t.Fatalf("fire-time RR recompute < 1.2 must block execution: opens=%d", ft.opens)
		}
		cancelled, err := st.Decision().ListLifecycles("u12-fire-rr-fail", store.LifecycleStatusEntryCancelled)
		if err != nil || len(cancelled) != 1 || !strings.Contains(cancelled[0].Note, "Risk-reward ratio") {
			t.Fatalf("expected cancelled lifecycle noting fire-time Risk-reward ratio failure, got %+v err=%v", cancelled, err)
		}
	})

	t.Run("sqlite_restart_preserves_llm_trigger_code_and_source", func(t *testing.T) {
		at1, _ := p02Trader(t, "u12-restart", true, st, 101.0)
		at1.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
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
		if ok := at1.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("registration failed")
		}

		at2, _ := p02Trader(t, "u12-restart", true, st, 101.0)
		at2.restorePendingConditionalEntries(t0.Add(5 * time.Minute))
		restored := at2.pendingConditionalEntries()
		if len(restored) != 1 ||
			restored[0].ConditionalSource != store.LifecycleEntrySourceLLMTriggerConditional ||
			restored[0].LLMTriggerCode != "5m_or_15m_close_below_trigger" {
			t.Fatalf("restart restore lost U12 provenance: %+v", restored)
		}
	})
}

// ============================================================================
// Unit U12b — Regression tests for adversarial review findings F1–F8
// ============================================================================

// u12NonStampedLongCase builds a non-stamped REVIEWABLE mms_squeeze_engine_long
// candidate with zone [100.0, 102.0], ATR15m = 2.02 (U10 effective band =
// [100.0, 102.707]), invalidation = 98.5, SL = 99.0, TP = 107.0.
func u12NonStampedLongCase(lastPrice float64, required []string, missing []local.V7ConfirmationCheck, trigger *kernel.DecisionTrigger) (*kernel.Context, *kernel.Decision) {
	zone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", HasATR: true, ATRPct: 2.0, LastClose: 101.2, LastCloseTimeUnix: 1764289200,
	}
	tf5 := local.V7ExecutionTimeframeSummary{
		Timeframe: "5m", LastClose: 101.2, LastCloseTimeUnix: 1764289200,
	}
	cand := kernel.CandidateCoin{
		Symbol:              "SQZUSDT",
		Direction:           "LONG",
		V7SignalID:          "sig-u12-sqz",
		V7SetupType:         string(local.V7SetupMMSSqueezeLong),
		V7SignalClass:       store.V7ClassImpulse,
		V7ExecutionTier:     "REVIEWABLE",
		V7TierReason:        "confirmation_passthrough_5m_or_15m_close_through_breakout_level",
		V7ConditionalEntry:  false,
		V7ConditionalSource: "",
		V7TriggerPrice:      0,
		V7Confidence:        "B",
		V7LiquidityScore:    90,
		V7EntryZone:         zone,
		V7Invalidation:      local.V7InvalidationRule{Price: 98.5, Reason: "mms_squeeze_inval"},
		V7Targets:           []local.V7Target{{Price: 107.0}, {Price: 110.0}},
		V7TP0Price:          103.5,
		V7TP1Price:          107.0,
		V7TP2Price:          110.0,
		V7RequiredConfirms:  required,
		V7ReasonCodes:       []string{"mms_squeeze_engine_long"},
		V7PriceContext:      &local.V7PriceContext{Last: lastPrice, Change1h: 3.2, Change4h: 8.0},
		V7DerivativesCtx:    &local.V7DerivativesContext{TakerBuy15m: 0.62, OIChange1h: 4.0, OIChange4h: 6.0},
		V7ExecutionContext:  &local.V7ExecutionContext{DataQuality: "complete_for_execution", Timeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15}},
		V7ConfirmTimeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		V7ConfirmSummary: &local.V7ConfirmationSummary{
			PassedHard:    true,
			PassedReview:  len(missing) == 0,
			MissingReview: missing,
		},
	}
	dec := &kernel.Decision{
		Symbol:                    "SQZUSDT",
		Action:                    "open_long",
		Leverage:                  10,
		PositionSizeUSD:           50,
		Price:                     102.0,
		StopLoss:                  99.0,
		TakeProfit:                107.0,
		Confidence:                80,
		SelectedHunterV7SignalID:  cand.V7SignalID,
		SelectedHunterV7Setup:     cand.V7SetupType,
		SelectedHunterV7Tier:      "REVIEWABLE",
		HunterV7ConditionalEntry:  false,
		HunterV7InvalidationPrice: 98.5,
		HunterV7TP0Price:          103.5,
		HunterV7TP1Price:          107.0,
		Trigger:                   trigger,
	}
	return &kernel.Context{CandidateCoins: []kernel.CandidateCoin{cand}}, dec
}

// F1 regression test: Situation (a) closed-bar codes accept ONLY directional
// edge band triggers (SHORT [effLower, rawLower], LONG [rawUpper, effUpper]),
// enforce wrong-side-of-livePrice for closed-bar codes too, and refuse to
// settle 5m_or_15m_close_* at fire time unless barClose actually crossed the
// directional zone edge.
func TestU12b_F1_ClosedBarDirectionalEdgeAndFireTimeEdge(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("short_interior_and_wrong_side_trigger_price_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			livePrice    float64
			triggerPrice float64
		}{
			{"review_fixture_101_8_above_live_and_rawLower", 101.0, 101.8},
			{"review_fixture_101_2_above_live_and_rawLower", 101.0, 101.2},
			{"interior_100_5_above_rawLower_below_live", 101.0, 100.5},
			{"wrong_side_of_live_inside_breakout_band", 99.5, 99.8}, // inside [99.293, 100.0] but live < trigger
		} {
			t.Run(tc.name, func(t *testing.T) {
				at, ft := p02Trader(t, "u12b-f1-s-"+tc.name, true, st, tc.livePrice)
				at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
				ctx, d := u12NonStampedShortCase(
					tc.livePrice,
					[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
					&kernel.DecisionTrigger{
						TriggerPrice:      tc.triggerPrice,
						RequiredClose:     "5m_or_15m_close_below_trigger",
						ExpiresInBars:     6,
						ActionIfTriggered: "open_short",
					},
				)
				d.Price = tc.triggerPrice
				act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
				if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
					t.Fatalf("%s: expected rejection, got registered act=%+v", tc.name, act)
				}
				if act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
					t.Fatalf("%s: expected llm_trigger_invalid with 0 opens/pending, got code=%q opens=%d pending=%d err=%s",
						tc.name, act.BlockedReasonCode, ft.opens, len(at.pendingConditionalEntries()), act.Error)
				}
			})
		}
	})

	t.Run("long_interior_and_wrong_side_trigger_price_rejected_and_edge_accepted", func(t *testing.T) {
		req := []string{"live_price_in_entry_zone", "5m_or_15m_close_above_trigger"}
		miss := []local.V7ConfirmationCheck{{Code: "5m_or_15m_close_above_trigger", Passed: false}}
		for _, tc := range []struct {
			name         string
			livePrice    float64
			triggerPrice float64
			wantOK       bool
		}{
			{"interior_100_5_below_rawUpper", 101.0, 100.5, false},
			{"interior_101_8_below_rawUpper", 101.0, 101.8, false},
			{"wrong_side_live_102_5_above_trigger_102_2", 102.5, 102.2, false},
			{"valid_edge_102_0_approaching_from_101_0", 101.0, 102.0, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				at, ft := p02Trader(t, "u12b-f1-l-"+tc.name, true, st, tc.livePrice)
				at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
				ctx, d := u12NonStampedLongCase(tc.livePrice, req, miss, &kernel.DecisionTrigger{
					TriggerPrice:      tc.triggerPrice,
					RequiredClose:     "5m_or_15m_close_above_trigger",
					ExpiresInBars:     6,
					ActionIfTriggered: "open_long",
				})
				d.Price = tc.triggerPrice
				act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
				ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0)
				if ok != tc.wantOK {
					t.Fatalf("%s: ok=%v want %v (act=%+v)", tc.name, ok, tc.wantOK, act)
				}
				if !tc.wantOK && act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid {
					t.Fatalf("%s: expected llm_trigger_invalid, got %q (%s)", tc.name, act.BlockedReasonCode, act.Error)
				}
				if ft.opens != 0 {
					t.Fatalf("%s: must never market open: opens=%d", tc.name, ft.opens)
				}
			})
		}
	})

	t.Run("fire_time_interior_1m_close_never_settles_closed_bar_code", func(t *testing.T) {
		at, _ := p02Trader(t, "u12b-f1-fire", true, st, 101.0)
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "PONSUSDT", Price: 101.0, Timestamp: time.Now()}
		}
		ctx, d := u12NonStampedShortCase(
			101.0,
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 101.2, RequiredClose: "5m_or_15m_close_below_trigger"},
		)
		// Simulate a legacy/tampered pending entry whose 1m bar closed at 101.0
		// (> EntryZone.Lower = 100.0): fireTimeCandidateWithPrice MUST NOT settle
		// 5m_or_15m_close_below_trigger.
		p := &hunterV7PendingEntry{
			Decision:          *d,
			Candidate:         ctx.CandidateCoins[0],
			Side:              "short",
			Trigger:           101.2,
			Invalidation:      103.0,
			CreatedAt:         t0,
			ExpiresAt:         t0.Add(30 * time.Minute),
			ConditionalSource: store.LifecycleEntrySourceLLMTriggerConditional,
			LLMTriggerCode:    "5m_or_15m_close_below_trigger",
			FiredBarClose:     101.0,
			FiredBarCloseTime: t0.Add(time.Minute).UnixMilli(),
		}
		fireCand, firePrice := at.fireTimeCandidateWithPrice(p, t0.Add(2*time.Minute))
		if fireCand.V7ConfirmSummary == nil || fireCand.V7ConfirmSummary.PassedReview || len(fireCand.V7ConfirmSummary.MissingReview) != 1 {
			t.Fatalf("interior 1m close 101.0 (> Lower 100.0) must NOT settle 5m_or_15m_close_below_trigger, got summary=%+v", fireCand.V7ConfirmSummary)
		}
		fireCtx := &kernel.Context{CandidateCoins: []kernel.CandidateCoin{fireCand}}
		if err := at.validateHunterV7ExecutionGuardAtFirePrice(fireCtx, d, firePrice); err == nil {
			t.Fatalf("fire-time guard must reject unsettled 5m_or_15m_close_below_trigger on interior bar close 101.0")
		}

		// Symmetric LONG: FiredBarClose = 101.5 (< EntryZone.Upper = 102.0) must NOT settle.
		longCtx, longDec := u12NonStampedLongCase(
			101.5,
			[]string{"live_price_in_entry_zone", "5m_or_15m_close_above_trigger"},
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_above_trigger", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 101.2, RequiredClose: "5m_or_15m_close_above_trigger"},
		)
		pLong := &hunterV7PendingEntry{
			Decision:          *longDec,
			Candidate:         longCtx.CandidateCoins[0],
			Side:              "long",
			Trigger:           101.2,
			Invalidation:      99.0,
			CreatedAt:         t0,
			ExpiresAt:         t0.Add(30 * time.Minute),
			ConditionalSource: store.LifecycleEntrySourceLLMTriggerConditional,
			LLMTriggerCode:    "5m_or_15m_close_above_trigger",
			FiredBarClose:     101.5,
			FiredBarCloseTime: t0.Add(time.Minute).UnixMilli(),
		}
		longFireCand, _ := at.fireTimeCandidateWithPrice(pLong, t0.Add(2*time.Minute))
		if longFireCand.V7ConfirmSummary == nil || longFireCand.V7ConfirmSummary.PassedReview || len(longFireCand.V7ConfirmSummary.MissingReview) != 1 {
			t.Fatalf("interior LONG 1m close 101.5 (< Upper 102.0) must NOT settle 5m_or_15m_close_above_trigger, got summary=%+v", longFireCand.V7ConfirmSummary)
		}
	})
}

// F3 regression test: Situation (b) rejects already-invalidated livePrice,
// stop-side zone breach (SHORT > rawUpper / LONG < rawLower), pullback
// rejection without breakout-side overshoot, livePrice beyond U10 outer bound,
// and never waives live_price_in_entry_zone unconditionally.
func TestU12b_F3_SituationBValidationGaps(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("rejects_live_price_past_invalidation_or_stop_loss_short_and_long", func(t *testing.T) {
		// Review fixture: SHORT geomInval = 102.5, StopLoss = 103.5, livePrice = 102.8 > geomInval 102.5
		// AND livePrice inside zone [100, 102] with tighter SL = 101.2 and livePrice = 101.5 >= SL.
		for _, tc := range []struct {
			name      string
			livePrice float64
			geomInval float64
			stopLoss  float64
			trigger   float64
		}{
			{"short_live_102_8_past_geom_inval_102_5", 102.8, 102.5, 103.5, 101.8},
			{"short_live_101_5_past_tighter_sl_101_2", 101.5, 103.5, 101.2, 100.8},
			{"short_live_104_5_past_both_inval_and_sl", 104.5, 103.5, 103.0, 101.8},
		} {
			t.Run(tc.name, func(t *testing.T) {
				at, ft := p02Trader(t, "u12b-f3-inv-"+tc.name, true, st, tc.livePrice)
				at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
				ctx, d := u12NonStampedShortCase(
					tc.livePrice,
					[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
					&kernel.DecisionTrigger{
						TriggerPrice:      tc.trigger,
						RequiredClose:     "live_price_in_entry_zone",
						ExpiresInBars:     6,
						ActionIfTriggered: "open_short",
					},
				)
				ctx.CandidateCoins[0].V7Invalidation.Price = tc.geomInval
				d.HunterV7InvalidationPrice = tc.geomInval
				d.StopLoss = tc.stopLoss
				d.Price = tc.trigger

				act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
				if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
					t.Fatalf("%s: already-invalidated livePrice must be rejected, got act=%+v", tc.name, act)
				}
				if act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
					t.Fatalf("%s: expected llm_trigger_invalid, got code=%q opens=%d pending=%d err=%s",
						tc.name, act.BlockedReasonCode, ft.opens, len(at.pendingConditionalEntries()), act.Error)
				}
			})
		}

		// Symmetric LONG: livePrice = 100.3 <= tighter SL = 100.5 (inside zone [100, 102]).
		atL, ftL := p02Trader(t, "u12b-f3-inv-long", true, st, 100.3)
		atL.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxL, dL := u12NonStampedLongCase(
			100.3,
			[]string{"live_price_in_entry_zone"},
			[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 101.0, RequiredClose: "live_price_in_entry_zone", ExpiresInBars: 6},
		)
		dL.StopLoss = 100.5
		dL.Price = 101.0
		actL := store.DecisionAction{Action: dL.Action, Symbol: dL.Symbol}
		if ok := atL.runGuardedDecision(ctxL, dL, &actL, &store.DecisionRecord{}, t0); ok || actL.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ftL.opens != 0 {
			t.Fatalf("LONG livePrice <= SL must be rejected with llm_trigger_invalid, got ok=%v act=%+v", ok, actL)
		}
	})

	t.Run("rejects_stop_side_zone_breach_short_and_long", func(t *testing.T) {
		// SHORT livePrice = 102.4 > rawUpper = 102.0 (both live_price_in_entry_zone and pullback_rejection).
		for _, code := range []string{"live_price_in_entry_zone", local.V7ConfirmPullbackRejection} {
			at, ft := p02Trader(t, "u12b-f3-stop-s-"+code, true, st, 102.4)
			at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
			ctx, d := u12NonStampedShortCase(
				102.4,
				[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
				&kernel.DecisionTrigger{TriggerPrice: 101.8, RequiredClose: code, ExpiresInBars: 6},
			)
			ctx.CandidateCoins[0].V7Invalidation.Price = 105.0
			d.HunterV7InvalidationPrice = 105.0
			d.StopLoss = 104.5
			d.Price = 101.8
			act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
			if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok || act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ft.opens != 0 {
				t.Fatalf("SHORT stop-side livePrice=102.4 > rawUpper=102.0 (%s) must reject, got ok=%v act=%+v", code, ok, act)
			}
		}
		// LONG livePrice = 99.5 < rawLower = 100.0 (stop side).
		atL, ftL := p02Trader(t, "u12b-f3-stop-l", true, st, 99.5)
		atL.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxL, dL := u12NonStampedLongCase(
			99.5,
			[]string{"live_price_in_entry_zone"},
			[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 100.5, RequiredClose: "live_price_in_entry_zone", ExpiresInBars: 6},
		)
		ctxL.CandidateCoins[0].V7Invalidation.Price = 96.0
		dL.HunterV7InvalidationPrice = 96.0
		dL.StopLoss = 97.0
		dL.Price = 100.5
		actL := store.DecisionAction{Action: dL.Action, Symbol: dL.Symbol}
		if ok := atL.runGuardedDecision(ctxL, dL, &actL, &store.DecisionRecord{}, t0); ok || actL.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ftL.opens != 0 {
			t.Fatalf("LONG stop-side livePrice=99.5 < rawLower=100.0 must reject, got ok=%v act=%+v", ok, actL)
		}
	})

	t.Run("rejects_pullback_rejection_without_breakout_side_overshoot", func(t *testing.T) {
		// SHORT inside zone (101.0 >= rawLower 100.0) -> no overshoot!
		at, ft := p02Trader(t, "u12b-f3-no-over-s", true, st, 101.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			101.0,
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: local.V7ConfirmPullbackRejection, ExpiresInBars: 6},
		)
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok || act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ft.opens != 0 {
			t.Fatalf("SHORT pullback rejection without overshoot (live=101.0 >= 100.0) must reject, got ok=%v act=%+v", ok, act)
		}

		// LONG inside zone (101.0 <= rawUpper 102.0) -> no overshoot!
		atL, ftL := p02Trader(t, "u12b-f3-no-over-l", true, st, 101.0)
		atL.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxL, dL := u12NonStampedLongCase(
			101.0,
			[]string{"live_price_in_entry_zone", "5m_or_15m_close_through_breakout_level"},
			[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_through_breakout_level", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 102.0, RequiredClose: local.V7ConfirmPullbackRejection, ExpiresInBars: 6},
		)
		actL := store.DecisionAction{Action: dL.Action, Symbol: dL.Symbol}
		if ok := atL.runGuardedDecision(ctxL, dL, &actL, &store.DecisionRecord{}, t0); ok || actL.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ftL.opens != 0 {
			t.Fatalf("LONG pullback rejection without overshoot (live=101.0 <= 102.0) must reject, got ok=%v act=%+v", ok, actL)
		}
	})

	t.Run("rejects_live_price_beyond_u10_outer_tolerance_band", func(t *testing.T) {
		// SHORT effLower = 100.0 - 0.35*2.02 = 99.293. Both 70.0 (30% crash) and 99.1 must reject!
		for _, live := range []float64{70.0, 99.1} {
			at, ft := p02Trader(t, "u12b-f3-u10-s", true, st, live)
			at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
			ctx, d := u12NonStampedShortCase(
				live,
				[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
				&kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: local.V7ConfirmPullbackRejection, ExpiresInBars: 6},
			)
			act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
			if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok || act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ft.opens != 0 {
				t.Fatalf("SHORT live=%.2f beyond U10 effLower=99.293 must reject, got ok=%v act=%+v", live, ok, act)
			}
		}
		// LONG effUpper = 102.0 + 0.35*2.02 = 102.707. Live = 103.0 must reject!
		atL, ftL := p02Trader(t, "u12b-f3-u10-l", true, st, 103.0)
		atL.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctxL, dL := u12NonStampedLongCase(
			103.0,
			[]string{"live_price_in_entry_zone"},
			[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 102.0, RequiredClose: local.V7ConfirmPullbackRejection, ExpiresInBars: 6},
		)
		actL := store.DecisionAction{Action: dL.Action, Symbol: dL.Symbol}
		if ok := atL.runGuardedDecision(ctxL, dL, &actL, &store.DecisionRecord{}, t0); ok || actL.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ftL.opens != 0 {
			t.Fatalf("LONG live=103.0 beyond U10 effUpper=102.707 must reject, got ok=%v act=%+v", ok, actL)
		}
	})

	t.Run("never_waives_live_price_in_entry_zone_unconditionally", func(t *testing.T) {
		ctx, _ := u12NonStampedShortCase(102.4, nil, nil)
		cand := &ctx.CandidateCoins[0]
		pullRes := resolvedLLMTrigger{
			situation:   llmTriggerSituationEntryZone,
			code:        local.V7ConfirmPullbackRejection,
			triggerMode: store.V7ConditionalModePullbackRejection,
		}
		// Stop-side (102.4), beyond-U10 (70.0), and in-zone (101.0) must NOT defer in pullback mode.
		for _, px := range []float64{102.4, 70.0, 101.0, 0} {
			if llmTriggerDefersConfirm(cand, pullRes, "short", "live_price_in_entry_zone", px) {
				t.Fatalf("live_price_in_entry_zone must NOT be deferred in pullback mode at livePrice=%.2f", px)
			}
		}
		// Genuine breakout-side overshoot inside U10 band (99.5 in [99.293, 100.0)) DOES defer.
		if !llmTriggerDefersConfirm(cand, pullRes, "short", "live_price_in_entry_zone", 99.5) {
			t.Fatalf("expected live_price_in_entry_zone deferral at valid overshoot 99.5")
		}
		// Situation (a) closed-bar NEVER defers live_price_in_entry_zone.
		closedRes := resolvedLLMTrigger{situation: llmTriggerSituationClosedBar, code: "5m_or_15m_close_below_trigger"}
		if llmTriggerDefersConfirm(cand, closedRes, "short", "live_price_in_entry_zone", 99.5) {
			t.Fatalf("Situation (a) must never defer live_price_in_entry_zone")
		}
	})
}

// F4 regression test: reproduces the review's exact triggering condition
// (non-stamped REVIEWABLE mms_squeeze_engine_long, zone=[100,102], live=102.5,
// MissingReview=[live_price_in_entry_zone, 5m_or_15m_close_through_breakout_level,
// 5m_or_15m_pullback_rejection_confirmed]) and verifies registration + pullback
// fire-time settlement agree 100% with zero deterministic guard failure.
func TestU12b_F4_PullbackDeferAndFireTimeSettleParity(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	base5m := time.Date(2026, 11, 28, 12, 5, 0, 0, time.UTC)
	st := newLifecycleStore(t)

	firePx := 101.2
	stubCoinAnkMarketTransport(t, firePx)
	at, ft := p02Trader(t, "u12b-f4-parity", true, st, firePx)
	at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	at.isRunning = true

	req := []string{
		"live_price_in_entry_zone",
		"5m_or_15m_close_through_breakout_level",
		local.V7ConfirmPullbackRejection,
	}
	miss := []local.V7ConfirmationCheck{
		{Code: "live_price_in_entry_zone", Passed: false},
		{Code: "5m_or_15m_close_through_breakout_level", Passed: false},
		{Code: local.V7ConfirmPullbackRejection, Passed: false},
	}
	ctx, d := u12NonStampedLongCase(102.5, req, miss, &kernel.DecisionTrigger{
		TriggerPrice:      101.5,
		RequiredClose:     local.V7ConfirmPullbackRejection,
		ExpiresInBars:     6,
		ActionIfTriggered: "open_long",
	})
	d.Price = 101.5
	act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
	if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); !ok {
		t.Fatalf("F4 registration failed: %+v", act)
	}
	if ft.opens != 0 || len(at.pendingConditionalEntries()) != 1 {
		t.Fatalf("expected 1 pending entry, 0 opens; got opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
	}

	// Deliver closed 5m bullish rejection bar re-entering [100.0, 102.0]
	// (open 100.7, high 101.3, low 100.1, close 101.2 -> bullish close in upper
	// half of range, lower wick rejection, closes inside [100, 102] at zone_pos 60% <= MaxZonePosLong 75%).
	bar5m := u11Bar(base5m, 5*time.Minute, 100.7, 101.3, 100.1, firePx)
	at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
		if tf == "5m" {
			return []datafetch.Kline{bar5m}
		}
		return nil
	}
	at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
		return &datafetch.SymbolSnapshot{Symbol: "SQZUSDT", Price: firePx, Timestamp: time.Now()}
	}

	at.checkHunterV7ConditionalEntries(base5m.Add(5*time.Minute + 5*time.Second))
	if ft.opens != 1 {
		cancelled, _ := st.Decision().ListLifecycles("u12b-f4-parity", store.LifecycleStatusEntryCancelled)
		t.Fatalf("F4: pullback fire must NOT hit deterministic guard failure for deferred codes; opens=%d cancelled=%+v", ft.opens, cancelled)
	}
	fired, err := st.Decision().ListLifecycles("u12b-f4-parity", store.LifecycleStatusEntryFired)
	if err != nil || len(fired) != 1 || fired[0].EntrySource != store.LifecycleEntrySourceLLMTriggerConditional {
		t.Fatalf("expected fired lifecycle with U12 marker, got %+v err=%v", fired, err)
	}

	// Also verify 5m_or_15m_close_above_entry_zone (LONG) settles identically.
	ctx2, d2 := u12NonStampedLongCase(102.5,
		[]string{"live_price_in_entry_zone", "5m_or_15m_close_above_entry_zone"},
		[]local.V7ConfirmationCheck{
			{Code: "live_price_in_entry_zone", Passed: false},
			{Code: "5m_or_15m_close_above_entry_zone", Passed: false},
		},
		&kernel.DecisionTrigger{TriggerPrice: 102.0, RequiredClose: local.V7ConfirmPullbackRejection},
	)
	p2 := &hunterV7PendingEntry{
		Decision:          *d2,
		Candidate:         ctx2.CandidateCoins[0],
		Side:              "long",
		Trigger:           102.0,
		Invalidation:      99.0,
		CreatedAt:         t0,
		ExpiresAt:         t0.Add(30 * time.Minute),
		ConditionalSource: store.LifecycleEntrySourceLLMTriggerConditional,
		LLMTriggerCode:    local.V7ConfirmPullbackRejection,
		TriggerMode:       store.V7ConditionalModePullbackRejection,
		FiredBarClose:     firePx,
		FiredBarCloseTime: base5m.Add(5 * time.Minute).UnixMilli(),
		FiredBarTF:        "5m",
	}
	fc2, _ := at.fireTimeCandidateWithPrice(p2, base5m.Add(5*time.Minute+5*time.Second))
	if fc2.V7ConfirmSummary == nil || !fc2.V7ConfirmSummary.PassedReview || len(fc2.V7ConfirmSummary.MissingReview) != 0 {
		t.Fatalf("5m_or_15m_close_above_entry_zone must be settled in pullback mode, got summary=%+v", fc2.V7ConfirmSummary)
	}
}

// F5 regression test: llmTriggerLivePrice NEVER falls back to LLM-controlled
// decision.Price (fails closed on 0), and Situation (b) enforces
// validateHunterV7SetupZonePosGuard (MinZonePosShort/MaxZonePosLong) against
// real livePrice and triggerPrice.
func TestU12b_F5_LivePriceFailClosedAndSituationBZonePosGuard(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("live_price_never_falls_back_to_decision_price_and_fails_closed", func(t *testing.T) {
		at, ft := p02Trader(t, "u12b-f5-noprice", true, st, 100.0)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			100.0,
			[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
			&kernel.DecisionTrigger{
				TriggerPrice:      100.0,
				RequiredClose:     "live_price_in_entry_zone",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_short",
			},
		)
		// Strip all real market prices; leave LLM-controlled decision.Price = 100.0.
		ctx.CandidateCoins[0].V7PriceContext = nil
		ctx.MarketDataMap = nil
		d.Price = 100.0

		if got := llmTriggerLivePrice(ctx, &ctx.CandidateCoins[0], d); got != 0 {
			t.Fatalf("llmTriggerLivePrice must NOT fall back to decision.Price (100.0); got %.4f", got)
		}
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("missing live price must fail closed and refuse registration, got act=%+v", act)
		}
		if act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("expected llm_trigger_invalid with 0 opens/pending, got code=%q opens=%d pending=%d err=%s",
				act.BlockedReasonCode, ft.opens, len(at.pendingConditionalEntries()), act.Error)
		}
	})

	t.Run("situation_b_min_zone_pos_short_bypass_blocked", func(t *testing.T) {
		// Review's exact example: alt_ladder_breakdown_short (MinZonePosShort=40),
		// zone=[100.0, 102.0], livePrice=100.5 (zone_pos=25% < 40%),
		// trigger={trigger_price: 100.2, required_close: "live_price_in_entry_zone"}.
		at, ft := p02Trader(t, "u12b-f5-zonepos", true, st, 100.5)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			100.5,
			nil,
			&kernel.DecisionTrigger{
				TriggerPrice:      100.2,
				RequiredClose:     "live_price_in_entry_zone",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_short",
			},
		)
		d.Price = 100.2
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("Situation (b) in-zone short with zone_pos=25%% < MinZonePosShort=40%% must be blocked, got act=%+v", act)
		}
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
			t.Fatalf("must neither open nor register: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
		}
		if !strings.Contains(act.Error, "zone_pos") {
			t.Fatalf("expected zone_pos guard error, got %q", act.Error)
		}
	})

	t.Run("situation_b_trigger_price_violating_min_zone_pos_blocked", func(t *testing.T) {
		// livePrice = 101.4 (zone_pos = 70% >= 40%) passes, but trigger_price = 100.2 (zone_pos = 10% < 40%) must block!
		at, ft := p02Trader(t, "u12b-f5-trig-zonepos", true, st, 101.4)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		ctx, d := u12NonStampedShortCase(
			101.4,
			nil,
			&kernel.DecisionTrigger{
				TriggerPrice:      100.2,
				RequiredClose:     "live_price_in_entry_zone",
				ExpiresInBars:     6,
				ActionIfTriggered: "open_short",
			},
		)
		d.Price = 100.2
		act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
		if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
			t.Fatalf("Situation (b) close-through trigger_price=100.2 (zone_pos=10%% < 40%%) must be blocked, got act=%+v", act)
		}
		if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 || !strings.Contains(act.Error, "zone_pos") {
			t.Fatalf("expected zone_pos guard block with 0 opens/pending, got opens=%d pending=%d err=%q", ft.opens, len(at.pendingConditionalEntries()), act.Error)
		}
	})
}

// F6 regression test: an unhydrated Decision (HunterV7ConditionalEntry=false)
// carrying d.Trigger != nil against a stamped U11/T2 candidate
// (candidate.V7ConditionalEntry=true) is NOT intercepted into U12; it reaches
// U11's F1 signal_contract_mismatch guard instead.
func TestU12b_F6_UnhydratedStampedCandidateNotInterceptedIntoU12(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)
	at, ft := p02Trader(t, "u12b-f6-stamped", true, st, 99.5)
	at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0

	ctx, d := u12NonStampedShortCase(
		99.5,
		[]local.V7ConfirmationCheck{
			{Code: "live_price_in_entry_zone", Passed: false},
			{Code: "5m_or_15m_close_below_trigger", Passed: false},
		},
		&kernel.DecisionTrigger{
			TriggerPrice:      100.0,
			RequiredClose:     local.V7ConfirmPullbackRejection,
			ExpiresInBars:     6,
			ActionIfTriggered: "open_short",
		},
	)
	// Stamp the candidate as U11 ladder_rebound_pullback, while leaving the
	// Decision unhydrated (d.HunterV7ConditionalEntry == false).
	ctx.CandidateCoins[0].V7ConditionalEntry = true
	ctx.CandidateCoins[0].V7ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
	ctx.CandidateCoins[0].V7TriggerPrice = 100.0
	d.HunterV7ConditionalEntry = false
	d.HunterV7ConditionalSource = ""

	act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
	if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
		t.Fatalf("unhydrated stamped U11 candidate must be blocked, not registered under U12: act=%+v", act)
	}
	if ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
		t.Fatalf("must neither open nor register: opens=%d pending=%d", ft.opens, len(at.pendingConditionalEntries()))
	}
	if act.ConditionalRerouteSource != "" {
		t.Fatalf("must NOT be intercepted into U12 (ConditionalRerouteSource=%q)", act.ConditionalRerouteSource)
	}
	if !strings.Contains(act.Error, "signal_contract_mismatch") ||
		!strings.Contains(act.Error, "conditional ladder_rebound_pullback candidate requires hydrated conditional decision") {
		t.Fatalf("expected U11 F1 signal_contract_mismatch guard error, got %q", act.Error)
	}

	// Defense-in-depth: direct call to evaluateHunterV7LLMTriggerHardBlocks also rejects.
	if _, err := at.evaluateHunterV7LLMTriggerHardBlocks(ctx, d, "short"); err == nil || !strings.Contains(err.Error(), "signal_contract_mismatch") {
		t.Fatalf("expected direct hard-blocks signal_contract_mismatch on stamped candidate, got %v", err)
	}
}

// F7 regression test: U12 pullback-mode fire-time original-zone check is wired
// into validateHunterV7EntryZone so refreshHunterV7OpenPreflight validates the
// live orderbook quote against ORIGINAL [Lower, Upper] (not just U10 band),
// and firePrice == 0 fails closed.
func TestU12b_F7_PullbackFireTimeOriginalZoneOnLiveOrderbookAndZeroFirePrice(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	base5m := time.Date(2026, 11, 28, 12, 5, 0, 0, time.UTC)
	st := newLifecycleStore(t)

	t.Run("preflight_live_orderbook_quote_outside_original_zone_blocked", func(t *testing.T) {
		// Orderbook bid is 99.80: within 0.5% drift of trigger 100.0 AND inside
		// U10 band [99.293, 102.0], but OUTSIDE original entry zone [100.0, 102.0]!
		// Snapshot firePrice is 100.90 (inside [100.0, 102.0], zone_pos=45% >= 40%).
		bookPx := 99.80
		snapPx := 100.90
		stubCoinAnkMarketTransport(t, bookPx)
		at, ft := p02Trader(t, "u12b-f7-preflight", true, st, bookPx)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.isRunning = true

		ctx, d := u12NonStampedShortCase(
			99.5, // overshot below 100.0 within U10 band [99.293, 100.0)
			[]local.V7ConfirmationCheck{
				{Code: "live_price_in_entry_zone", Passed: false},
				{Code: "5m_or_15m_close_below_trigger", Passed: false},
			},
			&kernel.DecisionTrigger{
				TriggerPrice:      100.0,
				RequiredClose:     local.V7ConfirmPullbackRejection,
				ExpiresInBars:     8,
				ActionIfTriggered: "open_short",
			},
		)
		if ok := at.runGuardedDecision(ctx, d, &store.DecisionAction{Action: d.Action, Symbol: d.Symbol}, &store.DecisionRecord{}, t0); !ok {
			t.Fatalf("F7 registration failed")
		}

		// Closed 5m bearish rejection bar inside [100.0, 102.0] closing at 100.90.
		bar5m := u11Bar(base5m, 5*time.Minute, 101.5, 101.8, 100.7, snapPx)
		at.conditional.barsByTF = func(_ string, tf string) []datafetch.Kline {
			if tf == "5m" {
				return []datafetch.Kline{bar5m}
			}
			return nil
		}
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "PONSUSDT", Price: snapPx, Timestamp: time.Now()}
		}

		at.checkHunterV7ConditionalEntries(base5m.Add(5*time.Minute + 5*time.Second))
		if ft.opens != 0 {
			t.Fatalf("F7: live orderbook finalPrice=99.80 outside original [100.0, 102.0] must block fill in refreshHunterV7OpenPreflight; opens=%d", ft.opens)
		}
		cancelled, err := st.Decision().ListLifecycles("u12b-f7-preflight", store.LifecycleStatusEntryCancelled)
		if err != nil || len(cancelled) != 1 || !strings.Contains(cancelled[0].Note, "outside original entry zone") {
			t.Fatalf("expected cancelled lifecycle noting outside original entry zone, got %+v err=%v", cancelled, err)
		}
	})

	t.Run("zero_fire_price_fails_closed", func(t *testing.T) {
		at, ft := p02Trader(t, "u12b-f7-zero-px", true, st, 100.90)
		at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		at.isRunning = true
		at.conditional.latest = func(string) *datafetch.SymbolSnapshot { return nil }

		ctx, d := u12NonStampedShortCase(
			99.5,
			[]local.V7ConfirmationCheck{{Code: "live_price_in_entry_zone", Passed: false}},
			&kernel.DecisionTrigger{TriggerPrice: 100.0, RequiredClose: local.V7ConfirmPullbackRejection},
		)
		p := &hunterV7PendingEntry{
			Decision:          *d,
			Candidate:         ctx.CandidateCoins[0],
			Side:              "short",
			Trigger:           100.0,
			Invalidation:      103.0,
			CreatedAt:         t0,
			ExpiresAt:         t0.Add(30 * time.Minute),
			ConditionalSource: store.LifecycleEntrySourceLLMTriggerConditional,
			LLMTriggerCode:    local.V7ConfirmPullbackRejection,
			TriggerMode:       store.V7ConditionalModePullbackRejection,
			FiredBarClose:     0, // forces firePrice == 0 when latest snapshot is nil
		}
		at.persistPendingEntry(p)
		at.executeHunterV7PendingEntry(p)
		if ft.opens != 0 {
			t.Fatalf("firePrice == 0 on U12 pullback entry must fail closed, got opens=%d", ft.opens)
		}
		cancelled, err := st.Decision().ListLifecycles("u12b-f7-zero-px", store.LifecycleStatusEntryCancelled)
		if err != nil || len(cancelled) != 1 || !strings.Contains(cancelled[0].Note, "missing live fire price") {
			t.Fatalf("expected cancelled lifecycle noting missing live fire price, got %+v err=%v", cancelled, err)
		}
	})
}

// F8(c) regression test: absurd expires_in_bars (review's 61489147 that
// previously wrapped int64 duration multiplication to +5.44m) is rejected
// fail-closed in BOTH validateHunterV7LLMTrigger and
// registerHunterV7ConditionalEntryWithOptions.
func TestU12b_F8_ExpiresInBarsOverflowRejectedFailClosed(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 30, 0, time.UTC)
	st := newLifecycleStore(t)

	// 1. Through runGuardedDecision -> validateHunterV7LLMTrigger fails closed with llm_trigger_invalid.
	at, ft := p02Trader(t, "u12b-f8-overflow", true, st, 101.0)
	at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	ctx, d := u12NonStampedShortCase(
		101.0,
		[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
		&kernel.DecisionTrigger{
			TriggerPrice:      100.0,
			RequiredClose:     "5m_or_15m_close_below_trigger",
			ExpiresInBars:     61489147, // previously wrapped int64 to +5.44m!
			ActionIfTriggered: "open_short",
		},
	)
	act := store.DecisionAction{Action: d.Action, Symbol: d.Symbol}
	if ok := at.runGuardedDecision(ctx, d, &act, &store.DecisionRecord{}, t0); ok {
		t.Fatalf("overflowing expires_in_bars=61489147 must be rejected fail-closed, got act=%+v", act)
	}
	if act.BlockedReasonCode != store.V7BlockedReasonLLMTriggerInvalid || ft.opens != 0 || len(at.pendingConditionalEntries()) != 0 {
		t.Fatalf("expected llm_trigger_invalid with 0 opens/pending, got code=%q opens=%d pending=%d err=%s",
			act.BlockedReasonCode, ft.opens, len(at.pendingConditionalEntries()), act.Error)
	}

	// 2. Direct call to registerHunterV7ConditionalEntryWithOptions also rejects before multiplication.
	regErr := at.registerHunterV7ConditionalEntryWithOptions(ctx, d, "short", &store.DecisionAction{}, t0, hunterV7ConditionalRegisterOptions{
		LLMTriggerConditional: true,
		LLMTriggerCode:        "5m_or_15m_close_below_trigger",
		TriggerOverride:       100.0,
		InvalidationOverride:  103.0,
		ExpiresInBars:         61489147,
	})
	if regErr == nil || len(at.pendingConditionalEntries()) != 0 {
		t.Fatalf("direct registerHunterV7ConditionalEntryWithOptions must reject overflowing expires_in_bars=61489147, got err=%v pending=%d",
			regErr, len(at.pendingConditionalEntries()))
	}
}
