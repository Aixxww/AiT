package kernel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/market"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

func TestU13_CounterTrendPredicateAndAbsentMarkerBehavior(t *testing.T) {
	cases := []struct {
		name       string
		coin       CandidateCoin
		wantCT     bool
		wantKnown  bool
	}{
		{
			name: "native_long_in_trend_down_with_marker",
			coin: CandidateCoin{
				Symbol:         "CVCUSDT",
				Direction:      "LONG",
				V7MarketRegime: string(local.V7RegimeTrendDown),
				V7RiskTags:     []string{store.V7RiskTagRegimeAgainstDirection},
			},
			wantCT:    true,
			wantKnown: true,
		},
		{
			name: "native_short_in_trend_up_with_marker",
			coin: CandidateCoin{
				Symbol:         "LUMIAUSDT",
				Direction:      "SHORT",
				V7MarketRegime: string(local.V7RegimeTrendUp),
				V7RiskTags:     []string{"low_liquidity", store.V7RiskTagRegimeAgainstDirection},
			},
			wantCT:    true,
			wantKnown: true,
		},
		{
			name: "marker_tag_present_even_if_regime_string_empty",
			coin: CandidateCoin{
				Symbol:     "TAGONLYUSDT",
				Direction:  "LONG",
				V7RiskTags: []string{store.V7RiskTagRegimeAgainstDirection},
			},
			wantCT:    true,
			wantKnown: true,
		},
		{
			name: "native_trend_aligned_long_in_trend_up",
			coin: CandidateCoin{
				Symbol:         "SANDUSDT",
				Direction:      "LONG",
				V7MarketRegime: string(local.V7RegimeTrendUp),
				V7RiskTags:     []string{"low_liquidity"},
			},
			wantCT:    false,
			wantKnown: true,
		},
		{
			name: "native_regime_neutral_range",
			coin: CandidateCoin{
				Symbol:         "NEUTUSDT",
				Direction:      "LONG",
				V7MarketRegime: string(local.V7RegimeRange),
				V7RiskTags:     nil,
			},
			wantCT:    false,
			wantKnown: true,
		},
		{
			name: "absent_market_regime_not_silently_counter_trend",
			coin: CandidateCoin{
				Symbol:         "UNKNOWNUSDT",
				Direction:      "LONG",
				V7MarketRegime: "",
				V7RiskTags:     nil,
			},
			wantCT:    false,
			wantKnown: false,
		},
		{
			name: "t2_stack_without_marker_treated_as_unknown_not_counter_trend",
			coin: CandidateCoin{
				Symbol:         "T2USDT",
				Direction:      "LONG",
				V7Stack:        local.V7StackT2,
				V7MarketRegime: string(local.V7RegimeTrendDown),
				V7RiskTags:     []string{"t2_triggered"},
			},
			wantCT:    false,
			wantKnown: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCT, gotKnown := HunterV7CandidateCounterTrend(tc.coin)
			if gotCT != tc.wantCT || gotKnown != tc.wantKnown {
				t.Fatalf("HunterV7CandidateCounterTrend = (%v, %v), want (%v, %v)", gotCT, gotKnown, tc.wantCT, tc.wantKnown)
			}
		})
	}
}

func u13ExecutableSignal(symbol string, regime local.V7MarketRegime, riskTags []string) local.V7SignalOutput {
	return local.V7SignalOutput{
		SignalID:         "58|" + symbol + "|LONG|range_expansion_event",
		Symbol:           symbol,
		Direction:        local.V7DirLong,
		SetupType:        local.V7SetupRangeExpansion,
		Status:           local.V7StatusCandidate,
		MarketRegime:     regime,
		EntryMode:        local.V7EntryImmediate,
		EntrySignal:      local.V7EntrySignalOpenNow,
		ExecutionQuality: local.V7ExecReady,
		Confidence:       "B",
		RiskLevel:        local.V7RiskLow,
		AIPriority:       78,
		SetupScore:       84,
		TimingScore:      78,
		RegimeFitScore:   67,
		LiquidityScore:   70,
		RiskScore:        23,
		ReasonCodes:      []string{"range_expansion_event", "event_continuation_long", "flow_taker_buy_aligned", "entry_open_now"},
		RiskTags:         append([]string(nil), riskTags...),
		RequiredConfirms: []string{"live_price_in_entry_zone", "taker_flow_not_flipping_against_direction"},
		EntryZone:        local.V7PriceZone{Lower: 99.0, Upper: 101.0},
		Invalidation:     local.V7InvalidationRule{Price: 97.5, Reason: "structural_stop"},
		Targets:          []local.V7Target{{Price: 105.2, Reason: "tp1"}},
		TP0Price:         102.0,
		TP1Price:         105.2,
		TP2Price:         106.0,
		PriceCtx:         &local.V7PriceContext{Last: 100.2, Change1h: 2.5, Change4h: 4.0, Change24h: 6.0},
		DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: 0.62, OIChange1h: 3.0, OIChange4h: 5.0},
		ConfirmSummary:   &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
		ExecutionReadiness: &local.V7ExecutionReadiness{
			Tier:        local.V7ReadinessExecutable,
			Reason:      "readiness_ready",
			ReadyScore:  82,
			DataQuality: "complete_for_execution",
		},
		ExecutionContext: &local.V7ExecutionContext{
			DataQuality: "complete_for_execution",
			Timeframes: map[string]local.V7ExecutionTimeframeSummary{
				"15m": {Timeframe: "15m", CandleCount: 30, HasEMA20: true, HasATR: true, ATRPct: 1.5, LastClose: 100.2},
				"5m":  {Timeframe: "5m", CandleCount: 30, HasEMA20: true, HasATR: true, LastClose: 100.2},
			},
		},
	}
}

