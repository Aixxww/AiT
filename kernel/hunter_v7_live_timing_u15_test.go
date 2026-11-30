package kernel

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/Aixxww/AiT/market"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U15 — Live-price timing payload geometry, market-immediate scan sort,
// unified 3-5/round expansion cap (Audit §4), and Run-2 / flood replay.
// ============================================================================

func u15MakeCandidate(sym, dir, setup, tier string, price, lo, hi, inval, tp, atr15m, readyScore float64) (CandidateCoin, *market.Data) {
	atrPct := 0.0
	if price > 0 && atr15m > 0 {
		atrPct = atr15m / price * 100
	}
	tf5 := local.V7ExecutionTimeframeSummary{
		Timeframe: "5m", CandleCount: 30, LastClose: price, LastCloseTimeUnix: 1764289200,
	}
	tf15 := local.V7ExecutionTimeframeSummary{
		Timeframe: "15m", CandleCount: 30, LastClose: price, LastCloseTimeUnix: 1764289200,
		HasATR: atrPct > 0, ATRPct: atrPct,
	}
	coin := CandidateCoin{
		Symbol:             sym,
		Sources:            []string{"hunter"},
		Direction:          dir,
		V7SignalID:         "sig-" + strings.ToLower(sym),
		V7SetupType:        setup,
		V7SignalClass:      store.V7ClassImpulse,
		V7Status:           "candidate",
		V7MarketRegime:     "trend_up",
		V7ExecutionQuality: "ready",
		V7ExecutionTier:    tier,
		V7TierReason:       "u15_test_ready",
		V7Confidence:       "B",
		V7AIPriority:       readyScore,
		V7SetupScore:       85,
		V7TimingScore:      80,
		V7RegimeFitScore:   80,
		V7LiquidityScore:   90,
		V7RiskScore:        15,
		V7EntryZone:        local.V7PriceZone{Lower: lo, Upper: hi},
		V7Invalidation:     local.V7InvalidationRule{Price: inval, Reason: "structural_stop"},
		V7Targets:          []local.V7Target{{Price: tp, Reason: "tp1"}},
		V7TP1Price:         tp,
		V7ReasonCodes:      []string{"flow_taker_buy_strong"},
		V7RequiredConfirms: []string{"live_price_in_entry_zone"},
		V7PriceContext:     &local.V7PriceContext{Last: price, Change1h: 1.5, Change4h: 2.5},
		V7DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: 0.60, OIChange1h: 2.0, OIChange4h: 4.0},
		V7ExecutionContext: &local.V7ExecutionContext{
			DataQuality: "complete_for_execution",
			Timeframes:  map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		},
		V7ConfirmTimeframes: map[string]local.V7ExecutionTimeframeSummary{"5m": tf5, "15m": tf15},
		V7ConfirmSummary: &local.V7ConfirmationSummary{
			PassedHard: true, PassedReview: true,
			BarEvidence: []local.V7ConfirmBarEvidence{{
				Code:             "5m_or_15m_close_above_trigger",
				Passed:           true,
				Timeframe:        "5m",
				DecidingTF:       "5m",
				BarCloseTimeUnix: 1764289200,
				BarClose:         100.0,
				ReferenceEdge:    hi,
				ClosedOnly:       true,
			}},
		},
		V7Readiness: &local.V7ExecutionReadiness{
			Tier:       local.V7ReadinessTier(tier),
			ReadyScore: readyScore,
		},
	}
	md := hunterV7PromptTestMarketData(sym, price)
	return coin, md
}

