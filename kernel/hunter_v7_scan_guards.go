package kernel

import (
	"fmt"
	"strings"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// HunterV7ExecutionGuardBlockStatusNonExecutableNow marks an open-reviewable
// candidate as NOT currently executable at scan/prompt time due to a
// deterministic execution-time guard failure (U14). The candidate stays visible
// in the payload (recall principle — a conditional entry via U12 may still
// apply where supported), and execution still re-checks and vetoes identically.
const HunterV7ExecutionGuardBlockStatusNonExecutableNow = "non_executable_now"

// Scan-time-determined execution guard identifiers (U14). Each corresponds 1-to-1
// to an execution-time guard in trader/ whose inputs are fully known at scan/prompt
// time. Execution-only guards (orderbook/REST refresh, LLM decision fields,
// live drift, account/margin/breaker state) are intentionally NOT approximated here.
const (
	V7ScanGuardMinZonePosShort              = "min_zone_pos_short"
	V7ScanGuardMaxZonePosLong               = "max_zone_pos_long"
	V7ScanGuardLivePriceInEntryZone         = "live_price_in_entry_zone"
	V7ScanGuardRequireOIFlush               = "setup_guard_require_oi_flush"
	V7ScanGuardWhaleFlowZonePosMax          = "whale_flow_zone_pos_max"
	V7ScanGuardWhaleFlowTakerBuyMin         = "whale_flow_taker_buy_min"
	V7ScanGuardRiskComboHighVolStopTight    = "risk_tag_combo_high_vol_stop_tightened"
	V7ScanGuardRiskComboHighVolGradeC       = "risk_tag_combo_high_vol_grade_c"
	V7ScanGuardRangeExpShortZonePosMax      = "range_expansion_short_zone_pos_max"
	V7ScanGuardRangeExpShortEMA20Extended   = "range_expansion_short_ema20_extended"
	V7ScanGuardRangeExpShortTakerBuyMax     = "range_expansion_short_taker_buy_max"
	V7ScanGuardMMSSqueezeShortBan           = "mms_squeeze_short_ban"
	V7ScanGuardHTFAgainstTrendFamily        = "htf_against_trend_family"
	V7ScanGuardRiskTagHardBlock             = "risk_tag_hard_block"
	V7ScanGuardRequiredConfirmHardFailed    = "required_confirm_hard_failed"
	V7ScanGuardRequiredConfirmUnrefreshable = "required_confirm_unrefreshable_failed"
)

// HunterV7ExecutionGuardBlock is one scan-time-determined execution guard
// failure surfaced as an advisory hard-block annotation in the LLM payload (U14).
// It never weakens, moves, or replaces any execution-time guard in trader/.
type HunterV7ExecutionGuardBlock struct {
	Guard    string `json:"guard"`
	Status   string `json:"status"`
	Actual   string `json:"actual"`
	Required string `json:"required"`
	Summary  string `json:"summary"`
}

func newHunterV7ScanGuardBlock(guard, actual, required string) HunterV7ExecutionGuardBlock {
	return HunterV7ExecutionGuardBlock{
		Guard:    guard,
		Status:   HunterV7ExecutionGuardBlockStatusNonExecutableNow,
		Actual:   actual,
		Required: required,
		Summary:  fmt.Sprintf("%s: %s vs %s", guard, actual, required),
	}
}

func hunterV7LookupSetupGuard(geometry HunterV7ExecutionGeometry, setupType string) (store.SetupGuardConfig, bool) {
	if strings.TrimSpace(setupType) == "" {
		return store.SetupGuardConfig{}, false
	}
	guards := geometry.SetupGuards
	if guards == nil {
		guards = store.BuiltinSetupGuards()
	}
	return store.LookupV7Setup(guards, setupType)
}

func hunterV7ScanGuardPrice(coin CandidateCoin, price float64) float64 {
	if price > 0 {
		return price
	}
	if coin.V7PriceContext != nil && coin.V7PriceContext.Last > 0 {
		return coin.V7PriceContext.Last
	}
	return 0
}

func hunterV7ScanGuardMMSShortBanActive(coin CandidateCoin, allCandidates []CandidateCoin) bool {
	if !strings.EqualFold(coin.Direction, "SHORT") || strings.TrimSpace(coin.Symbol) == "" {
		return false
	}
	hasBan := func(c CandidateCoin) bool {
		return containsStringValue(c.V7RiskTags, "mms_do_not_short_squeeze") ||
			containsStringValue(c.V7ReasonCodes, "mms_short_ban_active")
	}
	if hasBan(coin) {
		return true
	}
	for _, other := range allCandidates {
		if strings.EqualFold(other.Symbol, coin.Symbol) && hasBan(other) {
			return true
		}
	}
	return false
}

// EvaluateHunterV7ScanGuardBlocks evaluates every execution-time guard whose
// inputs are fully determined by scan/prompt-time facts for an open-reviewable
// Hunter v7 candidate (EXECUTABLE or REVIEWABLE).
//
// Returns nil when the candidate is WATCH/REJECTED, carries no v7 setup, or
// passes every scan-time-determined execution guard.
//
// Advisory duplication only (U14): this function NEVER alters tier, verdict,
// or execution-time guard behavior.
func EvaluateHunterV7ScanGuardBlocks(coin CandidateCoin, price float64, allCandidates []CandidateCoin, geometry HunterV7ExecutionGeometry) []HunterV7ExecutionGuardBlock {
	if coin.V7SetupType == "" {
		return nil
	}
	if !strings.EqualFold(coin.V7ExecutionTier, "EXECUTABLE") && !strings.EqualFold(coin.V7ExecutionTier, "REVIEWABLE") {
		return nil
	}

	evalPrice := hunterV7ScanGuardPrice(coin, price)
	var blocks []HunterV7ExecutionGuardBlock

	// 1. MMS squeeze-engine short ban (trader/auto_trader_risk.go:1943, 2738-2753).
	if hunterV7ScanGuardMMSShortBanActive(coin, allCandidates) {
		blocks = append(blocks, newHunterV7ScanGuardBlock(
			V7ScanGuardMMSSqueezeShortBan,
			"mms_short_ban_active=true",
			"no active MMS squeeze short ban on symbol",
		))
	}

	// 2. Risk tag wait_only / reject_only gate (trader/auto_trader_risk.go:1974-1983).
	seenHardTag := map[string]bool{}
	for _, tag := range coin.V7RiskTags {
		action, ok := local.HunterV7TagLLMAction(tag)
		if !ok || (action != local.V7TagActionWaitOnly && action != local.V7TagActionRejectOnly) {
			continue
		}
		if seenHardTag[tag] {
			continue
		}
		seenHardTag[tag] = true
		blocks = append(blocks, newHunterV7ScanGuardBlock(
			V7ScanGuardRiskTagHardBlock,
			fmt.Sprintf("risk_tag=%s (%s)", tag, action),
			"no wait_only/reject_only risk tag",
		))
	}

	// 3. HTF trend-family gate (trader/auto_trader_risk.go:1988-1991).
	if HunterV7HTFGate(coin) == store.V7HTFFamilyTrend {
		blocks = append(blocks, newHunterV7ScanGuardBlock(
			V7ScanGuardHTFAgainstTrendFamily,
			"htf_against_direction=true (trend_family)",
			"1h/4h aligned with trend-family direction",
		))
	}

	// 4. Required confirmations that cannot be satisfied by execution-time refresh
	// (trader/auto_trader_risk.go:2351-2403).
	// MissingHard is never refresh-satisfiable or deferred; non-refreshable
	// MissingReview / unpassed ContextChecks (or any MissingReview on EXECUTABLE,
	// where refresh waiver is restricted to REVIEWABLE) deterministically fail
	// direct execution. live_price_in_entry_zone is evaluated separately in (6)
	// with explicit price vs entry-zone bounds to avoid duplicate annotations.
	if coin.V7ConfirmSummary != nil {
		if machine := local.V7MachineConfirms(coin.V7RequiredConfirms); len(machine) > 0 {
			required := make(map[string]struct{}, len(machine))
			for _, code := range machine {
				required[code] = struct{}{}
			}
			seenHardConfirm := map[string]bool{}
			for _, check := range coin.V7ConfirmSummary.MissingHard {
				if _, ok := required[check.Code]; ok && !seenHardConfirm[check.Code] {
					seenHardConfirm[check.Code] = true
					blocks = append(blocks, newHunterV7ScanGuardBlock(
						V7ScanGuardRequiredConfirmHardFailed,
						fmt.Sprintf("missing_hard=%s", check.Code),
						fmt.Sprintf("%s passed", check.Code),
					))
				}
			}
			if !coin.V7ConditionalEntry {
				seenUnrefreshable := map[string]bool{}
				checkUnrefreshable := func(code, kind string) {
					if code == "live_price_in_entry_zone" || seenUnrefreshable[code] {
						return
					}
					if _, ok := required[code]; !ok {
						return
					}
					if local.V7ConfirmRefreshSatisfiable(code) && strings.EqualFold(coin.V7ExecutionTier, "REVIEWABLE") {
						return
					}
					seenUnrefreshable[code] = true
					blocks = append(blocks, newHunterV7ScanGuardBlock(
						V7ScanGuardRequiredConfirmUnrefreshable,
						fmt.Sprintf("%s=%s", kind, code),
						fmt.Sprintf("%s passed", code),
					))
				}
				for _, check := range coin.V7ConfirmSummary.MissingReview {
					checkUnrefreshable(check.Code, "missing_confirm")
				}
				for _, check := range coin.V7ConfirmSummary.ContextChecks {
					if !check.Passed {
						checkUnrefreshable(check.Code, "unverified_confirm")
					}
				}
			}
		}
	}

	// 5. Risk-tag wait-only combos (trader/auto_trader_risk.go:2604-2616).
	// Note: stale_data_risk is intentionally excluded here because Stage B live
	// micro-refresh at execution time can mint fresh_micro_confirmed and clear it.
	if containsStringValue(coin.V7RiskTags, "high_volatility") && containsStringValue(coin.V7RiskTags, "execution_stop_tightened") {
		blocks = append(blocks, newHunterV7ScanGuardBlock(
			V7ScanGuardRiskComboHighVolStopTight,
			"risk_tags=[high_volatility,execution_stop_tightened]",
			"combo forbidden (wait_only_risk_combo)",
		))
	}
	if containsStringValue(coin.V7RiskTags, "high_volatility") && strings.EqualFold(coin.V7Confidence, "C") {
		blocks = append(blocks, newHunterV7ScanGuardBlock(
			V7ScanGuardRiskComboHighVolGradeC,
			"risk_tag=high_volatility + grade=C",
			"combo forbidden (wait_only_risk_combo)",
		))
	}

	// 6. Entry-zone membership check (trader/auto_trader_risk.go:2498-2540).
	// Stamped conditional entries (V7ConditionalEntry == true) are exempt at
	// registration and evaluate at trigger/fire time.
	if !coin.V7ConditionalEntry &&
		containsStringValue(coin.V7RequiredConfirms, "live_price_in_entry_zone") &&
		evalPrice > 0 && coin.V7EntryZone.Lower > 0 && coin.V7EntryZone.Upper > 0 &&
		!HunterV7CandidateInsideEntryZone(coin, evalPrice) {
		effLo, effHi := coin.V7EntryZone.Lower, coin.V7EntryZone.Upper
		if lo, hi, ok := local.V7EffectiveEntryZone(
			coin.V7EntryZone,
			local.V7Direction(strings.ToUpper(strings.TrimSpace(coin.Direction))),
			local.V7SetupType(coin.V7SetupType),
			HunterV7CandidateATR15m(coin),
		); ok {
			effLo, effHi = lo, hi
		}
		blocks = append(blocks, newHunterV7ScanGuardBlock(
			V7ScanGuardLivePriceInEntryZone,
			fmt.Sprintf("price %s", hunterV7V2Num(evalPrice)),
			fmt.Sprintf("entry_zone [%s, %s]", hunterV7V2Num(effLo), hunterV7V2Num(effHi)),
		))
	}

	// 7. Whale-flow LONG guards (trader/auto_trader_risk.go:2702-2717).
	if coin.V7SetupType == "whale_flow_reversal" && strings.EqualFold(coin.Direction, "LONG") {
		if !coin.V7ConditionalEntry && evalPrice > 0 {
			if pos, ok := local.V7ZonePositionPctClamped(coin.V7EntryZone, evalPrice); ok && pos > 45 {
				blocks = append(blocks, newHunterV7ScanGuardBlock(
					V7ScanGuardWhaleFlowZonePosMax,
					fmt.Sprintf("zone_pos %.1f%%", pos),
					"max 45%",
				))
			}
		}
		floor := local.V7ConfirmTakerLongThreshold(local.V7SetupWhaleFlow)
		if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.TakerBuy15m > 0 && coin.V7DerivativesCtx.TakerBuy15m < floor {
			blocks = append(blocks, newHunterV7ScanGuardBlock(
				V7ScanGuardWhaleFlowTakerBuyMin,
				fmt.Sprintf("taker_buy_15m %.3f", coin.V7DerivativesCtx.TakerBuy15m),
				fmt.Sprintf("min %.3f", floor),
			))
		}
	}

	// 8. Per-setup guard checks: RequireOIFlush, MinZonePosShort, MaxZonePosLong
	// (trader/auto_trader_risk.go:2134-2180; store/resolve_hunter_v7.go:184-207).
	if guard, ok := hunterV7LookupSetupGuard(geometry, coin.V7SetupType); ok {
		if guard.RequireOIFlush && coin.V7DerivativesCtx != nil {
			oi1h := coin.V7DerivativesCtx.OIChange1h
			oi4h := coin.V7DerivativesCtx.OIChange4h
			if fundingReversalOIState(oi1h, oi4h) == "building" {
				blocks = append(blocks, newHunterV7ScanGuardBlock(
					V7ScanGuardRequireOIFlush,
					fmt.Sprintf("oi_state=building (1h=%+.2f%%, 4h=%+.2f%%)", oi1h, oi4h),
					"oi_state!=building (flush or failed_rebuild)",
				))
			}
		}
		// U10b Fix 1: MinZonePosShort / MaxZonePosLong do not veto confirmed
		// within-band breakout continuation entries; stamped conditional entries
		// evaluate at trigger/fire time rather than scan price.
		if !coin.V7ConditionalEntry && evalPrice > 0 && !HunterV7CandidateInBreakoutBand(coin, evalPrice) {
			if pos, ok := local.V7ZonePositionPctClamped(coin.V7EntryZone, evalPrice); ok {
				if strings.EqualFold(coin.Direction, "SHORT") && guard.MinZonePosShort > 0 && int(pos) < guard.MinZonePosShort {
					blocks = append(blocks, newHunterV7ScanGuardBlock(
						V7ScanGuardMinZonePosShort,
						fmt.Sprintf("zone_pos %.1f%%", pos),
						fmt.Sprintf("min %d%%", guard.MinZonePosShort),
					))
				}
				if strings.EqualFold(coin.Direction, "LONG") && guard.MaxZonePosLong < 100 && int(pos) > guard.MaxZonePosLong {
					blocks = append(blocks, newHunterV7ScanGuardBlock(
						V7ScanGuardMaxZonePosLong,
						fmt.Sprintf("zone_pos %.1f%%", pos),
						fmt.Sprintf("max %d%%", guard.MaxZonePosLong),
					))
				}
			}
		}
	}

	// 9. range_expansion_event SHORT static live-open guards
	// (trader/auto_trader_risk.go:1839-1854). Note: the 0.30% post-repair
	// live rebound check (line 1832) depends on execution-time live price vs
	// decision price and remains execution-only.
	if !coin.V7ConditionalEntry &&
		strings.EqualFold(coin.V7SetupType, "range_expansion_event") &&
		strings.EqualFold(coin.Direction, "SHORT") {
		maxPos := 0.0
		if coin.V7Readiness != nil && coin.V7Readiness.EntryZonePos > maxPos {
			maxPos = coin.V7Readiness.EntryZonePos
		}
		if coin.V7ConfirmSummary != nil && coin.V7ConfirmSummary.EntryZonePosition > maxPos {
			maxPos = coin.V7ConfirmSummary.EntryZonePosition
		}
		if maxPos > 80 {
			blocks = append(blocks, newHunterV7ScanGuardBlock(
				V7ScanGuardRangeExpShortZonePosMax,
				fmt.Sprintf("zone_pos %.1f%%", maxPos),
				"max 80%",
			))
		}
		if coin.V7ExecutionContext != nil {
			if tf, ok := coin.V7ExecutionContext.Timeframes["15m"]; ok && tf.CandleCount > 0 && tf.HasEMA20 && tf.CloseVsEMA20Pct <= -10 {
				blocks = append(blocks, newHunterV7ScanGuardBlock(
					V7ScanGuardRangeExpShortEMA20Extended,
					fmt.Sprintf("15m_close_vs_ema20 %.2f%%", tf.CloseVsEMA20Pct),
					"> -10.00%",
				))
			}
		}
		if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.TakerBuy15m >= 0.48 {
			blocks = append(blocks, newHunterV7ScanGuardBlock(
				V7ScanGuardRangeExpShortTakerBuyMax,
				fmt.Sprintf("taker_buy_15m %.3f", coin.V7DerivativesCtx.TakerBuy15m),
				"< 0.480",
			))
		}
	}

	if len(blocks) == 0 {
		return nil
	}
	return blocks
}

// FormatHunterV7ScanGuardBlockLine formats failing scan-time guard blocks as a
// single human-readable hard-block line for the LLM prompt. Returns "" when
// there are no blocks.
func FormatHunterV7ScanGuardBlockLine(blocks []HunterV7ExecutionGuardBlock) string {
	if len(blocks) == 0 {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Summary != "" {
			parts = append(parts, b.Summary)
		} else {
			parts = append(parts, fmt.Sprintf("%s: %s vs %s", b.Guard, b.Actual, b.Required))
		}
	}
	return "NOT currently executable (non-executable-now; conditional entry may still apply where supported) — " + strings.Join(parts, "; ")
}

func cloneHunterV7ScanGuardBlocks(in []HunterV7ExecutionGuardBlock) []HunterV7ExecutionGuardBlock {
	if len(in) == 0 {
		return nil
	}
	out := make([]HunterV7ExecutionGuardBlock, len(in))
	copy(out, in)
	return out
}

func hunterV7BoolPtr(v bool) *bool { return &v }

// hunterV7ResolveScanGuardBlocks returns coin.V7ScanGuardBlocks when scan-time
// evaluation already ran (assembly or prompt_final), or evaluates on demand for
// directly-constructed test candidates.
func hunterV7ResolveScanGuardBlocks(coin CandidateCoin, price float64, geometry HunterV7ExecutionGeometry) []HunterV7ExecutionGuardBlock {
	if coin.v7ScanGuardsEvaluated {
		return cloneHunterV7ScanGuardBlocks(coin.V7ScanGuardBlocks)
	}
	return EvaluateHunterV7ScanGuardBlocks(coin, price, nil, geometry)
}

// hunterV7V2SanitizeGuardBlocks ensures no Hybrid V2 deleted field tokens or
// flow_* labels can appear inside guard-block strings rendered in hybrid_v2.
func hunterV7V2SanitizeGuardBlocks(blocks []HunterV7ExecutionGuardBlock) []HunterV7ExecutionGuardBlock {
	if len(blocks) == 0 {
		return nil
	}
	out := make([]HunterV7ExecutionGuardBlock, len(blocks))
	for i, b := range blocks {
		b.Actual = hunterV7V2ReasonCode(b.Actual)
		b.Required = hunterV7V2ReasonCode(b.Required)
		b.Summary = hunterV7V2ReasonCode(b.Summary)
		out[i] = b
	}
	return out
}
