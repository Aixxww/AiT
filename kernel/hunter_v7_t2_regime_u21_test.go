package kernel

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/market"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U21 — T2 regime-direction tagging unified with U13 veto & payloads
// ============================================================================

func u21BuildT2Signal(symbol, setup, direction, status, lifecycle string, regime local.V7MarketRegime) local.V7SignalOutput {
	entry, stop, tp1, tp2 := 100.0, 97.5, 104.5, 107.5
	if direction == "SHORT" {
		stop, tp1, tp2 = 102.5, 95.5, 92.5
	}
	t2 := &local.V7T2Signal{
		Symbol:    symbol,
		SetupType: setup,
		Direction: direction,
		Status:    status,
		Score:     86,
		Trigger:   entry,
		Entry:     entry,
		Stop:      stop,
		Target1:   tp1,
		Target2:   tp2,
		ATR15mPct: 1.5,
		Reasons:   []string{"t2_u21_fixture"},
	}
	out := t2.ToV7SignalOutputWithLifecycle(regime, lifecycle)
	out.SignalID = fmt.Sprintf("21|%s|%s|%s", symbol, direction, setup)
	out.LiquidityScore = 80
	out.QuoteVolume24h = 25_000_000
	out.PriceCtx = &local.V7PriceContext{Last: entry, Change1h: 1.2, Change4h: 2.4}
	out.DerivativesCtx = &local.V7DerivativesContext{TakerBuy15m: 0.60, OIChange1h: 2.0, OIChange4h: 3.5}
	return out
}

