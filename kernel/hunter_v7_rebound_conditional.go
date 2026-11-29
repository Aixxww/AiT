package kernel

import (
	"strings"

	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// HunterV7AltLadderShortReboundConditionalReason is the REVIEWABLE tier reason
// for a native alt_ladder_breakdown_short candidate whose ONLY disqualifier is
// rebound_pending when v7_conditional_entry.enabled is true (U11 / P1-1).
const HunterV7AltLadderShortReboundConditionalReason = "alt_ladder_short_rebound_conditional"

// hunterV7AltLadderReboundDerivedTrigger derives the pullback conditional
// trigger price for a native ladder rebound candidate via U10's shared
// V7DeriveContinuationTriggerPrice (raw zone edge nearest the overshoot).
func hunterV7AltLadderReboundDerivedTrigger(coin CandidateCoin) (float64, bool) {
	return local.V7DeriveContinuationTriggerPrice(
		coin.V7EntryZone,
		local.V7Direction(strings.ToUpper(strings.TrimSpace(coin.Direction))),
		local.V7SetupType(coin.V7SetupType),
		HunterV7CandidateATR15m(coin),
	)
}

// hunterV7AltLadderShortReboundMissingMatch (F6) detects the rebound_pending
// missing-confirmation state order-insensitively across MissingReview so real
// altLadderBreakdownShortModule.ExplainScore ordering
// (live_price_in_entry_zone before 5m_or_15m_close_below_trigger) reaches
// rebound_pending identically to the reverse order.
func hunterV7AltLadderShortReboundMissingMatch(coin CandidateCoin, waitReason string) bool {
	switch waitReason {
	case "confirmation_missing_no_new_high_after_rejection":
		return true
	case "confirmation_missing_5m_or_15m_close_below_trigger":
		return !hunterV7ConfirmationPassed(coin, "no_new_high_after_rejection")
	case "confirmation_missing_live_price_in_entry_zone":
		if coin.V7ConfirmSummary != nil && len(coin.V7ConfirmSummary.MissingHard) > 0 {
			return false
		}
		missing := hunterV7MissingRequiredConfirmations(coin)
		hasReboundConfirm := false
		for _, code := range missing {
			switch code {
			case "no_new_high_after_rejection":
				hasReboundConfirm = true
			case "5m_or_15m_close_below_trigger":
				if !hunterV7ConfirmationPassed(coin, "no_new_high_after_rejection") {
					hasReboundConfirm = true
				}
			case "live_price_in_entry_zone":
				// Expected co-missing code on breakout-side overshoot.
			default:
				return false
			}
		}
		return hasReboundConfirm
	default:
		return false
	}
}

// hunterV7ShortHasOvershootBelowLower (F4) verifies that a SHORT rebound
// candidate actually overshot below entry-zone Lower (either current last
// price < Lower, or a recorded overshoot in 5m/15m closed-bar summaries). A
// candidate that has only ever sat inside [Lower, Upper] with no overshoot is
// not a rebound candidate.
func hunterV7ShortHasOvershootBelowLower(coin CandidateCoin, lower, lastPrice float64) bool {
	if lower <= 0 {
		return false
	}
	if lastPrice > 0 && lastPrice < lower {
		return true
	}
	checkTFMap := func(tfs map[string]local.V7ExecutionTimeframeSummary) bool {
		for _, name := range []string{"5m", "15m"} {
			tf, ok := tfs[name]
			if !ok {
				continue
			}
			if (tf.RecentLow3 > 0 && tf.RecentLow3 < lower) ||
				(tf.LastLow > 0 && tf.LastLow < lower) ||
				(tf.LastClose > 0 && tf.LastClose < lower) {
				return true
			}
		}
		return false
	}
	if checkTFMap(coin.V7ConfirmTimeframes) {
		return true
	}
	if coin.V7ExecutionContext != nil && checkTFMap(coin.V7ExecutionContext.Timeframes) {
		return true
	}
	return false
}

// hunterV7AltLadderReboundConditionalPromotion (U11 / P1-1, F4, F6) promotes a
// native ladder candidate whose ONLY disqualifier is rebound_pending to
// REVIEWABLE conditional entry when v7_conditional_entry.enabled is true.
// Promotion runs strictly at scan-time assembly (allowAssemblyReboundPromotion);
// prompt-final re-tiering may only re-validate an already-assembled rebound
// candidate (retainAssemblyReboundConditional), and runtime classifiers never
// promote. Candidates with missing/zero live price, no overshoot below Lower,
// any additional blocker, wait-only risk combos, or disabled switch fail closed.
func hunterV7AltLadderReboundConditionalPromotion(coin CandidateCoin, waitReason string, geometry HunterV7ExecutionGeometry) (bool, string) {
	if !geometry.ConditionalEntryEnabled {
		return false, ""
	}
	alreadyAssembledPullback := geometry.retainAssemblyReboundConditional &&
		coin.V7ConditionalEntry &&
		coin.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback
	if !geometry.allowAssemblyReboundPromotion && !alreadyAssembledPullback {
		return false, ""
	}
	if coin.v7AssumeMissingDataPasses || coin.v7AssumeConfirmationsPass {
		return false, ""
	}
	if coin.V7Stack == local.V7StackT2 || coin.V7SetupType != "alt_ladder_breakdown_short" || !strings.EqualFold(coin.Direction, "SHORT") {
		return false, ""
	}
	if hunterV7TakerDataMissing(coin) || coin.V7LiquidityScore <= 0 {
		return false, ""
	}
	if coin.V7ClassAdmission == store.V7AdmissionShadowOnly {
		return false, ""
	}
	if containsStringValue(coin.V7RiskTags, local.V7CorrelationFloorContextTag) ||
		containsStringValue(coin.V7RiskTags, "alt_ladder_late_short_risk") {
		return false, ""
	}
	if len(hunterV7HardBlockEntries(coin)) > 0 {
		return false, ""
	}
	// F4: trader-level hard wait-only risk combos (validateHunterV7RiskTagCombosOnly)
	// must block promotion at assembly too.
	if containsStringValue(coin.V7RiskTags, "high_volatility") &&
		(containsStringValue(coin.V7RiskTags, "execution_stop_tightened") || strings.EqualFold(coin.V7Confidence, "C")) {
		return false, ""
	}
	if containsStringValue(coin.V7RiskTags, "stale_data_risk") && !containsStringValue(coin.V7ReasonCodes, "fresh_micro_confirmed") {
		return false, ""
	}
	if tier, _ := hunterV7HTFTierCap(coin, "REVIEWABLE", HunterV7AltLadderShortReboundConditionalReason); tier != "REVIEWABLE" {
		return false, ""
	}
	trig, ok := hunterV7AltLadderReboundDerivedTrigger(coin)
	if !ok || trig <= 0 {
		return false, ""
	}
	if coin.V7Invalidation.Price <= 0 || coin.V7Invalidation.Price <= trig {
		return false, ""
	}
	lower, upper := coin.V7EntryZone.Lower, coin.V7EntryZone.Upper
	if lower > upper {
		lower, upper = upper, lower
	}
	// F4: missing/zero live price fails CLOSED.
	if coin.V7PriceContext == nil || coin.V7PriceContext.Last <= 0 {
		return false, ""
	}
	lastPrice := coin.V7PriceContext.Last
	if lastPrice >= coin.V7Invalidation.Price || lastPrice > upper {
		return false, ""
	}
	// F4: require evidence of actual overshoot below Lower for SHORT rebound.
	if !alreadyAssembledPullback && !hunterV7ShortHasOvershootBelowLower(coin, lower, lastPrice) {
		return false, ""
	}
	if coin.V7ConfirmSummary == nil || !coin.V7ConfirmSummary.PassedHard || len(coin.V7ConfirmSummary.MissingHard) > 0 {
		return false, ""
	}
	missing := hunterV7MissingRequiredConfirmations(coin)
	if len(missing) == 0 {
		return false, ""
	}
	hasReboundCore := false
	for _, code := range missing {
		switch code {
		case "5m_or_15m_close_below_trigger", "no_new_high_after_rejection":
			hasReboundCore = true
		case "live_price_in_entry_zone":
			// Only allowed when price overshot on the breakout side (below Lower),
			// never on the stop side (above Upper).
			if !(lastPrice < lower) {
				return false, ""
			}
		default:
			return false, ""
		}
	}
	if !hasReboundCore {
		return false, ""
	}
	optimistic := coin
	optimistic.v7AssumeConfirmationsPass = true
	optimistic.V7RRReferencePrice = trig
	optimistic.V7ConfirmSummary = hunterV7ProbeConfirmSummaryCodes(coin.V7ConfirmSummary, missing)
	optimistic.V7Readiness = hunterV7ProbeReadinessCodes(coin, missing)
	if rr, floor, ok := hunterV7BackendCappedRR(optimistic, geometry); !ok || rr < floor {
		return false, ""
	}
	if tier, _ := hunterV7TierRulesEval(optimistic, geometry); tier != "EXECUTABLE" && tier != "REVIEWABLE" {
		return false, ""
	}
	return true, HunterV7AltLadderShortReboundConditionalReason
}

func hunterV7ProbeConfirmSummaryCodes(summary *local.V7ConfirmationSummary, codes []string) *local.V7ConfirmationSummary {
	probe := summary
	for _, code := range codes {
		probe = hunterV7ProbeConfirmSummary(probe, code)
	}
	return probe
}

func hunterV7ProbeReadinessCodes(coin CandidateCoin, codes []string) *local.V7ExecutionReadiness {
	probeCoin := coin
	for _, code := range codes {
		probeCoin.V7Readiness = hunterV7ProbeReadiness(probeCoin, code)
	}
	return probeCoin.V7Readiness
}

// hunterV7StampLadderReboundConditionalAtAssembly (F5) stamps conditional
// metadata strictly at scan-time assembly for U11 native ladder rebound
// candidates when v7_conditional_entry.enabled is true. Pre-existing #162/T2
// stamping stays untouched in AssembleHunterV7CandidateCoins (HEAD semantics).
func hunterV7StampLadderReboundConditionalAtAssembly(cc *CandidateCoin, geometry HunterV7ExecutionGeometry) {
	if cc == nil || !geometry.ConditionalEntryEnabled || cc.V7Stack == local.V7StackT2 {
		return
	}
	if cc.V7ExecutionTier == "REVIEWABLE" && cc.V7TierReason == HunterV7AltLadderShortReboundConditionalReason {
		if trig, ok := hunterV7AltLadderReboundDerivedTrigger(*cc); ok {
			cc.V7ConditionalEntry = true
			cc.V7ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
			cc.V7TriggerPrice = trig
			cc.V7RRReferencePrice = trig
		}
	}
}

// hunterV7SyncLadderReboundConditionalStamp (F5) clears stale U11 ladder
// rebound conditional metadata during prompt-final re-tiering if live refresh
// resolved or demoted the candidate. It is strictly scoped to
// V7ConditionalSource == "ladder_rebound_pullback" and is 100% inert for T2
// (#162/U9) candidates and whenever v7_conditional_entry.enabled is false.
func hunterV7SyncLadderReboundConditionalStamp(cc *CandidateCoin, geometry HunterV7ExecutionGeometry) {
	if cc == nil || cc.V7Stack == local.V7StackT2 {
		return
	}
	if cc.V7ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback {
		return
	}
	if !geometry.ConditionalEntryEnabled ||
		cc.V7ExecutionTier != "REVIEWABLE" ||
		cc.V7TierReason != HunterV7AltLadderShortReboundConditionalReason {
		cc.V7ConditionalEntry = false
		cc.V7ConditionalSource = ""
		cc.V7TriggerPrice = 0
		cc.V7RRReferencePrice = 0
	}
}
