package kernel

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/market"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U10 (P1-2) — Kernel assembly, payload, trigger-display & out-of-zone tests
// ============================================================================

func u10AltLadderShortSignal(lastPrice, atr15mPct float64) local.V7SignalOutput {
	execCtx := &local.V7ExecutionContext{
		Timeframes: map[string]local.V7ExecutionTimeframeSummary{},
	}
	if atr15mPct > 0 {
		execCtx.Timeframes["15m"] = local.V7ExecutionTimeframeSummary{
			Timeframe: "15m",
			HasATR:    true,
			ATRPct:    atr15mPct,
			LastClose: 100.0,
		}
	}
	return local.V7SignalOutput{
		SignalID:         "sig-u10-short",
		Symbol:           "TESTUSDT",
		Direction:        local.V7DirShort,
		SetupType:        local.V7SetupAltLadderShort,
		Status:           local.V7StatusCandidate,
		Confidence:       "HIGH",
		RiskLevel:        local.V7RiskLow,
		MarketRegime:     local.V7RegimeTrendDown,
		AIPriority:       82,
		SetupScore:       80,
		TimingScore:      70,
		LiquidityScore:   90,
		RiskScore:        15,
		EntryZone:        local.V7PriceZone{Lower: 100.0, Upper: 102.0},
		Invalidation:     local.V7InvalidationRule{Price: 104.0, Reason: "alt_ladder_short_reclaim_stop"},
		Targets:          []local.V7Target{{Price: 94.0}, {Price: 90.0}},
		TP1Price:         94.0,
		TP2Price:         90.0,
		RequiredConfirms: []string{"live_price_in_entry_zone", "taker_buy_15m_lt_0_48", "5m_or_15m_close_below_trigger"},
		PriceCtx:         &local.V7PriceContext{Last: lastPrice},
		DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: 0.40},
		ExecutionContext: execCtx,
	}
}

func TestU10_AssemblyOutOfZoneMarkingDoesNotChangeTierOrRouting(t *testing.T) {
	// ATR15m = 2.0 (2% of 100), k = 0.35 -> band = 0.70 -> effZone = [99.30, 102.0].
	// Compare inside raw zone (101.0), within-band (99.60), and beyond-band (99.10).
	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 8.0}

	sigIn := u10AltLadderShortSignal(101.0, 2.0)
	sigBand := u10AltLadderShortSignal(99.60, 2.0)
	sigOut := u10AltLadderShortSignal(99.10, 2.0)

	cIn := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sigIn}, "BOTH", geom)[0]
	cBand := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sigBand}, "BOTH", geom)[0]
	cOut := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sigOut}, "BOTH", geom)[0]

	if cIn.V7PriceOutsideEntryZone {
		t.Fatalf("inside raw zone must not be marked out-of-zone")
	}
	if cBand.V7PriceOutsideEntryZone {
		t.Fatalf("within-band price (99.60 in [99.30, 102.0]) must not be marked out-of-zone")
	}
	if !cOut.V7PriceOutsideEntryZone {
		t.Fatalf("beyond-band price (99.10 < 99.30) must be marked V7PriceOutsideEntryZone=true")
	}

	// Marking-only contract: none of these register conditional entries or mutate V7TriggerPrice.
	for name, c := range map[string]CandidateCoin{"in": cIn, "band": cBand, "out": cOut} {
		if c.V7TriggerPrice != 0 {
			t.Errorf("%s: assembly must not mutate raw V7TriggerPrice (got %v)", name, c.V7TriggerPrice)
		}
		if c.V7ConditionalEntry {
			t.Errorf("%s: U10 must not register conditional entries", name)
		}
	}

	// Non-continuation setup at 99.60 (within 0.35*ATR below lower) fails closed to raw zone
	// and IS marked out-of-zone, while its tier/reason remain unaffected by the marker itself.
	sigRev := u10AltLadderShortSignal(99.60, 2.0)
	sigRev.SetupType = local.V7SetupType("trend_pullback_short")
	cRev := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sigRev}, "BOTH", geom)[0]
	if !cRev.V7PriceOutsideEntryZone {
		t.Fatalf("non-continuation setup below raw zone must be marked V7PriceOutsideEntryZone=true")
	}
}