// TestU21_T2PayloadAndVerdictSurfacing verifies that T2 signals converted via
// ToV7SignalOutputWithLifecycle automatically inherit U13's assembly/prompt_final
// veto verdicts and conditional_only payload surfacing with zero new veto logic,
// while aligned/empty/panic_dump T2 signals remain completely unannotated.
func TestU21_T2PayloadAndVerdictSurfacing(t *testing.T) {
	cfg := u11HybridConfig("en")
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 3.5
	cfg.RiskControl.T2MinRiskRewardRatio = 1.2
	cfg.RiskControl.T2MinStopLossPriceMovePct = 1.0

	engine := NewStrategyEngine(cfg)
	var recorded []store.HunterV7RegimeVetoRecord
	engine.SetV7RegimeVetoRecorder(func(rec store.HunterV7RegimeVetoRecord) {
		recorded = append(recorded, rec)
	})

	signals := []local.V7SignalOutput{
		// Counter-trend non-conditional T2 rows (must get conditional_only + veto verdict).
		u21BuildT2Signal("TRIGLONGUSDT", "ignition_early_long", "LONG", "WATCH", "TRIGGERED", local.V7RegimeTrendDown),
		u21BuildT2Signal("ARMEDLONGUSDT", "momentum_continuation_long", "LONG", "ARMED", "ARMED", local.V7RegimeTrendDown),
		u21BuildT2Signal("TRIGSHORTUSDT", "momentum_continuation_short", "SHORT", "WATCH", "TRIGGERED", local.V7RegimeTrendUp),
		// Counter-trend conditional WATCH passthrough (stamped tag, keeps conditional_on_trigger).
		u21BuildT2Signal("WATCHPASSUSDT", "ignition_early_long", "LONG", "WATCH", "WATCH", local.V7RegimeTrendDown),
		// Non-counter-trend T2 rows: aligned, empty regime, panic_dump.
		u21BuildT2Signal("ALIGNEDLONGUSDT", "momentum_continuation_long", "LONG", "ARMED", "ARMED", local.V7RegimeTrendUp),
		u21BuildT2Signal("ALIGNEDSHORTUSDT", "momentum_continuation_short", "SHORT", "ARMED", "ARMED", local.V7RegimeTrendDown),
		u21BuildT2Signal("EMPTYREGUSDT", "momentum_continuation_long", "LONG", "ARMED", "ARMED", ""),
		u21BuildT2Signal("PANICLONGUSDT", "momentum_continuation_long", "LONG", "ARMED", "ARMED", local.V7RegimePanicDump),
	}

	cands := engine.hunterV7SignalsToCandidateCoins(signals, "BOTH")
	if len(cands) != len(signals) {
		t.Fatalf("assembled %d candidates, want %d", len(cands), len(signals))
	}

	ctx := &Context{
		CallCount:      90,
		PromptTime:     time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC),
		CandidateCoins: cands,
		MarketDataMap:  map[string]*market.Data{},
	}
	for _, c := range cands {
		ctx.MarketDataMap[c.Symbol] = u13MarketData(c.Symbol, 100.0)
	}
	engine.FinalizeHunterV7Tiers(ctx)

	bySym := map[string]CandidateCoin{}
	for _, c := range ctx.CandidateCoins {
		bySym[c.Symbol] = c
	}

	// 1. Non-conditional counter-trend T2 candidates -> stamped, REVIEWABLE unchanged,
	// conditional_only + veto metadata across Legacy full, Compact, and Hybrid V2.
	for _, sym := range []string{"TRIGLONGUSDT", "ARMEDLONGUSDT", "TRIGSHORTUSDT"} {
		c := bySym[sym]
		if !containsStringValue(c.V7RiskTags, store.V7RiskTagRegimeAgainstDirection) {
			t.Fatalf("%s missing regime_against_direction tag: %v", sym, c.V7RiskTags)
		}
		if isCT, known := HunterV7CandidateCounterTrend(c); !isCT || !known {
			t.Fatalf("%s HunterV7CandidateCounterTrend = (%v, %v), want (true, true)", sym, isCT, known)
		}
		if c.V7ExecutionTier != "REVIEWABLE" {
			t.Fatalf("%s tier = %q (%s), want REVIEWABLE (tier must not change)", sym, c.V7ExecutionTier, c.V7TierReason)
		}
		if c.V7ConditionalEntry {
			t.Fatalf("%s expected non-conditional candidate", sym)
		}
		if c.V7RegimeVetoVerdict == nil || c.V7RegimeVetoVerdict.Reason != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("%s missing regime veto verdict: %+v", sym, c.V7RegimeVetoVerdict)
		}

		leg := buildHunterV7PromptPayload(c)
		if leg.ExecutionContract.EntryPermission != "conditional_only" ||
			leg.ExecutionContract.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
			leg.ExecutionContract.MarketOpenVetoStage != store.V7RegimeVetoStagePromptFinal {
			t.Fatalf("%s legacy contract mismatch: %+v", sym, leg.ExecutionContract)
		}
		comp := leg.compactView()
		if comp.ExecutionContract.EntryPermission != "conditional_only" ||
			comp.ExecutionContract.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			t.Fatalf("%s compact contract mismatch: %+v", sym, comp.ExecutionContract)
		}
		v2 := engine.buildHunterV7V2Payload(hunterV7PromptCandidate{
			Coin:   c,
			Data:   ctx.MarketDataMap[sym],
			Tier:   c.V7ExecutionTier,
			Reason: c.V7TierReason,
		}, ctx.PromptTime, engine.hunterV7ExecutionGeometry())
		if v2.Execution.EntryPermission != "conditional_only" ||
			v2.Execution.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
			v2.Execution.MarketOpenVetoStage != store.V7RegimeVetoStagePromptFinal {
			t.Fatalf("%s hybrid_v2 execution mismatch: %+v", sym, v2.Execution)
		}
	}

	// 2. Counter-trend WATCH passthrough -> stamped with regime_against_direction,
	// V7ConditionalEntry=true -> keeps conditional_on_trigger (already conditional).
	wp := bySym["WATCHPASSUSDT"]
	if !containsStringValue(wp.V7RiskTags, store.V7RiskTagRegimeAgainstDirection) {
		t.Fatalf("WATCHPASSUSDT missing regime_against_direction: %v", wp.V7RiskTags)
	}
	if !wp.V7ConditionalEntry || wp.V7ExecutionTier != "REVIEWABLE" {
		t.Fatalf("WATCHPASSUSDT expected REVIEWABLE conditional passthrough, got tier=%q cond=%v reason=%q",
			wp.V7ExecutionTier, wp.V7ConditionalEntry, wp.V7TierReason)
	}
	if isCT, known := HunterV7CandidateCounterTrend(wp); !isCT || !known {
		t.Fatalf("WATCHPASSUSDT HunterV7CandidateCounterTrend = (%v, %v), want (true, true)", isCT, known)
	}
	if wpLeg := buildHunterV7PromptPayload(wp); wpLeg.ExecutionContract.EntryPermission != "conditional_on_trigger" ||
		wpLeg.ExecutionContract.MarketOpenVetoReason != "" {
		t.Fatalf("WATCHPASSUSDT conditional passthrough altered unexpectedly: %+v", wpLeg.ExecutionContract)
	}

	// 3. Aligned / empty / panic_dump T2 rows -> zero tag, zero verdict, zero veto fields.
	for _, sym := range []string{"ALIGNEDLONGUSDT", "ALIGNEDSHORTUSDT", "EMPTYREGUSDT", "PANICLONGUSDT"} {
		c := bySym[sym]
		if containsStringValue(c.V7RiskTags, store.V7RiskTagRegimeAgainstDirection) {
			t.Fatalf("%s must NOT carry regime_against_direction: %v", sym, c.V7RiskTags)
		}
		if isCT, _ := HunterV7CandidateCounterTrend(c); isCT {
			t.Fatalf("%s unexpectedly counter-trend", sym)
		}
		if c.V7RegimeVetoVerdict != nil {
			t.Fatalf("%s unexpectedly got regime veto verdict: %+v", sym, c.V7RegimeVetoVerdict)
		}
		leg := buildHunterV7PromptPayload(c)
		if leg.ExecutionContract.EntryPermission == "conditional_only" ||
			leg.ExecutionContract.MarketOpenVetoReason != "" ||
			leg.ExecutionContract.MarketOpenVetoStage != "" {
			t.Fatalf("%s legacy contract leaked veto: %+v", sym, leg.ExecutionContract)
		}
		v2 := engine.buildHunterV7V2Payload(hunterV7PromptCandidate{
			Coin:   c,
			Data:   ctx.MarketDataMap[sym],
			Tier:   c.V7ExecutionTier,
			Reason: c.V7TierReason,
		}, ctx.PromptTime, engine.hunterV7ExecutionGeometry())
		if v2.Execution.EntryPermission == "conditional_only" ||
			v2.Execution.MarketOpenVetoReason != "" ||
			v2.Execution.MarketOpenVetoStage != "" {
			t.Fatalf("%s hybrid_v2 leaked veto: %+v", sym, v2.Execution)
		}
	}

	// 3 non-conditional counter-trend T2 candidates x 2 stages (assembly + prompt_final) = 6 verdicts.
	if len(recorded) != 6 {
		t.Fatalf("expected 6 regime veto verdicts (3 T2 CT x assembly+prompt_final), got %d: %+v", len(recorded), recorded)
	}
}

