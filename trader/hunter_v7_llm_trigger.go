package trader

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// Unit U12 (P1-3): consumption wiring for an LLM-chosen conditional open on a
// non-stamped candidate (open_long / open_short carrying a syntactically valid
// trigger object).
//
// Invariants:
//   - Only the two named P1-3 sole-blocker situations are accepted:
//     (a) closed-bar confirmation has not occurred yet
//         (local.V7ConfirmIsClosedBarTrigger matching side);
//     (b) price is temporarily outside the entry zone / beyond the breakout edge
//         within tolerance (live_price_in_entry_zone or
//         5m_or_15m_pullback_rejection_confirmed).
//   - Every hard block (WATCH/REJECTED tier, wait_only/reject_only risk tags or
//     reason codes, HTF gate, signal contract, MissingHard, freshness/snapshot
//     budget, risk-tag combos, OI flush, whale flow, and any non-awaited
//     required confirmation) retains full veto power and blocks registration.
//   - trigger_price is validated against candidate geometry (derived via U10
//     V7DeriveContinuationTriggerPrice when empty/absent; wrong side or beyond
//     the band -> refused with V7BlockedReasonLLMTriggerInvalid).
//   - When v7_conditional_entry.enabled is false, the decision is NEVER
//     registered and NEVER market-opened (blocked with
//     V7BlockedReasonLLMTriggerConditionalDisabled).
//   - Registration goes through the existing registerHunterV7ConditionalEntryWithOptions
//     path (daily-loss breaker, validateOpenDecision at trigger, effective
//     Stage-C sizing, max_positions, pending margin reservation, tighter
//     invalidation, SQLite persistence, F9 kline pinning) and stamps the
//     distinct U12 shadow marker LifecycleEntrySourceLLMTriggerConditional.

type llmTriggerSituation string

const (
	llmTriggerSituationClosedBar llmTriggerSituation = "closed_bar_confirm"
	llmTriggerSituationEntryZone llmTriggerSituation = "entry_zone"
)

type resolvedLLMTrigger struct {
	situation    llmTriggerSituation
	code         string
	triggerPrice float64
	invalidation float64
	triggerMode  string
	expiresBars  int
	// U36': set when the F1 wrong-side check was resolved by clamping the
	// trigger onto the refreshed live price (deviation <= 0.1%).
	wrongSideClamped      bool
	wrongSideDeviationPct float64
}

// hunterV7WrongSideClampMaxDeviationPct bounds U36' stage 2: after a REST
// micro-refresh, a close-through trigger whose refreshed live price still
// sits on the wrong side by at most this percentage (same order as the U31
// band clamp) is registered with the trigger clamped onto the refreshed
// live price instead of being voided. Larger deviations stay refused.
const hunterV7WrongSideClampMaxDeviationPct = 0.1

// llmTriggerWrongSideError is the F1 wrong-side rejection. It carries the
// measured deviation so the registration caller can decide whether a REST
// micro-refresh revalidation (U36' stage 1) is warranted, and so audits can
// accumulate wrong_side_deviation_pct samples from the error text alone.
type llmTriggerWrongSideError struct {
	Side         string
	TriggerPrice float64
	LivePrice    float64
	DeviationPct float64
}

func (e *llmTriggerWrongSideError) Error() string {
	return fmt.Sprintf("trigger_price %.8f is on the wrong side of live price %.8f for %s close-through trigger (wrong_side_deviation_pct=%.4f%%)", e.TriggerPrice, e.LivePrice, e.Side, e.DeviationPct)
}

// hunterV7WrongSideDeviationPct measures how far past the trigger the live
// price sits, as a percentage of the trigger price.
func hunterV7WrongSideDeviationPct(triggerPrice, livePrice float64) float64 {
	if !(triggerPrice > 0) {
		return 0
	}
	return math.Abs(livePrice-triggerPrice) / triggerPrice * 100
}

const (
	// llmTriggerBaseBarDuration is the base bar duration (5m) for expires_in_bars
	// on P1-3 LLM triggers (all accepted P1-3 codes use 5m/15m or live semantics).
	llmTriggerBaseBarDuration = 5 * time.Minute
	// maxLLMTriggerExpiresInBars bounds expires_in_bars fail-closed well below
	// int64 duration multiplication overflow (F8c; 1440 * 5m = 5 days).
	maxLLMTriggerExpiresInBars = 1440
)

// llmTriggerLivePrice returns the real market price for trigger validation from
// the candidate's price context or the cycle's MarketDataMap. It NEVER falls
// back to the LLM-controlled decision.Price; callers must fail closed on 0 (F5).
func llmTriggerLivePrice(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision) float64 {
	if candidate != nil && candidate.V7PriceContext != nil {
		p := candidate.V7PriceContext.Last
		if p > 0 && !math.IsNaN(p) && !math.IsInf(p, 0) {
			return p
		}
	}
	if ctx != nil && decision != nil {
		if data := ctx.MarketDataMap[decision.Symbol]; data != nil {
			p := data.CurrentPrice
			if p > 0 && !math.IsNaN(p) && !math.IsInf(p, 0) {
				return p
			}
		}
	}
	return 0
}

