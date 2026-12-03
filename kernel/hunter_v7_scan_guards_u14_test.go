package kernel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/market"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

func u14BaseExecutableShortCandidate(symbol, setup string, zone local.V7PriceZone, price float64) CandidateCoin {
	return CandidateCoin{
		Symbol:             symbol,
		Sources:            []string{"hunter_v7"},
		Direction:          "SHORT",
		V7SignalID:         "sig-u14-" + strings.ToLower(symbol),
		V7SetupType:        setup,
		V7Status:           "TRIGGERED",
		V7MarketRegime:     "trend_down",
		V7EntryMode:        "breakout",
		V7Confidence:       "B",
		V7RiskLevel:        "MEDIUM",
		V7AIPriority:       75,
		V7SetupScore:       74,
		V7TimingScore:      70,
		V7RegimeFitScore:   72,
		V7LiquidityScore:   80,
		V7RiskScore:        30,
		V7ExecutionTier:    "EXECUTABLE",
		V7TierReason:       "alt_ladder_short_ready_strong_confirmed",
		V7EntryZone:        zone,
		V7Invalidation:     local.V7InvalidationRule{Price: zone.Upper * 1.03, Reason: "structural_stop"},
		V7Targets:          []local.V7Target{{Price: zone.Lower * 0.96}, {Price: zone.Lower * 0.93}},
		V7TP0Price:         zone.Lower * 0.985,
		V7TP1Price:         zone.Lower * 0.96,
		V7TP2Price:         zone.Lower * 0.93,
		V7RequiredConfirms: []string{"live_price_in_entry_zone", "taker_buy_15m_lt_0_48"},
		V7ReasonCodes:      []string{setup},
		V7RiskTags:         []string{"execution_stop_tightened"},
		V7PriceContext:     &local.V7PriceContext{Last: price},
		V7DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: 0.41, OIChange1h: -0.6, OIChange4h: -1.2},
		V7ConfirmSummary:   &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
		V7ExecutionContext: &local.V7ExecutionContext{DataQuality: "complete_for_execution"},
	}
}

func u14BaseExecutableLongCandidate(symbol, setup string, zone local.V7PriceZone, price float64) CandidateCoin {
	c := u14BaseExecutableShortCandidate(symbol, setup, zone, price)
	c.Direction = "LONG"
	c.V7MarketRegime = "trend_up"
	c.V7TierReason = "readiness_ready"
	c.V7Invalidation = local.V7InvalidationRule{Price: zone.Lower * 0.97, Reason: "structural_stop"}
	c.V7Targets = []local.V7Target{{Price: zone.Upper * 1.04}, {Price: zone.Upper * 1.07}}
	c.V7TP0Price = zone.Upper * 1.015
	c.V7TP1Price = zone.Upper * 1.04
	c.V7TP2Price = zone.Upper * 1.07
	c.V7RequiredConfirms = []string{"live_price_in_entry_zone", "taker_buy_15m_gt_0_52"}
	c.V7DerivativesCtx = &local.V7DerivativesContext{TakerBuy15m: 0.61, OIChange1h: -0.6, OIChange4h: -1.2}
	return c
}

