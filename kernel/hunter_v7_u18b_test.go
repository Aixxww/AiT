package kernel

import (
	"testing"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// u18bGenericSignal builds a generic-fallback signal with the field shape
// the production router emits (fast_confirm, open-now when ready), with
// caller-chosen scores. Modeled on u13ExecutableSignal.
func u18bGenericSignal(symbol string, dir local.V7Direction, regime local.V7MarketRegime, aiPriority, setupScore, timingScore, riskScore float64, riskTags []string) local.V7SignalOutput {
	setup := local.V7SetupGenericMomentumLong
	if dir == local.V7DirShort {
		setup = local.V7SetupGenericBreakdownShort
	}
	return local.V7SignalOutput{
		SignalID:         "u18b|" + symbol,
		Symbol:           symbol,
		Direction:        dir,
		SetupType:        setup,
		GenericFallback:  true,
		Status:           local.V7StatusCandidate,
		MarketRegime:     regime,
		EntryMode:        local.V7EntryFastConfirm,
		EntrySignal:      local.V7EntrySignalOpenNow,
		ExecutionQuality: local.V7ExecReady,
		Confidence:       "B",
		RiskLevel:        local.V7RiskLow,
		AIPriority:       aiPriority,
		SetupScore:       setupScore,
		TimingScore:      timingScore,
		RegimeFitScore:   60,
		LiquidityScore:   70,
		RiskScore:        riskScore,
		ReasonCodes:      []string{"generic_fallback", "clean_60m_directional_mover", string(setup)},
		RiskTags:         append([]string(nil), riskTags...),
		RequiredConfirms: []string{"15m_close_above_vwap_or_ema20_or_entry_zone_upper"},
		EntryZone:        local.V7PriceZone{Lower: 99.0, Upper: 101.0},
		Invalidation:     local.V7InvalidationRule{Price: 98.0, Reason: "generic_momentum_long_invalidated"},
		Targets:          []local.V7Target{{Price: 104.0, Reason: "generic_fallback_target_1"}},
		TP0Price:         102.0,
		TP1Price:         104.0,
		TP2Price:         106.5,
		PriceCtx:         &local.V7PriceContext{Last: 100.2, Change1h: 3.0, Change4h: 4.0, Change24h: 6.0},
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

func u18bEngine(t *testing.T) *StrategyEngine {
	t.Helper()
	cfg := u11HybridConfig("en")
	cfg.RiskControl.MinRiskRewardRatio = 1.2
	cfg.RiskControl.MinStopLossPriceMovePct = 2.0
	cfg.RiskControl.MaxTakeProfitPriceMovePct = 3.5
	return NewStrategyEngine(cfg)
}

// TestU18b_TierCeilingNeverExecutable: even with extreme scores and a
// ready/open-now shape, a generic fallback candidate never assembles
// above REVIEWABLE — while the identical dedicated shape does reach
// EXECUTABLE (the control proving the shape is executable-capable).
func TestU18b_TierCeilingNeverExecutable(t *testing.T) {
	engine := u18bEngine(t)

	genLong := u18bGenericSignal("GENLUSDT", local.V7DirLong, local.V7RegimeTrendUp, 100, 100, 100, 0, nil)
	genShort := u18bGenericSignal("GENSUSDT", local.V7DirShort, local.V7RegimeTrendDown, 100, 100, 100, 0, nil)
	ded := u18bGenericSignal("DEDUSDT", local.V7DirLong, local.V7RegimeTrendUp, 78, 84, 78, 23, nil)
	ded.SetupType = local.V7SetupRangeExpansion
	ded.GenericFallback = false

	cands := engine.hunterV7SignalsToCandidateCoins([]local.V7SignalOutput{genLong, genShort, ded}, "BOTH")
	if len(cands) != 3 {
		t.Fatalf("assembled %d candidates, want 3", len(cands))
	}
	for i, c := range cands[:2] {
		if !c.V7GenericFallback {
			t.Errorf("candidate %d: V7GenericFallback marker lost in assembly", i)
		}
		if c.V7ExecutionTier == "EXECUTABLE" {
			t.Errorf("candidate %d (%s): generic fallback reached EXECUTABLE (%s)", i, c.Symbol, c.V7TierReason)
		}
	}
	if cands[2].V7ExecutionTier != "EXECUTABLE" {
		t.Fatalf("control failed: dedicated twin tier = %q (%s), want EXECUTABLE", cands[2].V7ExecutionTier, cands[2].V7TierReason)
	}
}

// TestU18b_TierSpecAndClamp: a qualifying generic candidate lands
// REVIEWABLE via the spec; the defensive clamp cuts an EXECUTABLE
// verdict (reachable only if the setup were unregistered) back to
// REVIEWABLE.
func TestU18b_TierSpecAndClamp(t *testing.T) {
	engine := u18bEngine(t)
	sig := u18bGenericSignal("SPECUSDT", local.V7DirLong, local.V7RegimeTrendUp, 58, 60, 58, 30, nil)
	cands := engine.hunterV7SignalsToCandidateCoins([]local.V7SignalOutput{sig}, "BOTH")
	if len(cands) != 1 {
		t.Fatalf("assembled %d, want 1", len(cands))
	}
	coin := cands[0]
	g := defaultGeometry()
	if tier, reason := classifyHunterV7CandidateTierWithGeometry(coin, g); tier != "REVIEWABLE" || reason != "generic_fallback_reviewable" {
		t.Fatalf("qualifying generic: %s/%s, want REVIEWABLE/generic_fallback_reviewable", tier, reason)
	}

	// Clamp: pretend the setup is unregistered (generic ready floor would
	// apply) with extreme scores. The unmarked twin must reach EXECUTABLE;
	// the marked coin must be clamped.
	extreme := coin
	extreme.V7SetupType = "unregistered_generic_like_setup"
	extreme.V7AIPriority, extreme.V7SetupScore, extreme.V7TimingScore, extreme.V7RiskScore = 100, 100, 100, 0
	twin := extreme
	twin.V7GenericFallback = false
	if tier, reason := classifyHunterV7CandidateTierWithGeometry(twin, g); tier != "EXECUTABLE" {
		t.Fatalf("clamp precondition failed: unmarked twin = %s/%s, want EXECUTABLE", tier, reason)
	}
	if tier, reason := classifyHunterV7CandidateTierWithGeometry(extreme, g); tier != "REVIEWABLE" || reason != "generic_fallback_tier_cap_reviewable" {
		t.Fatalf("clamped generic = %s/%s, want REVIEWABLE/generic_fallback_tier_cap_reviewable", tier, reason)
	}

	// Below the spec floors, a generic candidate does not reach REVIEWABLE.
	weak := coin
	weak.V7AIPriority = 44
	if tier, _ := classifyHunterV7CandidateTierWithGeometry(weak, g); tier == "REVIEWABLE" || tier == "EXECUTABLE" {
		t.Fatalf("sub-floor generic reached %s, want below REVIEWABLE", tier)
	}
}

// TestU18b_CounterTrendGenericIsConditionalOnly: a counter-trend generic
// long (U13-stamped) that reaches REVIEWABLE is marked conditional_only
// by the execution contract — it can never market-open.
func TestU18b_CounterTrendGenericIsConditionalOnly(t *testing.T) {
	engine := u18bEngine(t)
	sig := u18bGenericSignal("CTUSDT", local.V7DirLong, local.V7RegimeTrendDown, 58, 60, 58, 30,
		[]string{store.V7RiskTagRegimeAgainstDirection})
	cands := engine.hunterV7SignalsToCandidateCoins([]local.V7SignalOutput{sig}, "BOTH")
	if len(cands) != 1 {
		t.Fatalf("assembled %d, want 1", len(cands))
	}
	coin := cands[0]
	if coin.V7ExecutionTier != "REVIEWABLE" {
		t.Fatalf("counter-trend generic tier = %q (%s), want REVIEWABLE", coin.V7ExecutionTier, coin.V7TierReason)
	}
	if !HunterV7CandidateHasMarketOpenRegimeVeto(coin) {
		t.Fatal("counter-trend generic not recognized as regime-vetoed")
	}
	contract := buildHunterV7ExecutionContract(coin)
	if contract.EntryPermission != "conditional_only" {
		t.Fatalf("entry permission = %q, want conditional_only", contract.EntryPermission)
	}
}

// TestU18b_PromptSortAndFinalistRank: generic REVIEWABLE sorts strictly
// below dedicated REVIEWABLE (and dedicated conditional REVIEWABLE in the
// finalist rank), above WATCH.
func TestU18b_PromptSortAndFinalistRank(t *testing.T) {
	g := defaultGeometry()
	mk := func(generic bool, tier string) hunterV7PromptCandidate {
		return hunterV7PromptCandidate{
			Coin: CandidateCoin{Symbol: "XUSDT", V7GenericFallback: generic, V7ExecutionTier: tier},
			Tier: tier,
		}
	}
	dedBucket := hunterV7PromptSortBucket(mk(false, "REVIEWABLE"), g)
	genBucket := hunterV7PromptSortBucket(mk(true, "REVIEWABLE"), g)
	watchBucket := hunterV7PromptSortBucket(mk(false, "WATCH"), g)
	if !(dedBucket < genBucket && genBucket < watchBucket) {
		t.Fatalf("prompt buckets: dedicated REVIEWABLE=%d generic REVIEWABLE=%d WATCH=%d, want ded < generic < watch", dedBucket, genBucket, watchBucket)
	}

	dedRank := hunterV7FinalistTierRank(CandidateCoin{V7ExecutionTier: "REVIEWABLE"})
	genRank := hunterV7FinalistTierRank(CandidateCoin{V7ExecutionTier: "REVIEWABLE", V7GenericFallback: true})
	watchRank := hunterV7FinalistTierRank(CandidateCoin{V7ExecutionTier: "WATCH"})
	if !(dedRank < genRank && genRank < watchRank) {
		t.Fatalf("finalist ranks: dedicated=%d generic=%d watch=%d, want ded < generic < watch", dedRank, genRank, watchRank)
	}
}