// llmTriggerLivePriceInOvershootBand reports whether livePrice lies strictly on
// the breakout overshoot side of the raw entry zone AND within the U10
// effective entry tolerance band [effLower, effUpper]:
//   - SHORT: [effLower, rawLower)  where effLower = max(0, rawLower - 0.35*ATR15m)
//   - LONG:  (rawUpper, effUpper]  where effUpper = rawUpper + 0.35*ATR15m
//
// Non-continuation setups or missing ATR15m fail closed (eff == raw, empty overshoot band).
func llmTriggerLivePriceInOvershootBand(candidate *kernel.CandidateCoin, side string, livePrice float64) bool {
	if candidate == nil || !(livePrice > 0) || math.IsNaN(livePrice) || math.IsInf(livePrice, 0) {
		return false
	}
	zone := candidate.V7EntryZone
	if !(zone.Lower > 0 && zone.Upper > 0) || math.IsNaN(zone.Lower) || math.IsInf(zone.Lower, 0) || math.IsNaN(zone.Upper) || math.IsInf(zone.Upper, 0) {
		return false
	}
	rawLower, rawUpper := zone.Lower, zone.Upper
	if rawLower > rawUpper {
		rawLower, rawUpper = rawUpper, rawLower
	}
	dir := local.V7DirLong
	if side == "short" {
		dir = local.V7DirShort
	}
	setup := local.V7SetupType(candidate.V7SetupType)
	atr15m := kernel.HunterV7CandidateATR15m(*candidate)
	effLower, effUpper, effOK := local.V7EffectiveEntryZone(zone, dir, setup, atr15m)
	if !effOK {
		return false
	}
	if side == "short" {
		return livePrice >= effLower && livePrice < rawLower
	}
	if side == "long" {
		return livePrice > rawUpper && livePrice <= effUpper
	}
	return false
}

// hunterV7PullbackModeConfirmCode is the single shared set of confirmation
// codes (aside from live_price_in_entry_zone, which carries its own overshoot /
// fire-time original-zone predicate) that pullback-rejection mode defers at
// registration and settles at fire time on a closed 5m/15m pullback rejection
// bar (F4). Keeping registration and fire-time settlement on this one helper
// guarantees they cannot drift out of sync.
func hunterV7PullbackModeConfirmCode(side, code string) bool {
	switch code {
	case local.V7ConfirmPullbackRejection:
		return side == "short" || side == "long"
	case "5m_or_15m_close_below_trigger", "no_new_high_after_rejection":
		return side == "short"
	case "5m_or_15m_close_above_trigger", "5m_or_15m_close_above_entry_zone", "no_new_low_after_reclaim":
		return side == "long"
	case "5m_or_15m_close_through_breakout_level":
		return side == "short" || side == "long"
	default:
		return false
	}
}

// validateHunterV7LLMTrigger validates that decision.Trigger matches one of the
// two named P1-3 situations and that trigger_price and livePrice are
// geometrically valid against the candidate's zone/band and stop/target sides.
//
// Outer tolerance bound for Situation (b) (F3): the U10 effective entry band
// [effLower, effUpper] from local.V7EffectiveEntryZone(zone, dir, setup, atr15m):
//   - Continuation SHORT: [max(0, rawLower - 0.35*ATR15m), rawUpper]
//   - Continuation LONG:  [rawLower, rawUpper + 0.35*ATR15m]
//   - Non-continuation or missing ATR15m: [rawLower, rawUpper] (fail-closed)
func validateHunterV7LLMTrigger(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision, side string) (resolvedLLMTrigger, error) {
	return validateHunterV7LLMTriggerAtPrice(ctx, candidate, decision, side, 0, false)
}

