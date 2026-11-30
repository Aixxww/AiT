package trader

import (
	"fmt"
	"math"
	"strings"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

// Unit U15 — Decision-time & fire-time live-price timing re-verification.
//
// Invariants:
//   - Never falls back to closed-bar prices or LLM-reported decision.Price
//     (inherits U12b F5 lesson).
//   - Fail-closed: when live market price cannot be obtained, direct market
//     orders are rejected with V7BlockedReasonLivePriceTimingStale; conditional
//     orders follow existing conditional rules.
//   - Shadow bookkeeping: uses dedicated U15 reason codes
//     (V7BlockedReasonLivePriceTimingInvalidated / V7BlockedReasonLivePriceTimingStale)
//     kept strictly separate from existing blocked reasons.
//   - Does NOT change RR floor, 2% stop floor, 0.5% drift cap, veto steps, or
//     any config default.

func hunterV7FinitePositiveFloat(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// resolveHunterV7LiveTimingPrice returns the real live market price for U15
// timing re-verification.
//
// Precedence (never closed-bar close, never LLM-reported decision.Price):
//  1. When at.trader != nil: live exchange quote via freshOpenExecutionPrice
//     (best ask for long / best bid for short from orderbook, else GetMarketPrice).
//     If unavailable while at.trader != nil, returns ok=false (strict fail-closed).
//  2. When at.trader == nil (headless unit tests): ctx.MarketDataMap[symbol].CurrentPrice,
//     else candidate.V7PriceContext.Last.
func (at *AutoTrader) resolveHunterV7LiveTimingPrice(ctx *kernel.Context, candidate *kernel.CandidateCoin, symbol, side string) (price float64, source string, ok bool) {
	if at != nil && at.trader != nil {
		if live, freshOK := at.freshOpenExecutionPrice(symbol, side); freshOK && hunterV7FinitePositiveFloat(live) {
			return live, "live_orderbook_or_ticker", true
		}
		return 0, "live_quote_unavailable", false
	}
	if ctx != nil && symbol != "" {
		if data := ctx.MarketDataMap[symbol]; data != nil && hunterV7FinitePositiveFloat(data.CurrentPrice) {
			return data.CurrentPrice, "market_data_live", true
		}
	}
	if candidate != nil && candidate.V7PriceContext != nil && hunterV7FinitePositiveFloat(candidate.V7PriceContext.Last) {
		return candidate.V7PriceContext.Last, "candidate_price_context", true
	}
	return 0, "live_price_missing", false
}

// hunterV7DecisionTighterInvalidation returns the tighter stop/invalidation
// boundary across candidate.V7Invalidation.Price, decision.HunterV7InvalidationPrice,
// and decision.StopLoss:
//   - LONG:  max of all positive finite values (highest stop is tightest)
//   - SHORT: min of all positive finite values (lowest stop is tightest)
func hunterV7DecisionTighterInvalidation(candidate *kernel.CandidateCoin, decision *kernel.Decision, side string) (float64, bool) {
	vals := make([]float64, 0, 3)
	if candidate != nil && hunterV7FinitePositiveFloat(candidate.V7Invalidation.Price) {
		vals = append(vals, candidate.V7Invalidation.Price)
	}
	if decision != nil {
		if hunterV7FinitePositiveFloat(decision.HunterV7InvalidationPrice) {
			vals = append(vals, decision.HunterV7InvalidationPrice)
		}
		if hunterV7FinitePositiveFloat(decision.StopLoss) {
			vals = append(vals, decision.StopLoss)
		}
	}
	if len(vals) == 0 {
		return 0, false
	}
	tighter := vals[0]
	for _, v := range vals[1:] {
		switch side {
		case "long":
			if v > tighter {
				tighter = v
			}
		case "short":
			if v < tighter {
				tighter = v
			}
		default:
			return 0, false
		}
	}
	return tighter, true
}

func hunterV7CheckLivePriceInvalidation(candidate *kernel.CandidateCoin, decision *kernel.Decision, side string, livePrice float64, checkTarget bool) error {
	if !hunterV7FinitePositiveFloat(livePrice) {
		return nil
	}
	setup := ""
	if candidate != nil {
		setup = candidate.V7SetupType
	}
	symbol := ""
	if decision != nil {
		symbol = decision.Symbol
	} else if candidate != nil {
		symbol = candidate.Symbol
	}
	if inval, ok := hunterV7DecisionTighterInvalidation(candidate, decision, side); ok {
		if (side == "long" && livePrice <= inval) || (side == "short" && livePrice >= inval) {
			return fmt.Errorf("❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): live price %.8f already breached tighter invalidation/stop %.8f",
				setup, symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingInvalidated, livePrice, inval)
		}
	}
	if checkTarget && decision != nil && hunterV7FinitePositiveFloat(decision.TakeProfit) {
		if (side == "long" && livePrice >= decision.TakeProfit) || (side == "short" && livePrice <= decision.TakeProfit) {
			return fmt.Errorf("❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): live price %.8f already crossed take_profit %.8f",
				setup, symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingInvalidated, livePrice, decision.TakeProfit)
		}
	}
	return nil
}

func hunterV7HasTimingGeometry(candidate *kernel.CandidateCoin, decision *kernel.Decision) bool {
	if candidate != nil {
		if hunterV7FinitePositiveFloat(candidate.V7Invalidation.Price) ||
			kernel.HunterV7CandidateHasNonDegenerateEntryZone(*candidate) {
			return true
		}
	}
	if decision != nil {
		if hunterV7FinitePositiveFloat(decision.StopLoss) ||
			hunterV7FinitePositiveFloat(decision.TakeProfit) ||
			hunterV7FinitePositiveFloat(decision.HunterV7InvalidationPrice) {
			return true
		}
	}
	return false
}

// validateHunterV7DecisionLivePriceTiming performs U15 Spec #1 decision-time
// re-verification against the live market price after the LLM approves an open
// and before execution (market) or registration (conditional).
func (at *AutoTrader) validateHunterV7DecisionLivePriceTiming(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision, side string, isConditional bool) (string, error) {
	if decision == nil || !at.isHunterV7Strategy() {
		return "", nil
	}
	if side != "long" && side != "short" {
		return "", nil
	}
	setup := ""
	if candidate != nil {
		setup = candidate.V7SetupType
	}

	livePrice, source, liveOK := at.resolveHunterV7LiveTimingPrice(ctx, candidate, decision.Symbol, side)
	if !liveOK {
		if isConditional {
			// Constraint: when live market price cannot be obtained, conditional
			// orders follow existing rules (U12 F5 still fails closed in
			// validateHunterV7LLMTrigger; #162/U9/U11 follow existing checks).
			return "", nil
		}
		if (at != nil && at.trader != nil) || hunterV7HasTimingGeometry(candidate, decision) {
			return store.V7BlockedReasonLivePriceTimingStale, fmt.Errorf(
				"❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): live market price unavailable (%s); refusing to open on stale/closed-bar geometry",
				setup, decision.Symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingStale, source)
		}
		return "", nil
	}

	// 1. Shape not invalidated by live price (tighter invalidation/stop on
	//    either side; target breach also checked for direct market opens).
	if err := hunterV7CheckLivePriceInvalidation(candidate, decision, side, livePrice, !isConditional); err != nil {
		return store.V7BlockedReasonLivePriceTimingInvalidated, err
	}
	if isConditional {
		return "", nil
	}

	// 2. Live price inside U10 effective entry band (when candidate defines a
	//    non-degenerate entry zone).
	if candidate != nil && kernel.HunterV7CandidateHasNonDegenerateEntryZone(*candidate) {
		if !kernel.HunterV7CandidateInsideEntryZone(*candidate, livePrice) {
			return store.V7BlockedReasonLivePriceTimingStale, fmt.Errorf(
				"❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): live price %.8f is outside U10 effective entry band around [%.8f, %.8f]",
				setup, decision.Symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingStale, livePrice, candidate.V7EntryZone.Lower, candidate.V7EntryZone.Upper)
		}
	}

	// 3. Live price drift vs reference price <= configured drift cap (0.5% default).
	if maxDriftPct := at.decisionMaxEntryPriceDeviationPct(decision); maxDriftPct > 0 {
		refPrice := decisionDriftReferencePrice(decision, decision.Price)
		if hunterV7FinitePositiveFloat(refPrice) {
			driftPct := math.Abs(livePrice-refPrice) / refPrice * 100
			if driftPct > maxDriftPct {
				return store.V7BlockedReasonLivePriceTimingStale, fmt.Errorf(
					"❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): live price %.8f drifted %.3f%% from reference %.8f (max %.3f%%)",
					setup, decision.Symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingStale, livePrice, driftPct, refPrice, maxDriftPct)
			}
		}
	}

	// 4. Live-price RR (with TP capped to strategy/candidate max TP move) >= floor.
	minRR := at.decisionMinRiskRewardRatio(decision)
	if minRR > 0 && hunterV7FinitePositiveFloat(decision.StopLoss) && hunterV7FinitePositiveFloat(decision.TakeProfit) {
		effTP := decision.TakeProfit
		if maxTPPct := at.decisionMaxTakeProfitPriceMovePct(decision); maxTPPct > 0 {
			maxMove := livePrice * maxTPPct / 100
			switch side {
			case "long":
				if capTP := livePrice + maxMove; effTP > capTP {
					effTP = capTP
				}
			case "short":
				if capTP := livePrice - maxMove; effTP < capTP {
					effTP = capTP
				}
			}
		}
		var riskDist, rewardDist float64
		if side == "long" {
			riskDist = livePrice - decision.StopLoss
			rewardDist = effTP - livePrice
		} else {
			riskDist = decision.StopLoss - livePrice
			rewardDist = livePrice - effTP
		}
		if riskDist <= 0 || rewardDist <= 0 {
			return store.V7BlockedReasonLivePriceTimingInvalidated, fmt.Errorf(
				"❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): non-positive live risk/reward at %.8f (sl=%.8f, tp=%.8f)",
				setup, decision.Symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingInvalidated, livePrice, decision.StopLoss, effTP)
		}
		liveRR := rewardDist / riskDist
		if liveRR < minRR {
			return store.V7BlockedReasonLivePriceTimingStale, fmt.Errorf(
				"❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): live-price RR %.2f at %.8f below minimum %.2f (sl=%.8f, capped_tp=%.8f)",
				setup, decision.Symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingStale, liveRR, livePrice, minRR, decision.StopLoss, effTP)
		}
	}

	return "", nil
}

// validateHunterV7FireTimeLivePriceTiming enforces fire-time consistency across
// both market and conditional order paths on the live orderbook quote inside
// validateHunterV7LiveOpenGuard (U15 Spec #4):
//   - Tighter invalidation/stop must not be breached by the live orderbook quote.
//   - Non-pullback opens (market and close-through conditional fires) with a
//     non-degenerate entry zone must stay inside the U10 effective entry band
//     even when V7RequiredConfirms omits "live_price_in_entry_zone". (Pullback
//     conditional fires already enforce the stricter original [Lower, Upper]
//     zone in validateHunterV7EntryZone per U11 F2 / U12b F7.)
func validateHunterV7FireTimeLivePriceTiming(candidate *kernel.CandidateCoin, decision *kernel.Decision, side string, livePrice float64) error {
	if candidate == nil || decision == nil || !hunterV7FinitePositiveFloat(livePrice) {
		return nil
	}
	if err := hunterV7CheckLivePriceInvalidation(candidate, decision, side, livePrice, true); err != nil {
		return err
	}
	isPullbackFire := candidate.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback ||
		decision.HunterV7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback ||
		candidate.V7ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional ||
		decision.HunterV7ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional
	if !candidate.V7ConditionalEntry && !isPullbackFire && kernel.HunterV7CandidateHasNonDegenerateEntryZone(*candidate) {
		if !kernel.HunterV7CandidateInsideEntryZone(*candidate, livePrice) {
			return fmt.Errorf("❌ [HUNTER V7 LIVE TIMING] %s %s %s blocked (%s): fire-time live price %.8f is outside U10 effective entry band around [%.8f, %.8f]",
				candidate.V7SetupType, decision.Symbol, strings.ToUpper(side), store.V7BlockedReasonLivePriceTimingStale, livePrice, candidate.V7EntryZone.Lower, candidate.V7EntryZone.Upper)
		}
	}
	return nil
}