func TestU15_Spec2_ScanSortMarketImmediateFirst_ZeroTierChanges(t *testing.T) {
	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 3.5}

	// Build 6 candidates across all U15 sort buckets, deliberately giving
	// non-immediate candidates HIGHER ReadyScore/AIPriority to prove the
	// market-immediate comparator places immediately-enterable signals first
	// without altering any candidate's tier verdict.
	nowExec, nowMD := u15MakeCandidate("NOWEXECUSDT", "LONG", "range_expansion_event", "EXECUTABLE", 100.5, 100.0, 101.0, 98.0, 104.0, 1.0, 75)
	ctExec, ctMD := u15MakeCandidate("CTEXECUSDT", "LONG", "range_expansion_event", "EXECUTABLE", 100.5, 100.0, 101.0, 98.0, 104.0, 1.0, 95)
	ctExec.V7MarketRegime = "trend_down"
	ctExec.V7RiskTags = []string{store.V7RiskTagRegimeAgainstDirection}

	guardExec, guardMD := u15MakeCandidate("GUARDEXECUSDT", "SHORT", "alt_ladder_breakdown_short", "EXECUTABLE", 100.1, 100.0, 102.0, 103.0, 96.5, 1.0, 92)
	guardExec.V7ScanGuardBlocks = []HunterV7ExecutionGuardBlock{{Guard: V7ScanGuardMinZonePosShort, Status: HunterV7ExecutionGuardBlockStatusNonExecutableNow}}

	staleExec, staleMD := u15MakeCandidate("STALEEXECUSDT", "LONG", "range_expansion_event", "EXECUTABLE", 105.0, 100.0, 101.0, 98.0, 106.0, 1.0, 91)

	mktRev, mktRevMD := u15MakeCandidate("MKTREVUSDT", "LONG", "range_expansion_event", "REVIEWABLE", 100.5, 100.0, 101.0, 98.0, 104.0, 1.0, 70)
	condRev, condRevMD := u15MakeCandidate("CONDREVUSDT", "LONG", "ignition_early_long", "REVIEWABLE", 100.5, 100.0, 101.0, 98.0, 104.0, 1.0, 98)
	condRev.V7ConditionalEntry = true
	condRev.V7TriggerPrice = 101.0

	items := []hunterV7PromptCandidate{
		{Coin: condRev, Data: condRevMD, Tier: "REVIEWABLE", Reason: "t2_trigger_conditional_watch"},
		{Coin: ctExec, Data: ctMD, Tier: "EXECUTABLE", Reason: "ready"},
		{Coin: guardExec, Data: guardMD, Tier: "EXECUTABLE", Reason: "ready"},
		{Coin: staleExec, Data: staleMD, Tier: "EXECUTABLE", Reason: "ready"},
		{Coin: mktRev, Data: mktRevMD, Tier: "REVIEWABLE", Reason: "review"},
		{Coin: nowExec, Data: nowMD, Tier: "EXECUTABLE", Reason: "ready"},
	}

	// Verify bucket assignments directly.
	if got := hunterV7PromptSortBucket(items[5], geom); got != 0 {
		t.Fatalf("NOWEXECUSDT bucket = %d, want 0 (market-immediately-enterable EXECUTABLE)", got)
	}
	if got := hunterV7PromptSortBucket(items[1], geom); got != 1 {
		t.Fatalf("CTEXECUSDT bucket = %d, want 1 (counter-trend conditional-only EXECUTABLE)", got)
	}
	if got := hunterV7PromptSortBucket(items[2], geom); got != 1 {
		t.Fatalf("GUARDEXECUSDT bucket = %d, want 1 (U14 guard-blocked EXECUTABLE)", got)
	}
	if got := hunterV7PromptSortBucket(items[3], geom); got != 1 {
		t.Fatalf("STALEEXECUSDT bucket = %d, want 1 (out-of-band EXECUTABLE)", got)
	}
	if got := hunterV7PromptSortBucket(items[4], geom); got != 2 {
		t.Fatalf("MKTREVUSDT bucket = %d, want 2 (market-ready REVIEWABLE)", got)
	}
	if got := hunterV7PromptSortBucket(items[0], geom); got != 3 {
		t.Fatalf("CONDREVUSDT bucket = %d, want 3 (conditional REVIEWABLE)", got)
	}

	// Verify tier verdicts are untouched by the predicate.
	origTiers := map[string]string{
		"NOWEXECUSDT": "EXECUTABLE", "CTEXECUSDT": "EXECUTABLE",
		"GUARDEXECUSDT": "EXECUTABLE", "STALEEXECUSDT": "EXECUTABLE",
		"MKTREVUSDT": "REVIEWABLE", "CONDREVUSDT": "REVIEWABLE",
	}
	for _, it := range items {
		if it.Tier != origTiers[it.Coin.Symbol] || it.Coin.V7ExecutionTier != origTiers[it.Coin.Symbol] {
			t.Fatalf("%s tier mutated: item=%q coin=%q want=%q", it.Coin.Symbol, it.Tier, it.Coin.V7ExecutionTier, origTiers[it.Coin.Symbol])
		}
	}
}