// TestU14_MinZonePosShort_And_MaxZonePosLong_Annotations verifies the primary
// Run-2 cycle 71 LABUSDT SHORT scenario (zone_pos 2.8% vs min 40%), its long
// mirror (MaxZonePosLong), passing candidates (zero annotations), truncation
// boundaries, U10 breakout-band exemption, custom setup_guard override, and
// recall preservation across Legacy, Compact, and Hybrid V2 payloads/prompts.
func TestU14_MinZonePosShort_And_MaxZonePosLong_Annotations(t *testing.T) {
	// Run-2 cycle 71 LABUSDT SHORT geometry:
	// zone = [0.03475827437358299, 0.035329412056607876], price at 2.8% = 0.0347742662
	labZone := local.V7PriceZone{Lower: 0.03475827437358299, Upper: 0.035329412056607876}
	labPriceFail := labZone.Lower + 0.028*(labZone.Upper-labZone.Lower) // zone_pos = 2.8% < min 40%
	labPricePass := labZone.Lower + 0.55*(labZone.Upper-labZone.Lower)  // zone_pos = 55.0% >= min 40%

	failingShort := u14BaseExecutableShortCandidate("LABUSDT", "alt_ladder_breakdown_short", labZone, labPriceFail)
	passingShort := u14BaseExecutableShortCandidate("LABUSDT", "alt_ladder_breakdown_short", labZone, labPricePass)

	// 1. Direct evaluation & Legacy/Compact payload annotations on failing candidate.
	failPayload := buildHunterV7PromptPayload(failingShort)
	if failPayload.ExecutionTier != "EXECUTABLE" || failPayload.TierReason != "alt_ladder_short_ready_strong_confirmed" {
		t.Fatalf("tier/reason must remain unchanged (recall principle), got tier=%s reason=%s", failPayload.ExecutionTier, failPayload.TierReason)
	}
	c := failPayload.ExecutionContract
	if c.ExecutableNow == nil || *c.ExecutableNow != false {
		t.Fatalf("expected executable_now=false on failing zone_pos candidate, got %+v", c.ExecutableNow)
	}
	if len(c.ExecutionGuardBlocks) != 1 {
		t.Fatalf("expected 1 scan guard block, got %+v", c.ExecutionGuardBlocks)
	}
	blk := c.ExecutionGuardBlocks[0]
	if blk.Guard != V7ScanGuardMinZonePosShort ||
		blk.Status != HunterV7ExecutionGuardBlockStatusNonExecutableNow ||
		blk.Actual != "zone_pos 2.8%" ||
		blk.Required != "min 40%" ||
		!strings.Contains(blk.Summary, "zone_pos 2.8% vs min 40%") {
		t.Fatalf("unexpected MinZonePosShort block: %+v", blk)
	}
	if !strings.Contains(c.ExecutionGuardSummary, "NOT currently executable") ||
		!strings.Contains(c.ExecutionGuardSummary, "min_zone_pos_short: zone_pos 2.8% vs min 40%") {
		t.Fatalf("unexpected ExecutionGuardSummary: %q", c.ExecutionGuardSummary)
	}
	// Compact view mirrors execution_contract verbatim.
	compact := failPayload.compactView()
	if compact.ExecutionContract.ExecutableNow == nil || *compact.ExecutionContract.ExecutableNow != false ||
		len(compact.ExecutionContract.ExecutionGuardBlocks) != 1 ||
		compact.ExecutionContract.ExecutionGuardBlocks[0].Guard != V7ScanGuardMinZonePosShort {
		t.Fatalf("compact view missing scan guard annotation: %+v", compact.ExecutionContract)
	}

	// 2. Passing candidate carries ZERO annotations in struct or marshaled JSON.
	passPayload := buildHunterV7PromptPayload(passingShort)
	if passPayload.ExecutionContract.ExecutableNow != nil ||
		len(passPayload.ExecutionContract.ExecutionGuardBlocks) != 0 ||
		passPayload.ExecutionContract.ExecutionGuardSummary != "" {
		t.Fatalf("passing candidate must carry no guard annotation, got %+v", passPayload.ExecutionContract)
	}
	passJSON := marshalHunterV7JSON(passPayload)
	for _, forbidden := range []string{"executable_now", "execution_guard_blocks", "execution_guard_summary"} {
		if strings.Contains(passJSON, forbidden) {
			t.Fatalf("passing candidate JSON must omit %q, got %s", forbidden, passJSON)
		}
	}

	// 3. Rendered Legacy & Hybrid V2 user prompts: candidate stays visible AND
	// carries both human-readable hard-block line and machine-readable fields.
	cfgLegacy := store.GetDefaultStrategyConfig("en")
	cfgLegacy.CoinSource.SourceType = "hunter_v7"
	engLegacy := NewStrategyEngine(&cfgLegacy)

	var sbLegacy strings.Builder
	engLegacy.writeHunterV7ExpandedCandidate(&sbLegacy, hunterV7PromptCandidate{
		Coin:   failingShort,
		Data:   &market.Data{Symbol: "LABUSDT", CurrentPrice: labPriceFail},
		Tier:   "EXECUTABLE",
		Reason: failingShort.V7TierReason,
	}, 1, &Context{PromptTime: time.Date(2026, 11, 29, 23, 0, 0, 0, time.UTC)})
	legacyOut := sbLegacy.String()
	if !strings.Contains(legacyOut, "#### 1. LABUSDT [SHORT]") ||
		!strings.Contains(legacyOut, "execution_tier=EXECUTABLE tier_reason=alt_ladder_short_ready_strong_confirmed") ||
		!strings.Contains(legacyOut, "execution_guard_hard_block: NOT currently executable (non-executable-now;") ||
		!strings.Contains(legacyOut, "min_zone_pos_short: zone_pos 2.8% vs min 40%") ||
		!strings.Contains(legacyOut, `"executable_now":false`) {
		t.Fatalf("legacy rendered candidate missing expected visibility or annotation:\n%s", legacyOut)
	}

	var sbLegacyPass strings.Builder
	engLegacy.writeHunterV7ExpandedCandidate(&sbLegacyPass, hunterV7PromptCandidate{
		Coin:   passingShort,
		Data:   &market.Data{Symbol: "LABUSDT", CurrentPrice: labPricePass},
		Tier:   "EXECUTABLE",
		Reason: passingShort.V7TierReason,
	}, 1, &Context{PromptTime: time.Date(2026, 11, 29, 23, 0, 0, 0, time.UTC)})
	if strings.Contains(sbLegacyPass.String(), "execution_guard_hard_block") || strings.Contains(sbLegacyPass.String(), "executable_now") {
		t.Fatalf("passing legacy rendered candidate must omit hard-block line and JSON fields:\n%s", sbLegacyPass.String())
	}

	cfgV2 := u11HybridConfig("en")
	engV2 := NewStrategyEngine(cfgV2)
	var sbV2 strings.Builder
	engV2.writeHunterV7V2ExpandedCandidate(&sbV2, hunterV7PromptCandidate{
		Coin:   failingShort,
		Data:   &market.Data{Symbol: "LABUSDT", CurrentPrice: labPriceFail},
		Tier:   "EXECUTABLE",
		Reason: failingShort.V7TierReason,
	}, 1, time.Date(2026, 11, 29, 23, 0, 0, 0, time.UTC), engV2.hunterV7ExecutionGeometry(), engV2.hunterV7PromptConfig())
	v2Out := sbV2.String()
	if !strings.Contains(v2Out, "#### 1. LABUSDT [SHORT]") ||
		!strings.Contains(v2Out, "execution_guard_hard_block: NOT currently executable (non-executable-now;") ||
		!strings.Contains(v2Out, "min_zone_pos_short: zone_pos 2.8% vs min 40%") ||
		!strings.Contains(v2Out, `"executable_now":false`) ||
		!strings.Contains(v2Out, `"tier":"tier_EXECUTABLE"`) {
		t.Fatalf("hybrid_v2 rendered candidate missing expected visibility or annotation:\n%s", v2Out)
	}

	var sbV2Pass strings.Builder
	engV2.writeHunterV7V2ExpandedCandidate(&sbV2Pass, hunterV7PromptCandidate{
		Coin:   passingShort,
		Data:   &market.Data{Symbol: "LABUSDT", CurrentPrice: labPricePass},
		Tier:   "EXECUTABLE",
		Reason: passingShort.V7TierReason,
	}, 1, time.Date(2026, 11, 29, 23, 0, 0, 0, time.UTC), engV2.hunterV7ExecutionGeometry(), engV2.hunterV7PromptConfig())
	if strings.Contains(sbV2Pass.String(), "execution_guard_hard_block") || strings.Contains(sbV2Pass.String(), "executable_now") {
		t.Fatalf("passing hybrid_v2 rendered candidate must omit hard-block line and JSON fields:\n%s", sbV2Pass.String())
	}

	// 4. Long-side mirror (MaxZonePosLong) + int truncation boundary parity.
	longZone := local.V7PriceZone{Lower: 100.0, Upper: 110.0}
	// alt_ladder_momentum_long has MaxZonePosLong = 72
	longFail := u14BaseExecutableLongCandidate("ALTUSDT", "alt_ladder_momentum_long", longZone, 108.5) // 85.0% > 72%
	longBlocks := EvaluateHunterV7ScanGuardBlocks(longFail, 108.5, nil, HunterV7ExecutionGeometry{})
	if len(longBlocks) != 1 || longBlocks[0].Guard != V7ScanGuardMaxZonePosLong ||
		longBlocks[0].Actual != "zone_pos 85.0%" || longBlocks[0].Required != "max 72%" {
		t.Fatalf("unexpected MaxZonePosLong block: %+v", longBlocks)
	}
	// Truncation parity: 72.9% -> int(72.9)=72 (not > 72) passes; 73.1% fails.
	if b := EvaluateHunterV7ScanGuardBlocks(longFail, 107.29, nil, HunterV7ExecutionGeometry{}); len(b) != 0 {
		t.Fatalf("72.9%% must pass int(pos) > 72 parity, got %+v", b)
	}
	if b := EvaluateHunterV7ScanGuardBlocks(longFail, 107.31, nil, HunterV7ExecutionGeometry{}); len(b) != 1 {
		t.Fatalf("73.1%% must fail int(pos) > 72 parity, got %+v", b)
	}
	// Short truncation parity: 39.9% -> int(39.9)=39 < 40 fails; 40.0% passes.
	if b := EvaluateHunterV7ScanGuardBlocks(failingShort, labZone.Lower+0.399*(labZone.Upper-labZone.Lower), nil, HunterV7ExecutionGeometry{}); len(b) != 1 {
		t.Fatalf("39.9%% must fail int(pos) < 40 parity, got %+v", b)
	}
	if b := EvaluateHunterV7ScanGuardBlocks(failingShort, labZone.Lower+0.400*(labZone.Upper-labZone.Lower), nil, HunterV7ExecutionGeometry{}); len(b) != 0 {
		t.Fatalf("40.0%% must pass int(pos) < 40 parity, got %+v", b)
	}

	// 5. U10 breakout-band exemption parity: breakdown_momentum_short (MinZonePosShort=45)
	// with price inside the 0.35*ATR breakout tolerance band below Lower is exempt.
	brkZone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}
	brkShort := u14BaseExecutableShortCandidate("BRKUSDT", "breakdown_momentum_short", brkZone, 99.60)
	brkShort.V7ATR15mPct = 2.0 // ATR = 2.0, band = 0.70 -> effLower = 99.30
	if b := EvaluateHunterV7ScanGuardBlocks(brkShort, 99.60, nil, HunterV7ExecutionGeometry{}); len(b) != 0 {
		t.Fatalf("price inside U10 breakout band must be exempt from MinZonePosShort & entry-zone blocks, got %+v", b)
	}
	// Beyond the breakout band (99.10 < 99.30): both live_price_in_entry_zone and min_zone_pos_short fire.
	beyondBlocks := EvaluateHunterV7ScanGuardBlocks(brkShort, 99.10, nil, HunterV7ExecutionGeometry{})
	if len(beyondBlocks) != 2 ||
		beyondBlocks[0].Guard != V7ScanGuardLivePriceInEntryZone ||
		beyondBlocks[1].Guard != V7ScanGuardMinZonePosShort {
		t.Fatalf("price beyond U10 breakout band must surface both entry-zone and min_zone_pos_short blocks, got %+v", beyondBlocks)
	}

	// 6. Custom strategy setup_guard override takes precedence over builtin defaults.
	customCfg := store.GetDefaultStrategyConfig("en")
	customCfg.CoinSource.SourceType = "hunter_v7"
	customCfg.RiskControl.SetupGuard = map[string]store.SetupGuardConfig{
		"range_reversion": {MinZonePosShort: 70, MaxZonePosLong: 30},
	}
	customGeom := HunterV7ExecutionGeometryForConfig(&customCfg)
	rrShort := u14BaseExecutableShortCandidate("RRUSDT", "range_reversion", local.V7PriceZone{Lower: 100, Upper: 110}, 106.0) // 60%: passes builtin 55%, fails custom 70%
	if b := EvaluateHunterV7ScanGuardBlocks(rrShort, 106.0, nil, HunterV7ExecutionGeometry{}); len(b) != 0 {
		t.Fatalf("60%% should pass builtin range_reversion MinZonePosShort=55, got %+v", b)
	}
	customBlocks := EvaluateHunterV7ScanGuardBlocks(rrShort, 106.0, nil, customGeom)
	if len(customBlocks) != 1 || customBlocks[0].Guard != V7ScanGuardMinZonePosShort || customBlocks[0].Required != "min 70%" {
		t.Fatalf("60%% should fail custom range_reversion MinZonePosShort=70, got %+v", customBlocks)
	}

	// 7. WATCH / REJECTED and stamped conditional candidates emit no U14 scan guard blocks.
	watchShort := failingShort
	watchShort.V7ExecutionTier = "WATCH"
	if b := EvaluateHunterV7ScanGuardBlocks(watchShort, labPriceFail, nil, HunterV7ExecutionGeometry{}); len(b) != 0 {
		t.Fatalf("WATCH candidate must not emit U14 scan guard blocks, got %+v", b)
	}
	stampedCond := failingShort
	stampedCond.V7ConditionalEntry = true
	stampedCond.V7ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
	if b := EvaluateHunterV7ScanGuardBlocks(stampedCond, labPriceFail, nil, HunterV7ExecutionGeometry{}); len(b) != 0 {
		t.Fatalf("stamped conditional candidate must not emit price-dependent U14 guard blocks, got %+v", b)
	}
}

