package local

import (
	"math"
	"strings"

	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Hunter v7 — Geometry primitives (U2.1+, lean-core redesign)
// ============================================================================
// "Where is price inside the entry zone" was computed at five call sites with
// three divergent semantics: the provider clamped to 0-100, two kernel gates
// and two kernel display sites used raw values (negative = below the zone),
// and the trader additionally repaired inverted bounds. The divergence was
// partly intentional — displays need raw positions to say "below_zone" — so
// the resolution is one implementation with the variant made explicit at the
// call site, not a forced single semantic.

// Risk/reward floor (#77): the strategy's RiskControl.MinRiskRewardRatio is
// authoritative. The kernel passes it as V7Config.MinRiskRewardRatio; the
// former code floors (1.2 absolute / 1.5 executable) are gone. Geometry below
// the floor is invalid_rr and can never execute.

// EffectiveMinRR is the router's RR floor: the configured value, or the
// store default when the strategy leaves it unset.
func (c V7Config) EffectiveMinRR() float64 {
	if c.MinRiskRewardRatio > 0 {
		return c.MinRiskRewardRatio
	}
	return store.DefaultMinRiskRewardRatio
}

// EffectiveFeeNetCostPct is the router's OD-2 round-trip cost for fee-net
// RR checks (U22): the configured value, or the store default when unset
// — the same fallback store.EffectiveV7OutcomeTags applies, so the
// router, the kernel gate and the outcome tracker share one cost.
func (c V7Config) EffectiveFeeNetCostPct() float64 {
	if c.FeeNetCostPct > 0 {
		return c.FeeNetCostPct
	}
	return store.DefaultV7FeeNetCostPct
}

// V7ZonePositionPct returns price's RAW position inside the zone as a
// percentage of the zone span: 0 = lower bound, 100 = upper bound, negative =
// below the zone, >100 = above it. Inverted bounds are repaired by swapping.
// ok is false when the zone or price cannot support the computation.
//
// zone_position single source of truth (#134): this function and
// V7ZonePositionPctClamped are the ONLY implementations of the concept. The
// measure is direction-independent (from the lower edge for LONG and SHORT
// alike). The raw value is internal only — it feeds below_zone/above_zone
// classification and window-health falloff — and is never emitted; every
// emitted field (entry_zone_position, entry_zone_position_pct,
// entry_zone_pos, zone_position_pct) and every guard uses the clamped form.
func V7ZonePositionPct(zone V7PriceZone, price float64) (pos float64, ok bool) {
	lower, upper := zone.Lower, zone.Upper
	if price <= 0 || lower <= 0 || upper <= 0 {
		return 0, false
	}
	if lower > upper {
		lower, upper = upper, lower
	}
	if upper <= lower {
		return 0, false
	}
	return (price - lower) / (upper - lower) * 100, true
}

// V7ZonePositionPctClamped is the canonical zone_position (#134): the
// from-lower-edge percentage saturated to [0,100]. It is what every emitted
// field and every threshold comparison ("pos < 65", "pos > 80") means. For
// LONG a low value is the value/retest end of the zone; for SHORT a high value
// is the retest/premium end, and a low value is the chase end.
func V7ZonePositionPctClamped(zone V7PriceZone, price float64) (float64, bool) {
	pos, ok := V7ZonePositionPct(zone, price)
	if !ok {
		return 0, false
	}
	return clampFloat(pos, 0, 100), true
}

// ============================================================================
// Hunter v7 — Continuation entry-zone tolerance band & trigger derivation (U10 / P1-2)
// ============================================================================

// V7ContinuationZoneBandATRMult is the empirically-derived breakout-side ATR14(15m)
// tolerance multiplier k for continuation-type entry zones (plan-v2 §P1-2).
//
// Empirical measurement (2026-11-28 live run: sig.jsonl, dr.jsonl, m4/klines):
//   - 72/78 alt_ladder_short_rebound_pending records recover exact candidate-own
//     ATR14(15m) from altLadderShortEntryZone (median 2.34%, IQR 1.90%–3.46%).
//     On the 6/78 floor-bound records (pad == 0.006*P), recovered ATR (pad/0.45
//     = 1.333%*P) is an UPPER bound on true ATR15m, so dist/ATR is a LOWER bound.
//   - Across the 20 unfiltered breakout-side out-of-zone rebound_pending rows
//     with cached 1m klines, dist/ATR15m spans min=0.0015, p25=0.113, p50=0.161,
//     p75=0.368, p90=0.780, max=1.743: 14/20 lie <= 0.35 ATR (7 wins, +3.201R
//     sum; the 2 floor-bound rows at 0.022 and 0.059 LB remain << 0.35 even
//     after 15m TR% cross-check), while the unfiltered 0.350–0.729 ATR extended
//     cluster went 0/4 on rebound_pending (0/5 with contested C31 PONS).
//   - Across the 10 contested SHORT breakout-side native cases (Group A approvals +
//     Group B entry_not_in_zone + Group C rebound_pending head, using exact
//     LLM-quoted decision prices where present), the unfiltered outcome split
//     cleanly separates at k = 0.35: all 6 winning cases lie <= 0.348 ATR —
//     C18 ICNT (0.031, +2.476R), C06 RIF (0.032, +1.229R), C42 ME (0.042 floor LB,
//     +1.146R), C16 BLESS (0.058, +2.596R), C02 ICNT (0.083, +0.826R),
//     C17 WLFI (0.348 quoted / 0.243 bar-close, +1.112R) — whereas the entire
//     0.350–0.729 ATR breakout cluster went 0/5 stop-outs (C27 BLUR 0.350,
//     C31 PONS 0.400, C33 LISTA 0.419, C39 INIT 0.434, C41 INIT 0.729); only
//     two extreme chase outliers sit above 1.0 ATR (C20 BULLA 1.236 ATR / 3.00%
//     chase, not_filled on pullback; C27 BULLA 1.743 ATR / 6.62% chase, STOP).
//   - Pullback/stop-side out-of-zone rebound_pending rows went 0/3 (-1.614R mean,
//     down to 7 bps from invalidation on C21 BULLA), justifying a side-aware
//     breakout-side-only band:
//       LONG  continuation -> [zone.Lower, zone.Upper + k*ATR15m]
//       SHORT continuation -> [zone.Lower - k*ATR15m, zone.Upper]
//   - Hard cap V7ContinuationZoneBandATRMultCap = 0.50: exceeding 0.50*ATR15m
//     would exceed the entire native alt_ladder entry-zone width (0.495*ATR15m)
//     and >2x the untouched 0.50% entry-drift cap at median ATR15m (2.34%).
const (
	V7ContinuationZoneBandATRMult    = 0.35
	V7ContinuationZoneBandATRMultCap = 0.50
)

// V7IsContinuationSetup reports whether setup is a continuation-type entry
// (IMPULSE or TRIGGER class in store.DefaultV7SignalClassRegistry, plus
// mms_squeeze_engine_long which is a breakout fast-confirm continuation).
// Reversal, pullback-retest (including mms_trend_ride_long), range-reversion,
// and context-only setups return false and fail closed to the raw entry zone.
func V7IsContinuationSetup(setup V7SetupType) bool {
	canonical := store.V7CanonicalSetupType(strings.ToLower(strings.TrimSpace(string(setup))))
	if canonical == "" {
		return false
	}
	if canonical == string(V7SetupMMSSqueezeLong) {
		return true
	}
	entry, ok := store.DefaultV7SignalClassRegistry()[canonical]
	if !ok {
		return false
	}
	return entry.Class == store.V7ClassImpulse || entry.Class == store.V7ClassTrigger
}

// V7ATR15mFromMetadata resolves a candidate's own absolute ATR14(15m) from its
// execution-context 15m summary or T2 ATR15mPct field. It never falls back to
// ATR1h (different timeframe scale); missing or zero inputs return 0 so callers
// fail closed to the raw zone / no-trigger.
func V7ATR15mFromMetadata(zone V7PriceZone, execCtx *V7ExecutionContext, atr15mPct float64, fallbackPrice float64) float64 {
	zoneRef := 0.0
	if zone.Lower > 0 && zone.Upper > 0 {
		zoneRef = (zone.Lower + zone.Upper) / 2
	}
	if execCtx != nil {
		if tf, ok := execCtx.Timeframes["15m"]; ok && tf.HasATR && tf.ATRPct > 0 && !math.IsNaN(tf.ATRPct) && !math.IsInf(tf.ATRPct, 0) {
			ref := tf.LastClose
			if ref <= 0 {
				ref = zoneRef
			}
			if ref <= 0 {
				ref = fallbackPrice
			}
			if ref > 0 {
				return ref * (tf.ATRPct / 100.0)
			}
		}
	}
	if atr15mPct > 0 && !math.IsNaN(atr15mPct) && !math.IsInf(atr15mPct, 0) {
		ref := zoneRef
		if ref <= 0 {
			ref = fallbackPrice
		}
		if ref > 0 {
			return ref * (atr15mPct / 100.0)
		}
	}
	return 0
}

func v7ValidPositive(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func v7NormalizeDirection(dir V7Direction) V7Direction {
	switch strings.ToUpper(strings.TrimSpace(string(dir))) {
	case string(V7DirLong):
		return V7DirLong
	case string(V7DirShort):
		return V7DirShort
	default:
		return ""
	}
}

// V7EffectiveEntryZone returns the normalized entry zone [lower, upper] with
// the side-aware breakout-side tolerance band applied when setup is a
// continuation setup, dir is LONG or SHORT, and atr > 0:
//   - LONG  continuation: [lower, upper + k*atr]
//   - SHORT continuation: [max(0, lower - k*atr), upper]
//   - non-continuation setup, unknown direction, or atr <= 0 / NaN / Inf:
//     fail-closed to the raw normalized zone [lower, upper] (no band).
//
// Returns ok=false when zone bounds are missing or invalid.
func V7EffectiveEntryZone(zone V7PriceZone, dir V7Direction, setup V7SetupType, atr float64) (lower, upper float64, ok bool) {
	if !v7ValidPositive(zone.Lower) || !v7ValidPositive(zone.Upper) {
		return 0, 0, false
	}
	lower, upper = zone.Lower, zone.Upper
	if lower > upper {
		lower, upper = upper, lower
	}
	if !V7IsContinuationSetup(setup) || !v7ValidPositive(atr) {
		return lower, upper, true
	}
	band := V7ContinuationZoneBandATRMult * atr
	switch v7NormalizeDirection(dir) {
	case V7DirLong:
		upper += band
	case V7DirShort:
		lower -= band
		if lower < 0 {
			lower = 0
		}
	}
	return lower, upper, true
}

// V7PriceInsideEntryZone is the single source of truth for entry-zone
// membership across scoring, live confirmation, LLM payloads, and the execution
// guard (U10 / P1-2). It expands the breakout edge by k*ATR15m for continuation
// setups via V7EffectiveEntryZone and fails closed to the raw zone when ATR is
// zero/missing or setup is non-continuation.
func V7PriceInsideEntryZone(price float64, zone V7PriceZone, dir V7Direction, setup V7SetupType, atr float64) bool {
	if !v7ValidPositive(price) {
		return false
	}
	lower, upper, ok := V7EffectiveEntryZone(zone, dir, setup, atr)
	if !ok {
		return false
	}
	return price >= lower && price <= upper
}

// V7PriceInContinuationBreakoutBand reports whether price lies strictly beyond
// the raw breakout edge of zone (SHORT: price < rawLower; LONG: price > rawUpper)
// AND inside the effective tolerance band (V7PriceInsideEntryZone == true) for
// a continuation setup (V7IsContinuationSetup == true).
//
// U10b Fix 1: MinZonePosShort / MaxZonePosLong are pullback-retest rules and
// must not veto or downgrade confirmed within-band breakout continuation
// entries; prices inside the raw zone or beyond the band keep existing
// zone-position behavior unchanged.
func V7PriceInContinuationBreakoutBand(price float64, zone V7PriceZone, dir V7Direction, setup V7SetupType, atr float64) bool {
	if !v7ValidPositive(price) || !v7ValidPositive(zone.Lower) || !v7ValidPositive(zone.Upper) {
		return false
	}
	if !V7IsContinuationSetup(setup) {
		return false
	}
	rawLower, rawUpper := zone.Lower, zone.Upper
	if rawLower > rawUpper {
		rawLower, rawUpper = rawUpper, rawLower
	}
	normDir := v7NormalizeDirection(dir)
	switch normDir {
	case V7DirLong:
		if price <= rawUpper {
			return false
		}
	case V7DirShort:
		if price >= rawLower {
			return false
		}
	default:
		return false
	}
	return V7PriceInsideEntryZone(price, zone, normDir, setup, atr)
}

func v7ScoringATR15m(sig *V7SignalOutput, ctx *V7SymbolContext) float64 {
	if ctx != nil && v7ValidPositive(ctx.ATR15m) {
		return ctx.ATR15m
	}
	if sig == nil {
		return 0
	}
	var execCtx *V7ExecutionContext
	var price float64
	if ctx != nil {
		execCtx = ctx.ExecutionContext
		price = ctx.CurrentPrice
	}
	if execCtx == nil {
		execCtx = sig.ExecutionContext
	}
	return V7ATR15mFromMetadata(sig.EntryZone, execCtx, sig.ATR15mPct, price)
}

// V7DeriveContinuationTriggerPrice derives the trigger price for a
// continuation-type candidate whose explicit trigger_price is empty (<= 0),
// anchored to the RAW directional zone edge (U10b Fix 2):
//   - LONG  continuation: raw zone.Upper — the breakout/re-entry edge price
//     must close above (matching v7ClosedBarThroughEdgePredicate), with the
//     Item 1 tolerance band [Upper, Upper + k*ATR15m] providing headroom beyond
//     the trigger while keeping trigger_price in [zone.Lower, zone.Upper]
//     (Doctrine S3 coherence).
//   - SHORT continuation: raw zone.Lower — the breakdown/re-entry edge price
//     must close below (matching v7ClosedBarThroughEdgePredicate), with the
//     Item 1 tolerance band [Lower - k*ATR15m, Lower] providing headroom beyond
//     the trigger while keeping trigger_price in [zone.Lower, zone.Upper].
//
// Fail-closed refusals (returns (0, false), never fabricates a price):
//   - non-continuation setup (!V7IsContinuationSetup(setup))
//   - unknown/empty direction
//   - empty/invalid zone (lower <= 0 || upper <= 0 || NaN/Inf)
//   - zero, negative, or NaN/Inf ATR
func V7DeriveContinuationTriggerPrice(zone V7PriceZone, dir V7Direction, setup V7SetupType, atr float64) (float64, bool) {
	if !V7IsContinuationSetup(setup) || !v7ValidPositive(atr) {
		return 0, false
	}
	normDir := v7NormalizeDirection(dir)
	if normDir == "" {
		return 0, false
	}
	if !v7ValidPositive(zone.Lower) || !v7ValidPositive(zone.Upper) {
		return 0, false
	}
	lower, upper := zone.Lower, zone.Upper
	if lower > upper {
		lower, upper = upper, lower
	}
	var trigger float64
	switch normDir {
	case V7DirLong:
		trigger = upper
	case V7DirShort:
		trigger = lower
	default:
		return 0, false
	}
	if !v7ValidPositive(trigger) {
		return 0, false
	}
	return trigger, true
}