func TestU10_LivePriceUpdateSyncsOutOfZoneMarker(t *testing.T) {
	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 8.0}
	coin := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{u10AltLadderShortSignal(101.0, 2.0)}, "BOTH", geom)[0]
	if coin.V7PriceOutsideEntryZone {
		t.Fatalf("expected initially inside zone")
	}

	// Move live price within breakout band -> still inside, not marked out-of-zone.
	updatedBand := hunterV7CandidateWithLiveMarketPrice(coin, &market.Data{CurrentPrice: 99.5})
	if updatedBand.V7PriceOutsideEntryZone {
		t.Fatalf("within-band live price (99.5 >= 99.3) must not mark out-of-zone")
	}

	// Move live price beyond breakout band -> marked out-of-zone.
	updatedOut := hunterV7CandidateWithLiveMarketPrice(coin, &market.Data{CurrentPrice: 99.0})
	if !updatedOut.V7PriceOutsideEntryZone {
		t.Fatalf("beyond-band live price (99.0 < 99.3) must mark out-of-zone")
	}

	// Move live price above upper edge (pullback/stop side, NOT expanded) -> marked out-of-zone.
	updatedStopSide := hunterV7CandidateWithLiveMarketPrice(coin, &market.Data{CurrentPrice: 102.2})
	if !updatedStopSide.V7PriceOutsideEntryZone {
		t.Fatalf("stop-side live price (102.2 > 102.0) must mark out-of-zone")
	}
}