func u13MarketData(symbol string, price float64) *market.Data {
	return u11MarketData(symbol, price, 0)
}

func TestU13_PayloadAndVerdictSurfacing_PreservesTierForLLM(t *testing.T) {
	cfg := u11HybridConfig("en")
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	// U22: the fixture needs fee-net headroom — at the old 3.5 cap the
	// best achievable fee-net RR here is (3.5-0.15)/(2.69+0.15) = 1.18,
	// below the 1.2 floor, so the cap is 5.0 and TP1 sits inside it.
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 5.0

	engine := NewStrategyEngine(cfg)
	var recorded []store.HunterV7RegimeVetoRecord
	engine.SetV7RegimeVetoRecorder(func(rec store.HunterV7RegimeVetoRecord) {
		recorded = append(recorded, rec)
	})

	ctSig := u13ExecutableSignal("CVCUSDT", local.V7RegimeTrendDown, []string{store.V7RiskTagRegimeAgainstDirection})
	taSig := u13ExecutableSignal("SANDUSDT", local.V7RegimeTrendUp, nil)
	absSig := u13ExecutableSignal("ABSUSDT", "", nil)

	cands := engine.hunterV7SignalsToCandidateCoins([]local.V7SignalOutput{ctSig, taSig, absSig}, "BOTH")
	if len(cands) != 3 {
		t.Fatalf("assembled %d candidates, want 3", len(cands))
	}

	// Counter-trend candidate must NOT be demoted out of LLM view.
	ctCand, taCand, absCand := cands[0], cands[1], cands[2]
	if ctCand.V7ExecutionTier != "EXECUTABLE" {
		t.Fatalf("counter-trend assembly tier = %q (%s), want EXECUTABLE (must not demote out of LLM view)", ctCand.V7ExecutionTier, ctCand.V7TierReason)
	}
	if ctCand.V7RegimeVetoVerdict == nil ||
		ctCand.V7RegimeVetoVerdict.Stage != store.V7RegimeVetoStageAssembly ||
		ctCand.V7RegimeVetoVerdict.Reason != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
		t.Fatalf("expected assembly regime veto verdict on counter-trend candidate, got %+v", ctCand.V7RegimeVetoVerdict)
	}
	if taCand.V7RegimeVetoVerdict != nil {
		t.Fatalf("trend-aligned candidate must NOT have regime veto verdict, got %+v", taCand.V7RegimeVetoVerdict)
	}
	if absCand.V7RegimeVetoVerdict != nil {
		t.Fatalf("absent-marker candidate must NOT have regime veto verdict, got %+v", absCand.V7RegimeVetoVerdict)
	}
	if len(recorded) != 1 || recorded[0].Symbol != "CVCUSDT" || recorded[0].Stage != store.V7RegimeVetoStageAssembly {
		t.Fatalf("expected 1 assembly veto recorded for CVCUSDT, got %+v", recorded)
	}

	// Run prompt-final finalization.
	ctx := &Context{
		CallCount:      58,
		PromptTime:     time.Date(2026, 11, 29, 4, 25, 0, 0, time.UTC),
		CandidateCoins: cands,
		MarketDataMap: map[string]*market.Data{
			"CVCUSDT":  u13MarketData("CVCUSDT", 100.2),
			"SANDUSDT": u13MarketData("SANDUSDT", 100.2),
			"ABSUSDT":  u13MarketData("ABSUSDT", 100.2),
		},
	}
	engine.FinalizeHunterV7Tiers(ctx)

	if len(recorded) != 2 {
		t.Fatalf("expected 2 total veto records (assembly + prompt_final), got %d: %+v", len(recorded), recorded)
	}
	pfRec := recorded[1]
	if pfRec.Symbol != "CVCUSDT" || pfRec.Stage != store.V7RegimeVetoStagePromptFinal ||
		pfRec.Reason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
		pfRec.CycleNumber != 58 || pfRec.ExecutionTier != "EXECUTABLE" {
		t.Fatalf("unexpected prompt_final veto record: %+v", pfRec)
	}

	// Verify legacy payload, compact view, and Hybrid V2 payload surfacing.
	var ctFinal, taFinal, absFinal CandidateCoin
	for _, c := range ctx.CandidateCoins {
		switch c.Symbol {
		case "CVCUSDT":
			ctFinal = c
		case "SANDUSDT":
			taFinal = c
		case "ABSUSDT":
			absFinal = c
		}
	}
	if ctFinal.V7ExecutionTier != "EXECUTABLE" {
		t.Fatalf("counter-trend prompt-final tier = %q, want EXECUTABLE", ctFinal.V7ExecutionTier)
	}

	ctLegacy := buildHunterV7PromptPayload(ctFinal)
	if ctLegacy.ExecutionContract.EntryPermission != "conditional_only" ||
		ctLegacy.ExecutionContract.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
		ctLegacy.ExecutionContract.MarketOpenVetoStage != store.V7RegimeVetoStagePromptFinal {
		t.Fatalf("counter-trend legacy contract mismatch: %+v", ctLegacy.ExecutionContract)
	}
	if ctCompact := ctLegacy.compactView(); ctCompact.ExecutionContract.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
		ctCompact.ExecutionContract.EntryPermission != "conditional_only" {
		t.Fatalf("counter-trend compact contract mismatch: %+v", ctCompact.ExecutionContract)
	}

	ctV2 := engine.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   ctFinal,
		Data:   ctx.MarketDataMap["CVCUSDT"],
		Tier:   ctFinal.V7ExecutionTier,
		Reason: ctFinal.V7TierReason,
	}, ctx.PromptTime, engine.hunterV7ExecutionGeometry())
	if ctV2.Execution.Tier != "tier_EXECUTABLE" ||
		ctV2.Execution.EntryPermission != "conditional_only" ||
		ctV2.Execution.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
		ctV2.Execution.MarketOpenVetoStage != store.V7RegimeVetoStagePromptFinal {
		t.Fatalf("counter-trend hybrid_v2 execution mismatch: %+v", ctV2.Execution)
	}

	// Trend-aligned and absent-marker payloads must omit the new veto fields completely.
	for _, nonCT := range []CandidateCoin{taFinal, absFinal} {
		leg := buildHunterV7PromptPayload(nonCT)
		if leg.ExecutionContract.EntryPermission != "backend_checks_required" ||
			leg.ExecutionContract.MarketOpenVetoReason != "" ||
			leg.ExecutionContract.MarketOpenVetoStage != "" {
			t.Fatalf("%s non-CT legacy contract changed: %+v", nonCT.Symbol, leg.ExecutionContract)
		}
		rawLeg, _ := json.Marshal(leg)
		if strings.Contains(string(rawLeg), "market_open_veto") || strings.Contains(string(rawLeg), store.V7BlockedReasonCounterTrendMarketOpenForbidden) {
			t.Fatalf("%s non-CT legacy JSON leaked veto field: %s", nonCT.Symbol, string(rawLeg))
		}
		v2 := engine.buildHunterV7V2Payload(hunterV7PromptCandidate{
			Coin:   nonCT,
			Data:   ctx.MarketDataMap[nonCT.Symbol],
			Tier:   nonCT.V7ExecutionTier,
			Reason: nonCT.V7TierReason,
		}, ctx.PromptTime, engine.hunterV7ExecutionGeometry())
		rawV2, _ := json.Marshal(v2)
		if strings.Contains(string(rawV2), "market_open_veto") || strings.Contains(string(rawV2), store.V7BlockedReasonCounterTrendMarketOpenForbidden) {
			t.Fatalf("%s non-CT hybrid_v2 JSON leaked veto field: %s", nonCT.Symbol, string(rawV2))
		}
	}

	// Already-stamped conditional candidate keeps conditional_on_trigger unchanged.
	stampedCT := ctFinal
	stampedCT.V7ConditionalEntry = true
	stampedCT.V7TriggerPrice = 101.0
	if ct := buildHunterV7ExecutionContract(stampedCT); ct.EntryPermission != "conditional_on_trigger" || ct.MarketOpenVetoReason != "" {
		t.Fatalf("stamped counter-trend candidate should preserve conditional_on_trigger, got %+v", ct)
	}
}

