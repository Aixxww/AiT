package kernel

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/market"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U11 (P1-1) — Native ladder rebound_pending -> U9 pullback conditional
// ============================================================================

func u11LadderReboundSignal(lastPrice, atr15mPct float64) local.V7SignalOutput {
	execCtx := &local.V7ExecutionContext{
		DataQuality: "complete_for_execution",
		Timeframes:  map[string]local.V7ExecutionTimeframeSummary{},
	}
	if atr15mPct > 0 {
		execCtx.Timeframes["15m"] = local.V7ExecutionTimeframeSummary{
			Timeframe: "15m",
			HasATR:    true,
			ATRPct:    atr15mPct,
			LastClose: 100.8,
		}
		execCtx.Timeframes["5m"] = local.V7ExecutionTimeframeSummary{
			Timeframe: "5m",
			LastClose: 100.8,
		}
	}
	zone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}
	return local.V7SignalOutput{
		SignalID:         "sig-u11-ladder-short",
		Symbol:           "ICNTUSDT",
		Direction:        local.V7DirShort,
		SetupType:        local.V7SetupAltLadderShort,
		Status:           local.V7StatusCandidate,
		ExecutionQuality: local.V7ExecNearConfirm,
		Confidence:       "B",
		RiskLevel:        local.V7RiskLow,
		MarketRegime:     local.V7RegimeTrendDown,
		AIPriority:       72,
		SetupScore:       76,
		TimingScore:      66,
		RegimeFitScore:   80,
		LiquidityScore:   90,
		RiskScore:        15,
		ReasonCodes: []string{
			"alt_ladder_breakdown_short",
			"alt_ladder_downshift_mid",
			"alt_ladder_taker_sell",
			"alt_ladder_long_flush",
		},
		EntryZone:        zone,
		Invalidation:     local.V7InvalidationRule{Price: 103.5, Reason: "alt_ladder_short_reclaim_stop"},
		Targets:          []local.V7Target{{Price: 94.0}, {Price: 90.0}},
		TP0Price:         99.4,
		TP1Price:         94.0,
		TP2Price:         90.0,
		RequiredConfirms: []string{"live_price_in_entry_zone", "taker_buy_15m_lt_0_48", "5m_or_15m_close_below_trigger", "taker_flow_not_flipping_against_direction"},
		ConfirmSummary: &local.V7ConfirmationSummary{
			PassedHard:        true,
			PassedReview:      false,
			EntryZonePosition: 50,
			MissingReview: []local.V7ConfirmationCheck{
				{
					Code:      "5m_or_15m_close_below_trigger",
					Passed:    false,
					Actual:    100.8,
					Threshold: 100.0,
					Severity:  local.V7ConfirmReviewWait,
					Reason:    "short trigger has not cleared entry-zone lower bound on closed 5m/15m bar",
				},
			},
		},
		PriceCtx: &local.V7PriceContext{
			Last:      lastPrice,
			Change1h:  -3.2,
			Change4h:  -9.5,
			Change24h: -12.0,
			ATR1h:     2.2,
			ATR4h:     4.5,
			VWAP15m:   101.2,
		},
		DerivativesCtx: &local.V7DerivativesContext{
			OIValue:     15_000_000,
			OIChange1h:  -2.5,
			OIChange4h:  -4.0,
			TakerBuy15m: 0.42,
		},
		ExecutionContext: execCtx,
	}
}

func u11Geometry(enabled bool) HunterV7ExecutionGeometry {
	cfg := store.GetDefaultStrategyConfig("en")
	cfg.CoinSource.SourceType = "hunter_v7"
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	if enabled {
		// Default Classes=[TRIGGER] only — MUST NOT widen classes to IMPULSE.
		cfg.CoinSource.Hunter = &store.HunterConfig{
			V7ConditionalEntry: &store.V7ConditionalEntryConfig{Enabled: true},
		}
	}
	return HunterV7ExecutionGeometryForConfig(&cfg)
}