// TestU21_Run2RealDataReplay_T2RegimeTaggingAndZeroNonT2Diff replays all 6,406
// rows from Run 2 (run2/sig2b.json) comparing pre-U21 baseline vs U21 T2 regime
// tagging (applying local.StampV7RegimeAgainstDirection on T2 rows, matching
// ToV7SignalOutput / RunV7T2Module output):
//   - All 6,343 non-T2 rows have ZERO diff (byte-identical tiers, verdicts, payloads).
//   - All 31 trend-aligned T2 SHORT rows have ZERO diff.
//   - All 32 T2 counter-trend LONG rows are stamped with regime_against_direction,
//     with ZERO tier/reason/conditional changes.
//   - All 23 REVIEWABLE T2 counter-trend rows (18 ignition_early_long + 5
//     momentum_continuation_long) carry the mark and enter U13's veto/conditional scope.
//   - All 11 non-conditional rows (8 TRIGGERED + 3 ARMED) gain V7RegimeVetoVerdict
//     and entry_permission="conditional_only" across Legacy, Compact, and Hybrid V2.
func TestU21_Run2RealDataReplay_T2RegimeTaggingAndZeroNonT2Diff(t *testing.T) {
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
	cfg := u11HybridConfig("en")
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 3.5
	engine := NewStrategyEngine(cfg)
	promptTime := time.Date(2026, 11, 29, 4, 25, 0, 0, time.UTC)

	totalParsed := 0
	nonT2Rows := 0
	nonT2NoDirRows := 0
	nonT2Diffs := 0
	t2Total := 0
	t2Aligned := 0
	t2AlignedDiffs := 0
	t2Stamped := 0
	t2TierDiffs := 0
	t2ReviewableStamped := 0
	t2ReviewableBySetup := map[string]int{}
	t2ConditionalOnlyGained := 0
	t2TriggeredCovered := 0
	t2ArmedCovered := 0
	t2WatchPassthroughStamped := 0
	t2WatchTierStamped := 0
	var itemizedConditionalOnly []string
	var itemizedOtherStamped []string

	for _, r := range rows {
		if strings.TrimSpace(r.RawJSON) == "" {
			continue
		}
		var baseSig local.V7SignalOutput
		if err := json.Unmarshal([]byte(r.RawJSON), &baseSig); err != nil {
			continue
		}
		totalParsed++

		u21Sig := baseSig
		u21Sig.RiskTags = append([]string(nil), baseSig.RiskTags...)
		if u21Sig.Stack == local.V7StackT2 {
			local.StampV7RegimeAgainstDirection(&u21Sig)
		}

		baseCands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{baseSig}, "BOTH", geom)
		u21Cands := AssembleHunterV7CandidateCoins([]local.V7SignalOutput{u21Sig}, "BOTH", geom)
		if len(baseCands) != len(u21Cands) {
			t.Fatalf("cyc=%d %s candidate count changed %d -> %d", r.CycleNumber, r.Symbol, len(baseCands), len(u21Cands))
		}
		if len(baseCands) == 0 {
			if baseSig.Stack != local.V7StackT2 {
				nonT2NoDirRows++
			}
			continue
		}
		bc, uc := baseCands[0], u21Cands[0]

		baseLeg := marshalHunterV7JSON(buildHunterV7PromptPayload(bc))
		u21Leg := marshalHunterV7JSON(buildHunterV7PromptPayload(uc))
		baseComp := marshalHunterV7JSON(buildHunterV7PromptPayload(bc).compactView())
		u21Comp := marshalHunterV7JSON(buildHunterV7PromptPayload(uc).compactView())
		baseV2 := marshalHunterV7JSON(engine.buildHunterV7V2Payload(hunterV7PromptCandidate{
			Coin: bc, Tier: bc.V7ExecutionTier, Reason: bc.V7TierReason,
		}, promptTime, geom))
		u21V2 := marshalHunterV7JSON(engine.buildHunterV7V2Payload(hunterV7PromptCandidate{
			Coin: uc, Tier: uc.V7ExecutionTier, Reason: uc.V7TierReason,
		}, promptTime, geom))

		if baseSig.Stack != local.V7StackT2 {
			nonT2Rows++
			if baseLeg != u21Leg || baseComp != u21Comp || baseV2 != u21V2 ||
				bc.V7ExecutionTier != uc.V7ExecutionTier || bc.V7TierReason != uc.V7TierReason {
				nonT2Diffs++
			}
			continue
		}

		t2Total++
		if bc.V7ExecutionTier != uc.V7ExecutionTier ||
			bc.V7TierReason != uc.V7TierReason ||
			bc.V7ConditionalEntry != uc.V7ConditionalEntry {
			t2TierDiffs++
		}

		hasTag := containsStringValue(uc.V7RiskTags, store.V7RiskTagRegimeAgainstDirection)
		if !hasTag {
			t2Aligned++
			if baseLeg != u21Leg || baseComp != u21Comp || baseV2 != u21V2 {
				t2AlignedDiffs++
			}
			continue
		}

		t2Stamped++
		isCT, known := HunterV7CandidateCounterTrend(uc)
		if !isCT || !known {
			t.Fatalf("stamped T2 row cyc=%d %s returned HunterV7CandidateCounterTrend=(%v,%v)", r.CycleNumber, r.Symbol, isCT, known)
		}

		u21Payload := buildHunterV7PromptPayload(uc)
		basePayload := buildHunterV7PromptPayload(bc)
		u21V2Payload := engine.buildHunterV7V2Payload(hunterV7PromptCandidate{
			Coin: uc, Tier: uc.V7ExecutionTier, Reason: uc.V7TierReason,
		}, promptTime, geom)

		if uc.V7ExecutionTier == "REVIEWABLE" {
			t2ReviewableStamped++
			t2ReviewableBySetup[uc.V7SetupType]++
			if !uc.V7ConditionalEntry {
				if uc.V7RegimeVetoVerdict == nil ||
					uc.V7RegimeVetoVerdict.Reason != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
					t.Fatalf("non-conditional REVIEWABLE T2 CT row cyc=%d %s missing V7RegimeVetoVerdict", r.CycleNumber, r.Symbol)
				}
				if u21Payload.ExecutionContract.EntryPermission != "conditional_only" ||
					u21Payload.ExecutionContract.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden ||
					u21V2Payload.Execution.EntryPermission != "conditional_only" ||
					u21V2Payload.Execution.MarketOpenVetoReason != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
					t.Fatalf("non-conditional REVIEWABLE T2 CT row cyc=%d %s missing conditional_only annotation: leg=%+v v2=%+v",
						r.CycleNumber, r.Symbol, u21Payload.ExecutionContract, u21V2Payload.Execution)
				}
				t2ConditionalOnlyGained++
				switch uc.V7LifecycleState {
				case "TRIGGERED":
					t2TriggeredCovered++
				case "ARMED":
					t2ArmedCovered++
				}
				itemizedConditionalOnly = append(itemizedConditionalOnly, fmt.Sprintf(
					"cyc=%2d | %-12s | %-4s | %-28s | %-9s | %s | %s -> %s",
					r.CycleNumber, r.Symbol, r.Direction, uc.V7SetupType, uc.V7LifecycleState, uc.V7TierReason,
					basePayload.ExecutionContract.EntryPermission, u21Payload.ExecutionContract.EntryPermission,
				))
			} else {
				// Already-conditional WATCH passthrough preserves conditional_on_trigger.
				if u21Payload.ExecutionContract.EntryPermission != "conditional_on_trigger" ||
					u21V2Payload.Execution.EntryPermission != "conditional_on_trigger" ||
					baseV2 != u21V2 {
					t.Fatalf("conditional passthrough T2 row cyc=%d %s unexpectedly changed Hybrid V2 or entry_permission: %+v",
						r.CycleNumber, r.Symbol, u21Payload.ExecutionContract)
				}
				t2WatchPassthroughStamped++
				itemizedOtherStamped = append(itemizedOtherStamped, fmt.Sprintf(
					"cyc=%2d | %-12s | %-28s | %-10s | %-9s | entry_perm=%s (conditional_passthrough)",
					r.CycleNumber, r.Symbol, uc.V7SetupType, uc.V7ExecutionTier, uc.V7LifecycleState, u21Payload.ExecutionContract.EntryPermission,
				))
			}
		} else {
			if baseV2 != u21V2 {
				t.Fatalf("WATCH-tier T2 row cyc=%d %s unexpectedly changed Hybrid V2 payload", r.CycleNumber, r.Symbol)
			}
			t2WatchTierStamped++
			itemizedOtherStamped = append(itemizedOtherStamped, fmt.Sprintf(
				"cyc=%2d | %-12s | %-32s | %-10s | %-9s | entry_perm=%s",
				r.CycleNumber, r.Symbol, uc.V7SetupType, uc.V7ExecutionTier, uc.V7LifecycleState, u21Payload.ExecutionContract.EntryPermission,
			))
		}
	}

	if totalParsed != 6406 {
		t.Fatalf("totalParsed = %d, want 6406", totalParsed)
	}
	if nonT2Diffs != 0 {
		t.Fatalf("non-T2 rows had %d diffs, want 0 (out of %d)", nonT2Diffs, nonT2Rows)
	}
	if t2AlignedDiffs != 0 {
		t.Fatalf("trend-aligned T2 rows had %d diffs, want 0 (out of %d)", t2AlignedDiffs, t2Aligned)
	}
	if t2TierDiffs != 0 {
		t.Fatalf("T2 tier/reason/conditional changed on %d rows, want 0", t2TierDiffs)
	}
	if t2Stamped != 32 {
		t.Fatalf("t2Stamped = %d, want 32", t2Stamped)
	}
	if t2ReviewableStamped != 23 {
		t.Fatalf("t2ReviewableStamped = %d, want 23 (bySetup=%v)", t2ReviewableStamped, t2ReviewableBySetup)
	}
	if t2ReviewableBySetup["ignition_early_long"] != 18 || t2ReviewableBySetup["momentum_continuation_long"] != 5 {
		t.Fatalf("unexpected REVIEWABLE setup split: %v, want ignition_early_long=18 momentum_continuation_long=5", t2ReviewableBySetup)
	}
	if t2TriggeredCovered != 8 || t2ArmedCovered != 3 || t2ConditionalOnlyGained != 11 {
		t.Fatalf("conditional_only coverage = %d (triggered=%d, armed=%d), want 11 (triggered=8, armed=3)",
			t2ConditionalOnlyGained, t2TriggeredCovered, t2ArmedCovered)
	}
	if t2WatchPassthroughStamped != 12 || t2WatchTierStamped != 9 {
		t.Fatalf("passthrough=%d watch_tier=%d, want 12 and 9", t2WatchPassthroughStamped, t2WatchTierStamped)
	}

	if nonT2Rows+nonT2NoDirRows+t2Total != totalParsed {
		t.Fatalf("row accounting mismatch: nonT2=%d + noDir=%d + t2=%d != total=%d",
			nonT2Rows, nonT2NoDirRows, t2Total, totalParsed)
	}
	t.Logf("U21 Run-2 replay: parsed=%d non_t2_directional=%d non_t2_no_dir=%d (non_t2_total=%d, diffs=%d) | t2_total=%d (aligned_short=%d diffs=%d, stamped_long=%d tier_diffs=%d) | REVIEWABLE_stamped=%d (ignition_early_long=%d, momentum_continuation_long=%d) | conditional_only_gained=%d (TRIGGERED=%d, ARMED=%d) | passthrough_stamped=%d | watch_tier_stamped=%d",
		totalParsed, nonT2Rows, nonT2NoDirRows, nonT2Rows+nonT2NoDirRows, nonT2Diffs,
		t2Total, t2Aligned, t2AlignedDiffs, t2Stamped, t2TierDiffs,
		t2ReviewableStamped, t2ReviewableBySetup["ignition_early_long"], t2ReviewableBySetup["momentum_continuation_long"],
		t2ConditionalOnlyGained, t2TriggeredCovered, t2ArmedCovered,
		t2WatchPassthroughStamped, t2WatchTierStamped)
	for _, line := range itemizedConditionalOnly {
		t.Logf("  [CONDITIONAL_ONLY] %s", line)
	}
	for _, line := range itemizedOtherStamped {
		t.Logf("  [STAMPED_KEEP_PERM] %s", line)
	}
}