func TestU10_PayloadDisplayTriggerAndOutOfZoneMarker_LegacyAndV2(t *testing.T) {
	cfg := store.GetDefaultStrategyConfig("en")
	e := NewStrategyEngine(&cfg)
	geom := e.hunterV7ExecutionGeometry()

	// Empty-trigger SHORT continuation with ATR15m = 2.0 -> derived trigger = raw zone.Lower (100.0) (U10b Fix 2).
	coin := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{u10AltLadderShortSignal(99.60, 2.0)}, "BOTH", geom)[0]
	coin.V7EntrySignal = "entry_trigger_near"

	wantTrig := 100.0 // raw zone.Lower for SHORT continuation
	if got := HunterV7DisplayTriggerPrice(coin); math.Abs(got-wantTrig) > 1e-9 {
		t.Fatalf("HunterV7DisplayTriggerPrice = %v, want %v", got, wantTrig)
	}
	if coin.V7TriggerPrice != 0 {
		t.Fatalf("HunterV7DisplayTriggerPrice must not mutate coin.V7TriggerPrice")
	}

	// Legacy payload: within-band -> inside_entry_zone=true, price_outside_entry_zone omitted,
	// execution_geometry.trigger_price = derived trigger (raw edge), execution_contract.trigger_price = 0 (not conditional).
	payload := buildHunterV7PromptPayload(coin)
	if payload.ExecutionGeometry == nil {
		t.Fatalf("expected ExecutionGeometry")
	}
	if !payload.ExecutionGeometry.InsideEntryZone || payload.ExecutionGeometry.PriceOutsideEntryZone {
		t.Fatalf("within-band legacy geometry: inside=%v outside=%v, want true/false",
			payload.ExecutionGeometry.InsideEntryZone, payload.ExecutionGeometry.PriceOutsideEntryZone)
	}
	if math.Abs(payload.ExecutionGeometry.TriggerPrice-wantTrig) > 1e-9 {
		t.Fatalf("legacy ExecutionGeometry.TriggerPrice = %v, want %v", payload.ExecutionGeometry.TriggerPrice, wantTrig)
	}
	if payload.ExecutionContract.TriggerPrice != 0 || payload.ExecutionContract.EntryPermission == "conditional_on_trigger" {
		t.Fatalf("U10 must not set conditional_on_trigger contract: %+v", payload.ExecutionContract)
	}
	if payload.SuggestedTrigger == nil || math.Abs(payload.SuggestedTrigger.TriggerPrice-wantTrig) > 1e-9 {
		t.Fatalf("SuggestedTrigger.TriggerPrice = %+v, want %v", payload.SuggestedTrigger, wantTrig)
	}

	// U10b Fix 2 — V2 payload containment:
	// 1. EXECUTABLE role_full in-zone continuation candidate with empty V7TriggerPrice -> NO derived trigger_price.
	v2Exec := e.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   coin,
		Tier:   "EXECUTABLE",
		Reason: "test",
		Data:   &market.Data{CurrentPrice: 99.60},
	}, time.Now(), geom)
	if v2Exec.Signal.PriceOutsideEntryZone {
		t.Fatalf("within-band v2 Signal.PriceOutsideEntryZone = true, want false")
	}
	if v2Exec.Signal.TriggerPrice != 0 {
		t.Fatalf("EXECUTABLE in-zone v2 Signal.TriggerPrice = %v, want 0 (no derived fallback)", v2Exec.Signal.TriggerPrice)
	}
	rawExec, _ := json.Marshal(v2Exec)
	if strings.Contains(string(rawExec), `"trigger_price"`) {
		t.Fatalf("EXECUTABLE in-zone v2 JSON must omit trigger_price, got %s", string(rawExec))
	}
	if strings.Contains(string(rawExec), "price_outside_entry_zone") {
		t.Fatalf("within-band v2 JSON should omit price_outside_entry_zone, got %s", string(rawExec))
	}

	// 2. role_full in-zone REVIEWABLE (non-conditional) with empty V7TriggerPrice -> NO derived trigger_price.
	v2In := e.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   coin,
		Tier:   "REVIEWABLE",
		Reason: "test",
		Data:   &market.Data{CurrentPrice: 99.60},
	}, time.Now(), geom)
	if v2In.Signal.TriggerPrice != 0 {
		t.Fatalf("role_full in-zone REVIEWABLE v2 Signal.TriggerPrice = %v, want 0", v2In.Signal.TriggerPrice)
	}

	// 3. Awaiting-trigger candidates (conditional entry OR WATCH OR out-of-zone non-EXECUTABLE) DO get derived trigger_price (raw edge).
	coinCond := coin
	coinCond.V7ConditionalEntry = true
	v2Cond := e.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   coinCond,
		Tier:   "REVIEWABLE",
		Reason: "test_conditional",
		Data:   &market.Data{CurrentPrice: 99.60},
	}, time.Now(), geom)
	if math.Abs(v2Cond.Signal.TriggerPrice-wantTrig) > 1e-9 {
		t.Fatalf("conditional awaiting-trigger v2 Signal.TriggerPrice = %v, want %v", v2Cond.Signal.TriggerPrice, wantTrig)
	}

	v2Watch := e.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   coin,
		Tier:   "WATCH",
		Reason: "alt_ladder_short_rebound_pending",
		Data:   &market.Data{CurrentPrice: 99.60},
	}, time.Now(), geom)
	if math.Abs(v2Watch.Signal.TriggerPrice-wantTrig) > 1e-9 {
		t.Fatalf("WATCH awaiting-trigger v2 Signal.TriggerPrice = %v, want %v", v2Watch.Signal.TriggerPrice, wantTrig)
	}

	// Move price beyond band (99.10 < 99.30): both legacy and v2 explicitly emit price_outside_entry_zone:true,
	// and non-EXECUTABLE out-of-zone v2 emits the derived re-entry trigger (raw zone.Lower = 100.0).
	coinOut := hunterV7CandidateWithLiveMarketPrice(coin, &market.Data{CurrentPrice: 99.10})
	payloadOut := buildHunterV7PromptPayload(coinOut)
	if payloadOut.ExecutionGeometry.InsideEntryZone || !payloadOut.ExecutionGeometry.PriceOutsideEntryZone {
		t.Fatalf("beyond-band legacy geometry: inside=%v outside=%v, want false/true",
			payloadOut.ExecutionGeometry.InsideEntryZone, payloadOut.ExecutionGeometry.PriceOutsideEntryZone)
	}
	rawLegOut, _ := json.Marshal(payloadOut.ExecutionGeometry)
	if !strings.Contains(string(rawLegOut), `"price_outside_entry_zone":true`) {
		t.Fatalf("beyond-band legacy JSON must include price_outside_entry_zone:true, got %s", string(rawLegOut))
	}

	v2Out := e.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   coinOut,
		Tier:   "REVIEWABLE",
		Reason: "test",
		Data:   &market.Data{CurrentPrice: 99.10},
	}, time.Now(), geom)
	if !v2Out.Signal.PriceOutsideEntryZone {
		t.Fatalf("beyond-band v2 Signal.PriceOutsideEntryZone = false, want true")
	}
	if math.Abs(v2Out.Signal.TriggerPrice-wantTrig) > 1e-9 {
		t.Fatalf("out-of-zone awaiting-trigger v2 Signal.TriggerPrice = %v, want %v", v2Out.Signal.TriggerPrice, wantTrig)
	}
	rawV2Out, _ := json.Marshal(v2Out)
	if !strings.Contains(string(rawV2Out), `"price_outside_entry_zone":true`) {
		t.Fatalf("beyond-band v2 JSON must include price_outside_entry_zone:true, got %s", string(rawV2Out))
	}

	// Zero-ATR candidate refuses trigger fabrication (display trigger = 0, omitted from JSON).
	coinNoATR := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{u10AltLadderShortSignal(101.0, 0)}, "BOTH", geom)[0]
	if got := HunterV7DisplayTriggerPrice(coinNoATR); got != 0 {
		t.Fatalf("zero-ATR candidate must not fabricate trigger price, got %v", got)
	}
	rawNoATR, _ := json.Marshal(buildHunterV7ExecutionGeometry(coinNoATR))
	if strings.Contains(string(rawNoATR), `"trigger_price"`) {
		t.Fatalf("zero-ATR execution_geometry must omit trigger_price, got %s", string(rawNoATR))
	}

	// Explicit V7TriggerPrice is always preserved verbatim everywhere (including EXECUTABLE v2).
	coinExplicit := coin
	coinExplicit.V7TriggerPrice = 98.75
	if got := HunterV7DisplayTriggerPrice(coinExplicit); got != 98.75 {
		t.Fatalf("explicit V7TriggerPrice must be preserved, got %v", got)
	}
	v2Explicit := e.buildHunterV7V2Payload(hunterV7PromptCandidate{
		Coin:   coinExplicit,
		Tier:   "EXECUTABLE",
		Reason: "test",
		Data:   &market.Data{CurrentPrice: 99.60},
	}, time.Now(), geom)
	if v2Explicit.Signal.TriggerPrice != 98.75 {
		t.Fatalf("explicit V7TriggerPrice must be preserved in EXECUTABLE v2, got %v", v2Explicit.Signal.TriggerPrice)
	}
}

