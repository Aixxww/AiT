package local

import "math"

// ============================================================================
// Hunter v7 — Generic Directional Mover Fallback Classifier (U18b)
// ============================================================================
// Emitted by V7Router.RouteDetailed AFTER the 22-module loop and BEFORE
// ResolveV7Conflicts / RouteV7SignalsForLLM, for symbols where ZERO
// dedicated modules produced a signal this cycle. It exists because the
// checkpoint replay (2026-11-30) measured clean directional movers dying
// as module_no_match at [18.96%, 36.49%] — far above the 15% gate line —
// while LLM-visible candidates sat at 1.37–1.65/cycle against the 3–5
// target band.
//
// Design constraints (audit U18b scope + Mandatory Risk Review):
//   - Every fallback signal runs through the full v7SignalPass chain
//     (including AssessV7Risk, so U13 stamps regime_against_direction and
//     the kernel marks counter-trend rows conditional_only), the
//     correlation filter (own theme bucket), MinAIPriority, MaxOutput and
//     U15's prompt sort/expansion cap. No second truncator lives here.
//   - Tier ceiling REVIEWABLE, never EXECUTABLE: enforced by the tier
//     spec (kernel hunterV7GenericFallbackTierSpec, no Ready/NearConfirm
//     rules) AND by a defensive clamp in
//     classifyHunterV7CandidateTierWithGeometry keyed on the
//     GenericFallback marker.
//   - In U15's prompt sort and the finalist-refresh rank, generic
//     REVIEWABLE rows sort strictly below every dedicated REVIEWABLE row.
//   - Geometry follows the native ATR15m/VWAP15m idiom
//     (rangeExpansionEntryZone / altLadder*Invalidation): invalidation
//     distance >= max(2.2% of price, 1.1 × ATR15m), clearing the 2.0%
//     stop-loss floor. NO MinZonePosShort / MaxZonePosLong guards are
//     attached (neither in cfg thresholds nor BuiltinSetupGuards): a
//     price-centered zone sits at ~28% (SHORT) / ~72% (LONG) zone
//     position and would be deterministically vetoed (the U14 trap).
//   - Registered as V7ClassImpulse so U10's V7EffectiveEntryZone
//     tolerance band and V7DeriveContinuationTriggerPrice apply.

const (
	v7GenericFallbackMinLiquidity   = 50.0 // AssessLiquidityScore floor (audit gate)
	v7GenericFallbackMinAmplitude   = 3.0  // trailing-60m amplitude, percent
	v7GenericFallbackMinEfficiency  = 0.6  // |net 60m move| / 60m range (U16 clean)
	v7GenericFallbackStopPctFloor   = 2.2  // invalidation distance floor, % of price
	v7GenericFallbackStopATRMult    = 1.1  // invalidation distance floor, × ATR15m
	v7GenericFallbackTarget1RiskMul = 1.6  // T1 distance, × stop distance
	v7GenericFallbackTarget2RiskMul = 2.4  // T2 distance, × stop distance
)

// v7GenericFallbackDirection evaluates the emission gate for one symbol.
// ok=false when any condition fails; the direction is the sign of the
// trailing-60m net move (ctx.Change1h, the U18a rolling return — its
// anchor spans exactly the Amplitude60m/Efficiency60m window).
func v7GenericFallbackDirection(ctx *V7SymbolContext) (V7Direction, bool) {
	if ctx == nil || ctx.Snapshot == nil || ctx.CurrentPrice <= 0 {
		return "", false
	}
	if ctx.ATR15m <= 0 { // complete 15m klines exist
		return "", false
	}
	if AssessLiquidityScore(ctx) < v7GenericFallbackMinLiquidity {
		return "", false
	}
	if ctx.Amplitude60m < v7GenericFallbackMinAmplitude {
		return "", false
	}
	if ctx.Efficiency60m < v7GenericFallbackMinEfficiency {
		return "", false
	}
	switch {
	case ctx.Change1h > 0:
		return V7DirLong, true
	case ctx.Change1h < 0:
		return V7DirShort, true
	}
	return "", false
}