// TestU14_AllAuditedScanTimeGuards_Coverage verifies every audited scan-time-determined
// guard and explicitly confirms that execution-only guards (stale_data_risk,
// refresh-satisfiable REVIEWABLE confirmations) are NOT falsely annotated.
func TestU14_AllAuditedScanTimeGuards_Coverage(t *testing.T) {
	zone := local.V7PriceZone{Lower: 100.0, Upper: 110.0}

	hasGuard := func(blocks []HunterV7ExecutionGuardBlock, want string) (HunterV7ExecutionGuardBlock, bool) {
		for _, b := range blocks {
			if b.Guard == want {
				return b, true
			}
		}
		return HunterV7ExecutionGuardBlock{}, false
	}

	t.Run("live_price_in_entry_zone", func(t *testing.T) {
		c := u14BaseExecutableLongCandidate("EZUSDT", "leader_momentum_long", zone, 112.0)
		b := EvaluateHunterV7ScanGuardBlocks(c, 112.0, nil, HunterV7ExecutionGeometry{})
		blk, ok := hasGuard(b, V7ScanGuardLivePriceInEntryZone)
		if !ok || !strings.Contains(blk.Actual, "112") || !strings.Contains(blk.Required, "[100, 110]") {
			t.Fatalf("expected live_price_in_entry_zone block, got %+v", b)
		}
		// If live_price_in_entry_zone is not in RequiredConfirms, validateHunterV7EntryZone is a no-op.
		c.V7RequiredConfirms = []string{"taker_buy_15m_gt_0_52"}
		if b2 := EvaluateHunterV7ScanGuardBlocks(c, 112.0, nil, HunterV7ExecutionGeometry{}); len(b2) != 0 {
			t.Fatalf("without live_price_in_entry_zone in RequiredConfirms, must not annotate, got %+v", b2)
		}
	})

	t.Run("setup_guard_require_oi_flush", func(t *testing.T) {
		c := u14BaseExecutableShortCandidate("FRUSDT", "funding_reversal", zone, 105.0)
		c.V7DerivativesCtx = &local.V7DerivativesContext{OIChange1h: 1.5, OIChange4h: 0.4, TakerBuy15m: 0.42}
		b := EvaluateHunterV7ScanGuardBlocks(c, 105.0, nil, HunterV7ExecutionGeometry{})
		if blk, ok := hasGuard(b, V7ScanGuardRequireOIFlush); !ok || !strings.Contains(blk.Actual, "oi_state=building") {
			t.Fatalf("expected require_oi_flush block, got %+v", b)
		}
		// Flush passes.
		c.V7DerivativesCtx.OIChange1h = -0.5
		c.V7DerivativesCtx.OIChange4h = -0.2
		if b2 := EvaluateHunterV7ScanGuardBlocks(c, 105.0, nil, HunterV7ExecutionGeometry{}); len(b2) != 0 {
			t.Fatalf("OI flush must pass, got %+v", b2)
		}
	})

	t.Run("whale_flow_guards", func(t *testing.T) {
		c := u14BaseExecutableLongCandidate("WHALEUSDT", "whale_flow_reversal", zone, 106.25) // zone_pos=62.5% > 45%
		c.V7DerivativesCtx.TakerBuy15m = 0.51                                                 // < 0.56
		b := EvaluateHunterV7ScanGuardBlocks(c, 106.25, nil, HunterV7ExecutionGeometry{})
		if blk, ok := hasGuard(b, V7ScanGuardWhaleFlowZonePosMax); !ok || blk.Actual != "zone_pos 62.5%" || blk.Required != "max 45%" {
			t.Fatalf("expected whale_flow_zone_pos_max, got %+v", b)
		}
		if blk, ok := hasGuard(b, V7ScanGuardWhaleFlowTakerBuyMin); !ok || blk.Actual != "taker_buy_15m 0.510" || blk.Required != "min 0.560" {
			t.Fatalf("expected whale_flow_taker_buy_min, got %+v", b)
		}
		c.V7DerivativesCtx.TakerBuy15m = 0.58
		if b2 := EvaluateHunterV7ScanGuardBlocks(c, 104.0, nil, HunterV7ExecutionGeometry{}); len(b2) != 0 {
			t.Fatalf("passing whale_flow LONG must carry no annotation, got %+v", b2)
		}
	})

	t.Run("risk_tag_combos_and_stale_data_excluded", func(t *testing.T) {
		c := u14BaseExecutableLongCandidate("CMB1USDT", "leader_momentum_long", zone, 104.0)
		c.V7RiskTags = []string{"high_volatility", "execution_stop_tightened"}
		c.V7Confidence = "C"
		b := EvaluateHunterV7ScanGuardBlocks(c, 104.0, nil, HunterV7ExecutionGeometry{})
		if _, ok := hasGuard(b, V7ScanGuardRiskComboHighVolStopTight); !ok {
			t.Fatalf("expected high_vol+stop_tightened block, got %+v", b)
		}
		if blk, ok := hasGuard(b, V7ScanGuardRiskComboHighVolGradeC); !ok || strings.Contains(strings.ToLower(blk.Summary), "confidence") {
			t.Fatalf("expected high_vol+grade=C block without deleted token 'confidence', got %+v", b)
		}
		// stale_data_risk alone is execution-only (Stage B refresh can mint fresh_micro_confirmed).
		cStale := u14BaseExecutableLongCandidate("STALEUSDT", "leader_momentum_long", zone, 104.0)
		cStale.V7RiskTags = []string{"stale_data_risk"}
		if b2 := EvaluateHunterV7ScanGuardBlocks(cStale, 104.0, nil, HunterV7ExecutionGeometry{}); len(b2) != 0 {
			t.Fatalf("execution-only stale_data_risk must NOT be annotated as scan-time hard block, got %+v", b2)
		}
	})

	t.Run("range_expansion_short_static_guards", func(t *testing.T) {
		c := u14BaseExecutableShortCandidate("REUSDT", "range_expansion_event", zone, 108.5)
		c.V7Readiness = &local.V7ExecutionReadiness{EntryZonePos: 85.0}
		c.V7ExecutionContext = &local.V7ExecutionContext{
			DataQuality: "complete_for_execution",
			Timeframes: map[string]local.V7ExecutionTimeframeSummary{
				"15m": {CandleCount: 20, HasEMA20: true, CloseVsEMA20Pct: -11.5},
			},
		}
		c.V7DerivativesCtx = &local.V7DerivativesContext{TakerBuy15m: 0.51}
		b := EvaluateHunterV7ScanGuardBlocks(c, 108.5, nil, HunterV7ExecutionGeometry{})
		for _, want := range []string{
			V7ScanGuardRangeExpShortZonePosMax,
			V7ScanGuardRangeExpShortEMA20Extended,
			V7ScanGuardRangeExpShortTakerBuyMax,
		} {
			if _, ok := hasGuard(b, want); !ok {
				t.Fatalf("expected %s block, got %+v", want, b)
			}
		}
	})

	t.Run("mms_squeeze_short_ban_cross_candidate", func(t *testing.T) {
		shortCand := u14BaseExecutableShortCandidate("MMSUSDT", "breakdown_momentum_short", zone, 106.0)
		siblingLong := u14BaseExecutableLongCandidate("MMSUSDT", "mms_squeeze_engine_long", zone, 104.0)
		siblingLong.V7ReasonCodes = append(siblingLong.V7ReasonCodes, "mms_short_ban_active")
		b := EvaluateHunterV7ScanGuardBlocks(shortCand, 106.0, []CandidateCoin{shortCand, siblingLong}, HunterV7ExecutionGeometry{})
		if _, ok := hasGuard(b, V7ScanGuardMMSSqueezeShortBan); !ok {
			t.Fatalf("expected cross-candidate mms_squeeze_short_ban block, got %+v", b)
		}
	})

	t.Run("htf_trend_family_and_wait_only_tag", func(t *testing.T) {
		c := u14BaseExecutableLongCandidate("HTFUSDT", "leader_momentum_long", zone, 104.0)
		c.V7RiskTags = []string{local.V7HTFAgainstDirectionTag, "do_not_market_chase"}
		b := EvaluateHunterV7ScanGuardBlocks(c, 104.0, nil, HunterV7ExecutionGeometry{})
		if _, ok := hasGuard(b, V7ScanGuardHTFAgainstTrendFamily); !ok {
			t.Fatalf("expected htf_against_trend_family block, got %+v", b)
		}
		if _, ok := hasGuard(b, V7ScanGuardRiskTagHardBlock); !ok {
			t.Fatalf("expected risk_tag_hard_block for do_not_market_chase, got %+v", b)
		}
	})

	t.Run("required_confirm_hard_and_unrefreshable_vs_refreshable", func(t *testing.T) {
		// Refreshable MissingReview on REVIEWABLE -> execution-only (NOT annotated).
		cRev := u14BaseExecutableShortCandidate("REVUSDT", "breakdown_momentum_short", zone, 106.0)
		cRev.V7ExecutionTier = "REVIEWABLE"
		cRev.V7RequiredConfirms = []string{"5m_or_15m_close_below_trigger"}
		cRev.V7ConfirmSummary = &local.V7ConfirmationSummary{
			PassedHard:    true,
			MissingReview: []local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
		}
		if b := EvaluateHunterV7ScanGuardBlocks(cRev, 106.0, nil, HunterV7ExecutionGeometry{}); len(b) != 0 {
			t.Fatalf("refresh-satisfiable MissingReview on REVIEWABLE must stay execution-only, got %+v", b)
		}
		// Non-refreshable MissingReview -> annotated.
		cUnref := cRev
		cUnref.V7RequiredConfirms = []string{"taker_buy_15m_lt_0_45"}
		cUnref.V7ConfirmSummary = &local.V7ConfirmationSummary{
			PassedHard:    true,
			MissingReview: []local.V7ConfirmationCheck{{Code: "taker_buy_15m_lt_0_45", Passed: false}},
		}
		bUnref := EvaluateHunterV7ScanGuardBlocks(cUnref, 106.0, nil, HunterV7ExecutionGeometry{})
		if _, ok := hasGuard(bUnref, V7ScanGuardRequiredConfirmUnrefreshable); !ok {
			t.Fatalf("non-refreshable MissingReview must be annotated, got %+v", bUnref)
		}
		// MissingHard -> always annotated.
		cHard := cRev
		cHard.V7RequiredConfirms = []string{"taker_buy_15m_lt_0_48"}
		cHard.V7ConfirmSummary = &local.V7ConfirmationSummary{
			PassedHard:  false,
			MissingHard: []local.V7ConfirmationCheck{{Code: "taker_buy_15m_lt_0_48", Passed: false}},
		}
		bHard := EvaluateHunterV7ScanGuardBlocks(cHard, 106.0, nil, HunterV7ExecutionGeometry{})
		if _, ok := hasGuard(bHard, V7ScanGuardRequiredConfirmHardFailed); !ok {
			t.Fatalf("MissingHard must be annotated, got %+v", bHard)
		}
	})
}