func TestU10b_PromptLiveConfirmDemotesLivePriceInEntryZone(t *testing.T) {
	geom := HunterV7ExecutionGeometry{MinRR: 1.2, MinSLMovePct: 2.0, MaxTPMovePct: 8.0}
	sig := u10AltLadderShortSignal(101.0, 2.0) // zone [100, 102], ATR=2.0, effZone=[99.3, 102]
	sig.RequiredConfirms = []string{"live_price_in_entry_zone"}
	sig.ConfirmSummary = &local.V7ConfirmationSummary{
		PassedHard:   true,
		PassedReview: true,
	}
	coin := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{sig}, "BOTH", geom)[0]
	now := time.Now()

	// 1. Prompt-time price within band (99.60 >= 99.30): stays PassedReview=true, MissingReview empty.
	inBand := hunterV7ApplyLiveConfirmationsAt(coin, &market.Data{CurrentPrice: 99.60}, now)
	if inBand.V7ConfirmSummary == nil || !inBand.V7ConfirmSummary.PassedReview || len(inBand.V7ConfirmSummary.MissingReview) != 0 {
		t.Fatalf("within-band live price must keep PassedReview=true, got %+v", inBand.V7ConfirmSummary)
	}

	// 2. Prompt-time price beyond band (99.10 < 99.30): demotes live_price_in_entry_zone into MissingReview and sets PassedReview=false.
	outBand := hunterV7ApplyLiveConfirmationsAt(coin, &market.Data{CurrentPrice: 99.10}, now)
	if outBand.V7ConfirmSummary == nil || outBand.V7ConfirmSummary.PassedReview {
		t.Fatalf("beyond-band live price must demote PassedReview to false, got %+v", outBand.V7ConfirmSummary)
	}
	found := false
	for _, chk := range outBand.V7ConfirmSummary.MissingReview {
		if chk.Code == "live_price_in_entry_zone" && !chk.Passed {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected live_price_in_entry_zone in MissingReview after demotion, got %+v", outBand.V7ConfirmSummary.MissingReview)
	}

	// 3. Stop-side out-of-zone price (102.20 > 102.0): also demotes.
	stopSide := hunterV7ApplyLiveConfirmationsAt(coin, &market.Data{CurrentPrice: 102.20}, now)
	if stopSide.V7ConfirmSummary == nil || stopSide.V7ConfirmSummary.PassedReview {
		t.Fatalf("stop-side live price must demote PassedReview to false, got %+v", stopSide.V7ConfirmSummary)
	}
}