// buildV7GenericFallbackSignal constructs the fallback signal for a
// symbol that passed the gate. Scores are deliberately mid-band: the
// fallback is the weakest evidence class in the system, so a qualifying
// with-trend mover lands near (not above) dedicated setups' reviewable
// floors, and a counter-trend mover in a hostile regime usually stays
// below them (see the tier spec in kernel/hunter_v7_tier_rules.go).
func buildV7GenericFallbackSignal(ctx *V7SymbolContext, regime V7MarketRegime, dir V7Direction) *V7SignalOutput {
	setup := V7SetupGenericMomentumLong
	if dir == V7DirShort {
		setup = V7SetupGenericBreakdownShort
	}
	s := newV7Signal(ctx, regime, setup, dir, V7EntryFastConfirm, "B")
	s.reason("generic_fallback", "clean_60m_directional_mover", string(setup))
	sig := s.sig
	sig.GenericFallback = true

	s.add(30)
	switch {
	case ctx.Amplitude60m >= 6:
		s.add(20, "amplitude_60m_strong")
	case ctx.Amplitude60m >= 4.5:
		s.add(14, "amplitude_60m_major")
	default:
		s.add(8, "amplitude_60m_event")
	}
	switch {
	case ctx.Efficiency60m >= 0.85:
		s.add(16, "efficiency_60m_strong")
	case ctx.Efficiency60m >= 0.7:
		s.add(12, "efficiency_60m_solid")
	default:
		s.add(8, "efficiency_60m_clean")
	}
	if genericFallbackFlowAligned(ctx, dir) {
		if dir == V7DirShort {
			s.add(10, "flow_taker_sell_aligned")
		} else {
			s.add(10, "flow_taker_buy_aligned")
		}
	} else {
		sig.ExecutionQuality = V7ExecNearConfirm
		sig.Confidence = "C"
	}

	sig.SetupScore = clampFloat(s.score, 0, 100)
	sig.TimingScore = genericFallbackTimingScore(ctx, dir)
	sig.EntryZone = genericFallbackEntryZone(ctx, dir)
	sig.Invalidation = genericFallbackInvalidation(ctx, dir)
	sig.Targets = genericFallbackTargets(ctx, sig)
	sig.RequiredConfirms = genericFallbackRequiredConfirms(dir)
	sig.PriceCtx = buildPriceCtx(ctx)
	sig.DerivativesCtx = buildDerivCtx(ctx)
	return sig
}

// emitV7GenericFallbacks builds fallback signals for every universe
// symbol absent from matched (the symbols the dedicated module loop
// produced at least one signal for), applying the same per-signal pass
// chain module signals receive. Called by RouteDetailed after the
// module loop (and after the breaker feed, which counts module output
// only) and before conflict resolution.
func emitV7GenericFallbacks(universe []V7SymbolContext, matched map[string]bool, regime V7MarketRegime, passes []v7SignalPass) []V7SignalOutput {
	var out []V7SignalOutput
	for i := range universe {
		ctx := &universe[i]
		if ctx.Symbol == "" || matched[ctx.Symbol] {
			continue
		}
		dir, ok := v7GenericFallbackDirection(ctx)
		if !ok {
			continue
		}
		sig := buildV7GenericFallbackSignal(ctx, regime, dir)
		if sig == nil {
			continue
		}
		for j := range passes {
			passes[j].apply(sig, ctx)
		}
		out = append(out, *sig)
	}
	return out
}

func genericFallbackFlowAligned(ctx *V7SymbolContext, dir V7Direction) bool {
	if ctx.TakerBuy15m <= 0 {
		return false
	}
	if dir == V7DirShort {
		return ctx.TakerBuy15m <= 0.48
	}
	return ctx.TakerBuy15m >= 0.52
}

