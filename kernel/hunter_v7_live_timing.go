package kernel

import (
	"math"
	"strings"

	local "github.com/Aixxww/AiT/provider/local"
)

// HunterV7LivePriceTiming carries structured live-price timing geometry for a
// Hunter v7 candidate (U15). All fields are additive and read-only; they let
// the LLM judge entry timing at the live market price rather than closed-bar
// confirmations alone.
//
// Field naming adheres to the hybrid_v2 unit-suffix dictionary (_price,
// _atr15m, _ratio, _pct) and contains zero hybrid_v2 deleted-list tokens.
type HunterV7LivePriceTiming struct {
	LivePrice                float64  `json:"live_price"`
	DistToZoneLowerATR15m    *float64 `json:"dist_to_zone_lower_atr15m,omitempty"`
	DistToZoneUpperATR15m    *float64 `json:"dist_to_zone_upper_atr15m,omitempty"`
	LiveRRRatio              *float64 `json:"live_rr_ratio,omitempty"`
	LiveDriftVsTriggerPct    *float64 `json:"live_drift_vs_trigger_pct,omitempty"`
	ConfirmBarClosePrice     float64  `json:"confirm_bar_close_price,omitempty"`
	ConfirmBarTF             string   `json:"confirm_bar_tf,omitempty"`
	LiveVsConfirmBarClosePct *float64 `json:"live_vs_confirm_bar_close_pct,omitempty"`
	LiveInsideEffectiveBand  bool     `json:"live_inside_effective_band"`
	LiveInvalidated          bool     `json:"live_invalidated,omitempty"`
}

func cloneHunterV7LivePriceTiming(in *HunterV7LivePriceTiming) *HunterV7LivePriceTiming {
	if in == nil {
		return nil
	}
	cp := *in
	clonePtr := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	cp.DistToZoneLowerATR15m = clonePtr(in.DistToZoneLowerATR15m)
	cp.DistToZoneUpperATR15m = clonePtr(in.DistToZoneUpperATR15m)
	cp.LiveRRRatio = clonePtr(in.LiveRRRatio)
	cp.LiveDriftVsTriggerPct = clonePtr(in.LiveDriftVsTriggerPct)
	cp.LiveVsConfirmBarClosePct = clonePtr(in.LiveVsConfirmBarClosePct)
	return &cp
}