func TestU10b_LegacyCompactAndReadinessCoherentInBreakoutBand(t *testing.T) {
	cfg := store.GetDefaultStrategyConfig("en")
	e := NewStrategyEngine(&cfg)
	geom := e.hunterV7ExecutionGeometry()
	// Non-degenerate zone [100, 102], ATR15m=2.0 -> SHORT effZone [99.30, 102.0], LONG effZone [100.0, 102.70].
	shortCoin := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{u10AltLadderShortSignal(99.60, 2.0)}, "BOTH", geom)[0]

	// 1. SHORT within breakout band (99.60): zone_location=in_breakout_band (NOT below_zone), PriceDeviation=0.
	compactBand := e.formatHunterV7ExecutionCompact(&market.Data{CurrentPrice: 99.60}, &shortCoin)
	if !strings.Contains(compactBand, "zone_location=in_breakout_band") {
		t.Fatalf("within-band SHORT compact line must emit zone_location=in_breakout_band, got: %s", compactBand)
	}
	if strings.Contains(compactBand, "zone_location=below_zone") {
		t.Fatalf("within-band SHORT compact line must not contradict inside_entry_zone with below_zone: %s", compactBand)
	}
	readinessBand := hunterV7PromptExecutionReadiness(shortCoin, &market.Data{CurrentPrice: 99.60}, "REVIEWABLE", "test")
	if readinessBand.PriceDeviation != 0 {
		t.Fatalf("within-band SHORT readiness.PriceDeviation = %v, want 0", readinessBand.PriceDeviation)
	}
	if !buildHunterV7ExecutionGeometry(shortCoin).InsideEntryZone {
		t.Fatalf("expected execution_geometry.inside_entry_zone=true at 99.60")
	}

	// 2. LONG within breakout band (102.30): zone_location=in_breakout_band (NOT above_zone), PriceDeviation=0.
	longSig := u10AltLadderShortSignal(102.30, 2.0)
	longSig.Direction = local.V7DirLong
	longSig.SetupType = local.V7SetupAltLadderLong
	longSig.Invalidation.Price = 98.0
	longSig.Targets = []local.V7Target{{Price: 108.0}}
	longSig.TP1Price = 108.0
	longCoin := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{longSig}, "BOTH", geom)[0]
	compactLongBand := e.formatHunterV7ExecutionCompact(&market.Data{CurrentPrice: 102.30}, &longCoin)
	if !strings.Contains(compactLongBand, "zone_location=in_breakout_band") {
		t.Fatalf("within-band LONG compact line must emit zone_location=in_breakout_band, got: %s", compactLongBand)
	}
	if strings.Contains(compactLongBand, "zone_location=above_zone") {
		t.Fatalf("within-band LONG compact line must not emit above_zone: %s", compactLongBand)
	}
	readinessLongBand := hunterV7PromptExecutionReadiness(longCoin, &market.Data{CurrentPrice: 102.30}, "REVIEWABLE", "test")
	if readinessLongBand.PriceDeviation != 0 {
		t.Fatalf("within-band LONG readiness.PriceDeviation = %v, want 0", readinessLongBand.PriceDeviation)
	}

	// 3. Inside raw zone (101.0): raw-zone presentation unchanged (zone_middle).
	compactRaw := e.formatHunterV7ExecutionCompact(&market.Data{CurrentPrice: 101.0}, &shortCoin)
	if !strings.Contains(compactRaw, "zone_location=zone_middle") {
		t.Fatalf("in-raw-zone compact line must remain zone_middle, got: %s", compactRaw)
	}

	// 4. Beyond band SHORT (99.10): remains below_zone with negative PriceDeviation.
	compactOut := e.formatHunterV7ExecutionCompact(&market.Data{CurrentPrice: 99.10}, &shortCoin)
	if !strings.Contains(compactOut, "zone_location=below_zone") {
		t.Fatalf("beyond-band SHORT compact line must remain below_zone, got: %s", compactOut)
	}
	readinessOut := hunterV7PromptExecutionReadiness(shortCoin, &market.Data{CurrentPrice: 99.10}, "REVIEWABLE", "test")
	if readinessOut.PriceDeviation >= 0 {
		t.Fatalf("beyond-band SHORT readiness.PriceDeviation = %v, want < 0", readinessOut.PriceDeviation)
	}

	// 5. Stop-side SHORT (102.20): remains above_zone with positive PriceDeviation.
	compactStop := e.formatHunterV7ExecutionCompact(&market.Data{CurrentPrice: 102.20}, &shortCoin)
	if !strings.Contains(compactStop, "zone_location=above_zone") {
		t.Fatalf("stop-side SHORT compact line must remain above_zone, got: %s", compactStop)
	}
	readinessStop := hunterV7PromptExecutionReadiness(shortCoin, &market.Data{CurrentPrice: 102.20}, "REVIEWABLE", "test")
	if readinessStop.PriceDeviation <= 0 {
		t.Fatalf("stop-side SHORT readiness.PriceDeviation = %v, want > 0", readinessStop.PriceDeviation)
	}

	// 6. Non-continuation setup at 99.60: remains below_zone with negative PriceDeviation.
	revSig := u10AltLadderShortSignal(99.60, 2.0)
	revSig.SetupType = local.V7SetupType("trend_pullback_short")
	revCoin := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{revSig}, "BOTH", geom)[0]
	compactRev := e.formatHunterV7ExecutionCompact(&market.Data{CurrentPrice: 99.60}, &revCoin)
	if !strings.Contains(compactRev, "zone_location=below_zone") {
		t.Fatalf("non-continuation compact line must remain below_zone, got: %s", compactRev)
	}
	readinessRev := hunterV7PromptExecutionReadiness(revCoin, &market.Data{CurrentPrice: 99.60}, "REVIEWABLE", "test")
	if readinessRev.PriceDeviation >= 0 {
		t.Fatalf("non-continuation readiness.PriceDeviation = %v, want < 0", readinessRev.PriceDeviation)
	}
}