// TestU14_HybridV2DeletedTokensNeverLeakViaGuardBlocks ensures every U14
// annotation field and human-readable line respects Hybrid V2's deleted-field
// exclusion list (TestU11DeletedFieldsNeverReachHybridPrompt).
func TestU14_HybridV2DeletedTokensNeverLeakViaGuardBlocks(t *testing.T) {
	cfg := u11HybridConfig("en")
	eng := NewStrategyEngine(cfg)
	zone := local.V7PriceZone{Lower: 100.0, Upper: 110.0}

	c := u14BaseExecutableShortCandidate("DELUSDT", "alt_ladder_breakdown_short", zone, 100.28)
	c.V7Confidence = "C"
	c.V7RiskTags = []string{"high_volatility", "execution_stop_tightened", "flow_taker_buy_against_short"}
	c.V7ConfirmSummary = &local.V7ConfirmationSummary{
		PassedHard:  false,
		MissingHard: []local.V7ConfirmationCheck{{Code: "taker_buy_15m_lt_0_48", Passed: false}},
	}
	var sb strings.Builder
	eng.writeHunterV7V2ExpandedCandidate(&sb, hunterV7PromptCandidate{
		Coin:   c,
		Data:   u11MarketData("DELUSDT", 100.28, -1.2),
		Tier:   "EXECUTABLE",
		Reason: c.V7TierReason,
	}, 1, u11PromptTime, eng.hunterV7ExecutionGeometry(), eng.hunterV7PromptConfig())

	out := sb.String()
	if !strings.Contains(out, "execution_guard_hard_block:") || !strings.Contains(out, `"executable_now":false`) {
		t.Fatalf("expected U14 guard annotations in hybrid_v2 output:\n%s", out)
	}
	if hits := u11DeletedHits(out); len(hits) > 0 {
		t.Fatalf("hybrid_v2 output with U14 guard annotations leaked deleted tokens: %v\n%s", hits, out)
	}
}