func TestU15_Spec3_PayloadLivePriceGeometryAndPromptWording(t *testing.T) {
	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 3.5}
	// Live price 100.50, entry zone [100.0, 102.0], ATR15m = 2.0,
	// trigger = 100.0, confirm bar close = 100.0, invalidation = 98.0, TP = 104.0.
	coin, md := u15MakeCandidate("TIMINGUSDT", "LONG", "range_expansion_event", "EXECUTABLE", 100.50, 100.0, 102.0, 98.0, 104.0, 2.0, 85)
	coin.V7TriggerPrice = 100.0
	coin.V7LivePriceTiming = BuildHunterV7LivePriceTiming(coin, 100.50, geom)

	lt := coin.V7LivePriceTiming
	if lt == nil {
		t.Fatal("expected non-nil V7LivePriceTiming")
	}
	// dist_lower = (100.5 - 100.0) / 2.0 = +0.25 ATR15m
	// dist_upper = (100.5 - 102.0) / 2.0 = -0.75 ATR15m
	if lt.DistToZoneLowerATR15m == nil || math.Abs(*lt.DistToZoneLowerATR15m-0.25) > 1e-4 {
		t.Fatalf("dist_to_zone_lower_atr15m = %v, want 0.25", lt.DistToZoneLowerATR15m)
	}
	if lt.DistToZoneUpperATR15m == nil || math.Abs(*lt.DistToZoneUpperATR15m-(-0.75)) > 1e-4 {
		t.Fatalf("dist_to_zone_upper_atr15m = %v, want -0.75", lt.DistToZoneUpperATR15m)
	}
	// drift vs trigger 100.0 = +0.5%
	if lt.LiveDriftVsTriggerPct == nil || math.Abs(*lt.LiveDriftVsTriggerPct-0.5) > 1e-4 {
		t.Fatalf("live_drift_vs_trigger_pct = %v, want 0.5", lt.LiveDriftVsTriggerPct)
	}
	// deviation vs confirm bar close 100.0 = +0.5%
	if lt.ConfirmBarClosePrice != 100.0 || lt.ConfirmBarTF != "5m" || lt.LiveVsConfirmBarClosePct == nil || math.Abs(*lt.LiveVsConfirmBarClosePct-0.5) > 1e-4 {
		t.Fatalf("confirm bar deviation mismatch: %+v", lt)
	}
	// live RR (U22 fee-net): risk = (100.5 - 98.0)/100.5 = 2.48756% (>= 2.0% floor), reward = (104.0 - 100.5)/100.5 = 3.48259% (<= 3.5% cap) => fee-net RR = (3.48259 - 0.15) / (2.48756 + 0.15) = 1.2635 (gross 1.400)
	if lt.LiveRRRatio == nil || math.Abs(*lt.LiveRRRatio-1.2635) > 0.01 {
		t.Fatalf("live_rr_ratio = %v, want ~1.2635 (fee-net)", lt.LiveRRRatio)
	}
	if !lt.LiveInsideEffectiveBand || lt.LiveInvalidated {
		t.Fatalf("expected inside_band=true invalidated=false, got %+v", lt)
	}

	// Verify live-invalidated state sets live_invalidated=true and live_rr_ratio=0.
	invTiming := BuildHunterV7LivePriceTiming(coin, 97.5, geom)
	if invTiming == nil || !invTiming.LiveInvalidated || invTiming.LiveRRRatio == nil || *invTiming.LiveRRRatio != 0 {
		t.Fatalf("expected live_invalidated=true and live_rr_ratio=0 at 97.5 <= inval 98.0, got %+v", invTiming)
	}

	// Verify Legacy full JSON, Legacy compact JSON, and Hybrid V2 JSON all carry live_price_timing.
	fullJSON := marshalHunterV7JSON(buildHunterV7PromptPayload(coin))
	compactJSON := marshalHunterV7JSON(buildHunterV7PromptPayload(coin).compactView())
	for label, raw := range map[string]string{"legacy_full": fullJSON, "legacy_compact": compactJSON} {
		for _, key := range []string{`"live_price_timing"`, `"dist_to_zone_lower_atr15m"`, `"dist_to_zone_upper_atr15m"`, `"live_rr_ratio"`, `"live_drift_vs_trigger_pct"`, `"live_vs_confirm_bar_close_pct"`} {
			if !strings.Contains(raw, key) {
				t.Errorf("%s payload missing %s: %s", label, key, raw)
			}
		}
	}

	// Hybrid V2 payload check + zero deleted-token check.
	cfgV2 := u11HybridConfig("en")
	engV2 := NewStrategyEngine(cfgV2)
	v2Payload := engV2.buildHunterV7V2Payload(hunterV7PromptCandidate{Coin: coin, Data: md, Tier: "EXECUTABLE", Reason: "ready"}, u11PromptTime, geom)
	v2Raw, err := json.Marshal(v2Payload)
	if err != nil {
		t.Fatalf("marshal v2 payload: %v", err)
	}
	if v2Payload.Signal.LivePriceTiming == nil {
		t.Fatal("hybrid_v2 signal.live_price_timing must be populated")
	}
	if hits := u11DeletedHits(string(v2Raw)); len(hits) > 0 {
		t.Fatalf("hybrid_v2 live_price_timing leaked deleted tokens: %v", hits)
	}

	// Doctrine S3/S5 wording check across Legacy & Hybrid V2 (EN + ZH).
	inLegacy := NewStrategyEngine(u11FixtureConfig("en")).hunterV7DoctrineInputs()
	for _, lang := range []Language{LangEnglish, LangChinese} {
		leg := hunterV7DoctrinePrompt(lang, inLegacy)
		if !strings.Contains(leg, "live_price_timing") {
			t.Errorf("legacy %s doctrine missing live_price_timing S3/S5 guidance", lang)
		}
		v2 := hunterV7DoctrineV2Prompt(lang, engV2.hunterV7DoctrineV2Options())
		if !strings.Contains(v2, "signal.live_price_timing") {
			t.Errorf("hybrid_v2 %s doctrine missing signal.live_price_timing S3/S5 guidance", lang)
		}
		if hits := u11DeletedHits(v2); len(hits) > 0 {
			t.Errorf("hybrid_v2 %s doctrine leaked deleted tokens: %v", lang, hits)
		}
	}
}