// validateHunterV7LLMTriggerAtPrice is validateHunterV7LLMTrigger with an
// optional live-price override obtained from a REST micro-refresh (U36'
// stage 1). When refreshed is true, an F1 wrong-side miss no larger than
// hunterV7WrongSideClampMaxDeviationPct is resolved by clamping the trigger
// onto the refreshed live price (stage 2) instead of refusing; the
// confirmation semantics of the registered entry are unchanged (a
// confirmation-coded entry still needs its closed confirmation bar through
// the clamped trigger). Without refreshed, any wrong-side miss refuses with
// a *llmTriggerWrongSideError carrying the measured deviation.
func validateHunterV7LLMTriggerAtPrice(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision, side string, livePriceOverride float64, refreshed bool) (resolvedLLMTrigger, error) {
	if candidate == nil || decision == nil || decision.Trigger == nil {
		return resolvedLLMTrigger{}, fmt.Errorf("missing trigger object")
	}
	tr := decision.Trigger
	if tr.ExpiresInBars < 0 {
		return resolvedLLMTrigger{}, fmt.Errorf("negative trigger.expires_in_bars %d", tr.ExpiresInBars)
	}
	if tr.ExpiresInBars > maxLLMTriggerExpiresInBars {
		return resolvedLLMTrigger{}, fmt.Errorf("trigger.expires_in_bars %d exceeds maximum allowed %d", tr.ExpiresInBars, maxLLMTriggerExpiresInBars)
	}
	if act := strings.TrimSpace(tr.ActionIfTriggered); act != "" && !strings.EqualFold(act, decision.Action) {
		return resolvedLLMTrigger{}, fmt.Errorf("trigger.action_if_triggered %q conflicts with decision action %q", act, decision.Action)
	}

	code := strings.TrimSpace(tr.RequiredClose)
	var situation llmTriggerSituation
	switch {
	case local.V7ConfirmIsClosedBarTrigger(code) && hunterV7ClosedBarTriggerMatchesSide(code, side):
		situation = llmTriggerSituationClosedBar
	case code == "live_price_in_entry_zone" || code == local.V7ConfirmPullbackRejection:
		situation = llmTriggerSituationEntryZone
	default:
		return resolvedLLMTrigger{}, fmt.Errorf("trigger.required_close %q does not match an allowed %s conditional confirmation/zone code", code, side)
	}

	zone := candidate.V7EntryZone
	if !(zone.Lower > 0 && zone.Upper > 0) || math.IsNaN(zone.Lower) || math.IsInf(zone.Lower, 0) || math.IsNaN(zone.Upper) || math.IsInf(zone.Upper, 0) {
		return resolvedLLMTrigger{}, fmt.Errorf("candidate has no valid entry zone for conditional trigger validation")
	}
	rawLower, rawUpper := zone.Lower, zone.Upper
	if rawLower > rawUpper {
		rawLower, rawUpper = rawUpper, rawLower
	}

	dir := local.V7DirLong
	if side == "short" {
		dir = local.V7DirShort
	}
	setup := local.V7SetupType(candidate.V7SetupType)
	atr15m := kernel.HunterV7CandidateATR15m(*candidate)
	effLower, effUpper, effOK := local.V7EffectiveEntryZone(zone, dir, setup, atr15m)
	if !effOK {
		return resolvedLLMTrigger{}, fmt.Errorf("cannot compute candidate effective entry band")
	}

	// F5: fail closed when no real market livePrice is available (never fall
	// back to LLM-controlled decision.Price or skip checks on 0).
	livePrice := llmTriggerLivePrice(ctx, candidate, decision)
	if livePriceOverride > 0 && !math.IsNaN(livePriceOverride) && !math.IsInf(livePriceOverride, 0) {
		livePrice = livePriceOverride
	}
	if !(livePrice > 0) {
		return resolvedLLMTrigger{}, fmt.Errorf("missing live market price for conditional trigger validation")
	}

	triggerMode := ""
	if situation == llmTriggerSituationEntryZone {
		// F3: reject stop-side breach of the entry zone (SHORT above rawUpper,
		// LONG below rawLower).
		if (side == "short" && livePrice > rawUpper) || (side == "long" && livePrice < rawLower) {
			return resolvedLLMTrigger{}, fmt.Errorf("live price %.8f is on the stop side of entry zone [%.8f, %.8f] for %s", livePrice, rawLower, rawUpper, side)
		}
		// F3: reject livePrice outside the U10 effective entry band outer bound.
		if livePrice < effLower || livePrice > effUpper {
			return resolvedLLMTrigger{}, fmt.Errorf("live price %.8f is outside U10 tolerance band [%.8f, %.8f]", livePrice, effLower, effUpper)
		}
		overshot := (side == "short" && livePrice < rawLower) || (side == "long" && livePrice > rawUpper)
		if code == local.V7ConfirmPullbackRejection {
			// F3: 5m_or_15m_pullback_rejection_confirmed requires actual
			// breakout-side overshoot beyond the raw zone edge.
			if !overshot {
				return resolvedLLMTrigger{}, fmt.Errorf("pullback rejection trigger requires breakout-side overshoot beyond entry zone [%.8f, %.8f] for %s, got live price %.8f", rawLower, rawUpper, side, livePrice)
			}
			triggerMode = store.V7ConditionalModePullbackRejection
		} else if code == "live_price_in_entry_zone" && overshot {
			// When price has already overshot past the breakout edge within the
			// U10 tolerance band, waiting for zone re-entry must use the
			// closed-bar pullback-rejection monitor rather than 1m close-through.
			triggerMode = store.V7ConditionalModePullbackRejection
		}
	}

	triggerPrice := tr.TriggerPrice
	if math.IsNaN(triggerPrice) || math.IsInf(triggerPrice, 0) {
		return resolvedLLMTrigger{}, fmt.Errorf("non-finite trigger.trigger_price")
	}
	if triggerPrice < 0 {
		return resolvedLLMTrigger{}, fmt.Errorf("negative trigger.trigger_price %.8f", triggerPrice)
	}
	if triggerPrice == 0 {
		if derived, ok := local.V7DeriveContinuationTriggerPrice(zone, dir, setup, atr15m); ok {
			triggerPrice = derived
		} else if candidate.V7TriggerPrice > 0 && !math.IsNaN(candidate.V7TriggerPrice) && !math.IsInf(candidate.V7TriggerPrice, 0) {
			triggerPrice = candidate.V7TriggerPrice
		} else {
			return resolvedLLMTrigger{}, fmt.Errorf("trigger.trigger_price is empty and U10 continuation trigger cannot be derived for %s", candidate.V7SetupType)
		}
	}

	// Band validation:
	//   - F1: Situation (a) closed-bar triggers validate strictly against the
	//     predicate's directional edge band (SHORT: [effLower, rawLower],
	//     LONG: [rawUpper, effUpper]), never interior zone prices.
	//   - Situation (b) (both pullback and close-through entry-zone triggers)
	//     must lie inside the original entry zone [rawLower, rawUpper].
	//   - U31: a trigger price that misses its band by at most 0.1% is
	//     clamped to the nearest band edge instead of voiding the order —
	//     the LLM derives the price from rounded figures and a hairline
	//     miss (observed live: 0.006% below the long band) carries no
	//     strategy information. Larger misses still reject.
	if situation == llmTriggerSituationClosedBar {
		if side == "short" {
			triggerPrice = clampTriggerPriceToBand(triggerPrice, effLower, rawLower)
			if triggerPrice < effLower || triggerPrice > rawLower {
				return resolvedLLMTrigger{}, fmt.Errorf("trigger_price %.8f is outside short closed-bar directional trigger band [%.8f, %.8f]", triggerPrice, effLower, rawLower)
			}
		} else {
			triggerPrice = clampTriggerPriceToBand(triggerPrice, rawUpper, effUpper)
			if triggerPrice < rawUpper || triggerPrice > effUpper {
				return resolvedLLMTrigger{}, fmt.Errorf("trigger_price %.8f is outside long closed-bar directional trigger band [%.8f, %.8f]", triggerPrice, rawUpper, effUpper)
			}
		}
	} else {
		triggerPrice = clampTriggerPriceToBand(triggerPrice, rawLower, rawUpper)
		if triggerPrice < rawLower || triggerPrice > rawUpper {
			return resolvedLLMTrigger{}, fmt.Errorf("trigger_price %.8f is outside original entry zone [%.8f, %.8f]", triggerPrice, rawLower, rawUpper)
		}
	}

	// F1: wrong-side-of-livePrice validation applies to ALL close-through
	// triggers (both Situation (a) closed-bar codes and Situation (b)
	// close-through live_price_in_entry_zone): livePrice must be on the
	// approaching side so a 1m close cannot fire immediately on the wrong side.
	// U36': on a refreshed live price, a miss within
	// hunterV7WrongSideClampMaxDeviationPct is clamped onto the live price
	// instead of refused (the snapshot price can lag the market by more than
	// the miss itself; observed live: 0.02%). The invalidation / take-profit
	// geometry checks below still run against the clamped trigger.
	wrongSideClamped := false
	wrongSideDeviationPct := 0.0
	if triggerMode == "" {
		if (side == "short" && livePrice < triggerPrice) || (side == "long" && livePrice > triggerPrice) {
			devPct := hunterV7WrongSideDeviationPct(triggerPrice, livePrice)
			if refreshed && devPct <= hunterV7WrongSideClampMaxDeviationPct {
				triggerPrice = livePrice
				wrongSideClamped = true
				wrongSideDeviationPct = devPct
			} else {
				return resolvedLLMTrigger{}, &llmTriggerWrongSideError{Side: side, TriggerPrice: triggerPrice, LivePrice: livePrice, DeviationPct: devPct}
			}
		}
	}

	// Wrong-side validation against invalidation / stop_loss (U9b tighter stop)
	// on BOTH triggerPrice and livePrice (F3), plus take_profit on triggerPrice.
	geomInval := decision.HunterV7InvalidationPrice
	if geomInval <= 0 && candidate.V7Invalidation.Price > 0 {
		geomInval = candidate.V7Invalidation.Price
	}
	inval, ok := hunterV7TighterInvalidation(side, triggerPrice, geomInval, decision.StopLoss)
	if !ok {
		return resolvedLLMTrigger{}, fmt.Errorf("trigger_price %.8f is on the wrong side of invalidation/stop_loss (geom=%.8f, sl=%.8f)", triggerPrice, geomInval, decision.StopLoss)
	}
	if (side == "short" && livePrice >= inval) || (side == "long" && livePrice <= inval) {
		return resolvedLLMTrigger{}, fmt.Errorf("live price %.8f has already crossed invalidation/stop_loss %.8f (geom=%.8f, sl=%.8f)", livePrice, inval, geomInval, decision.StopLoss)
	}
	if decision.TakeProfit > 0 {
		if (side == "long" && decision.TakeProfit <= triggerPrice) || (side == "short" && decision.TakeProfit >= triggerPrice) {
			return resolvedLLMTrigger{}, fmt.Errorf("trigger_price %.8f is on the wrong side of take_profit %.8f", triggerPrice, decision.TakeProfit)
		}
	}

	return resolvedLLMTrigger{
		situation:             situation,
		code:                  code,
		triggerPrice:          triggerPrice,
		invalidation:          inval,
		triggerMode:           triggerMode,
		expiresBars:           tr.ExpiresInBars,
		wrongSideClamped:      wrongSideClamped,
		wrongSideDeviationPct: wrongSideDeviationPct,
	}, nil
}

