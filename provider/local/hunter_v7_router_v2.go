package local

import (
	"math"
	"sort"
	"strings"
)

// U49 — router v2 policy. The legacy router ranks by the
// AIPriority composite (setup .35 + timing .20 + regime .20 +
// liquidity .15 − risk .10) and lets stretched, chase-prone
// signals reach the LLM as market-open candidates — the audited
// EXEC pocket (MFE median 0.86R, worse than the field) and the
// replay M3 demote bucket (15 stretched rows, mean −0.894R, PF
// 0.04) are the receipts. Router v2 makes three structural
// changes, all behind cfg.RouterV2Mode (shadow default):
//
//  1. Ranking: liquidity becomes a hard floor only; the LLM
//     shortlist sorts by TradableRoomR' (the U46 room formula on
//     the signal's own geometry) instead of AIPriority, and the
//     MinAIPriority gate no longer drops rows.
//  2. Stretch demotion: StretchATR15m >= 4.0, or Impulse60m >=
//     2.5 ATR, or an HTF-conflict tag → no market entry, no
//     EXECUTABLE: the signal is converted to a pullback
//     conditional (entry mode breakout_or_pullback, status
//     wait-confirm).
//  3. Entry-mode policy by setup class: IMPULSE → pullback only
//     (75m window), TRIGGER → close confirmation (30m window;
//     the trader's fire path adds the 90s / +0.25R market window),
//     REVERSAL → market only after confirmation completes
//     (entry mode wait_confirm).
//
// Family grades: A = the alt_ladder double family (isolated, the
// only cells with hard positive replay evidence — the same set
// U48 caps at the 1.25% hard top); B = ignition /
// range_expansion / generic families (hypothesis-isolated: they
// trade only through the U45 breaker recovery path); C = the
// rest. Grades are bookkeeping for U52's graduation gates; the
// router itself only stamps them.
//
// The plan's "delete the timing>=70 gate and the T2 exemption"
// lands in the kernel: under enforce, Task-2 candidates are
// tiered by the native rules (no separate T2 tier rule, no
// confirmation-wait skip, no T2 EXEC cap) — see
// classifyHunterV7CandidateTierWithGeometryMode. No single
// literal timing>=70 gate exists in the code; the readiness
// promotion family it referred to is superseded for T2 by that
// unification.

const (
	RouterV2ModeShadow  = "shadow"
	RouterV2ModeEnforce = "enforce"
	RouterV2ModeOff     = "off"

	routerV2StretchATRMin   = 4.0
	routerV2ImpulseATRMin   = 2.5
	routerV2LiquidityFloor  = 70.0
	routerV2ImpulseWindowM  = 75
	routerV2TriggerWindowM  = 30
	routerV2TriggerMarketS  = 90
	routerV2TriggerMaxOverR = 0.25
)

// EffectiveRouterV2Mode normalizes the config value.
func (c V7Config) EffectiveRouterV2Mode() string {
	switch strings.ToLower(strings.TrimSpace(c.RouterV2Mode)) {
	case RouterV2ModeEnforce:
		return RouterV2ModeEnforce
	case RouterV2ModeOff:
		return RouterV2ModeOff
	default:
		return RouterV2ModeShadow
	}
}

// RouterV2FamilyGrade returns the family grade for a setup type.
func RouterV2FamilyGrade(setup V7SetupType) string {
	switch setup {
	case V7SetupAltLadderLong, V7SetupAltLadderShort:
		return "A"
	case V7SetupRangeExpansion, V7SetupGenericMomentumLong, V7SetupGenericBreakdownShort:
		return "B"
	default:
		return "C"
	}
}

// RouterV2SetupClass classifies a setup into its entry-policy
// class: IMPULSE / TRIGGER / REVERSAL / "" (no policy).
func RouterV2SetupClass(setup V7SetupType) string {
	switch setup {
	case V7SetupLeaderMomentumLong, V7SetupDisplacementLong, V7SetupGenericMomentumLong,
		V7SetupBreakdownShort, V7SetupAltLadderLong, V7SetupAltLadderShort,
		V7SetupRangeExpansion, V7SetupShortSqueezeLong, V7SetupMMSSqueezeLong, V7SetupMMSTrendRideLong:
		return "IMPULSE"
	case V7SetupTrendBreakoutLong, V7SetupAccumulationLong, V7SetupVolatilitySqueeze,
		V7SetupGenericBreakdownShort, V7SetupRelativeWeaknessShort, V7SetupDistributionShort,
		V7SetupLongSqueezeShort, V7SetupPreBreakoutWatch:
		return "TRIGGER"
	case V7SetupPullbackLong, V7SetupPanicReversalLong, V7SetupFundingReversal,
		V7SetupWhaleFlow, V7SetupRangeReversion, V7SetupMMSBottomWakeLong:
		return "REVERSAL"
	default:
		return ""
	}
}

// RouterV2ClassWindowMinutes is the conditional-entry window for
// a setup class (0 = no class window).
func RouterV2ClassWindowMinutes(setup V7SetupType) int {
	switch RouterV2SetupClass(setup) {
	case "IMPULSE":
		return routerV2ImpulseWindowM
	case "TRIGGER":
		return routerV2TriggerWindowM
	default:
		return 0
	}
}