func TestU13_GoldenUniverseNonCounterTrendRowsZeroVerdictChanges(t *testing.T) {
	fixturePath := filepath.Join("..", "provider", "local", "testdata", "golden", "universe-20260726.json")
	fixture, err := local.LoadV7GoldenFixture(fixturePath)
	if err != nil {
		t.Fatalf("load golden fixture: %v", err)
	}
	res := local.NewV7Router().RouteDetailed(fixture.Universe, fixture.Regime, fixture.Config)
	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 3.5}
	coins := AssembleHunterV7CandidateCoins(res.OutputSignals, "BOTH", geom)

	ctCount := 0
	nonCTCount := 0
	for _, c := range coins {
		isCT, _ := HunterV7CandidateCounterTrend(c)
		if isCT {
			ctCount++
			continue
		}
		nonCTCount++
		if c.V7RegimeVetoVerdict != nil {
			t.Fatalf("non-counter-trend golden row %s unexpectedly got V7RegimeVetoVerdict: %+v", c.Symbol, c.V7RegimeVetoVerdict)
		}
		contract := buildHunterV7ExecutionContract(c)
		if contract.MarketOpenVetoReason != "" || contract.MarketOpenVetoStage != "" || contract.EntryPermission == "conditional_only" {
			t.Fatalf("non-counter-trend golden row %s contract altered: %+v", c.Symbol, contract)
		}
	}
	if ctCount == 0 || nonCTCount == 0 {
		t.Fatalf("expected both CT and non-CT rows in golden universe, got ct=%d nonCT=%d", ctCount, nonCTCount)
	}
	t.Logf("golden universe-20260726 audit: nonCT=%d (0 verdict/contract changes), CT=%d", nonCTCount, ctCount)
}