func TestU11_ReboundOnlyPromotesConditionalWhenEnabledAndStaysWatchWhenDisabled(t *testing.T) {
	// Verify Classes=[TRIGGER] is NOT widened.
	gEnabled := u11Geometry(true)
	if !gEnabled.ConditionalEntryEnabled {
		t.Fatalf("expected ConditionalEntryEnabled=true")
	}
	if gEnabled.ConditionalClasses[store.V7ClassImpulse] {
		t.Fatalf("ConditionalClasses must NOT include IMPULSE: %v", gEnabled.ConditionalClasses)
	}
	if !gEnabled.ConditionalClasses[store.V7ClassTrigger] || len(gEnabled.ConditionalClasses) != 1 {
		t.Fatalf("ConditionalClasses must remain [TRIGGER] only: %v", gEnabled.ConditionalClasses)
	}

	// 1. Disabled -> byte-identical WATCH / alt_ladder_short_rebound_pending.
	// Use actual overshot price (99.60 < Lower 100.0) per F4 rebound-state gating.
	sig := u11LadderReboundSignal(99.60, 2.0)
	off := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", u11Geometry(false))
	if len(off) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(off))
	}
	if off[0].V7ExecutionTier != "WATCH" || off[0].V7TierReason != "alt_ladder_short_rebound_pending" ||
		off[0].V7ConditionalEntry || off[0].V7ConditionalSource != "" || off[0].V7TriggerPrice != 0 {
		t.Fatalf("disabled must stay WATCH/rebound_pending unchanged: tier=%s reason=%s cond=%v src=%q trig=%v",
			off[0].V7ExecutionTier, off[0].V7TierReason, off[0].V7ConditionalEntry, off[0].V7ConditionalSource, off[0].V7TriggerPrice)
	}

	// 2. Enabled -> REVIEWABLE / alt_ladder_short_rebound_conditional with derived trigger = raw zone.Lower (100.0).
	on := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", gEnabled)
	c := on[0]
	if c.V7ExecutionTier != "REVIEWABLE" || c.V7TierReason != HunterV7AltLadderShortReboundConditionalReason {
		t.Fatalf("enabled: got %s/%s, want REVIEWABLE/%s", c.V7ExecutionTier, c.V7TierReason, HunterV7AltLadderShortReboundConditionalReason)
	}
	if !c.V7ConditionalEntry || c.V7ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback {
		t.Fatalf("expected conditional stamp + source, got cond=%v src=%q", c.V7ConditionalEntry, c.V7ConditionalSource)
	}
	if math.Abs(c.V7TriggerPrice-100.0) > 1e-9 || math.Abs(c.V7RRReferencePrice-100.0) > 1e-9 {
		t.Fatalf("derived trigger=%v rrRef=%v, want 100.0", c.V7TriggerPrice, c.V7RRReferencePrice)
	}

	// 3. Overshoot below raw zone (99.0 < effLower 99.3, live_price_in_entry_zone also in MissingReview)
	// in BOTH reversed order AND real ExplainScore order (F6: live_price_in_entry_zone FIRST).
	for _, order := range []string{"close_first", "live_zone_first_explain_score_order"} {
		sigOvershoot := u11LadderReboundSignal(99.0, 2.0)
		liveZoneChk := local.V7ConfirmationCheck{
			Code: "live_price_in_entry_zone", Passed: false, Actual: 99.0, Threshold: 100.0, Severity: local.V7ConfirmReviewWait,
		}
		if order == "close_first" {
			sigOvershoot.ConfirmSummary.MissingReview = append(sigOvershoot.ConfirmSummary.MissingReview, liveZoneChk)
		} else {
			sigOvershoot.ConfirmSummary.MissingReview = append([]local.V7ConfirmationCheck{liveZoneChk}, sigOvershoot.ConfirmSummary.MissingReview...)
		}
		overOff := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sigOvershoot}, "BOTH", u11Geometry(false))[0]
		if overOff.V7ExecutionTier != "WATCH" || overOff.V7TierReason != "alt_ladder_short_rebound_pending" || overOff.V7ConditionalEntry {
			t.Fatalf("%s disabled: got %s/%s cond=%v, want WATCH/alt_ladder_short_rebound_pending", order, overOff.V7ExecutionTier, overOff.V7TierReason, overOff.V7ConditionalEntry)
		}
		over := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sigOvershoot}, "BOTH", gEnabled)[0]
		if over.V7ExecutionTier != "REVIEWABLE" || over.V7TierReason != HunterV7AltLadderShortReboundConditionalReason || !over.V7ConditionalEntry || math.Abs(over.V7TriggerPrice-100.0) > 1e-9 {
			t.Fatalf("%s enabled: breakout-side overshoot should promote conditional: tier=%s reason=%s cond=%v trig=%v",
				order, over.V7ExecutionTier, over.V7TierReason, over.V7ConditionalEntry, over.V7TriggerPrice)
		}
		if !over.V7PriceOutsideEntryZone {
			t.Fatalf("%s: overshoot beyond band should keep V7PriceOutsideEntryZone=true", order)
		}
	}

	// 4. Decision hydration carries conditional entry + source + trigger + invalidation
	// identically for exact and whitespace-padded SelectedHunterV7SignalID (F1).
	ds := []Decision{
		{Symbol: c.Symbol, Action: "open_short", SelectedHunterV7SignalID: c.V7SignalID},
		{Symbol: c.Symbol, Action: "open_short", SelectedHunterV7SignalID: "  " + c.V7SignalID + " \t"},
	}
	hydrateHunterV7DecisionExecutionPlans(ds, on)
	for idx, d := range ds {
		if d.SelectedHunterV7SignalID != c.V7SignalID ||
			!d.HunterV7ConditionalEntry ||
			d.HunterV7ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback ||
			math.Abs(d.HunterV7TriggerPrice-100.0) > 1e-9 ||
			math.Abs(d.HunterV7InvalidationPrice-103.5) > 1e-9 {
			t.Fatalf("decision[%d] unexpected hydrated decision: %+v", idx, d)
		}
	}
	// extractDecisions also trims SelectedHunterV7SignalID (F1).
	rawReply := `<decision>[{"symbol":"ICNTUSDT","action":"open_short","leverage":5,"position_size_usd":50,"price":100.0,"stop_loss":103.0,"take_profit":94.0,"confidence":80,"selected_hunter_v7_signal_id":" ` + c.V7SignalID + ` "}]</decision>`
	extracted, err := extractDecisions(rawReply)
	if err != nil || len(extracted) != 1 || extracted[0].SelectedHunterV7SignalID != c.V7SignalID {
		t.Fatalf("extractDecisions must trim SelectedHunterV7SignalID: got %+v err=%v", extracted, err)
	}
}