func TestU15_Audit5_UnifiedExpansionCap3To5AndReplay(t *testing.T) {
	// 1. Unit cap check across small & flooded pools.
	for _, poolSize := range []int{1, 3, 5, 8, 12, 20, 40} {
		if got := hunterV7OpenReviewExpansionLimit(poolSize, 0, 5); got != 5 {
			t.Fatalf("flat limit(pool=%d) = %d, want 5", poolSize, got)
		}
		if got := hunterV7OpenReviewExpansionLimit(poolSize, 1, 5); got != 3 {
			t.Fatalf("with-positions limit(pool=%d) = %d, want 3", poolSize, got)
		}
	}

	// 2. Recall-flood stress replay (simulating U17a/U18a/U19 pushing 15 REVIEWABLE
	//    across 10 distinct setups + 1 EXECUTABLE): expanded count MUST stay <= 5
	//    (flat) and <= 3 (with open position), with zero unbounded diversity slots,
	//    and the market-immediately-enterable EXECUTABLE always ranked #1.
	setups := []string{
		"alt_ladder_breakdown_short", "alt_ladder_momentum_long", "range_expansion_event",
		"breakdown_momentum_short", "mms_trend_ride_long", "mms_squeeze_engine_long",
		"trend_breakout_long", "funding_reversal", "whale_flow_reversal", "displacement_momentum_long",
	}
	cfg := store.GetDefaultStrategyConfig("en")
	cfg.CoinSource.SourceType = "hunter_v7"
	cfg.RiskControl.MaxPositions = 5
	eng := NewStrategyEngine(&cfg)

	for _, posCount := range []int{0, 1} {
		wantCap := 5
		if posCount > 0 {
			wantCap = 3
		}
		items := make([]hunterV7PromptCandidate, 0, 16)
		for i := 0; i < 15; i++ {
			sym := fmt.Sprintf("FLOOD%02dUSDT", i)
			setup := setups[i%len(setups)]
			c, md := u15MakeCandidate(sym, "LONG", setup, "REVIEWABLE", 100.5, 100.0, 101.0, 98.0, 104.0, 1.0, float64(90-i))
			items = append(items, hunterV7PromptCandidate{Coin: c, Data: md, Tier: "REVIEWABLE", Reason: "flood_review"})
		}
		execC, execMD := u15MakeCandidate("EXECNOWUSDT", "LONG", "range_expansion_event", "EXECUTABLE", 100.5, 100.0, 101.0, 98.0, 104.0, 1.0, 80)
		items = append(items, hunterV7PromptCandidate{Coin: execC, Data: execMD, Tier: "EXECUTABLE", Reason: "ready"})

		limit := hunterV7OpenReviewExpansionLimit(len(items), posCount, 5)
		if limit != wantCap {
			t.Fatalf("posCount=%d limit=%d want=%d", posCount, limit, wantCap)
		}
		sel := hunterV7SelectExpandedOpenReview(items, limit)
		if len(sel) != wantCap {
			t.Fatalf("posCount=%d expanded=%d, want exactly %d (3-5 target, no unbounded diversity slots)", posCount, len(sel), wantCap)
		}
		if !sel[len(items)-1] {
			t.Fatalf("posCount=%d EXECUTABLE candidate must be in expanded set", posCount)
		}

		// Also verify through BuildUserPrompt on Legacy and Hybrid V2.
		ctx := &Context{
			CurrentTime:    "2026-11-30 03:00:00",
			CallCount:      1,
			Account:        AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
			CandidateCoins: make([]CandidateCoin, 0, len(items)),
			MarketDataMap:  make(map[string]*market.Data, len(items)),
		}
		for i := 0; i < posCount; i++ {
			ctx.Positions = append(ctx.Positions, PositionInfo{Symbol: fmt.Sprintf("HELD%dUSDT", i), Side: "long", EntryPrice: 10, MarkPrice: 10.1, Quantity: 1, Leverage: 3})
		}
		for _, it := range items {
			ctx.CandidateCoins = append(ctx.CandidateCoins, it.Coin)
			ctx.MarketDataMap[it.Coin.Symbol] = it.Data
		}
		// Pre-populate finalized items so tiers stay controlled in this flood test.
		ctx.hunterV7Final = &hunterV7FinalTiers{items: items}
		userPrompt := eng.BuildUserPrompt(ctx)
		gotHeaders := strings.Count(userPrompt, "#### ")
		if gotHeaders != wantCap {
			t.Fatalf("posCount=%d legacy prompt expanded headers = %d, want %d", posCount, gotHeaders, wantCap)
		}
	}

	// 3. Real Run-2 sig2b.json per-cycle replay: prove every cycle expands <= 5
	//    candidates and 0 cycles ever exceed the 3-5/round ceiling.
	sigPath := "/home/hatch/workspace/ait-live-postmortem-20261128/run2/sig2b.json"
	raw, err := os.ReadFile(sigPath)
	if err != nil {
		t.Skipf("Run-2 replay fixture not present at %s: %v", sigPath, err)
	}
	var rows []struct {
		CycleNumber   int    `json:"cycle_number"`
		Symbol        string `json:"symbol"`
		SetupType     string `json:"setup_type"`
		ExecutionTier string `json:"execution_tier"`
		RawJSON       string `json:"raw_json"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse sig2b.json: %v", err)
	}
	byCycle := map[int][]hunterV7PromptCandidate{}
	for _, r := range rows {
		if r.ExecutionTier != "EXECUTABLE" && r.ExecutionTier != "REVIEWABLE" {
			continue
		}
		byCycle[r.CycleNumber] = append(byCycle[r.CycleNumber], hunterV7PromptCandidate{
			Tier: r.ExecutionTier,
			Coin: CandidateCoin{Symbol: r.Symbol, V7SetupType: r.SetupType, V7ExecutionTier: r.ExecutionTier},
		})
	}
	maxExpanded := 0
	for cyc, cycItems := range byCycle {
		lim := hunterV7OpenReviewExpansionLimit(len(cycItems), 0, 5)
		sel := hunterV7SelectExpandedOpenReview(cycItems, lim)
		if len(sel) > 5 {
			t.Fatalf("Run-2 cycle %d expanded %d > 5", cyc, len(sel))
		}
		if len(sel) > maxExpanded {
			maxExpanded = len(sel)
		}
	}
	t.Logf("Run-2 replay across %d E/R cycles: max_expanded=%d (cap=5)", len(byCycle), maxExpanded)
}