func genericFallbackTimingScore(ctx *V7SymbolContext, dir V7Direction) float64 {
	score := 45.0
	velocity := ctx.Velocity15m
	change := ctx.Change1h
	if dir == V7DirShort {
		velocity = -velocity
		change = -change
	}
	if velocity >= 1.2 {
		score += 18
	}
	if change >= 2.0 {
		score += 14
	}
	if ctx.VolumeBurst15m >= 1.5 || ctx.VolumeBurst5m >= 1.5 {
		score += 10
	}
	return clampFloat(score, 25, 88)
}

// genericFallbackEntryZone follows the range-expansion idiom: a
// price-centered zone biased toward the move (continuation side is the
// narrow side), with the long lower edge anchored to VWAP15m when price
// rides above it.
func genericFallbackEntryZone(ctx *V7SymbolContext, dir V7Direction) V7PriceZone {
	atr := atrFallback(ctx)
	if dir == V7DirShort {
		return V7PriceZone{Lower: ctx.CurrentPrice - atr*0.25, Upper: ctx.CurrentPrice + atr*0.65}
	}
	lower := ctx.CurrentPrice - atr*0.65
	upper := ctx.CurrentPrice + atr*0.25
	if ctx.VWAP15m > 0 && ctx.VWAP15m < ctx.CurrentPrice && ctx.VWAP15m > lower {
		lower = ctx.VWAP15m - atr*0.25
	}
	return V7PriceZone{Lower: lower, Upper: upper}
}

// genericFallbackInvalidation places the stop at
// max(2.2% of price, 1.1 × ATR15m) against the direction — always beyond
// the 2.0% stop-loss floor (store/resolve_hunter_v7.go) by construction.
func genericFallbackInvalidation(ctx *V7SymbolContext, dir V7Direction) V7InvalidationRule {
	risk := math.Max(ctx.CurrentPrice*v7GenericFallbackStopPctFloor/100, ctx.ATR15m*v7GenericFallbackStopATRMult)
	if dir == V7DirShort {
		return V7InvalidationRule{Price: ctx.CurrentPrice + risk, Reason: "generic_breakdown_short_invalidated"}
	}
	return V7InvalidationRule{Price: ctx.CurrentPrice - risk, Reason: "generic_momentum_long_invalidated"}
}

func genericFallbackTargets(ctx *V7SymbolContext, sig *V7SignalOutput) []V7Target {
	entry := (sig.EntryZone.Lower + sig.EntryZone.Upper) / 2
	if entry <= 0 {
		entry = ctx.CurrentPrice
	}
	atr := atrFallback(ctx)
	risk := math.Abs(entry - sig.Invalidation.Price)
	if risk <= 0 {
		risk = math.Max(ctx.CurrentPrice*v7GenericFallbackStopPctFloor/100, atr*v7GenericFallbackStopATRMult)
	}
	d1 := math.Max(atr*2.0, risk*v7GenericFallbackTarget1RiskMul)
	d2 := math.Max(atr*3.2, risk*v7GenericFallbackTarget2RiskMul)
	if sig.Direction == V7DirShort {
		return []V7Target{
			{Price: entry - d1, Reason: "generic_fallback_target_1"},
			{Price: entry - d2, Reason: "generic_fallback_target_2"},
		}
	}
	return []V7Target{
		{Price: entry + d1, Reason: "generic_fallback_target_1"},
		{Price: entry + d2, Reason: "generic_fallback_target_2"},
	}
}

// genericFallbackRequiredConfirms mirrors the range-expansion event
// module's confirmation set (all codes registered in v7ConfirmVocab).
func genericFallbackRequiredConfirms(dir V7Direction) []string {
	if dir == V7DirShort {
		return []string{
			"15m_close_below_vwap_or_ema20_or_entry_zone_lower",
			"taker_buy_15m_lt_0_48",
			"no_new_high_after_rejection",
		}
	}
	return []string{
		"15m_close_above_vwap_or_ema20_or_entry_zone_upper",
		"taker_buy_15m_gt_0_52",
		"no_new_low_after_reclaim",
	}
}