// evaluateHunterV7LLMTriggerHardBlocks enforces all hard blocks and non-trigger
// Stage-A/B/C veto checks before a U12 LLM-trigger open can be considered for
// conditional registration.
func (at *AutoTrader) evaluateHunterV7LLMTriggerHardBlocks(ctx *kernel.Context, decision *kernel.Decision, side string) (*kernel.CandidateCoin, error) {
	if decision.Action == "open_short" && hunterV7MMSSqueezeShortBanActive(ctx, decision.Symbol) {
		return nil, fmt.Errorf("❌ [HUNTER V7 GUARD] %s SHORT blocked: MMS squeeze-engine short ban active", decision.Symbol)
	}
	candidate := hunterV7CandidateForDecision(ctx, decision)
	if candidate == nil {
		if strings.TrimSpace(decision.SelectedHunterV7SignalID) != "" {
			return nil, fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected_hunter_v7_signal_id %q does not match any current candidate (signal_contract_mismatch)",
				decision.Symbol, decision.SelectedHunterV7SignalID)
		}
		return nil, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: symbol/direction is not in this cycle's candidate set (outside_candidate_set)",
			decision.Symbol, decision.Action)
	}
	if !strings.EqualFold(market.Normalize(candidate.Symbol), market.Normalize(decision.Symbol)) {
		return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected_hunter_v7_signal_id %q belongs to %s (signal_contract_mismatch)",
			decision.Symbol, decision.SelectedHunterV7SignalID, candidate.Symbol)
	}
	if candidate.V7SetupType == "" {
		return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: candidate carries no Hunter v7 setup (outside_candidate_set)",
			decision.Symbol, decision.Action)
	}
	// F6 defense-in-depth: a stamped #162/U11 conditional candidate must never
	// be intercepted onto the U12 LLM-trigger path.
	if candidate.V7ConditionalEntry {
		return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: stamped conditional candidate (%s) requires hydrated conditional decision (signal_contract_mismatch)",
			candidate.V7SetupType, decision.Symbol, candidate.V7ConditionalSource)
	}
	if strings.EqualFold(candidate.V7ExecutionTier, "WATCH") || strings.EqualFold(candidate.V7ExecutionTier, "REJECTED") {
		return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: execution_tier=%s (%s)",
			candidate.V7SetupType, decision.Symbol, candidate.V7ExecutionTier, candidate.V7TierReason)
	}
	// Enforce wait_only / reject_only across BOTH risk_tags and reason_codes
	// (matching execution_contract.hard_blocks).
	for _, tag := range append(append([]string{}, candidate.V7ReasonCodes...), candidate.V7RiskTags...) {
		action, ok := local.HunterV7TagLLMAction(tag)
		if !ok {
			continue
		}
		if action == local.V7TagActionWaitOnly || action == local.V7TagActionRejectOnly {
			return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: hard_block tag %s is %s",
				candidate.V7SetupType, decision.Symbol, tag, action)
		}
	}
	switch kernel.HunterV7HTFGate(*candidate) {
	case store.V7HTFFamilyTrend:
		return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: trend-family setup against the candidate's 1h/4h direction (htf_against_trend_family)",
			candidate.V7SetupType, decision.Symbol)
	case store.V7HTFFamilyCounterTrend:
		if decision.Confidence < store.V7CounterTrendMinConfidence {
			return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: confidence %d below the counter-trend floor %d against the candidate's 1h/4h direction (htf_against_counter_trend)",
				candidate.V7SetupType, decision.Symbol, decision.Confidence, store.V7CounterTrendMinConfidence)
		}
	}
	backfillHunterV7SignalID(ctx, candidate, decision) // U40
	if err := validateHunterV7DecisionSignalContract(candidate, decision); err != nil {
		return candidate, err
	}
	if err := validateHunterV7DecisionReasoningDirection(decision); err != nil {
		return candidate, err
	}
	if containsStringValue(candidate.V7RiskTags, "stale_data_risk") && !containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") {
		price := llmTriggerLivePrice(ctx, candidate, decision)
		if !(price > 0) {
			return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: missing live market price for stale_data_risk micro-refresh",
				candidate.V7SetupType, decision.Symbol)
		}
		evidence, err := at.collectHunterV7RefreshEvidence(ctx, decision, side, price, decision.Price)
		if err != nil {
			return candidate, err
		}
		evidence.applyTo(candidate)
	}
	if err := validateHunterV7SignalFreshness(candidate, decision); err != nil {
		return candidate, err
	}
	if err := at.validateHunterV7SnapshotBudget(candidate, decision); err != nil {
		return candidate, err
	}
	if err := validateHunterV7RiskTagCombosOnly(candidate, decision); err != nil {
		return candidate, err
	}
	if guard := at.setupGuardForSetup(candidate.V7SetupType); guard != nil && guard.RequireOIFlush {
		if hunterV7FundingReversalOIState(candidate) == "building" {
			return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: OI is still building; wait for OI flush or failed rebuild", candidate.V7SetupType, decision.Symbol)
		}
	}
	if candidate.V7ConfirmSummary != nil && (!candidate.V7ConfirmSummary.PassedHard || len(candidate.V7ConfirmSummary.MissingHard) > 0) {
		code := "hard_confirmation_failed"
		if len(candidate.V7ConfirmSummary.MissingHard) > 0 {
			code = candidate.V7ConfirmSummary.MissingHard[0].Code
		}
		return candidate, fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: hard confirmation %s failed (confirmation_missing)",
			candidate.V7SetupType, decision.Symbol, code)
	}
	return candidate, nil
}