// TestU14_GoldenUniverse_ZeroTierOrVerdictChanges confirms that on the frozen
// golden universe (universe-20260726.json), U14 introduces zero tier/verdict
// changes and zero spurious annotations on passing candidates.
//
// U39 supersedes the "at least one E/R row" premise: the frozen
// universe's only two assembly E/R rows (OPUSDT, SANDUSDT) were
// carried by the removed stop-widening fiction — at their RR
// reference prices their raw stops sit below the 2% floor — so both
// now demote to WATCH/stop_below_floor and the universe has no E/R
// rows. The U14 invariant itself (no scan-guard blocks on E/R rows)
// is unchanged and still asserted.
func TestU14_GoldenUniverse_ZeroTierOrVerdictChanges(t *testing.T) {
	fixturePath := filepath.Join("..", "provider", "local", "testdata", "golden", "universe-20260726.json")
	fixture, err := local.LoadV7GoldenFixture(fixturePath)
	if err != nil {
		t.Fatalf("load golden fixture: %v", err)
	}
	result := local.NewV7Router().RouteDetailed(fixture.Universe, fixture.Regime, fixture.Config)
	cfg := store.GetDefaultStrategyConfig("zh")
	cfg.CoinSource.SourceType = "hunter_v7"
	cfg.CoinSource.HunterLimit = len(result.OutputSignals)
	eng := NewStrategyEngine(&cfg)
	coins := eng.hunterV7SignalsToCandidateCoins(result.OutputSignals, "BOTH")

	erCount := 0
	for _, c := range coins {
		if c.V7ExecutionTier == "EXECUTABLE" || c.V7ExecutionTier == "REVIEWABLE" {
			erCount++
			if len(c.V7ScanGuardBlocks) != 0 {
				t.Fatalf("golden passing E/R row %s (%s) unexpectedly got scan guard blocks: %+v", c.Symbol, c.V7SetupType, c.V7ScanGuardBlocks)
			}
		}
	}
	// U39: the frozen universe's two fiction-carried E/R rows now
	// demote on their raw stops; pin that outcome so any future
	// restoration of E/R rows here is a deliberate change.
	for _, sym := range []string{"OPUSDT", "SANDUSDT"} {
		found := false
		for _, c := range coins {
			if c.Symbol == sym {
				found = true
				if c.V7ExecutionTier != "WATCH" || c.V7TierReason != "stop_below_floor" {
					t.Fatalf("%s = %s/%s, want WATCH/stop_below_floor (U39)", sym, c.V7ExecutionTier, c.V7TierReason)
				}
			}
		}
		if !found {
			t.Fatalf("%s missing from golden universe assembly", sym)
		}
	}
	t.Logf("golden universe E/R rows after U39: %d", erCount)
}