func TestU13_Run2RealDataReplayAudit(t *testing.T) {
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
		MarketRegime  string `json:"market_regime"`
		RawJSON       string `json:"raw_json"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("unmarshal run2 sig2b.json: %v", err)
	}

	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 3.5}
	totalParsed := 0
	liveTieredParsed := 0
	ctTotal := 0
	ctLiveTiered := 0
	ctVetoedLiveTiered := 0
	ctVetoedLiveExec := 0
	ctVetoedLiveRev := 0
	ctVetoedAll := 0
	ctVetoedAllExec := 0
	ctVetoedAllRev := 0
	nonCTVetoed := 0
	t2UntaggedCounterTrendER := 0
	for _, r := range rows {
		if strings.TrimSpace(r.RawJSON) == "" {
			continue
		}
		var sig local.V7SignalOutput
		if err := json.Unmarshal([]byte(r.RawJSON), &sig); err != nil {
			continue
		}
		totalParsed++
		isLiveTiered := strings.TrimSpace(r.ExecutionTier) != ""
		if isLiveTiered {
			liveTieredParsed++
		}
		cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", geom)
		if len(cands) == 0 {
			continue
		}
		c := cands[0]
		isCT, markerKnown := HunterV7CandidateCounterTrend(c)
		if isCT {
			ctTotal++
			if isLiveTiered {
				ctLiveTiered++
			}
			if c.V7RegimeVetoVerdict != nil {
				ctVetoedAll++
				switch c.V7ExecutionTier {
				case "EXECUTABLE":
					ctVetoedAllExec++
				case "REVIEWABLE":
					ctVetoedAllRev++
				}
				if isLiveTiered {
					ctVetoedLiveTiered++
					switch c.V7ExecutionTier {
					case "EXECUTABLE":
						ctVetoedLiveExec++
					case "REVIEWABLE":
						ctVetoedLiveRev++
					}
				}
			}
		} else {
			if c.V7RegimeVetoVerdict != nil {
				nonCTVetoed++
			}
			if !markerKnown && c.V7Stack == local.V7StackT2 &&
				((strings.EqualFold(c.Direction, "LONG") && strings.EqualFold(c.V7MarketRegime, "trend_down")) ||
					(strings.EqualFold(c.Direction, "SHORT") && strings.EqualFold(c.V7MarketRegime, "trend_up"))) &&
				(c.V7ExecutionTier == "EXECUTABLE" || c.V7ExecutionTier == "REVIEWABLE") {
				t2UntaggedCounterTrendER++
			}
		}
	}
	if nonCTVetoed != 0 {
		t.Fatalf("non-counter-trend rows received regime veto verdict: %d", nonCTVetoed)
	}
	t.Logf("Run-2 replay (parsed=%d/%d, live_tiered=%d): ct_total=%d (live_tiered=%d), vetoed_live_tiered=%d (EXECUTABLE=%d REVIEWABLE=%d), vetoed_all_raw=%d (EXECUTABLE=%d REVIEWABLE=%d), non_ct_vetoed=%d, t2_untagged_ct_ER=%d",
		totalParsed, len(rows), liveTieredParsed, ctTotal, ctLiveTiered,
		ctVetoedLiveTiered, ctVetoedLiveExec, ctVetoedLiveRev,
		ctVetoedAll, ctVetoedAllExec, ctVetoedAllRev,
		nonCTVetoed, t2UntaggedCounterTrendER)
}