func llmTriggerDefersConfirm(candidate *kernel.CandidateCoin, res resolvedLLMTrigger, side, code string, livePrice float64) bool {
	// F3: never waive live_price_in_entry_zone unconditionally. It is deferred
	// only in Situation (b) when livePrice is genuinely in the breakout-side
	// overshoot band within U10 tolerance (pullback mode), or already inside
	// the original entry zone (close-through mode).
	if code == "live_price_in_entry_zone" {
		if res.situation != llmTriggerSituationEntryZone {
			return false
		}
		if res.triggerMode == store.V7ConditionalModePullbackRejection {
			return llmTriggerLivePriceInOvershootBand(candidate, side, livePrice)
		}
		return res.code == "live_price_in_entry_zone" && candidate != nil &&
			hunterV7PriceInsideOriginalEntryZone(candidate.V7EntryZone, livePrice)
	}
	// F4: pullback mode defers strictly the shared set settled at fire time by
	// settledByPullback (hunterV7PullbackModeConfirmCode).
	if res.triggerMode == store.V7ConditionalModePullbackRejection {
		return hunterV7PullbackModeConfirmCode(side, code)
	}
	// Close-through Situation (a) defers only the single awaited closed-bar code.
	return res.situation == llmTriggerSituationClosedBar && code == res.code
}