// TestU14_FinalizeHunterV7Tiers_ReEvaluatesAtLivePromptPrice verifies the full
// end-to-end prompt pipeline (hunterV7PromptItems -> finalizeHunterV7Tiers ->
// BuildUserPrompt) when live market price shifts from scan price (31.8%) to
// Run-2 cycle 71 prompt price (2.8%): the candidate remains EXECUTABLE and
// visible, V7ScanGuardBlocks updates to 2.8% vs min 40% on ctx.CandidateCoins,
// and both Legacy and Hybrid V2 prompts render the human-readable line + JSON.
func TestU14_FinalizeHunterV7Tiers_ReEvaluatesAtLivePromptPrice(t *testing.T) {
	labZone := local.V7PriceZone{Lower: 0.03475827437358299, Upper: 0.035329412056607876}
	scanPrice := labZone.Lower + 0.318*(labZone.Upper-labZone.Lower)
	livePrice := labZone.Lower + 0.028*(labZone.Upper-labZone.Lower)

	sig := local.V7SignalOutput{
		SignalID:         "sig-lab-71",
		Symbol:           "LABUSDT",
		Direction:        local.V7DirShort,
		SetupType:        local.V7SetupAltLadderShort,
		Status:           local.V7StatusCandidate,
		MarketRegime:     local.V7RegimeTrendDown,
		EntryMode:        local.V7EntryFastConfirm,
		ExecutionQuality: local.V7ExecReady,
		Confidence:       "B",
		RiskLevel:        local.V7RiskMedium,
		AIPriority:       82,
		SetupScore:       80,
		TimingScore:      75,
		RegimeFitScore:   78,
		LiquidityScore:   82,
		RiskScore:        25,
		EntryZone:        labZone,
		// U22: stop at scanPrice*1.012 (was 1.021 in the run-2 fixture).
		// At 1.021 the capped fee-net RR at the live price is 1.13 < 1.2 —
		// the candidate now fails the fee-net floor by design, which is
		// not what this scan-guard test exercises.
		// U39: the historical fixture stop was scanPrice*1.012 (1.2%),
		// feasible only while sub-floor stops were widened at
		// execution; 1.021 gives an executable 2.1% stop so the U14
		// scan-guard re-evaluation below remains the subject.
		Invalidation:     local.V7InvalidationRule{Price: scanPrice * 1.021, Reason: "structural_stop"},
		Targets:          []local.V7Target{{Price: scanPrice * 0.96}, {Price: scanPrice * 0.93}},
		TP0Price:         scanPrice * 0.985,
		TP1Price:         scanPrice * 0.96,
		TP2Price:         scanPrice * 0.93,
		RequiredConfirms: []string{"live_price_in_entry_zone", "taker_buy_15m_lt_0_48"},
		ReasonCodes:      []string{"alt_ladder_breakdown_short", "alt_ladder_taker_sell", "alt_ladder_new_shorts"},
		RiskTags:         []string{"execution_stop_tightened"},
		PriceCtx:         &local.V7PriceContext{Last: scanPrice},
		DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: 0.36, OIChange1h: -0.8, OIChange4h: -1.5},
		ConfirmSummary:   &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true, EntryZonePosition: 31.8},
		ExecutionReadiness: &local.V7ExecutionReadiness{
			Tier:         local.V7ReadinessExecutable,
			Reason:       "readiness_ready",
			ReadyScore:   90.67,
			WindowHealth: 100,
			EntryZonePos: 31.8,
			DataQuality:  "complete",
		},
		ExecutionContext: &local.V7ExecutionContext{DataQuality: "complete_for_execution"},
	}

	for _, mode := range []string{"legacy", "hybrid_v2"} {
		t.Run(mode, func(t *testing.T) {
			var cfg store.StrategyConfig
			if mode == "hybrid_v2" {
				cfg = *u11HybridConfig("en")
			} else {
				cfg = store.GetDefaultStrategyConfig("en")
				cfg.CoinSource.SourceType = "hunter_v7"
			}
			// U39: mirror the production AIK11 strategy config
			// (max_take_profit_price_move_pct = 5.5). Under the 3.0
			// library default cap, this fixture's live-price stop
			// (2.59% at the 2.8% zone position) cannot clear the
			// fee-net RR floor even at the cap (max ≈1.04 < 1.2), so
			// the finalize re-evaluation would demote it on geometry
			// and the scan-guard behavior under test would never run.
			cfg.RiskControl.MaxTakeProfitPriceMovePct = 5.5
			eng := NewStrategyEngine(&cfg)
			cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", eng.hunterV7ExecutionGeometry())
			if len(cands) != 1 || len(cands[0].V7ScanGuardBlocks) != 1 || cands[0].V7ScanGuardBlocks[0].Actual != "zone_pos 31.8%" {
				t.Fatalf("assembly expected 31.8%% scan guard block, got %+v", cands)
			}

			ctx := &Context{
				CurrentTime:    "2026-11-29 23:00:00",
				PromptTime:     time.Date(2026, 11, 29, 23, 0, 0, 0, time.UTC),
				CallCount:      71,
				Account:        AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
				CandidateCoins: cands,
				MarketDataMap: map[string]*market.Data{
					"LABUSDT": u11MarketData("LABUSDT", livePrice, -2.1),
				},
			}
			eng.FinalizeHunterV7Tiers(ctx)
			finalCand := ctx.CandidateCoins[0]
			if finalCand.V7ExecutionTier != "EXECUTABLE" && finalCand.V7ExecutionTier != "REVIEWABLE" {
				t.Fatalf("expected open-reviewable tier preserved, got %s (%s)", finalCand.V7ExecutionTier, finalCand.V7TierReason)
			}
			if len(finalCand.V7ScanGuardBlocks) != 1 ||
				finalCand.V7ScanGuardBlocks[0].Guard != V7ScanGuardMinZonePosShort ||
				finalCand.V7ScanGuardBlocks[0].Actual != "zone_pos 2.8%" ||
				finalCand.V7ScanGuardBlocks[0].Required != "min 40%" {
				t.Fatalf("prompt-final write-back expected 2.8%% vs min 40%%, got %+v", finalCand.V7ScanGuardBlocks)
			}
			userPrompt := eng.BuildUserPrompt(ctx)
			if !strings.Contains(userPrompt, "LABUSDT") ||
				!strings.Contains(userPrompt, "execution_guard_hard_block: NOT currently executable") ||
				!strings.Contains(userPrompt, "min_zone_pos_short: zone_pos 2.8% vs min 40%") ||
				!strings.Contains(userPrompt, `"executable_now":false`) {
				t.Fatalf("%s user prompt missing LABUSDT visibility or U14 hard-block annotation", mode)
			}
			if mode == "hybrid_v2" {
				if hits := u11DeletedHits(userPrompt); len(hits) > 0 {
					t.Fatalf("hybrid_v2 prompt leaked deleted tokens: %v", hits)
				}
			}
		})
	}
}

