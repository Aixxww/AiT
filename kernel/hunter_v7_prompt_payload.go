package kernel

import (
	"encoding/json"
	"strings"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// V7PromptPayload is the single serialization surface for a Hunter v7 signal
// on its way into the LLM prompt (U4.1). The full JSON, the compact JSON and
// the execution-compact text line are all views over this one struct, so a
// field added here reaches every encoding without touching three encoders.
// Field order and JSON tags are frozen: they define the prompt byte layout.
type V7PromptPayload struct {
	SignalID              string                       `json:"signal_id,omitempty"`
	Symbol                string                       `json:"symbol"`
	Direction             string                       `json:"direction"`
	SetupType             string                       `json:"setup_type"`
	ExecutionTier         string                       `json:"execution_tier,omitempty"`
	TierReason            string                       `json:"tier_reason,omitempty"`
	Status                string                       `json:"status"`
	MarketRegime          string                       `json:"market_regime"`
	EntryMode             string                       `json:"entry_mode"`
	MarketShape           string                       `json:"market_shape,omitempty"`
	EntrySignal           string                       `json:"entry_signal,omitempty"`
	ExecutionQuality      string                       `json:"execution_quality,omitempty"`
	ExecutionPolicy       string                       `json:"execution_policy,omitempty"`
	DoNotOpenUntilConfirm bool                         `json:"do_not_open_until_confirmed,omitempty"`
	Confidence            string                       `json:"confidence"`
	RiskLevel             string                       `json:"risk_level"`
	AIPriority            float64                      `json:"ai_priority"`
	SetupScore            float64                      `json:"setup_score"`
	TimingScore           float64                      `json:"timing_score"`
	RegimeFitScore        float64                      `json:"regime_fit_score"`
	LiquidityScore        float64                      `json:"liquidity_score"`
	RiskScore             float64                      `json:"risk_score"`
	ReasonCodes           []string                     `json:"reason_codes"`
	RiskTags              []string                     `json:"risk_tags"`
	RequiredConfirmations []string                     `json:"required_confirmations"`
	ConfirmationSummary   *local.V7ConfirmationSummary `json:"confirmation_summary,omitempty"`
	ExecutionGeometry     *hunterV7ExecutionGeometry   `json:"execution_geometry,omitempty"`
	LivePriceTiming       *HunterV7LivePriceTiming     `json:"live_price_timing,omitempty"`
	// FirstExit* (U25): which backend exit binds first for this
	// candidate, in R of the planned stop, derived from the strategy's
	// effective protector config (see hunter_v7_first_exit.go). Stamped
	// by the engine, not by buildHunterV7PromptPayload.
	FirstExitR          float64 `json:"first_exit_r,omitempty"`
	FirstExitRule       string  `json:"first_exit_rule,omitempty"`
	FirstExitWindowMin  float64 `json:"first_exit_window_min,omitempty"`
	// SwingHigh / SwingLow / TPLevelCap (U27): recent swing extremes and
	// the failed-swing take-profit level cap for extension-tagged
	// candidates. Stamped by the engine (hunterV7ApplyExtensionLevels via
	// the payload stamp), not by buildHunterV7PromptPayload.
	SwingHigh           float64 `json:"swing_high,omitempty"`
	SwingLow            float64 `json:"swing_low,omitempty"`
	TPLevelCap          float64 `json:"tp_level_cap,omitempty"`
	// CellN / CellWinRatePct / CellAvgFeeNetR (U28): the candidate cell's
	// recorded fee-net track record (base rate), stamped from the
	// injected cell-stats provider. Absent = cell unproven.
	CellN          int      `json:"cell_n,omitempty"`
	CellWinRatePct *float64 `json:"cell_win_rate_pct,omitempty"`
	CellAvgFeeNetR *float64 `json:"cell_avg_fee_net_r,omitempty"`
	// Family fields (U34): the setup-family (setup x direction) track
	// record and its impairment verdict. family_impaired=true means the
	// family met the impairment criterion and this candidate was demoted
	// to REVIEWABLE (tier reason family_impaired_demotion).
	FamilyImpaired   bool     `json:"family_impaired,omitempty"`
	FamilyN          int      `json:"family_n,omitempty"`
	FamilyWinRatePct *float64 `json:"family_win_rate_pct,omitempty"`
	// U35 C5b': trailing-60m move normalized by 1h ATR (change_1h in units of
	// ATR_1h percent), so the adjudicator can tell a routine squeeze ignition
	// from a blow-off in volatility units. Present only when ATR is known.
	Extension60mATRRatio *float64 `json:"extension_60m_atr_ratio,omitempty"`
	FamilyAvgFeeNetR *float64 `json:"family_avg_fee_net_r,omitempty"`
	TP0DistancePct float64  `json:"tp0_distance_pct,omitempty"`
	MoveStopToBreakeven bool    `json:"move_stop_to_breakeven,omitempty"`
	PositionSizeHint    string  `json:"position_size_hint,omitempty"`
	// ExecutionContract is the machine-derived permission envelope.  It keeps
	// entry and protection authority with the backend rather than asking the
	// LLM to reconstruct it from prose examples in the doctrine.
	ExecutionContract  hunterV7ExecutionContract     `json:"execution_contract"`
	SuggestedTrigger   *DecisionTrigger              `json:"suggested_trigger,omitempty"`
	TagSemantics       []local.HunterV7TagDefinition `json:"tag_semantics,omitempty"`
	EntryZone          local.V7PriceZone             `json:"entry_zone"`
	Invalidation       local.V7InvalidationRule      `json:"invalidation"`
	Targets            []local.V7Target              `json:"targets"`
	TP0Price           float64                       `json:"tp0_price,omitempty"`
	TP0RR              float64                       `json:"tp0_rr,omitempty"`
	TP0TimeWindow      string                        `json:"tp0_time_window,omitempty"`
	TP0Method          string                        `json:"tp0_method,omitempty"`
	TP1Price           float64                       `json:"tp1_price,omitempty"`
	TP1RR              float64                       `json:"tp1_rr,omitempty"`
	TP1TimeWindow      string                        `json:"tp1_time_window,omitempty"`
	TP1Method          string                        `json:"tp1_method,omitempty"`
	TP2Price           float64                       `json:"tp2_price,omitempty"`
	TP2RR              float64                       `json:"tp2_rr,omitempty"`
	TP2TimeWindow      string                        `json:"tp2_time_window,omitempty"`
	TP2Method          string                        `json:"tp2_method,omitempty"`
	TakeProfitPlan     *local.V7TakeProfitPlan       `json:"take_profit_plan,omitempty"`
	PriceContext       *local.V7PriceContext         `json:"price_context,omitempty"`
	DerivativesContext *local.V7DerivativesContext   `json:"derivatives_context,omitempty"`
	DataFreshness      local.V7DataFreshness         `json:"data_freshness,omitempty"`
	ExecutionReadiness *local.V7ExecutionReadiness   `json:"execution_readiness,omitempty"`
	ExecutionContext   *local.V7ExecutionContext     `json:"execution_context,omitempty"`
}

// buildHunterV7PromptPayload assembles the payload from the candidate's
// cached verdict and derived execution fields. Since the U6.3 emission flip,
// modules emit the canonical flow_ taker vocabulary directly, so the payload
// carries the candidate's tags verbatim.
func buildHunterV7PromptPayload(coin CandidateCoin) V7PromptPayload {
	reasonCodes := coin.V7ReasonCodes
	riskTags := coin.V7RiskTags
	return V7PromptPayload{
		SignalID:              coin.V7SignalID,
		Symbol:                coin.Symbol,
		Direction:             coin.Direction,
		SetupType:             coin.V7SetupType,
		ExecutionTier:         coin.V7ExecutionTier,
		TierReason:            coin.V7TierReason,
		Status:                coin.V7Status,
		MarketRegime:          coin.V7MarketRegime,
		EntryMode:             coin.V7EntryMode,
		MarketShape:           coin.V7MarketShape,
		EntrySignal:           coin.V7EntrySignal,
		ExecutionQuality:      coin.V7ExecutionQuality,
		ExecutionPolicy:       hunterV7ExecutionPolicy(coin),
		DoNotOpenUntilConfirm: hunterV7DoNotOpenUntilConfirmed(coin),
		Confidence:            coin.V7Confidence,
		RiskLevel:             coin.V7RiskLevel,
		AIPriority:            coin.V7AIPriority,
		SetupScore:            coin.V7SetupScore,
		TimingScore:           coin.V7TimingScore,
		RegimeFitScore:        coin.V7RegimeFitScore,
		LiquidityScore:        coin.V7LiquidityScore,
		RiskScore:             coin.V7RiskScore,
		ReasonCodes:           reasonCodes,
		RiskTags:              riskTags,
		RequiredConfirmations: coin.V7RequiredConfirms,
		ConfirmationSummary:   coin.V7ConfirmSummary,
		SwingHigh:             coin.V7SwingHigh,
		SwingLow:              coin.V7SwingLow,
		TPLevelCap:            coin.V7TPLevelCap,
		CellN:                 hunterV7CellN(coin),
		CellWinRatePct:        hunterV7CellWinRatePtr(coin),
		CellAvgFeeNetR:        hunterV7CellAvgFeeNetRPtr(coin),
		Extension60mATRRatio:  hunterV7Extension60mATRRatio(coin.V7PriceContext),
		FamilyImpaired:        hunterV7FamilyImpaired(coin),
		FamilyN:               hunterV7FamilyN(coin),
		FamilyWinRatePct:      hunterV7FamilyWinRatePtr(coin),
		FamilyAvgFeeNetR:      hunterV7FamilyAvgFeeNetRPtr(coin),
		ExecutionGeometry:     buildHunterV7ExecutionGeometry(coin),
		LivePriceTiming:       hunterV7ResolveLivePriceTiming(coin),
		TP0DistancePct:        hunterV7EffectiveTP0DistancePct(coin),
		MoveStopToBreakeven:   hunterV7EffectiveMoveStopToBreakeven(coin),
		PositionSizeHint:      hunterV7PositionSizeHint(coin),
		ExecutionContract:     buildHunterV7ExecutionContract(coin),
		SuggestedTrigger:      buildHunterV7SuggestedTrigger(coin),
		TagSemantics:          local.DescribeHunterV7Tags(reasonCodes, riskTags, coin.V7RequiredConfirms),
		EntryZone:             coin.V7EntryZone,
		Invalidation:          coin.V7Invalidation,
		Targets:               coin.V7Targets,
		TP0Price:              hunterV7EffectiveTP0Price(coin),
		TP0RR:                 coin.V7TP0RR,
		TP0TimeWindow:         coin.V7TP0TimeWindow,
		TP0Method:             coin.V7TP0Method,
		TP1Price:              coin.V7TP1Price,
		TP1RR:                 coin.V7TP1RR,
		TP1TimeWindow:         coin.V7TP1TimeWindow,
		TP1Method:             coin.V7TP1Method,
		TP2Price:              coin.V7TP2Price,
		TP2RR:                 coin.V7TP2RR,
		TP2TimeWindow:         coin.V7TP2TimeWindow,
		TP2Method:             coin.V7TP2Method,
		TakeProfitPlan:        coin.V7TPPlan,
		PriceContext:          coin.V7PriceContext,
		DerivativesContext:    coin.V7DerivativesCtx,
		DataFreshness:         coin.V7DataFreshness,
		ExecutionReadiness:    coin.V7Readiness,
		ExecutionContext:      coin.V7ExecutionContext,
	}
}

// hunterV7ExecutionContract is intentionally descriptive, not a second
// decision engine.  The router/tier gate remains the sole authority.  This
// compact contract gives the LLM a stable answer to the five operational
// questions it must not infer from a setup's narrative: may it enter, what
// must be confirmed, what blocks it, how should size be constrained, and how
// is the position protected after entry.
type hunterV7ExecutionContract struct {
	EntryPermission string   `json:"entry_permission"`
	MustConfirm     []string `json:"must_confirm,omitempty"`
	HardBlocks      []string `json:"hard_blocks,omitempty"`
	SizePolicy      string   `json:"size_policy"`
	ExitPolicy      string   `json:"exit_policy"`
	// MinRR is this candidate's RR admission floor when it differs from the
	// strategy floor (Task-2 candidates, U2/P2a). Omitted for native.
	MinRR float64 `json:"min_rr,omitempty"`
	// MinStopPct is this candidate's minimum stop distance (percent) when it
	// differs from the strategy floor (Task-2 candidates, U4/P2b). Omitted
	// for native.
	MinStopPct float64 `json:"min_stop_pct,omitempty"`
	// MaxTPPct is this candidate's TP1 distance cap (percent) when its class
	// profile differs from the strategy cap (U6). Omitted otherwise.
	MaxTPPct float64 `json:"max_tp_pct,omitempty"`
	// U9: drift contract when the class profile differs from the strategy,
	// and the trigger of a conditional entry. Omitted otherwise.
	MaxDriftPct    float64 `json:"max_drift_pct,omitempty"`
	DriftReference string  `json:"drift_reference,omitempty"`
	TriggerPrice   float64 `json:"trigger_price,omitempty"`
	// U11 / P1-1: explicit pullback conditional-entry metadata for native
	// ladder rebound_pending candidates (omitted for all other candidates).
	ConditionalEntryMode      string `json:"conditional_entry_mode,omitempty"`
	ConditionalSource         string `json:"conditional_source,omitempty"`
	ReboundState              string `json:"rebound_state,omitempty"`
	ConditionalTriggerConfirm string `json:"conditional_trigger_confirm,omitempty"`
	LLMRole                   string `json:"llm_role,omitempty"`
	// U13: regime-direction asymmetry veto metadata for open-reviewable
	// counter-trend candidates (regime_against_direction). Omitted for all
	// trend-aligned, regime-neutral, and WATCH/REJECTED/stamped candidates.
	MarketOpenVetoReason string `json:"market_open_veto_reason,omitempty"`
	MarketOpenVetoStage  string `json:"market_open_veto_stage,omitempty"`
	// U14: scan-time-determined execution guard hard-block annotations.
	// Advisory duplication only; omitted when all scan-time guards pass.
	ExecutableNow         *bool                         `json:"executable_now,omitempty"`
	ExecutionGuardBlocks  []HunterV7ExecutionGuardBlock `json:"execution_guard_blocks,omitempty"`
	ExecutionGuardSummary string                        `json:"execution_guard_summary,omitempty"`
}

func buildHunterV7ExecutionContract(coin CandidateCoin) hunterV7ExecutionContract {
	contract := hunterV7ExecutionContract{
		MustConfirm: append([]string{}, coin.V7RequiredConfirms...),
		ExitPolicy:  "backend_stop_and_target_only",
		MinRR:       coin.V7RequiredRR,
		MinStopPct:  coin.V7RequiredMinStop,
		MaxTPPct:    coin.V7RequiredMaxTP,

		MaxDriftPct:    coin.V7RequiredMaxDrift,
		DriftReference: coin.V7DriftReference,
	}

	switch {
	case coin.V7ConditionalEntry:
		contract.EntryPermission = "conditional_on_trigger"
		contract.TriggerPrice = coin.V7TriggerPrice
		if coin.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback {
			contract.ConditionalEntryMode = store.V7ConditionalModePullbackRejection
			contract.ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
			contract.ReboundState = "rebound_pending"
			contract.ConditionalTriggerConfirm = local.V7ConfirmPullbackRejection
			contract.LLMRole = store.V7LLMRoleDecideBeforeTrigger
		}
		if coin.V7ConditionalSource == store.LifecycleEntrySourceExtensionLateStage {
			contract.ConditionalEntryMode = store.V7ConditionalModeExtensionFreshLeg
			contract.ConditionalSource = store.LifecycleEntrySourceExtensionLateStage
			contract.LLMRole = store.V7LLMRoleDecideBeforeTrigger
		}
	case coin.V7ExecutionTier == "EXECUTABLE":
		contract.EntryPermission = "backend_checks_required"
	case coin.V7ExecutionTier == "REVIEWABLE":
		contract.EntryPermission = "live_confirmation_required"
	default:
		contract.EntryPermission = "no_direct_open"
	}
	if HunterV7CandidateHasMarketOpenRegimeVeto(coin) {
		contract.EntryPermission = "conditional_only"
		contract.MarketOpenVetoReason = store.V7BlockedReasonCounterTrendMarketOpenForbidden
		stage := store.V7RegimeVetoStagePromptFinal
		if coin.V7RegimeVetoVerdict != nil && coin.V7RegimeVetoVerdict.Stage != "" {
			stage = coin.V7RegimeVetoVerdict.Stage
		}
		contract.MarketOpenVetoStage = stage
	}

	contract.HardBlocks = hunterV7HardBlockEntries(coin)
	if coin.V7ExecutionTier == "WATCH" || coin.V7ExecutionTier == "REJECTED" {
		contract.HardBlocks = appendUniqueHunterV7ContractValue(contract.HardBlocks, "execution_tier_"+strings.ToLower(coin.V7ExecutionTier))
	}
	if blocks := hunterV7ResolveScanGuardBlocks(coin, 0, HunterV7ExecutionGeometry{}); len(blocks) > 0 {
		contract.ExecutableNow = hunterV7BoolPtr(false)
		contract.ExecutionGuardBlocks = blocks
		contract.ExecutionGuardSummary = FormatHunterV7ScanGuardBlockLine(blocks)
	}

	contract.SizePolicy = hunterV7PositionSizeHint(coin)
	if contract.SizePolicy == "" {
		contract.SizePolicy = "normal_only_after_backend_checks"
		for _, tag := range coin.V7RiskTags {
			action, ok := local.HunterV7TagLLMAction(tag)
			if ok && (action == local.V7TagActionReduceOrWait || action == local.V7TagActionReviewableOnly) {
				contract.SizePolicy = "conservative_only_after_live_checks"
				break
			}
		}
	}
	if coin.V7ExecutionTier == "WATCH" || coin.V7ExecutionTier == "REJECTED" {
		contract.SizePolicy = "no_position"
	}

	if hunterV7EffectiveTP0Price(coin) > 0 && hunterV7EffectiveMoveStopToBreakeven(coin) {
		contract.ExitPolicy = "partial_tp0_then_breakeven_runner_to_tp1_tp2"
	}
	if coin.V7SetupType == "whale_flow_reversal" {
		contract.ExitPolicy = "mfe_fast_protect_then_partial_tp0_then_breakeven_runner_to_tp1_tp2"
	}
	return contract
}

// hunterV7HardBlockEntries returns the candidate-carried entries that
// land in execution_contract.hard_blocks: reason codes and risk tags
// whose catalog LLM action is wait_only or reject_only, reason codes
// first, de-duplicated. The #161 pass-through exclusion uses this same
// set, so the contract and the exclusion can never drift apart.
func hunterV7HardBlockEntries(coin CandidateCoin) []string {
	var blocks []string
	for _, tag := range append(append([]string{}, coin.V7ReasonCodes...), coin.V7RiskTags...) {
		action, ok := local.HunterV7TagLLMAction(tag)
		if !ok || (action != local.V7TagActionWaitOnly && action != local.V7TagActionRejectOnly) {
			continue
		}
		blocks = appendUniqueHunterV7ContractValue(blocks, tag)
	}
	return blocks
}

func appendUniqueHunterV7ContractValue(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// hunterV7CompactPromptView is the compact-JSON mask over V7PromptPayload
// (U4.2): the subset of payload fields the collapsed candidate list carries.
// Tags mirror the payload's so both encodings stay aligned by construction.
//
// The collapsed list holds EXECUTABLE/REVIEWABLE candidates beyond the
// open-review expansion limit, which the LLM may still open (#138, R1-#4).
// The view therefore carries every decision-relevant pre-computed field the
// doctrine tells the LLM to read before an open: the scores (the weakest-
// score rule), reason_codes / risk_tags (the counter-trend boundary),
// required_confirmations and confirmation_summary (REVIEWABLE opens need
// every item visible), execution_geometry, the TP levels, the derivatives
// context and the data freshness. Deliberately dropped, to stay compact:
// tag_semantics (the tag policy block above the list defines the actions),
// the TP time windows and methods, take_profit_plan, suggested_trigger and
// position_size_hint (execution_contract.size_policy carries the sizing).
type hunterV7CompactPromptView struct {
	Symbol                string                       `json:"symbol"`
	Direction             string                       `json:"direction"`
	SetupType             string                       `json:"setup_type"`
	ExecutionTier         string                       `json:"execution_tier"`
	TierReason            string                       `json:"tier_reason"`
	AIPriority            float64                      `json:"ai_priority"`
	ExecutionQuality      string                       `json:"execution_quality,omitempty"`
	SetupScore            float64                      `json:"setup_score"`
	TimingScore           float64                      `json:"timing_score"`
	RegimeFitScore        float64                      `json:"regime_fit_score"`
	LiquidityScore        float64                      `json:"liquidity_score"`
	RiskScore             float64                      `json:"risk_score"`
	ReasonCodes           []string                     `json:"reason_codes"`
	RiskTags              []string                     `json:"risk_tags"`
	RequiredConfirmations []string                     `json:"required_confirmations"`
	ConfirmationSummary   *local.V7ConfirmationSummary `json:"confirmation_summary,omitempty"`
	ExecutionGeometry     *hunterV7ExecutionGeometry   `json:"execution_geometry,omitempty"`
	LivePriceTiming       *HunterV7LivePriceTiming     `json:"live_price_timing,omitempty"`
	FirstExitR            float64                      `json:"first_exit_r,omitempty"`
	FirstExitRule         string                       `json:"first_exit_rule,omitempty"`
	FirstExitWindowMin    float64                      `json:"first_exit_window_min,omitempty"`
	SwingHigh             float64                      `json:"swing_high,omitempty"`
	SwingLow              float64                      `json:"swing_low,omitempty"`
	TPLevelCap            float64                      `json:"tp_level_cap,omitempty"`
	CellN                 int                          `json:"cell_n,omitempty"`
	CellWinRatePct        *float64                     `json:"cell_win_rate_pct,omitempty"`
	CellAvgFeeNetR        *float64                     `json:"cell_avg_fee_net_r,omitempty"`
	FamilyImpaired        bool                         `json:"family_impaired,omitempty"`
	FamilyN               int                          `json:"family_n,omitempty"`
	FamilyWinRatePct      *float64                     `json:"family_win_rate_pct,omitempty"`
	Extension60mATRRatio  *float64                     `json:"extension_60m_atr_ratio,omitempty"`
	FamilyAvgFeeNetR      *float64                     `json:"family_avg_fee_net_r,omitempty"`
	ExecutionContract     hunterV7ExecutionContract    `json:"execution_contract"`
	EntryZone             local.V7PriceZone            `json:"entry_zone"`
	Invalidation          local.V7InvalidationRule     `json:"invalidation"`
	Targets               []local.V7Target             `json:"targets"`
	TP0Price              float64                      `json:"tp0_price,omitempty"`
	TP1Price              float64                      `json:"tp1_price,omitempty"`
	TP2Price              float64                      `json:"tp2_price,omitempty"`
	PriceContext          *local.V7PriceContext        `json:"price_context,omitempty"`
	DerivativesContext    *local.V7DerivativesContext  `json:"derivatives_context,omitempty"`
	DataFreshness         local.V7DataFreshness        `json:"data_freshness,omitempty"`
	ExecutionReadiness    *local.V7ExecutionReadiness  `json:"execution_readiness,omitempty"`
	ExecutionContext      *local.V7ExecutionContext    `json:"execution_context,omitempty"`
}

func (p V7PromptPayload) compactView() hunterV7CompactPromptView {
	return hunterV7CompactPromptView{
		Symbol:                p.Symbol,
		Direction:             p.Direction,
		SetupType:             p.SetupType,
		ExecutionTier:         p.ExecutionTier,
		TierReason:            p.TierReason,
		AIPriority:            p.AIPriority,
		ExecutionQuality:      p.ExecutionQuality,
		SetupScore:            p.SetupScore,
		TimingScore:           p.TimingScore,
		RegimeFitScore:        p.RegimeFitScore,
		LiquidityScore:        p.LiquidityScore,
		RiskScore:             p.RiskScore,
		ReasonCodes:           p.ReasonCodes,
		RiskTags:              p.RiskTags,
		RequiredConfirmations: p.RequiredConfirmations,
		ConfirmationSummary:   p.ConfirmationSummary,
		ExecutionGeometry:     p.ExecutionGeometry,
		LivePriceTiming:       p.LivePriceTiming,
		FirstExitR:            p.FirstExitR,
		FirstExitRule:         p.FirstExitRule,
		FirstExitWindowMin:    p.FirstExitWindowMin,
		SwingHigh:             p.SwingHigh,
		SwingLow:              p.SwingLow,
		TPLevelCap:            p.TPLevelCap,
		CellN:                 p.CellN,
		CellWinRatePct:        p.CellWinRatePct,
		CellAvgFeeNetR:        p.CellAvgFeeNetR,
		FamilyImpaired:        p.FamilyImpaired,
		FamilyN:               p.FamilyN,
		Extension60mATRRatio:  p.Extension60mATRRatio,
		FamilyWinRatePct:      p.FamilyWinRatePct,
		FamilyAvgFeeNetR:      p.FamilyAvgFeeNetR,
		ExecutionContract:     p.ExecutionContract,
		EntryZone:             p.EntryZone,
		Invalidation:          p.Invalidation,
		Targets:               p.Targets,
		TP0Price:              p.TP0Price,
		TP1Price:              p.TP1Price,
		TP2Price:              p.TP2Price,
		PriceContext:          p.PriceContext,
		DerivativesContext:    p.DerivativesContext,
		DataFreshness:         p.DataFreshness,
		ExecutionReadiness:    p.ExecutionReadiness,
		ExecutionContext:      p.ExecutionContext,
	}
}

func hunterV7ResolveLivePriceTiming(coin CandidateCoin) *HunterV7LivePriceTiming {
	if coin.V7LivePriceTiming != nil {
		return coin.V7LivePriceTiming
	}
	return BuildHunterV7LivePriceTiming(coin, 0, HunterV7ExecutionGeometry{})
}

func marshalHunterV7JSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(data)
}