// evaluateHunterV7LLMTriggerRemainingChecks enforces all non-awaited required
// confirmations and zone/whale guards after trigger geometry is resolved.
func (at *AutoTrader) evaluateHunterV7LLMTriggerRemainingChecks(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision, side string, res resolvedLLMTrigger) error {
	if err := validateHunterV7WhaleFlowGuard(candidate, decision, res.triggerPrice); err != nil {
		return err
	}
	livePrice := llmTriggerLivePrice(ctx, candidate, decision)
	if !(livePrice > 0) {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: missing live market price for conditional trigger guard checks",
			candidate.V7SetupType, decision.Symbol)
	}
	if machine := local.V7MachineConfirms(candidate.V7RequiredConfirms); len(machine) > 0 {
		required := make(map[string]struct{}, len(machine))
		for _, code := range machine {
			required[code] = struct{}{}
		}
		summary := candidate.V7ConfirmSummary
		if summary == nil {
			for code := range required {
				if llmTriggerDefersConfirm(candidate, res, side, code, livePrice) {
					continue
				}
				if hunterV7ReviewableConfirmationSatisfiedByRefreshAtPrice(candidate, code, livePrice) {
					continue
				}
				return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmation %s cannot be machine-verified (confirmation_missing)",
					candidate.V7SetupType, decision.Symbol, code)
			}
		} else {
			for _, check := range summary.MissingHard {
				if _, ok := required[check.Code]; ok {
					return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmation %s failed (confirmation_missing)",
						candidate.V7SetupType, decision.Symbol, check.Code)
				}
			}
			for _, check := range summary.MissingReview {
				if _, ok := required[check.Code]; !ok {
					continue
				}
				if llmTriggerDefersConfirm(candidate, res, side, check.Code, livePrice) {
					continue
				}
				if hunterV7ReviewableConfirmationSatisfiedByRefreshAtPrice(candidate, check.Code, livePrice) {
					continue
				}
				return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmation %s failed (confirmation_missing)",
					candidate.V7SetupType, decision.Symbol, check.Code)
			}
			for _, check := range summary.ContextChecks {
				if check.Passed {
					continue
				}
				if _, ok := required[check.Code]; !ok {
					continue
				}
				if llmTriggerDefersConfirm(candidate, res, side, check.Code, livePrice) {
					continue
				}
				if hunterV7ReviewableConfirmationSatisfiedByRefreshAtPrice(candidate, check.Code, livePrice) {
					continue
				}
				return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmation %s is context-only/unverified (confirmation_missing)",
					candidate.V7SetupType, decision.Symbol, check.Code)
			}
		}
	}

	// Situation (a) (awaiting closed-bar confirmation) does NOT waive an
	// out-of-band entry zone on livePrice.
	if res.situation == llmTriggerSituationClosedBar {
		if err := validateHunterV7EntryZone(candidate, decision, livePrice); err != nil {
			return err
		}
	}
	// F5: enforce setup zone-position guard (MinZonePosShort / MaxZonePosLong)
	// in BOTH Situation (a) and Situation (b) against real livePrice (when not
	// in the continuation breakout band), and also against res.triggerPrice for
	// close-through Situation (b) entries where triggerPrice is inside the raw zone.
	if guard := at.setupGuardForSetup(candidate.V7SetupType); guard != nil {
		if !kernel.HunterV7CandidateInBreakoutBand(*candidate, livePrice) {
			if err := at.validateHunterV7SetupZonePosGuard(candidate, decision, guard, livePrice); err != nil {
				return err
			}
		}
		if res.situation == llmTriggerSituationEntryZone && res.triggerMode == "" && !kernel.HunterV7CandidateInBreakoutBand(*candidate, res.triggerPrice) {
			if err := at.validateHunterV7SetupZonePosGuard(candidate, decision, guard, res.triggerPrice); err != nil {
				return err
			}
		}
	}
	return nil
}

// revalidateLLMTriggerAfterRefresh implements U36' stage 1 for
// handleHunterV7LLMTriggerDecision: when validation against the cycle
// snapshot price refused with an F1 wrong-side error, refresh the symbol
// snapshot through the U31 REST micro-refresh mechanism (one retry, shared
// timeout budget) and revalidate against the refreshed live price.
// attempted=false means firstErr was not a wrong-side refusal and stands
// untouched. When the refresh itself is unavailable or fails, the original
// snapshot-price refusal stands (its error text already carries the
// wrong_side_deviation_pct sample).
func (at *AutoTrader) revalidateLLMTriggerAfterRefresh(ctx *kernel.Context, candidate *kernel.CandidateCoin, d *kernel.Decision, side string, firstErr error) (resolvedLLMTrigger, error, bool) {
	var wsErr *llmTriggerWrongSideError
	if !errors.As(firstErr, &wsErr) {
		return resolvedLLMTrigger{}, firstErr, false
	}
	se := at.snapshotEngine
	if se == nil && at.strategyEngine != nil {
		se = at.strategyEngine.GetSnapshotEngine()
	}
	if se == nil {
		return resolvedLLMTrigger{}, firstErr, true
	}
	refreshCtx, cancel := context.WithTimeout(context.Background(), hunterV7RESTRefreshTimeout)
	defer cancel()
	refreshed, err := refreshSymbolSnapshotWithRetry(refreshCtx, func(rctx context.Context) (*datafetch.SymbolSnapshot, error) {
		return se.RefreshSymbolSnapshot(rctx, d.Symbol, datafetch.FastKlineIntervals, false)
	})
	if err != nil || refreshed == nil || !(refreshed.Price > 0) || math.IsNaN(refreshed.Price) || math.IsInf(refreshed.Price, 0) {
		return resolvedLLMTrigger{}, firstErr, true
	}
	res, rerr := validateHunterV7LLMTriggerAtPrice(ctx, candidate, d, side, refreshed.Price, true)
	return res, rerr, true
}