// TestU14_Run2RealDataReplay_GoldenDiffAnnotationOnly replays all 6,406 Run-2
// signal rows and verifies:
//   - Stripping U14 annotation fields yields byte-identical JSON payloads
//     (zero tier, reason, verdict, conditional, RR, or U13 changes).
//   - Run-2 cycle 31 (DR cycle 71) LABUSDT SHORT alt_ladder_breakdown_short
//     carries the min_zone_pos_short hard-block annotation while remaining EXECUTABLE.
//   - Reports itemized annotation counts across all live-tiered E/R rows.
func TestU14_Run2RealDataReplay_GoldenDiffAnnotationOnly(t *testing.T) {
	sigPath := "/home/hatch/workspace/ait-live-postmortem-20261128/run2/sig2b.json"
	raw, err := os.ReadFile(sigPath)
	if err != nil {
		t.Skipf("run2 data not available at %s: %v", sigPath, err)
	}
	var rows []struct {
		CycleNumber   int    `json:"cycle_number"`
		Symbol        string `json:"symbol"`
		Direction     string `json:"direction"`
		SetupType     string `json:"setup_type"`
		Stack         string `json:"stack"`
		ExecutionTier string `json:"execution_tier"`
		TierReason    string `json:"tier_reason"`
		RawJSON       string `json:"raw_json"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("unmarshal run2 sig2b.json: %v", err)
	}

	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 3.5}
	totalParsed := 0
	liveERCount := 0
	annotatedLiveER := 0
	annotatedAllRaw := 0
	guardCounts := map[string]int{}
	var itemized []string
	foundLabCyc31 := false

	for _, r := range rows {
		if strings.TrimSpace(r.RawJSON) == "" {
			continue
		}
		var sig local.V7SignalOutput
		if err := json.Unmarshal([]byte(r.RawJSON), &sig); err != nil {
			continue
		}
		totalParsed++
		cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", geom)
		if len(cands) == 0 {
			continue
		}
		c := cands[0]

		// Verify annotation-only golden diff: stripping U14 fields from payload
		// matches a baseline payload built with empty scan-guard blocks byte-for-byte.
		withAnn := buildHunterV7PromptPayload(c)
		stripped := withAnn
		stripped.ExecutionContract.ExecutableNow = nil
		stripped.ExecutionContract.ExecutionGuardBlocks = nil
		stripped.ExecutionContract.ExecutionGuardSummary = ""

		baselineCoin := c
		baselineCoin.V7ScanGuardBlocks = nil
		baselineCoin.v7ScanGuardsEvaluated = true
		baselinePayload := buildHunterV7PromptPayload(baselineCoin)

		if marshalHunterV7JSON(stripped) != marshalHunterV7JSON(baselinePayload) {
			t.Fatalf("non-annotation payload diff on cyc=%d %s %s %s", r.CycleNumber, r.Symbol, r.Direction, r.SetupType)
		}

		if len(c.V7ScanGuardBlocks) > 0 {
			annotatedAllRaw++
		}
		isLiveER := r.ExecutionTier == "EXECUTABLE" || r.ExecutionTier == "REVIEWABLE"
		if isLiveER {
			liveERCount++
			if len(c.V7ScanGuardBlocks) > 0 {
				annotatedLiveER++
				var gNames []string
				for _, b := range c.V7ScanGuardBlocks {
					guardCounts[b.Guard]++
					gNames = append(gNames, b.Summary)
				}
				itemized = append(itemized,
					strings.Join([]string{
						"cyc=" + string(rune('0'+r.CycleNumber/10)) + string(rune('0'+r.CycleNumber%10)),
						r.Symbol, r.Direction, r.SetupType, c.V7ExecutionTier,
						strings.Join(gNames, "; "),
					}, " | "))
			}
			if r.CycleNumber == 31 && r.Symbol == "LABUSDT" && r.Direction == "SHORT" && r.SetupType == "alt_ladder_breakdown_short" {
				foundLabCyc31 = true
				if c.V7ExecutionTier != "EXECUTABLE" {
					t.Fatalf("LABUSDT cyc 31 tier changed from EXECUTABLE to %s", c.V7ExecutionTier)
				}
				if len(c.V7ScanGuardBlocks) != 1 || c.V7ScanGuardBlocks[0].Guard != V7ScanGuardMinZonePosShort {
					t.Fatalf("LABUSDT cyc 31 expected min_zone_pos_short annotation, got %+v", c.V7ScanGuardBlocks)
				}
			}
		}
	}

	if !foundLabCyc31 {
		t.Fatalf("Run-2 cycle 31 LABUSDT SHORT alt_ladder_breakdown_short not found in replay")
	}
	keys := make([]string, 0, len(guardCounts))
	for k := range guardCounts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+"="+string(rune('0'+guardCounts[k]/10))+string(rune('0'+guardCounts[k]%10)))
	}
	t.Logf("Run-2 replay (parsed=%d/%d, live_ER=%d): annotated_live_ER=%d, annotated_all_raw=%d, guard_counts=%v, non_annotation_diffs=0",
		totalParsed, len(rows), liveERCount, annotatedLiveER, annotatedAllRaw, guardCounts)
	for _, line := range itemized {
		t.Logf("  itemized: %s", line)
	}
}