func TestU11_ReboundPlusAdditionalBlockerStaysUnchanged(t *testing.T) {
	gEnabled := u11Geometry(true)

	cases := []struct {
		name   string
		mutate func(*local.V7SignalOutput)
	}{
		{
			name: "additional_taker_confirmation_missing",
			mutate: func(s *local.V7SignalOutput) {
				s.ConfirmSummary.MissingReview = append(s.ConfirmSummary.MissingReview, local.V7ConfirmationCheck{
					Code: "taker_buy_15m_lt_0_48", Passed: false, Actual: 0.51, Threshold: 0.48, Severity: local.V7ConfirmReviewWait,
				})
			},
		},
		{
			name: "hard_rr_block_present",
			mutate: func(s *local.V7SignalOutput) {
				s.ConfirmSummary.PassedHard = false
				s.ConfirmSummary.MissingHard = []local.V7ConfirmationCheck{{Code: local.V7ConfirmRiskRewardMinRR, Passed: false, Severity: local.V7ConfirmHardBlock}}
			},
		},
		{
			name: "rr_below_floor_at_trigger",
			mutate: func(s *local.V7SignalOutput) {
				// Trigger 100.0, Invalidation 103.5 (3.5% risk), Target 97.5 (2.5% reward -> RR 0.71 < 1.2).
				s.Targets = []local.V7Target{{Price: 97.5}}
				s.TP1Price = 97.5
				s.TP2Price = 97.5
			},
		},
		{
			name: "late_short_risk_tag",
			mutate: func(s *local.V7SignalOutput) {
				s.RiskTags = append(s.RiskTags, "alt_ladder_late_short_risk")
			},
		},
		{
			name: "do_not_open_until_confirmed",
			mutate: func(s *local.V7SignalOutput) {
				s.RiskTags = append(s.RiskTags, "do_not_open_until_confirmed")
			},
		},
		{
			name: "chase_risk_quality",
			mutate: func(s *local.V7SignalOutput) {
				s.ExecutionQuality = local.V7ExecChaseRisk
			},
		},
		{
			name: "conflict_watch_status",
			mutate: func(s *local.V7SignalOutput) {
				s.Status = local.V7StatusConflictWatch
			},
		},
		{
			name: "htf_bullish_against_short",
			mutate: func(s *local.V7SignalOutput) {
				s.RiskTags = append(s.RiskTags, local.V7HTFAgainstDirectionTag)
			},
		},
		{
			name: "missing_atr_cannot_derive_trigger",
			mutate: func(s *local.V7SignalOutput) {
				s.ExecutionContext.Timeframes["15m"] = local.V7ExecutionTimeframeSummary{Timeframe: "15m", LastClose: 100.8}
			},
		},
		{
			name: "stop_side_above_zone_upper",
			mutate: func(s *local.V7SignalOutput) {
				s.PriceCtx.Last = 102.5
			},
		},
		{
			name: "already_invalidated",
			mutate: func(s *local.V7SignalOutput) {
				s.PriceCtx.Last = 103.6
			},
		},
		{
			name: "missing_liquidity_data",
			mutate: func(s *local.V7SignalOutput) {
				s.LiquidityScore = 0
			},
		},
		{
			name: "weak_taker_fails_reviewable_floor",
			mutate: func(s *local.V7SignalOutput) {
				s.DerivativesCtx.TakerBuy15m = 0.51 // fails short taker alignment ceiling (<= 0.48)
			},
		},
		{
			name: "correlation_floor_context_tag",
			mutate: func(s *local.V7SignalOutput) {
				s.RiskTags = append(s.RiskTags, local.V7CorrelationFloorContextTag)
			},
		},
		// F4 negative cases: missing/zero live price, in-zone without overshoot,
		// trader-level wait-only risk combos, stale_data_risk without fresh_micro_confirmed.
		{
			name: "missing_price_context_fails_closed",
			mutate: func(s *local.V7SignalOutput) {
				s.PriceCtx = nil
			},
		},
		{
			name: "zero_last_price_fails_closed",
			mutate: func(s *local.V7SignalOutput) {
				s.PriceCtx.Last = 0
			},
		},
		{
			name: "in_zone_never_overshot_not_rebound",
			mutate: func(s *local.V7SignalOutput) {
				s.PriceCtx.Last = 101.80
			},
		},
		{
			name: "wait_only_combo_high_vol_stop_tightened",
			mutate: func(s *local.V7SignalOutput) {
				s.RiskTags = append(s.RiskTags, "high_volatility", "execution_stop_tightened")
			},
		},
		{
			name: "wait_only_combo_high_vol_confidence_c",
			mutate: func(s *local.V7SignalOutput) {
				s.RiskTags = append(s.RiskTags, "high_volatility")
				s.Confidence = "C"
			},
		},
		{
			name: "stale_data_risk_without_fresh_micro",
			mutate: func(s *local.V7SignalOutput) {
				s.RiskTags = append(s.RiskTags, "stale_data_risk")
			},
		},
		{
			name: "live_price_in_entry_zone_only_not_rebound_pending",
			mutate: func(s *local.V7SignalOutput) {
				s.ConfirmSummary.MissingReview = []local.V7ConfirmationCheck{
					{Code: "live_price_in_entry_zone", Passed: false, Actual: 99.0, Threshold: 100.0, Severity: local.V7ConfirmReviewWait},
				}
			},
		},
		{
			name: "explain_score_order_with_extra_taker_blocker",
			mutate: func(s *local.V7SignalOutput) {
				s.ConfirmSummary.MissingReview = []local.V7ConfirmationCheck{
					{Code: "live_price_in_entry_zone", Passed: false, Actual: 99.0, Threshold: 100.0, Severity: local.V7ConfirmReviewWait},
					{Code: "taker_buy_15m_lt_0_48", Passed: false, Actual: 0.51, Threshold: 0.48, Severity: local.V7ConfirmReviewWait},
					{Code: "5m_or_15m_close_below_trigger", Passed: false, Actual: 100.8, Threshold: 100.0, Severity: local.V7ConfirmReviewWait},
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := u11LadderReboundSignal(99.60, 2.0)
			tc.mutate(&sig)
			gotOn := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", gEnabled)[0]
			gotOff := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", u11Geometry(false))[0]
			if gotOn.V7ExecutionTier != gotOff.V7ExecutionTier || gotOn.V7TierReason != gotOff.V7TierReason {
				t.Fatalf("blocker %s moved tier/reason: enabled=%s/%s vs disabled=%s/%s",
					tc.name, gotOn.V7ExecutionTier, gotOn.V7TierReason, gotOff.V7ExecutionTier, gotOff.V7TierReason)
			}
			if gotOn.V7ConditionalEntry || gotOn.V7ConditionalSource != "" || gotOn.V7TriggerPrice != 0 {
				t.Fatalf("blocker %s must not stamp conditional: cond=%v src=%q trig=%v",
					tc.name, gotOn.V7ConditionalEntry, gotOn.V7ConditionalSource, gotOn.V7TriggerPrice)
			}
		})
	}
}

func TestU11_PromptPayloadPresentation_LegacyAndHybridV2(t *testing.T) {
	cfg := store.GetDefaultStrategyConfig("en")
	cfg.CoinSource.SourceType = "hunter_v7"
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	cfg.CoinSource.Hunter = &store.HunterConfig{
		V7ConditionalEntry: &store.V7ConditionalEntryConfig{Enabled: true},
	}
	e := NewStrategyEngine(&cfg)

	sig := u11LadderReboundSignal(99.60, 2.0)
	sig.ExecutionContext.Timeframes["15m"] = local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", HasATR: true, ATRPct: 2.0, LastClose: 100.0,
	} // ATR15m = 2.0 -> k*ATR = 0.70 -> effZone = [99.30, 102.0]
	cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", e.hunterV7ExecutionGeometry())
	coin := cands[0]

	// 1. Legacy payload (full + compact) carries explicit rebound state, derived trigger, U10 band geometry,
	// conditional_on_trigger permission, pullback mode, and decide_before_trigger role.
	payload := buildHunterV7PromptPayload(coin)
	if payload.ExecutionContract.EntryPermission != "conditional_on_trigger" ||
		math.Abs(payload.ExecutionContract.TriggerPrice-100.0) > 1e-9 ||
		payload.ExecutionContract.ConditionalEntryMode != store.V7ConditionalModePullbackRejection ||
		payload.ExecutionContract.ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback ||
		payload.ExecutionContract.ReboundState != "rebound_pending" ||
		payload.ExecutionContract.ConditionalTriggerConfirm != local.V7ConfirmPullbackRejection ||
		payload.ExecutionContract.LLMRole != store.V7LLMRoleDecideBeforeTrigger {
		t.Fatalf("unexpected legacy execution_contract: %+v", payload.ExecutionContract)
	}
	if payload.ExecutionGeometry == nil ||
		math.Abs(payload.ExecutionGeometry.EffectiveEntryZoneLower-99.30) > 1e-6 ||
		math.Abs(payload.ExecutionGeometry.EffectiveEntryZoneUpper-102.0) > 1e-6 ||
		math.Abs(payload.ExecutionGeometry.TriggerPrice-100.0) > 1e-9 {
		t.Fatalf("unexpected legacy execution_geometry: %+v", payload.ExecutionGeometry)
	}
	compactRaw, err := json.Marshal(payload.compactView())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"tier_reason":"alt_ladder_short_rebound_conditional"`,
		`"entry_permission":"conditional_on_trigger"`,
		`"conditional_entry_mode":"pullback_zone_reentry_rejection"`,
		`"rebound_state":"rebound_pending"`,
		`"llm_role":"decide_before_trigger"`,
	} {
		if !strings.Contains(string(compactRaw), want) {
			t.Fatalf("compact payload missing %s: %s", want, string(compactRaw))
		}
	}

	// 2. Hybrid v2 payload carries role_decide_before_trigger, conditional_on_trigger,
	// pullback mode, rebound_pending, derived trigger, and U10 effective band geometry.
	v2 := e.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   coin,
		Data:   &market.Data{Symbol: coin.Symbol, CurrentPrice: 99.60},
		Tier:   coin.V7ExecutionTier,
		Reason: coin.V7TierReason,
	}, time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC), e.hunterV7ExecutionGeometry())
	if v2.Execution.Tier != "tier_REVIEWABLE" ||
		v2.Execution.TierReason != HunterV7AltLadderShortReboundConditionalReason ||
		v2.Execution.EntryPermission != "conditional_on_trigger" ||
		v2.Execution.LLMRole != "role_decide_before_trigger" ||
		v2.Execution.ConditionalEntryMode != store.V7ConditionalModePullbackRejection ||
		v2.Execution.ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback ||
		v2.Execution.ConditionalTriggerConfirm != local.V7ConfirmPullbackRejection {
		t.Fatalf("unexpected hybrid_v2 execution: %+v", v2.Execution)
	}
	if v2.Signal.ReboundState != "rebound_pending" ||
		math.Abs(v2.Signal.TriggerPrice-100.0) > 1e-9 ||
		math.Abs(v2.Signal.EffectiveEntryZoneLowerPrice-99.30) > 1e-6 ||
		math.Abs(v2.Signal.EffectiveEntryZoneUpperPrice-102.0) > 1e-6 {
		t.Fatalf("unexpected hybrid_v2 signal: %+v", v2.Signal)
	}
}

func TestU11_FinalizeHunterV7Tiers_ClearsStaleConditionalWhenResolvedAtPromptTime(t *testing.T) {
	cfg := store.GetDefaultStrategyConfig("en")
	cfg.CoinSource.SourceType = "hunter_v7"
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	cfg.CoinSource.Hunter = &store.HunterConfig{
		V7ConditionalEntry: &store.V7ConditionalEntryConfig{Enabled: true},
	}
	e := NewStrategyEngine(&cfg)

	sig := u11LadderReboundSignal(99.60, 2.0)
	sig.ExecutionQuality = local.V7ExecReady
	cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", e.hunterV7ExecutionGeometry())
	if !cands[0].V7ConditionalEntry || cands[0].V7TierReason != HunterV7AltLadderShortReboundConditionalReason {
		t.Fatalf("expected assembled rebound conditional, got %s/%s cond=%v", cands[0].V7ExecutionTier, cands[0].V7TierReason, cands[0].V7ConditionalEntry)
	}

	// Closed 5m bar at prompt time settles 5m_or_15m_close_below_trigger (close 99.8 <= 100.0) -> EXECUTABLE, no longer conditional.
	promptTime := time.Date(2026, 11, 28, 10, 5, 5, 0, time.UTC)
	ctx := &Context{
		PromptTime:     promptTime,
		CandidateCoins: cands,
		MarketDataMap: map[string]*market.Data{
			"ICNTUSDT": {
				Symbol:       "ICNTUSDT",
				CurrentPrice: 99.8,
				TimeframeData: map[string]*market.TimeframeSeriesData{
					"5m": {
						Timeframe: "5m",
						Klines: []market.KlineBar{
							{Time: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC).UnixMilli(), Open: 100.6, High: 100.7, Low: 99.7, Close: 99.8, Volume: 1000},
						},
					},
					"15m": {
						Timeframe:   "15m",
						EMA20Values: []float64{100.5},
						ATR14:       2.0,
						Klines: []market.KlineBar{
							{Time: time.Date(2026, 11, 28, 9, 45, 0, 0, time.UTC).UnixMilli(), Open: 100.8, High: 100.9, Low: 99.7, Close: 99.8, Volume: 3000},
						},
					},
				},
			},
		},
	}
	e.FinalizeHunterV7Tiers(ctx)
	got := ctx.CandidateCoins[0]
	if got.V7ExecutionTier != "EXECUTABLE" || got.V7ConditionalEntry || got.V7ConditionalSource != "" || got.V7TriggerPrice != 0 {
		t.Fatalf("resolved candidate must clear conditional stamp: tier=%s reason=%s cond=%v src=%q trig=%v",
			got.V7ExecutionTier, got.V7TierReason, got.V7ConditionalEntry, got.V7ConditionalSource, got.V7TriggerPrice)
	}
}

// TestU11_GoldenUniverseDiffOnlyTouchesLadderRebound verifies golden discipline:
// toggling v7_conditional_entry.enabled on the frozen 2026-07-26 universe moves
// ONLY native ladder rebound_pending rows (zero other rows change).
func TestU11_GoldenUniverseDiffOnlyTouchesLadderRebound(t *testing.T) {
	fixturePath := filepath.Join("..", "provider", "local", "testdata", "golden", "universe-20260726.json")
	fixture, err := local.LoadV7GoldenFixture(fixturePath)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	res := local.NewV7Router().RouteDetailed(fixture.Universe, fixture.Regime, fixture.Config)

	cfgOff := store.GetDefaultStrategyConfig("zh")
	cfgOff.CoinSource.SourceType = "hunter_v7"
	gOff := HunterV7ExecutionGeometryForConfig(&cfgOff)

	cfgOn := store.GetDefaultStrategyConfig("zh")
	cfgOn.CoinSource.SourceType = "hunter_v7"
	cfgOn.CoinSource.Hunter = &store.HunterConfig{
		V7ConditionalEntry: &store.V7ConditionalEntryConfig{Enabled: true},
	}
	gOn := HunterV7ExecutionGeometryForConfig(&cfgOn)

	cOff := AssembleHunterV7CandidateCoins(res.OutputSignals, "BOTH", gOff)
	cOn := AssembleHunterV7CandidateCoins(res.OutputSignals, "BOTH", gOn)
	if len(cOff) != len(cOn) {
		t.Fatalf("candidate count changed: %d -> %d", len(cOff), len(cOn))
	}
	moved := 0
	for i := range cOff {
		a, b := cOff[i], cOn[i]
		if a.V7ExecutionTier != b.V7ExecutionTier || a.V7TierReason != b.V7TierReason || a.V7ConditionalEntry != b.V7ConditionalEntry {
			moved++
			if a.V7SetupType != "alt_ladder_breakdown_short" || a.V7TierReason != "alt_ladder_short_rebound_pending" ||
				b.V7ExecutionTier != "REVIEWABLE" || b.V7TierReason != HunterV7AltLadderShortReboundConditionalReason || !b.V7ConditionalEntry {
				t.Fatalf("unexpected non-ladder-rebound row moved: %s %s: %s/%s (cond=%v) -> %s/%s (cond=%v)",
					a.Symbol, a.V7SetupType, a.V7ExecutionTier, a.V7TierReason, a.V7ConditionalEntry,
					b.V7ExecutionTier, b.V7TierReason, b.V7ConditionalEntry)
			}
			t.Logf("ladder rebound row moved as expected: %s %s %s/%s -> %s/%s (trigger=%.6f)",
				a.Symbol, a.V7SetupType, a.V7ExecutionTier, a.V7TierReason, b.V7ExecutionTier, b.V7TierReason, b.V7TriggerPrice)
		}
	}
	t.Logf("golden universe-20260726 diff: %d/%d rows moved (all ladder rebound_pending)", moved, len(cOff))
}

// TestU11_F4_PromotionGatedStrictlyToScanAssembly verifies F4:
// (a) A WATCH candidate at scan time (e.g. price above Upper) must NOT promote
// when reached from FinalizeHunterV7Tiers / hunterV7PromptItems even if live
// price subsequently drops below Lower.
// (b) ClassifyHunterV7CandidateTierForRuntime must NEVER promote a WATCH
// candidate.
// (c) ConditionalClasses alone with ConditionalEntryEnabled=false must NOT
// enable ladder rebound promotion.
func TestU11_F4_PromotionGatedStrictlyToScanAssembly(t *testing.T) {
	cfg := store.GetDefaultStrategyConfig("en")
	cfg.CoinSource.SourceType = "hunter_v7"
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 6.0
	cfg.CoinSource.Hunter = &store.HunterConfig{
		V7ConditionalEntry: &store.V7ConditionalEntryConfig{Enabled: true},
	}
	e := NewStrategyEngine(&cfg)
	gEnabled := e.hunterV7ExecutionGeometry()

	// Scan-time lastPrice=102.5 (> Upper 102.0) -> stays WATCH at assembly.
	sig := u11LadderReboundSignal(102.5, 2.0)
	cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", gEnabled)
	if cands[0].V7ExecutionTier != "WATCH" || cands[0].V7ConditionalEntry {
		t.Fatalf("expected WATCH at assembly for price above Upper, got %s/%s cond=%v",
			cands[0].V7ExecutionTier, cands[0].V7TierReason, cands[0].V7ConditionalEntry)
	}

	// Prompt-final live price drops to 99.60 (overshot below Lower): MUST NOT promote at prompt time!
	ctx := &Context{
		PromptTime:     time.Date(2026, 11, 28, 10, 5, 5, 0, time.UTC),
		CandidateCoins: cands,
		MarketDataMap: map[string]*market.Data{
			"ICNTUSDT": {Symbol: "ICNTUSDT", CurrentPrice: 99.60},
		},
	}
	e.FinalizeHunterV7Tiers(ctx)
	got := ctx.CandidateCoins[0]
	if got.V7ExecutionTier != "WATCH" || got.V7ConditionalEntry || got.V7ConditionalSource != "" {
		t.Fatalf("FinalizeHunterV7Tiers must NEVER promote WATCH rebound candidate: got %s/%s cond=%v src=%q",
			got.V7ExecutionTier, got.V7TierReason, got.V7ConditionalEntry, got.V7ConditionalSource)
	}

	// Runtime classifier must NEVER promote even when coin has overshot price and ConditionalEntryEnabled=true.
	overshot := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{u11LadderReboundSignal(99.60, 2.0)}, "BOTH", u11Geometry(false))[0]
	rtTier, rtReason := ClassifyHunterV7CandidateTierForRuntime(overshot, gEnabled)
	if rtTier != "WATCH" || rtReason != "alt_ladder_short_rebound_pending" {
		t.Fatalf("ClassifyHunterV7CandidateTierForRuntime must NEVER promote: got %s/%s", rtTier, rtReason)
	}

	// ConditionalClasses alone with ConditionalEntryEnabled=false must NOT promote at assembly.
	gClassesOnly := u11Geometry(false)
	gClassesOnly.ConditionalClasses = map[string]bool{store.V7ClassTrigger: true}
	res := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{u11LadderReboundSignal(99.60, 2.0)}, "BOTH", gClassesOnly)[0]
	if res.V7ExecutionTier != "WATCH" || res.V7ConditionalEntry {
		t.Fatalf("ConditionalClasses alone must not enable U11 promotion: got %s/%s cond=%v",
			res.V7ExecutionTier, res.V7TierReason, res.V7ConditionalEntry)
	}
}

// TestU11_F5_StampingFidelity_T2Drift4AAnd4B verifies F5 + Check +A:
// #162/T2 V7ConditionalEntry is decided ONCE at assembly and NEVER overwritten
// by hunterV7PromptItems or FinalizeHunterV7Tiers (both disabled and enabled).
func TestU11_F5_StampingFidelity_T2Drift4AAnd4B(t *testing.T) {
	mkEngine := func(condEnabled bool) *StrategyEngine {
		cfg := store.GetDefaultStrategyConfig("en")
		cfg.CoinSource.SourceType = "hunter_v7"
		cfg.RiskControl.MinRiskRewardRatio = 1.2
		cfg.RiskControl.MinStopLossPriceMovePct = 0.5
		cfg.RiskControl.MaxTakeProfitPriceMovePct = 6.0
		cfg.CoinSource.Hunter = &store.HunterConfig{
			V7T2Enabled:        true,
			V7ConditionalEntry: &store.V7ConditionalEntryConfig{Enabled: condEnabled},
			V7Prompt:           &store.V7PromptConfig{PayloadVersion: store.V7PayloadVersionHybridV2},
		}
		return NewStrategyEngine(&cfg)
	}

	for _, condEnabled := range []bool{false, true} {
		name := "disabled"
		if condEnabled {
			name = "enabled"
		}
		t.Run("4A_t2_assembled_reviewable_demoted_to_watch_"+name, func(t *testing.T) {
			e := mkEngine(condEnabled)
			coin := CandidateCoin{
				Symbol:             "TRIGUSDT",
				Direction:          "LONG",
				V7SignalID:         "sig-t2-4a",
				V7SetupType:        "ignition_early_long",
				V7Stack:            local.V7StackT2,
				V7SignalClass:      store.V7ClassTrigger,
				V7LifecycleState:   "ARMED",
				V7ExecutionTier:    "REVIEWABLE",
				V7TierReason:       "t2_awaiting_trigger_passthrough_trigger_armed",
				V7ConditionalEntry: true,
				V7TriggerPrice:     100.0,
				V7RRReferencePrice: 100.0,
				V7EntryZone:        local.V7PriceZone{Lower: 99.5, Upper: 100.0},
				V7Invalidation:     local.V7InvalidationRule{Price: 98.5},
				V7Targets:          []local.V7Target{{Price: 100.5}},
				V7TP1Price:         100.5,
				V7LiquidityScore:   90,
				V7PriceContext:     &local.V7PriceContext{Last: 100.0},
				V7ConfirmSummary:   &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
			}
			ctx := &Context{
				PromptTime:     time.Date(2026, 11, 28, 10, 5, 0, 0, time.UTC),
				CandidateCoins: []CandidateCoin{coin},
				MarketDataMap: map[string]*market.Data{
					"TRIGUSDT": {Symbol: "TRIGUSDT", CurrentPrice: 100.0},
				},
			}
			items := e.finalizeHunterV7Tiers(ctx, nil)
			if len(items) != 1 {
				t.Fatalf("expected 1 prompt item, got %d", len(items))
			}
			if items[0].Tier != "WATCH" {
				t.Fatalf("precondition: expected demotion to WATCH, got %s/%s", items[0].Tier, items[0].Reason)
			}
			if !items[0].Coin.V7ConditionalEntry || !ctx.CandidateCoins[0].V7ConditionalEntry {
				t.Fatalf("4A drift: V7ConditionalEntry was overwritten to false (item=%v ctx=%v)",
					items[0].Coin.V7ConditionalEntry, ctx.CandidateCoins[0].V7ConditionalEntry)
			}
			legacy := buildHunterV7ExecutionContract(items[0].Coin)
			if legacy.EntryPermission != "conditional_on_trigger" || math.Abs(legacy.TriggerPrice-100.0) > 1e-9 {
				t.Fatalf("4A legacy payload drift: %+v", legacy)
			}
			v2 := e.buildHunterV7V2Payload(items[0], ctx.PromptTime, e.hunterV7ExecutionGeometry())
			if v2.Execution.EntryPermission != "conditional_on_trigger" || v2.Execution.LLMRole != "role_decide_before_trigger" {
				t.Fatalf("4A hybrid_v2 payload drift: %+v", v2.Execution)
			}
		})

		t.Run("4B_t2_assembled_watch_upgraded_to_reviewable_"+name, func(t *testing.T) {
			e := mkEngine(condEnabled)
			coin := CandidateCoin{
				Symbol:             "TRIGUSDT",
				Direction:          "LONG",
				V7SignalID:         "sig-t2-4b",
				V7SetupType:        "ignition_early_long",
				V7Stack:            local.V7StackT2,
				V7SignalClass:      store.V7ClassTrigger,
				V7LifecycleState:   "ARMED",
				V7ExecutionTier:    "WATCH",
				V7TierReason:       hunterV7RRBelowFloorReason,
				V7ConditionalEntry: false,
				V7TriggerPrice:     100.0,
				V7RRReferencePrice: 100.0,
				V7EntryZone:        local.V7PriceZone{Lower: 99.5, Upper: 100.0},
				V7Invalidation:     local.V7InvalidationRule{Price: 98.5},
				V7Targets:          []local.V7Target{{Price: 103.5}},
				V7TP1Price:         103.5,
				V7LiquidityScore:   90,
				V7PriceContext:     &local.V7PriceContext{Last: 100.2},
				V7ConfirmSummary:   &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
			}
			ctx := &Context{
				PromptTime:     time.Date(2026, 11, 28, 10, 5, 0, 0, time.UTC),
				CandidateCoins: []CandidateCoin{coin},
				MarketDataMap: map[string]*market.Data{
					"TRIGUSDT": {Symbol: "TRIGUSDT", CurrentPrice: 99.2},
				},
			}
			items := e.finalizeHunterV7Tiers(ctx, nil)
			if len(items) != 1 {
				t.Fatalf("expected 1 prompt item, got %d", len(items))
			}
			wantReason := "t2_awaiting_trigger_passthrough_trigger_armed"
			if condEnabled {
				wantReason = "t2_trigger_conditional_armed"
			}
			if items[0].Tier != "REVIEWABLE" || items[0].Reason != wantReason {
				t.Fatalf("precondition: expected REVIEWABLE/%s, got %s/%s",
					wantReason, items[0].Tier, items[0].Reason)
			}
			if items[0].Coin.V7ConditionalEntry || ctx.CandidateCoins[0].V7ConditionalEntry {
				t.Fatalf("4B drift: V7ConditionalEntry was flipped to true (item=%v ctx=%v)",
					items[0].Coin.V7ConditionalEntry, ctx.CandidateCoins[0].V7ConditionalEntry)
			}
			legacy := buildHunterV7ExecutionContract(items[0].Coin)
			if legacy.EntryPermission != "live_confirmation_required" {
				t.Fatalf("4B legacy payload drift: got %+v, want live_confirmation_required", legacy)
			}
			v2 := e.buildHunterV7V2Payload(items[0], ctx.PromptTime, e.hunterV7ExecutionGeometry())
			if v2.Execution.EntryPermission != "live_confirmation_required" || v2.Execution.LLMRole != "role_full" {
				t.Fatalf("4B hybrid_v2 payload drift: %+v", v2.Execution)
			}
		})
	}
}

// TestU11_F8_HybridV2DoctrineNamesPullbackFieldsAndTrigger verifies F8:
// Hybrid V2 doctrine (EN and ZH) names all six U11 pullback fields and scopes
// 1m close-through vs 5m/15m pullback rejection truthfully without introducing
// any deleted fields.
func TestU11_F8_HybridV2DoctrineNamesPullbackFieldsAndTrigger(t *testing.T) {
	opts := hunterV7DoctrineV2Options{
		BarsPerTimeframe:   20,
		Timeframes:         []string{"5m", "15m", "1h", "4h"},
		ConditionalMinutes: 120,
	}
	wantTokens := []string{
		"rebound_state",
		"effective_entry_zone_lower_price",
		"effective_entry_zone_upper_price",
		"conditional_entry_mode",
		"conditional_source",
		"conditional_trigger_confirm",
		"ladder_rebound_pullback",
		"pullback_zone_reentry_rejection",
		"5m_or_15m_pullback_rejection_confirmed",
	}
	for _, lang := range []Language{LangEnglish, LangChinese} {
		doc := hunterV7DoctrineV2Prompt(lang, opts)
		for _, tok := range wantTokens {
			if !strings.Contains(doc, tok) {
				t.Errorf("lang=%s doctrine missing %q", lang, tok)
			}
		}
		if hits := u11DeletedHits(doc); len(hits) > 0 {
			t.Errorf("lang=%s doctrine introduced deleted tokens: %v", lang, hits)
		}
	}
}

// TestU11_F11_PostmortemRealReboundPendingReplay replays REAL rebound_pending
// rows from run-1 sig.jsonl (78 rows) and run-2 sig2b.json (62 rows) through
// BOTH AssembleHunterV7CandidateCoins AND FinalizeHunterV7Tiers with
// v7_conditional_entry.enabled=false and enabled=true, reporting exact counts.
func TestU11_F11_PostmortemRealReboundPendingReplay(t *testing.T) {
	postDir := "/home/hatch/workspace/ait-live-postmortem-20261128"
	if _, err := os.Stat(postDir); err != nil {
		t.Skipf("postmortem data directory not present: %v", err)
	}

	mkEngine := func(enabled bool) *StrategyEngine {
		cfg := store.GetDefaultStrategyConfig("en")
		cfg.CoinSource.SourceType = "hunter_v7"
		cfg.RiskControl.MinRiskRewardRatio = 1.2
		cfg.RiskControl.MinStopLossPriceMovePct = 2.0
		cfg.RiskControl.MaxTakeProfitPriceMovePct = 3.5
		cfg.RiskControl.MaxEntryPriceDeviationPct = 0.5
		cfg.CoinSource.Hunter = &store.HunterConfig{
			V7T2Enabled:        true,
			V7ConditionalEntry: &store.V7ConditionalEntryConfig{Enabled: enabled},
		}
		return NewStrategyEngine(&cfg)
	}

	// --- Run 2: sig2b.json (62 real rebound_pending rows with full raw_json) ---
	t.Run("run2_sig2b_62_rows", func(t *testing.T) {
		rawBytes, err := os.ReadFile(filepath.Join(postDir, "run2", "sig2b.json"))
		if err != nil {
			t.Fatalf("read sig2b.json: %v", err)
		}
		var rows []struct {
			TierReason string `json:"tier_reason"`
			RawJSON    string `json:"raw_json"`
		}
		if err := json.Unmarshal(rawBytes, &rows); err != nil {
			t.Fatalf("unmarshal sig2b.json: %v", err)
		}
		var sigs []local.V7SignalOutput
		for _, r := range rows {
			if r.TierReason != "alt_ladder_short_rebound_pending" || r.RawJSON == "" {
				continue
			}
			var s local.V7SignalOutput
			if err := json.Unmarshal([]byte(r.RawJSON), &s); err != nil {
				t.Fatalf("unmarshal raw_json: %v", err)
			}
			sigs = append(sigs, s)
		}
		if len(sigs) != 62 {
			t.Fatalf("expected 62 rebound_pending rows in sig2b.json, got %d", len(sigs))
		}

		runReplay := func(enabled bool) (assembledPromoted, finalizedPromoted int) {
			e := mkEngine(enabled)
			geom := e.hunterV7ExecutionGeometry()
			for _, s := range sigs {
				cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{s}, "BOTH", geom)
				if len(cands) != 1 {
					continue
				}
				c := cands[0]
				assemProm := c.V7ExecutionTier == "REVIEWABLE" && c.V7TierReason == HunterV7AltLadderShortReboundConditionalReason && c.V7ConditionalEntry
				if assemProm {
					assembledPromoted++
				}
				px := 0.0
				if c.V7PriceContext != nil {
					px = c.V7PriceContext.Last
				}
				ctx := &Context{
					PromptTime:     time.Date(2026, 11, 28, 18, 10, 0, 0, time.UTC),
					CandidateCoins: cands,
					MarketDataMap:  map[string]*market.Data{c.Symbol: {Symbol: c.Symbol, CurrentPrice: px}},
				}
				e.FinalizeHunterV7Tiers(ctx)
				fc := ctx.CandidateCoins[0]
				finProm := fc.V7ExecutionTier == "REVIEWABLE" && fc.V7TierReason == HunterV7AltLadderShortReboundConditionalReason && fc.V7ConditionalEntry
				if finProm {
					finalizedPromoted++
				}
				if !assemProm && finProm {
					t.Errorf("F4 violation on %s: promoted at FinalizeHunterV7Tiers without assembly promotion", c.Symbol)
				}
			}
			return assembledPromoted, finalizedPromoted
		}

		disAssem, disFin := runReplay(false)
		enAssem, enFin := runReplay(true)
		t.Logf("run2 sig2b.json (n=%d): disabled assembled=%d finalized=%d | enabled assembled=%d finalized=%d",
			len(sigs), disAssem, disFin, enAssem, enFin)
		if disAssem != 0 || disFin != 0 {
			t.Fatalf("disabled must promote 0 rows, got assembled=%d finalized=%d", disAssem, disFin)
		}
		if enFin > enAssem {
			t.Fatalf("FinalizeHunterV7Tiers must never increase promoted count: assembled=%d finalized=%d", enAssem, enFin)
		}
		if enAssem == 0 || enFin == 0 {
			t.Fatalf("expected non-zero real promotions on sig2b.json with enabled=true, got assembled=%d finalized=%d", enAssem, enFin)
		}
	})

	// --- Run 1: sig.jsonl (78 real rebound_pending summary rows) ---
	t.Run("run1_sig_jsonl_78_rows", func(t *testing.T) {
		f, err := os.Open(filepath.Join(postDir, "sig.jsonl"))
		if err != nil {
			t.Fatalf("open sig.jsonl: %v", err)
		}
		defer f.Close()

		type sigJSONLRow struct {
			Symbol            string  `json:"symbol"`
			Direction         string  `json:"direction"`
			SetupType         string  `json:"setup_type"`
			TierReason        string  `json:"tier_reason"`
			EntryZoneLower    float64 `json:"entry_zone_lower"`
			EntryZoneUpper    float64 `json:"entry_zone_upper"`
			InvalidationPrice float64 `json:"invalidation_price"`
			TP0Price          float64 `json:"tp0_price"`
			TP1Price          float64 `json:"tp1_price"`
			TP2Price          float64 `json:"tp2_price"`
			AIPriority        float64 `json:"ai_priority"`
			LiquidityScore    float64 `json:"liquidity_score"`
			RiskScore         float64 `json:"risk_score"`
		}
		var rows []sigJSONLRow
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1024*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var r sigJSONLRow
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				continue
			}
			if r.TierReason == "alt_ladder_short_rebound_pending" {
				rows = append(rows, r)
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatalf("scan sig.jsonl: %v", err)
		}
		if len(rows) != 78 {
			t.Fatalf("expected 78 rebound_pending rows in sig.jsonl, got %d", len(rows))
		}

		buildSig := func(r sigJSONLRow, withOvershoot bool) local.V7SignalOutput {
			pad := (r.EntryZoneUpper - r.EntryZoneLower) / 1.10
			scanPx := r.EntryZoneLower + 0.35*pad
			atr15m := pad / 0.45
			atrPct := 0.0
			if scanPx > 0 {
				atrPct = atr15m / scanPx * 100
			}
			lastPx := scanPx
			if withOvershoot {
				lastPx = r.EntryZoneLower * 0.998
			}
			sig := u11LadderReboundSignal(lastPx, atrPct)
			sig.SignalID = "sig1-" + r.Symbol
			sig.Symbol = r.Symbol
			sig.AIPriority = r.AIPriority
			sig.LiquidityScore = r.LiquidityScore
			sig.RiskScore = r.RiskScore
			sig.EntryZone = local.V7PriceZone{Lower: r.EntryZoneLower, Upper: r.EntryZoneUpper}
			sig.Invalidation = local.V7InvalidationRule{Price: r.InvalidationPrice, Reason: "alt_ladder_short_reclaim_stop"}
			sig.TP0Price = r.TP0Price
			sig.TP1Price = r.TP1Price
			sig.TP2Price = r.TP2Price
			sig.Targets = []local.V7Target{{Price: r.TP1Price}, {Price: r.TP2Price}}
			sig.ExecutionContext.Timeframes["15m"] = local.V7ExecutionTimeframeSummary{
				Timeframe: "15m", HasATR: atrPct > 0, ATRPct: atrPct, LastClose: scanPx,
			}
			sig.ExecutionContext.Timeframes["5m"] = local.V7ExecutionTimeframeSummary{
				Timeframe: "5m", LastClose: scanPx,
			}
			return sig
		}

		runReplay := func(enabled, withOvershoot bool) (assemProm, finProm int) {
			e := mkEngine(enabled)
			geom := e.hunterV7ExecutionGeometry()
			for _, r := range rows {
				s := buildSig(r, withOvershoot)
				cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{s}, "BOTH", geom)
				if len(cands) != 1 {
					continue
				}
				c := cands[0]
				ap := c.V7ExecutionTier == "REVIEWABLE" && c.V7TierReason == HunterV7AltLadderShortReboundConditionalReason && c.V7ConditionalEntry
				if ap {
					assemProm++
				}
				ctx := &Context{
					PromptTime:     time.Date(2026, 11, 28, 10, 5, 0, 0, time.UTC),
					CandidateCoins: cands,
					MarketDataMap:  map[string]*market.Data{c.Symbol: {Symbol: c.Symbol, CurrentPrice: s.PriceCtx.Last}},
				}
				e.FinalizeHunterV7Tiers(ctx)
				fc := ctx.CandidateCoins[0]
				fp := fc.V7ExecutionTier == "REVIEWABLE" && fc.V7TierReason == HunterV7AltLadderShortReboundConditionalReason && fc.V7ConditionalEntry
				if fp {
					finProm++
				}
				if !ap && fp {
					t.Errorf("F4 violation on %s: promoted at FinalizeHunterV7Tiers", c.Symbol)
				}
			}
			return assemProm, finProm
		}

		noOverDisA, noOverDisF := runReplay(false, false)
		noOverEnA, noOverEnF := runReplay(true, false)
		overDisA, overDisF := runReplay(false, true)
		overEnA, overEnF := runReplay(true, true)
		t.Logf("run1 sig.jsonl (n=%d) no-overshoot-field: disabled=%d/%d enabled=%d/%d | with-overshoot-geometry: disabled=%d/%d enabled=%d/%d",
			len(rows), noOverDisA, noOverDisF, noOverEnA, noOverEnF, overDisA, overDisF, overEnA, overEnF)
		if noOverDisA != 0 || noOverDisF != 0 || overDisA != 0 || overDisF != 0 {
			t.Fatalf("disabled must promote 0 rows")
		}
		if noOverEnA != 0 || noOverEnF != 0 {
			t.Fatalf("without overshoot evidence F4 must fail closed (0 promoted), got %d/%d", noOverEnA, noOverEnF)
		}
		if overEnA == 0 || overEnF != overEnA {
			t.Fatalf("expected non-zero geometry-eligible promotions with overshoot and identical finalize count, got %d/%d", overEnA, overEnF)
		}
	})
}