// handleHunterV7LLMTriggerDecision processes an open_long/open_short decision
// carrying a non-nil trigger object on a non-stamped Hunter v7 candidate.
// It never opens at market: it either registers a pending conditional entry
// with the distinct U12 source marker or records a fail-closed blocked outcome.
func (at *AutoTrader) handleHunterV7LLMTriggerDecision(ctx *kernel.Context, d *kernel.Decision, actionRecord *store.DecisionAction, record *store.DecisionRecord, now time.Time) bool {
	side := "long"
	if d.Action == "open_short" {
		side = "short"
	}

	// 1. Hard blocks & non-trigger vetoes always run first (never bypassed).
	candidate, hardErr := at.evaluateHunterV7LLMTriggerHardBlocks(ctx, d, side)
	if hardErr != nil {
		at.logErrorf("❌ Hunter v7 LLM-trigger conditional blocked by hard guard (%s %s): %v", d.Symbol, d.Action, hardErr)
		actionRecord.Error = hardErr.Error()
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s blocked: %v", d.Symbol, d.Action, hardErr))
		}
		return false
	}

	// 2. Validate trigger semantics (two P1-3 situations) and trigger_price geometry.
	res, trigErr := validateHunterV7LLMTrigger(ctx, candidate, d, side)
	if trigErr != nil {
		// U36' stage 1: an F1 wrong-side refusal may be an artefact of the
		// cycle snapshot price lagging the market (observed live: AKE cycle
		// 201 missed by 0.02%, LIGHT cycle 200 by 0.64%). Refresh the symbol
		// snapshot once and revalidate against the refreshed live price
		// before the refusal stands; stage 2/3 then apply inside the
		// revalidation. Any other refusal is left untouched.
		if refreshedRes, refreshedErr, attempted := at.revalidateLLMTriggerAfterRefresh(ctx, candidate, d, side, trigErr); attempted {
			if refreshedErr == nil {
				var firstWSErr *llmTriggerWrongSideError
				snapshotDevPct := 0.0
				if errors.As(trigErr, &firstWSErr) {
					snapshotDevPct = firstWSErr.DeviationPct
				}
				clampNote := ""
				if refreshedRes.wrongSideClamped {
					clampNote = fmt.Sprintf(" (stage 2: trigger clamped onto refreshed live price, refreshed wrong_side_deviation_pct=%.4f%%)", refreshedRes.wrongSideDeviationPct)
				}
				logger.Infof("  🛠 [HUNTER V7 U36] %s %s wrong-side refusal revalidated after REST micro-refresh (snapshot wrong_side_deviation_pct=%.4f%%); registering with trigger %.8f%s", d.Symbol, d.Action, snapshotDevPct, refreshedRes.triggerPrice, clampNote)
				if record != nil {
					record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("🛠 %s %s U36 revalidated after REST refresh (snapshot wrong_side_deviation_pct=%.4f%%), trigger %.8f%s", d.Symbol, d.Action, snapshotDevPct, refreshedRes.triggerPrice, clampNote))
				}
			}
			res, trigErr = refreshedRes, refreshedErr
		}
	}
	if trigErr != nil {
		actionRecord.BlockedReasonCode = store.V7BlockedReasonLLMTriggerInvalid
		actionRecord.ConditionalRerouteSource = store.LifecycleEntrySourceLLMTriggerConditional
		actionRecord.Error = fmt.Sprintf("❌ [HUNTER V7 CONDITIONAL] %s %s %s: %v", d.Symbol, d.Action, store.V7BlockedReasonLLMTriggerInvalid, trigErr)
		at.logErrorf("%s", actionRecord.Error)
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s %s: %v", d.Symbol, d.Action, store.V7BlockedReasonLLMTriggerInvalid, trigErr))
		}
		return false
	}

	// 2b. U15 Spec #1: re-verify live market price against tighter invalidation
	// (catching live exchange price movement after prompt snapshot build).
	if code, liveErr := at.validateHunterV7DecisionLivePriceTiming(ctx, candidate, d, side, true); liveErr != nil {
		actionRecord.BlockedReasonCode = code
		actionRecord.ConditionalRerouteSource = store.LifecycleEntrySourceLLMTriggerConditional
		actionRecord.Error = liveErr.Error()
		at.logErrorf("%s", actionRecord.Error)
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s %s: %v", d.Symbol, d.Action, code, liveErr))
		}
		return false
	}

	// 3. Enforce all remaining non-awaited confirmations & zone/whale guards.
	if remErr := at.evaluateHunterV7LLMTriggerRemainingChecks(ctx, candidate, d, side, res); remErr != nil {
		at.logErrorf("❌ Hunter v7 LLM-trigger conditional blocked by remaining guard (%s %s): %v", d.Symbol, d.Action, remErr)
		actionRecord.Error = remErr.Error()
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s blocked: %v", d.Symbol, d.Action, remErr))
		}
		return false
	}

	// 4. Strategy switch gate: disabled -> fail closed, NEVER market-opened.
	// U13: when the candidate is counter-trend (regime_against_direction), surface
	// counter_trend_market_open_forbidden and persist the veto verdict record.
	if !at.conditionalEntryEnabled() {
		isCT, markerKnown := kernel.HunterV7CandidateCounterTrend(*candidate)
		if !markerKnown {
			logger.Debugf("[HUNTER V7 U13] llm_trigger %s %s (%s): regime_against_direction marker absent/unknown (market_regime=%q, stack=%q); treating as non-counter-trend",
				candidate.V7SetupType, d.Symbol, d.Action, candidate.V7MarketRegime, candidate.V7Stack)
		}
		if isCT {
			actionRecord.BlockedReasonCode = store.V7BlockedReasonCounterTrendMarketOpenForbidden
			actionRecord.ConditionalRerouteSource = store.LifecycleEntrySourceLLMTriggerConditional
			actionRecord.Error = fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked (%s): counter-trend candidate (%s) cannot open at market and conditional entry is disabled (%w)",
				d.Symbol, d.Action, store.V7BlockedReasonCounterTrendMarketOpenForbidden, store.V7RiskTagRegimeAgainstDirection, errConditionalEntryDisabled).Error()
			at.recordV7RegimeVeto(ctx, candidate, d, store.V7RegimeVetoStageExecutionGuard, now)
		} else {
			actionRecord.BlockedReasonCode = store.V7BlockedReasonLLMTriggerConditionalDisabled
			actionRecord.ConditionalRerouteSource = store.LifecycleEntrySourceLLMTriggerConditional
			actionRecord.Error = fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: LLM conditional trigger cannot register while conditional entry is disabled (%w)",
				d.Symbol, d.Action, errConditionalEntryDisabled).Error()
		}
		at.logErrorf("%s", actionRecord.Error)
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s %s", d.Symbol, d.Action, actionRecord.BlockedReasonCode))
		}
		return false
	}

	// 5. Daily-loss breaker gate (armed blocks registration; shadow allows).
	if breakerErr := at.enforceDailyLossBreaker(d.Symbol, d.Action); breakerErr != nil {
		actionRecord.BlockedReasonCode = store.V7BlockedReasonLLMTriggerConditionalFailed
		actionRecord.ConditionalRerouteSource = store.LifecycleEntrySourceLLMTriggerConditional
		actionRecord.Error = breakerErr.Error()
		at.logErrorf("❌ Hunter v7 LLM-trigger conditional blocked by daily-loss breaker (%s %s): %v", d.Symbol, d.Action, breakerErr)
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s %s: %v", d.Symbol, d.Action, store.V7BlockedReasonLLMTriggerConditionalFailed, breakerErr))
		}
		return false
	}

	// 6. Register through the existing conditional-entry machinery.
	regErr := at.registerHunterV7ConditionalEntryWithOptions(ctx, d, side, actionRecord, now, hunterV7ConditionalRegisterOptions{
		LLMTriggerConditional: true,
		LLMTriggerCode:        res.code,
		TriggerModeOverride:   res.triggerMode,
		TriggerOverride:       res.triggerPrice,
		InvalidationOverride:  res.invalidation,
		ExpiresInBars:         res.expiresBars,
	})
	if regErr != nil {
		if errors.Is(regErr, errConditionalEntryDisabled) {
			if actionRecord.BlockedReasonCode != store.V7BlockedReasonCounterTrendMarketOpenForbidden {
				actionRecord.BlockedReasonCode = store.V7BlockedReasonLLMTriggerConditionalDisabled
			}
		} else {
			actionRecord.BlockedReasonCode = store.V7BlockedReasonLLMTriggerConditionalFailed
		}
		actionRecord.ConditionalRerouteSource = store.LifecycleEntrySourceLLMTriggerConditional
		actionRecord.Error = regErr.Error()
		at.logErrorf("❌ Hunter v7 LLM-trigger conditional registration failed (%s %s, status=%s): %v",
			d.Symbol, d.Action, actionRecord.BlockedReasonCode, regErr)
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s %s: %v", d.Symbol, d.Action, actionRecord.BlockedReasonCode, regErr))
		}
		return false
	}

	actionRecord.Success = true
	if record != nil {
		record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("⏳ %s %s %s (required_close=%s trigger=%.8f invalidation=%.8f mode=%s)",
			d.Symbol, d.Action, store.V7BlockedReasonLLMTriggerConditional, res.code, res.triggerPrice, res.invalidation, res.triggerMode))
	}
	return true
}

// clampTriggerPriceToBand pulls a trigger price onto the nearest band edge
// when it misses the band by at most 0.1% (U31 near-miss tolerance); prices
// inside the band or further outside are returned unchanged.
func clampTriggerPriceToBand(tp, lo, hi float64) float64 {
	const tol = 0.001
	if tp < lo && tp >= lo*(1-tol) {
		return lo
	}
	if tp > hi && tp <= hi*(1+tol) {
		return hi
	}
	return tp
}