func hunterV7FinitePositive(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// HunterV7CandidateHasNonDegenerateEntryZone reports whether the candidate
// defines a non-empty effective entry band (either Lower != Upper, or a
// continuation setup with positive ATR15m that expands a single-price zone).
func HunterV7CandidateHasNonDegenerateEntryZone(coin CandidateCoin) bool {
	z := coin.V7EntryZone
	if !hunterV7FinitePositive(z.Lower) || !hunterV7FinitePositive(z.Upper) {
		return false
	}
	lo, hi := z.Lower, z.Upper
	if lo > hi {
		lo, hi = hi, lo
	}
	if hi > lo {
		return true
	}
	effLo, effHi, ok := local.V7EffectiveEntryZone(
		z,
		local.V7Direction(strings.ToUpper(strings.TrimSpace(coin.Direction))),
		local.V7SetupType(coin.V7SetupType),
		HunterV7CandidateATR15m(coin),
	)
	return ok && effHi > effLo
}

func hunterV7ConfirmBarClose(coin CandidateCoin) (closePrice float64, tf string) {
	if coin.V7ConfirmSummary != nil && len(coin.V7ConfirmSummary.BarEvidence) > 0 {
		var bestTs int64 = -1
		bestPassed := false
		for _, ev := range coin.V7ConfirmSummary.BarEvidence {
			if !ev.ClosedOnly || !hunterV7FinitePositive(ev.BarClose) {
				continue
			}
			candTF := strings.TrimSpace(ev.DecidingTF)
			if candTF == "" || candTF == "none" {
				candTF = strings.TrimSpace(ev.Timeframe)
			}
			better := false
			if closePrice <= 0 {
				better = true
			} else if ev.BarCloseTimeUnix > bestTs {
				better = true
			} else if ev.BarCloseTimeUnix == bestTs {
				if ev.Passed && !bestPassed {
					better = true
				} else if ev.Passed == bestPassed && candTF == "5m" && tf != "5m" {
					better = true
				}
			}
			if better {
				closePrice = ev.BarClose
				tf = candTF
				bestTs = ev.BarCloseTimeUnix
				bestPassed = ev.Passed
			}
		}
		if closePrice > 0 {
			return closePrice, tf
		}
	}
	for _, tfName := range []string{"5m", "15m"} {
		if coin.V7ConfirmTimeframes != nil {
			if s, ok := coin.V7ConfirmTimeframes[tfName]; ok && hunterV7FinitePositive(s.LastClose) {
				return s.LastClose, tfName
			}
		}
	}
	if coin.V7ExecutionContext != nil && coin.V7ExecutionContext.Timeframes != nil {
		for _, tfName := range []string{"5m", "15m"} {
			if s, ok := coin.V7ExecutionContext.Timeframes[tfName]; ok && hunterV7FinitePositive(s.LastClose) {
				return s.LastClose, tfName
			}
		}
	}
	return 0, ""
}

// BuildHunterV7LivePriceTiming computes structured live-price timing geometry
// for a Hunter v7 candidate at livePrice (falling back to coin.V7PriceContext.Last
// when livePrice <= 0; returns nil if no finite positive live price exists).
func BuildHunterV7LivePriceTiming(coin CandidateCoin, livePrice float64, geometry HunterV7ExecutionGeometry) *HunterV7LivePriceTiming {
	if coin.V7SetupType == "" {
		return nil
	}
	if !hunterV7FinitePositive(livePrice) && coin.V7PriceContext != nil {
		livePrice = coin.V7PriceContext.Last
	}
	if !hunterV7FinitePositive(livePrice) {
		return nil
	}

	out := &HunterV7LivePriceTiming{
		LivePrice: livePrice,
	}

	// 1. Live-price distance to both entry-zone edges (in ATR15m units) + U10 effective band check.
	z := coin.V7EntryZone
	if hunterV7FinitePositive(z.Lower) && hunterV7FinitePositive(z.Upper) {
		lo, hi := z.Lower, z.Upper
		if lo > hi {
			lo, hi = hi, lo
		}
		out.LiveInsideEffectiveBand = HunterV7CandidateInsideEntryZone(coin, livePrice)
		if atr15m := HunterV7CandidateATR15m(coin); hunterV7FinitePositive(atr15m) {
			out.DistToZoneLowerATR15m = hunterV7V2Ptr(hunterV7V2Round((livePrice-lo)/atr15m, 4))
			out.DistToZoneUpperATR15m = hunterV7V2Ptr(hunterV7V2Round((livePrice-hi)/atr15m, 4))
		}
	}

	// 2. Live-price invalidation check + live-price capped RR.
	if inval := coin.V7Invalidation.Price; hunterV7FinitePositive(inval) {
		if (strings.EqualFold(coin.Direction, "LONG") && livePrice <= inval) ||
			(strings.EqualFold(coin.Direction, "SHORT") && livePrice >= inval) {
			out.LiveInvalidated = true
			out.LiveRRRatio = hunterV7V2Ptr(0)
		} else {
			liveCoin := coin
			liveCoin.V7RRReferencePrice = 0
			liveCoin.V7PriceContext = &local.V7PriceContext{Last: livePrice}
			if len(liveCoin.V7Targets) == 0 && hunterV7FinitePositive(liveCoin.V7TP1Price) {
				liveCoin.V7Targets = []local.V7Target{{Price: liveCoin.V7TP1Price}}
			}
			if rr, _, ok := hunterV7BackendCappedRR(liveCoin, geometry); ok && !math.IsNaN(rr) && !math.IsInf(rr, 0) {
				out.LiveRRRatio = hunterV7V2Ptr(hunterV7V2Round(rr, 3))
			}
		}
	}

	// 3. Live-price drift vs trigger price (%).
	triggerPrice := coin.V7TriggerPrice
	if !hunterV7FinitePositive(triggerPrice) {
		triggerPrice = HunterV7DisplayTriggerPrice(coin)
	}
	if hunterV7FinitePositive(triggerPrice) {
		out.LiveDriftVsTriggerPct = hunterV7V2Ptr(hunterV7V2Round((livePrice-triggerPrice)/triggerPrice*100, 4))
	}

	// 4. Deviation between confirm-bar close and live price (%).
	if confirmClose, confirmTF := hunterV7ConfirmBarClose(coin); hunterV7FinitePositive(confirmClose) {
		out.ConfirmBarClosePrice = confirmClose
		out.ConfirmBarTF = confirmTF
		out.LiveVsConfirmBarClosePct = hunterV7V2Ptr(hunterV7V2Round((livePrice-confirmClose)/confirmClose*100, 4))
	}

	return out
}

func hunterV7ConfirmationsAllSatisfied(coin CandidateCoin) bool {
	if coin.V7ConfirmSummary == nil {
		return true
	}
	s := coin.V7ConfirmSummary
	if !s.PassedHard || len(s.MissingHard) > 0 || !s.PassedReview || len(s.MissingReview) > 0 {
		return false
	}
	if len(coin.V7RequiredConfirms) > 0 && len(s.ContextChecks) > 0 {
		req := make(map[string]struct{}, len(coin.V7RequiredConfirms))
		for _, code := range local.V7MachineConfirms(coin.V7RequiredConfirms) {
			req[code] = struct{}{}
		}
		for _, chk := range s.ContextChecks {
			if !chk.Passed {
				if _, isReq := req[chk.Code]; isReq {
					return false
				}
			}
		}
	}
	return true
}

// HunterV7CandidateMarketImmediateEnterable reports whether coin can open at
// market NOW (U15 Spec #2): EXECUTABLE, non-conditional, not regime-vetoed
// (U13), zero U14 scan-guard blocks, confirmations satisfied, and live-price
// timing geometry holds (not invalidated, inside U10 effective entry band when
// zone is defined, and live-price RR >= floor when targets/invalidation exist).
//
// Read-only predicate for presentation sorting & truncation priority ONLY — it
// NEVER alters any candidate's tier verdict.
func HunterV7CandidateMarketImmediateEnterable(coin CandidateCoin, livePrice float64, geometry HunterV7ExecutionGeometry) bool {
	if !strings.EqualFold(coin.V7ExecutionTier, "EXECUTABLE") {
		return false
	}
	if coin.V7ConditionalEntry {
		return false
	}
	if HunterV7CandidateHasMarketOpenRegimeVeto(coin) {
		return false
	}
	if len(coin.V7ScanGuardBlocks) > 0 {
		return false
	}
	if !hunterV7ConfirmationsAllSatisfied(coin) {
		return false
	}
	timing := coin.V7LivePriceTiming
	if timing == nil || (hunterV7FinitePositive(livePrice) && math.Abs(timing.LivePrice-livePrice) > 1e-12) {
		timing = BuildHunterV7LivePriceTiming(coin, livePrice, geometry)
	}
	if timing == nil || timing.LiveInvalidated {
		return false
	}
	if HunterV7CandidateHasNonDegenerateEntryZone(coin) && !timing.LiveInsideEffectiveBand {
		return false
	}
	if timing.LiveRRRatio != nil {
		minRR, _, _ := hunterV7CandidateRisk(coin, geometry)
		if minRR > 0 && *timing.LiveRRRatio < minRR {
			return false
		}
	}
	return true
}

// HunterV7CandidateMarketReadyReviewable reports whether a REVIEWABLE candidate
// is non-conditional, not regime-vetoed, free of U14 hard guard blocks, and not
// invalidated by live price — so market-enterable reviewable candidates sort
// ahead of conditional/waiting or guard-blocked reviewable candidates.
func HunterV7CandidateMarketReadyReviewable(coin CandidateCoin, livePrice float64, geometry HunterV7ExecutionGeometry) bool {
	if !strings.EqualFold(coin.V7ExecutionTier, "REVIEWABLE") {
		return false
	}
	if coin.V7ConditionalEntry {
		return false
	}
	if HunterV7CandidateHasMarketOpenRegimeVeto(coin) {
		return false
	}
	if len(coin.V7ScanGuardBlocks) > 0 {
		return false
	}
	timing := coin.V7LivePriceTiming
	if timing == nil || (hunterV7FinitePositive(livePrice) && math.Abs(timing.LivePrice-livePrice) > 1e-12) {
		timing = BuildHunterV7LivePriceTiming(coin, livePrice, geometry)
	}
	if timing != nil {
		if timing.LiveInvalidated {
			return false
		}
		if HunterV7CandidateHasNonDegenerateEntryZone(coin) && !timing.LiveInsideEffectiveBand {
			return false
		}
	}
	return true
}

// hunterV7PromptSortBucket maps a finalized prompt candidate to its U15
// presentation-order priority bucket (lower sorts first). Tier ordering
// (EXECUTABLE < REVIEWABLE < WATCH < REJECTED) is strictly preserved; within
// EXECUTABLE and REVIEWABLE, market-immediately-enterable / market-ready
// candidates sort ahead of conditional, regime-vetoed, guard-blocked, or
// live-timing-stale candidates.
func hunterV7PromptSortBucket(item hunterV7PromptCandidate, geometry HunterV7ExecutionGeometry) int {
	coin := item.Coin
	coin.V7ExecutionTier = item.Tier
	coin.V7TierReason = item.Reason
	price := 0.0
	if item.Data != nil && hunterV7FinitePositive(item.Data.CurrentPrice) {
		price = item.Data.CurrentPrice
	}
	switch item.Tier {
	case "EXECUTABLE":
		if HunterV7CandidateMarketImmediateEnterable(coin, price, geometry) {
			return 0
		}
		return 1
	case "REVIEWABLE":
		// U18b: generic fallback rows rank strictly below every dedicated
		// REVIEWABLE row (buckets 2-3), regardless of market readiness.
		if coin.V7GenericFallback {
			return 4
		}
		if HunterV7CandidateMarketReadyReviewable(coin, price, geometry) {
			return 2
		}
		return 3
	case "WATCH":
		return 5
	case "REJECTED":
		return 6
	default:
		return 7
	}
}