// RouterV2StretchMetrics computes the stretch measures from the
// symbol context: distance from the 15m mean (Bollinger middle)
// in 15m-ATR units, and the 60m impulse in 1h-ATR units.
func RouterV2StretchMetrics(sig *V7SignalOutput, ctx *V7SymbolContext) (stretch, impulse float64) {
	if ctx == nil || ctx.CurrentPrice <= 0 {
		return 0, 0
	}
	if ctx.BBMiddle15m > 0 && ctx.ATR15m > 0 {
		stretch = math.Abs(ctx.CurrentPrice-ctx.BBMiddle15m) / ctx.ATR15m
	}
	atr := ctx.ATR1h
	if atr <= 0 {
		atr = ctx.ATR15m
	}
	if atr > 0 {
		impulse = math.Abs(ctx.Change1h) / 100 * ctx.CurrentPrice / atr
	}
	return stretch, impulse
}

// RouterV2TradableRoom computes TradableRoomR' on the signal's
// own geometry (same formula as the U46 telemetry): fee-adjusted
// distance to TP1 over fee-adjusted stop distance.
func RouterV2TradableRoom(sig *V7SignalOutput, feePct float64) (float64, bool) {
	if sig == nil {
		return 0, false
	}
	entry := 0.0
	if sig.PriceCtx != nil {
		entry = sig.PriceCtx.Last
	}
	if entry <= 0 && sig.EntryZone.Lower > 0 && sig.EntryZone.Upper > 0 {
		entry = (sig.EntryZone.Lower + sig.EntryZone.Upper) / 2
	}
	stop := sig.Invalidation.Price
	tp1 := sig.TP1Price
	if entry <= 0 || stop <= 0 || tp1 <= 0 {
		return 0, false
	}
	d := math.Abs(entry-stop) / entry
	room := math.Abs(tp1-entry) / entry
	if d <= 0 {
		return 0, false
	}
	return (room - feePct) / (d + feePct), true
}

// applyRouterV2Pass is the router pass: it stamps the v2 verdict
// on every signal and, under enforce, applies the stretch
// demotion and the class entry-mode policy.
func applyRouterV2Pass(sig *V7SignalOutput, ctx *V7SymbolContext, cfg V7Config) {
	mode := cfg.EffectiveRouterV2Mode()
	if mode == RouterV2ModeOff || sig == nil {
		return
	}
	fee := cfg.EffectiveFeeNetCostPct()
	if room, ok := RouterV2TradableRoom(sig, fee); ok {
		sig.RouterV2Room, sig.RouterV2RoomOK = room, true
	}
	stretch, impulse := RouterV2StretchMetrics(sig, ctx)
	var reasons []string
	if stretch >= routerV2StretchATRMin {
		reasons = append(reasons, "stretch_atr")
	}
	if impulse >= routerV2ImpulseATRMin {
		reasons = append(reasons, "impulse_60m")
	}
	// HTF conflict: this pass runs BEFORE the htf_direction pass
	// (which must stay last), so the fact is computed with the
	// same predicate the tagger uses; a pre-existing tag (e.g.
	// from an earlier pipeline stage) counts too.
	htfConflict := v7HTFAgainstDirection(sig, ctx)
	for _, tag := range sig.RiskTags {
		if tag == V7HTFAgainstDirectionTag {
			htfConflict = true
			break
		}
	}
	if htfConflict {
		reasons = append(reasons, "htf_conflict")
	}
	sig.RouterV2Stretched = len(reasons) > 0
	sig.RouterV2Reasons = reasons
	if mode != RouterV2ModeEnforce {
		return
	}
	if sig.RouterV2Stretched {
		// No market entry, no EXECUTABLE: pullback conditional.
		sig.EntryMode = V7EntryBreakout
		if sig.Status == V7StatusCandidate {
			sig.Status = V7StatusWaitConfirm
		}
		sig.ReasonCodes = appendIfMissing(sig.ReasonCodes, "router_v2_stretch_cond_pullback")
	}
	switch RouterV2SetupClass(sig.SetupType) {
	case "IMPULSE":
		if sig.EntryMode == V7EntryImmediate {
			sig.EntryMode = V7EntryBreakout
			sig.ReasonCodes = appendIfMissing(sig.ReasonCodes, "router_v2_impulse_pullback_only")
		}
	case "TRIGGER":
		if sig.EntryMode == V7EntryImmediate {
			sig.EntryMode = V7EntryWaitConfirm
			sig.ReasonCodes = appendIfMissing(sig.ReasonCodes, "router_v2_trigger_close_confirm")
		}
	case "REVERSAL":
		if sig.EntryMode == V7EntryImmediate {
			sig.EntryMode = V7EntryWaitConfirm
			sig.ReasonCodes = appendIfMissing(sig.ReasonCodes, "router_v2_reversal_confirm_first")
		}
	}
}

// sortRouterV2ByRoom orders signals by TradableRoomR' desc;
// signals without a computable room go last, AIPriority breaks
// ties (stable for equal keys via the caller's sort).
func sortRouterV2ByRoom(signals []V7SignalOutput, feePct float64) {
	for i := range signals {
		if room, ok := RouterV2TradableRoom(&signals[i], feePct); ok {
			signals[i].RouterV2Room, signals[i].RouterV2RoomOK = room, true
		}
	}
	sort.SliceStable(signals, func(i, j int) bool {
		a, b := signals[i], signals[j]
		if a.RouterV2RoomOK != b.RouterV2RoomOK {
			return a.RouterV2RoomOK
		}
		if a.RouterV2RoomOK && a.RouterV2Room != b.RouterV2Room {
			return a.RouterV2Room > b.RouterV2Room
		}
		return a.AIPriority > b.AIPriority
	})
}
