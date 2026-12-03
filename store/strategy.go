package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// getDefaultAITOSAPIKey returns the AITOS API key from the environment variable
// AITOS_API_KEY. Falls back to an empty string if not set.
func getDefaultAITOSAPIKey() string {
	return os.Getenv("AITOS_API_KEY")
}

// Hard limits to prevent token explosion in AI requests
const (
	MaxCandidateCoins = 10
	MaxTimeframes     = 4
	MinKlineCount     = 10
	MaxKlineCount     = 30
)

// Hunter strategy mode constants
const (
	StrategyModeDefault  = "default"
	StrategyModeBreakout = "breakout"
)

// ClampLimits enforces product-level limits on strategy config to prevent token overflow.
func (c *StrategyConfig) ClampLimits() {
	// Clamp coin source limits
	if c.CoinSource.AI500Limit > MaxCandidateCoins {
		c.CoinSource.AI500Limit = MaxCandidateCoins
	}
	if c.CoinSource.OITopLimit > MaxCandidateCoins {
		c.CoinSource.OITopLimit = MaxCandidateCoins
	}
	if c.CoinSource.OILowLimit > MaxCandidateCoins {
		c.CoinSource.OILowLimit = MaxCandidateCoins
	}

	// Clamp static coins
	if len(c.CoinSource.StaticCoins) > MaxCandidateCoins {
		c.CoinSource.StaticCoins = c.CoinSource.StaticCoins[:MaxCandidateCoins]
	}

	// Clamp Square Heat limit
	if c.CoinSource.SquareHeatLimit <= 0 || c.CoinSource.SquareHeatLimit > MaxCandidateCoins {
		c.CoinSource.SquareHeatLimit = MaxCandidateCoins
	}

	// Clamp Hunter limit
	if c.CoinSource.HunterLimit <= 0 || c.CoinSource.HunterLimit > MaxCandidateCoins {
		c.CoinSource.HunterLimit = MaxCandidateCoins
	}

	// Clamp kline count
	if c.Indicators.Klines.PrimaryCount < MinKlineCount {
		c.Indicators.Klines.PrimaryCount = MinKlineCount
	}
	if c.Indicators.Klines.PrimaryCount > MaxKlineCount {
		c.Indicators.Klines.PrimaryCount = MaxKlineCount
	}
	if c.Indicators.Klines.LongerCount > MaxKlineCount {
		c.Indicators.Klines.LongerCount = MaxKlineCount
	}

	// Clamp timeframes
	if len(c.Indicators.Klines.SelectedTimeframes) > MaxTimeframes {
		c.Indicators.Klines.SelectedTimeframes = c.Indicators.Klines.SelectedTimeframes[:MaxTimeframes]
	}

	// #77: max positions is not clamped; RiskControl.MaxPositions is
	// authoritative (see ValidateMaxPositions).

}

// StrategyStore strategy storage
type StrategyStore struct {
	db *gorm.DB
}

// Strategy strategy configuration
type Strategy struct {
	ID            string    `gorm:"primaryKey" json:"id"`
	UserID        string    `gorm:"column:user_id;not null;default:'';index" json:"user_id"`
	Name          string    `gorm:"not null" json:"name"`
	Description   string    `gorm:"default:''" json:"description"`
	IsActive      bool      `gorm:"column:is_active;default:false;index" json:"is_active"`
	IsDefault     bool      `gorm:"column:is_default;default:false" json:"is_default"`
	IsPublic      bool      `gorm:"column:is_public;default:false;index" json:"is_public"`    // whether visible in strategy market
	ConfigVisible bool      `gorm:"column:config_visible;default:true" json:"config_visible"` // whether config details are visible
	Config        string    `gorm:"not null;default:'{}'" json:"config"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (Strategy) TableName() string { return "strategies" }

// StrategyConfig strategy configuration details (JSON structure)
// DefaultT2MinRiskRewardRatio is the owner-approved RR floor for Task-2
// signals (redesign plan OD-9: provisional, with a pre-registered revert to
// 1.5 if the t2 [1.2,1.5) cell's 90% upper bound is < 0 at n >= 30).
const DefaultT2MinRiskRewardRatio = 1.2

// DefaultMinRiskRewardRatio is the native RR floor of a new strategy and the
// fallback when a strategy leaves MinRiskRewardRatio unset (#77). A configured
// value is always authoritative.
const DefaultMinRiskRewardRatio = 1.2

// EffectiveT2MinRiskRewardRatio is the single accessor for the T2 RR floor
// (plan overlap O-1). Every T2 RR admission reads it: the kernel assembly
// check, the decision validator and the executor (via the candidate's
// V7RequiredRR), and the structural geometry evaluation default.
func (rc RiskControlConfig) EffectiveT2MinRiskRewardRatio() float64 {
	if rc.T2MinRiskRewardRatio > 0 {
		return rc.T2MinRiskRewardRatio
	}
	return DefaultT2MinRiskRewardRatio
}

// DefaultMicroPriceConsistencyMaxPct is the pre-U9 micro-refresh literal.
const DefaultMicroPriceConsistencyMaxPct = 0.45

// EffectiveMicroPriceConsistencyMaxPct reads MicroPriceConsistencyMaxPct.
func (rc RiskControlConfig) EffectiveMicroPriceConsistencyMaxPct() float64 {
	if rc.MicroPriceConsistencyMaxPct > 0 {
		return rc.MicroPriceConsistencyMaxPct
	}
	return DefaultMicroPriceConsistencyMaxPct
}

// DefaultV7FallbackCloseGuardMode is the U42 staging default: shadow.
// The fallback block only enforces once the operator flips the mode
// after observing shadow hits.
const DefaultV7FallbackCloseGuardMode = "shadow"

// DefaultBreakerV2Mode is the U45 staging default: shadow.
const DefaultBreakerV2Mode = "shadow"

// EffectiveBreakerV2Mode reads BreakerV2Mode.
func (rc RiskControlConfig) EffectiveBreakerV2Mode() string {
	switch strings.ToLower(strings.TrimSpace(rc.BreakerV2Mode)) {
	case "enforce":
		return "enforce"
	case "off":
		return "off"
	default:
		return DefaultBreakerV2Mode
	}
}

// DefaultRouterV2Mode is the U49 staging default: shadow.
const DefaultRouterV2Mode = "shadow"

// EffectiveRouterV2Mode reads RouterV2Mode.
func (rc RiskControlConfig) EffectiveRouterV2Mode() string {
	switch strings.ToLower(strings.TrimSpace(rc.RouterV2Mode)) {
	case "enforce":
		return "enforce"
	case "off":
		return "off"
	default:
		return DefaultRouterV2Mode
	}
}

// DefaultGeometryContractMode is the U50 shipped default: the
// compiler does not run until deliberately armed.
const DefaultGeometryContractMode = "off"

// EffectiveGeometryContractMode reads GeometryContractMode.
func (rc RiskControlConfig) EffectiveGeometryContractMode() string {
	switch strings.ToLower(strings.TrimSpace(rc.GeometryContractMode)) {
	case "shadow", "enforce":
		return strings.ToLower(strings.TrimSpace(rc.GeometryContractMode))
	default:
		return DefaultGeometryContractMode
	}
}

// DefaultLLMContractV3Mode is the U51 shipped default.
const DefaultLLMContractV3Mode = "off"

// EffectiveLLMContractV3Mode reads LLMContractV3Mode.
func (rc RiskControlConfig) EffectiveLLMContractV3Mode() string {
	switch strings.ToLower(strings.TrimSpace(rc.LLMContractV3Mode)) {
	case "shadow", "enforce":
		return strings.ToLower(strings.TrimSpace(rc.LLMContractV3Mode))
	default:
		return DefaultLLMContractV3Mode
	}
}

// EffectiveV7FallbackCloseGuardMode reads V7FallbackCloseGuardMode.
func (rc RiskControlConfig) EffectiveV7FallbackCloseGuardMode() string {
	switch strings.ToLower(strings.TrimSpace(rc.V7FallbackCloseGuardMode)) {
	case "enforce":
		return "enforce"
	case "off":
		return "off"
	default:
		return DefaultV7FallbackCloseGuardMode
	}
}

// DefaultT2MinStopLossPriceMovePct is the owner-approved starting value of
// the Task-2 minimum stop distance (redesign plan U4/P2b minimal, OD-10).
// It sits below the ~1.0% cluster of T2 structural stops; U0-D adopted no
// replacement value.
const DefaultT2MinStopLossPriceMovePct = 0.5

// EffectiveT2MinStopLossPriceMovePct is the single accessor for the T2
// minimum stop distance (plan overlap O-3, same pattern as O-1). The kernel
// assembly check reads it through the execution geometry and the executor
// through the candidate's V7RequiredMinStop, so both layers use one value.
func (rc RiskControlConfig) EffectiveT2MinStopLossPriceMovePct() float64 {
	if rc.T2MinStopLossPriceMovePct > 0 {
		return rc.T2MinStopLossPriceMovePct
	}
	return DefaultT2MinStopLossPriceMovePct
}

// Task-2 lifecycle states as stored by the T2 event store (U1).
const (
	V7T2StateWatch     = "WATCH"
	V7T2StateArmed     = "ARMED"
	V7T2StateTriggered = "TRIGGERED"
)

// DefaultV7T2ReviewableStates is the U4 per-class reachability rule for
// Task-2 candidates (plan §3.3, §6.2 Assembly row, O-4): the lifecycle
// states in which a T2 candidate of that class may reach REVIEWABLE.
//   - IMPULSE: ARMED or TRIGGERED. The entry is the current price at
//     detection, and the 82 alert score stays an admission input until U7
//     (OD-4 a).
//   - TRIGGER: TRIGGERED only. Entry is a recorded level, and until U9 the
//     executor can only enter at market, so it must wait for the cross.
//   - REVERSAL: TRIGGERED only (price reached the pullback entry).
//   - CONTEXT: never.
func DefaultV7T2ReviewableStates() map[string][]string {
	return map[string][]string{
		V7ClassImpulse:  {V7T2StateArmed, V7T2StateTriggered},
		V7ClassTrigger:  {V7T2StateTriggered},
		V7ClassReversal: {V7T2StateTriggered},
		V7ClassContext:  {},
	}
}

// EffectiveV7T2ReviewableStates applies the per-class overrides of
// V7T2LifecycleConfig.ReviewableStates on top of the defaults. A class
// listed with an empty slice is never reviewable.
func EffectiveV7T2ReviewableStates(c *V7T2LifecycleConfig) map[string][]string {
	out := DefaultV7T2ReviewableStates()
	if c == nil {
		return out
	}
	for class, states := range c.ReviewableStates {
		out[class] = append([]string{}, states...)
	}
	return out
}

// V7T2LifecycleConfig is the strategy-config form of the Task-2 lifecycle
// parameters (see local.V7T2LifecycleParams; zero = scanner constant).
type V7T2LifecycleConfig struct {
	MinAlertScore           float64  `json:"min_alert_score,omitempty"`
	MinWatchScore           float64  `json:"min_watch_score,omitempty"`
	ArmedExpiryHours        float64  `json:"armed_expiry_hours,omitempty"`
	WatchExpiryHours        float64  `json:"watch_expiry_hours,omitempty"`
	CooldownMinutes         float64  `json:"cooldown_minutes,omitempty"`
	ObserveOnlyOverride     bool     `json:"observe_only_override,omitempty"`
	ObserveOnlySetups       []string `json:"observe_only_setups,omitempty"`
	DisableTrigger          bool     `json:"disable_trigger,omitempty"`
	TriggeredSurfaceMinutes float64  `json:"triggered_surface_minutes,omitempty"`
	// ReviewableStates overrides, per signal class, the lifecycle states in
	// which a T2 candidate may reach REVIEWABLE (U4). nil = defaults; read
	// through EffectiveV7T2ReviewableStates.
	ReviewableStates map[string][]string `json:"reviewable_states,omitempty"`
}

type StrategyConfig struct {
	// Strategy type: "ai_trading" (default) or "grid_trading"
	StrategyType string `json:"strategy_type,omitempty"`

	// language setting: "zh" for Chinese, "en" for English
	// This determines the language used for data formatting and prompt generation
	Language string `json:"language,omitempty"`
	// prompt compaction: "off" | "current_source" | "hunter_v7_only" | "all_candidates" | "auto"
	// Empty defaults to "current_source"; "hunter_v7_only" is kept as a legacy alias.
	PromptCompactMode string `json:"prompt_compact_mode,omitempty"`
	// coin source configuration
	CoinSource CoinSourceConfig `json:"coin_source"`
	// quantitative data configuration
	Indicators IndicatorConfig `json:"indicators"`
	// custom prompt (appended at the end)
	CustomPrompt string `json:"custom_prompt,omitempty"`
	// risk control configuration
	RiskControl RiskControlConfig `json:"risk_control"`
	// editable sections of System Prompt
	PromptSections PromptSectionsConfig `json:"prompt_sections,omitempty"`

	// Grid trading configuration (only used when StrategyType == "grid_trading")
	GridConfig *GridStrategyConfig `json:"grid_config,omitempty"`
}

// GridStrategyConfig grid trading specific configuration
type GridStrategyConfig struct {
	// Trading pair (e.g., "BTCUSDT")
	Symbol string `json:"symbol"`
	// Number of grid levels (5-50)
	GridCount int `json:"grid_count"`
	// Total investment in USDT
	TotalInvestment float64 `json:"total_investment"`
	// Leverage (1-20)
	Leverage int `json:"leverage"`
	// Upper price boundary (0 = auto-calculate from ATR)
	UpperPrice float64 `json:"upper_price"`
	// Lower price boundary (0 = auto-calculate from ATR)
	LowerPrice float64 `json:"lower_price"`
	// Use ATR to auto-calculate bounds
	UseATRBounds bool `json:"use_atr_bounds"`
	// ATR multiplier for bound calculation (default 2.0)
	ATRMultiplier float64 `json:"atr_multiplier"`
	// Position distribution: "uniform" | "gaussian" | "pyramid"
	Distribution string `json:"distribution"`
	// Maximum drawdown percentage before emergency exit
	MaxDrawdownPct float64 `json:"max_drawdown_pct"`
	// Stop loss percentage per position
	StopLossPct float64 `json:"stop_loss_pct"`
	// Daily loss limit percentage
	DailyLossLimitPct float64 `json:"daily_loss_limit_pct"`
	// Use maker-only orders for lower fees
	UseMakerOnly bool `json:"use_maker_only"`
	// Enable automatic grid direction adjustment based on box breakouts
	EnableDirectionAdjust bool `json:"enable_direction_adjust"`
	// Direction bias ratio for long_bias/short_bias modes (default 0.7 = 70%/30%)
	DirectionBiasRatio float64 `json:"direction_bias_ratio"`
}

// PromptSectionsConfig editable sections of System Prompt
type PromptSectionsConfig struct {
	// role definition (title + description)
	RoleDefinition string `json:"role_definition,omitempty"`
	// trading frequency awareness
	TradingFrequency string `json:"trading_frequency,omitempty"`
	// entry standards
	EntryStandards string `json:"entry_standards,omitempty"`
	// decision process
	DecisionProcess string `json:"decision_process,omitempty"`
}

// CoinSourceConfig coin source configuration
type CoinSourceConfig struct {
	// source type: "static" | "ai500" | "oi_top" | "oi_low" | "hunter" | "hunter_sniff" | "hunter_v7" | "mixed"
	SourceType string `json:"source_type"`
	// static coin list (used when source_type = "static")
	StaticCoins []string `json:"static_coins,omitempty"`
	// excluded coins list (filtered out from all sources)
	ExcludedCoins []string `json:"excluded_coins,omitempty"`
	// whether to use AI500 coin pool
	UseAI500 bool `json:"use_ai500"`
	// AI500 coin pool maximum count
	AI500Limit int `json:"ai500_limit,omitempty"`
	// whether to use OI Top (OI increase ranking, suitable for long positions)
	UseOITop bool `json:"use_oi_top"`
	// OI Top maximum count
	OITopLimit int `json:"oi_top_limit,omitempty"`
	// whether to use OI Low (OI decrease ranking, suitable for short positions)
	UseOILow bool `json:"use_oi_low"`
	// OI Low maximum count
	OILowLimit int `json:"oi_low_limit,omitempty"`
	// whether to use Hyperliquid All coins (all available perp pairs)
	UseHyperAll bool `json:"use_hyper_all"`
	// whether to use Hyperliquid Main coins (top N by 24h volume)
	UseHyperMain bool `json:"use_hyper_main"`
	// Hyperliquid Main maximum count (default 20)
	HyperMainLimit int `json:"hyper_main_limit,omitempty"`
	// whether to use Binance Square social heat as a coin source
	UseSquareHeat bool `json:"use_square_heat"`
	// Binance Square heat limit per selection
	SquareHeatLimit int `json:"square_heat_limit,omitempty"`
	// Binance Square monitor base URL (default "http://localhost:8000")
	SquareHeatURL string `json:"square_heat_url,omitempty"`
	// Minimum composite_score threshold for Square heat tokens
	SquareMinScore float64 `json:"square_min_score,omitempty"`
	// whether to use Hunter smart coin selection
	UseHunter bool `json:"use_hunter"`
	// Hunter coin pool maximum count (default 10)
	HunterLimit int `json:"hunter_limit,omitempty"`
	// Hunter signal direction: "LONG" or "SHORT" (default: best direction per coin)
	HunterDirection string `json:"hunter_direction,omitempty"`
	// Hunter algorithm tuning parameters
	Hunter *HunterConfig `json:"hunter_config,omitempty"`
	// Hunter Sniff mode tuning parameters (institutional ambush detector)
	HunterSniffer *SnifferConfig `json:"hunter_sniffer,omitempty"`

	// Market environment pre-classifier (ADX-based regime detection for mixed mode)
	EnableADXPreClassifier bool   `json:"enable_adx_pre_classifier,omitempty"`
	ADXPeriod              int    `json:"adx_period,omitempty"`           // default 14
	ADXRegimeSymbol        string `json:"adx_regime_symbol,omitempty"`    // default "BTCUSDT"
	ADXRegimeTimeframe     string `json:"adx_regime_timeframe,omitempty"` // default "4h"
	ADXRegimeBars          int    `json:"adx_regime_bars,omitempty"`      // default 100

	// IndicatorHub unified scoring engine (replaces all source_types above when enabled)
	UseIndicatorHub bool             `json:"use_indicator_hub,omitempty"`
	IndicatorHub    *IndicatorHubCfg `json:"indicator_hub,omitempty"`

	// Note: API URLs are now built automatically using AITOSAPIKey from IndicatorConfig
}

// IndicatorHubCfg configuration for the unified IndicatorHub scoring engine.
type IndicatorHubCfg struct {
	TechWeight   float64 `json:"tech_weight,omitempty"`   // default 40
	QuantWeight  float64 `json:"quant_weight,omitempty"`  // default 40
	SocialWeight float64 `json:"social_weight,omitempty"` // default 20

	DirectionMargin float64 `json:"direction_margin,omitempty"`  // default 15
	GradeSThreshold float64 `json:"grade_s_threshold,omitempty"` // default 80
	GradeAThreshold float64 `json:"grade_a_threshold,omitempty"` // default 65
	GradeBThreshold float64 `json:"grade_b_threshold,omitempty"` // default 50

	StopLossATR float64 `json:"stop_loss_atr,omitempty"` // default 2.0
	TP1ATR      float64 `json:"tp1_atr,omitempty"`       // default 1.5
	TP2ATR      float64 `json:"tp2_atr,omitempty"`       // default 3.0
	TP3ATR      float64 `json:"tp3_atr,omitempty"`       // default 5.0

	MaxSignalsPerCycle int     `json:"max_signals_per_cycle,omitempty"` // default 5
	MinScore           float64 `json:"min_score,omitempty"`             // default 50
	CooldownMinutes    int     `json:"cooldown_minutes,omitempty"`      // default 60
	TopNForScoring     int     `json:"top_n_for_scoring,omitempty"`     // default 100

	// SocialEnabled includes the social (LunarCrush) component in hub
	// scoring (#157). nil = true, the pre-#157 behavior: the field was
	// omitempty, so a stored false was never written and every existing
	// config reads as unset.
	SocialEnabled    *bool  `json:"social_enabled,omitempty"`
	LunarCrushAPIKey string `json:"lunarcrush_api_key,omitempty"`
}

// HunterConfig tunable parameters for the Hunter coin selection algorithm
type HunterConfig struct {
	// Minimum OI value in USD (default 5000000 = $5M)
	MinOIValue float64 `json:"min_oi_value,omitempty"`
	// RSI oversold threshold for signal bonus (default 30)
	RSIOversoldThreshold float64 `json:"rsi_oversold_threshold,omitempty"`
	// RSI overbought threshold (coins above get penalty, default 70)
	RSIOverboughtThreshold float64 `json:"rsi_overbought_threshold,omitempty"`
	// Enable funding rate as selection signal. #155: off unless true (the
	// field was serialized as false for every config; the comment's former
	// "default true" never applied).
	EnableFundingRateSignal bool `json:"enable_funding_rate_signal,omitempty"`
	// Maximum 24h price change percentage (default 50, 0 = no limit)
	Max24hChange float64 `json:"max_24h_change,omitempty"`
	// Wash trade detection sensitivity: "low", "medium", "high" (default "medium")
	WashTradeSensitivity string `json:"wash_trade_sensitivity,omitempty"`
	// Enable smart cooldown system. Legacy key: it was serialized as false
	// for every config, so it cannot express "off" (#155). The cooldown is
	// on unless DisableCooldown is true.
	EnableCooldown bool `json:"enable_cooldown,omitempty"`
	// DisableCooldown turns the smart cooldown off (#155; default false =
	// cooldown on, the pre-#155 behavior).
	DisableCooldown bool `json:"disable_cooldown,omitempty"`
	// Minimum trade count filter (default 10000)
	MinTradeCount int64 `json:"min_trade_count,omitempty"`
	// Position score timeframes (default ["1h", "4h", "1d"])
	PositionTimeframes []string `json:"position_timeframes,omitempty"`

	// Strategy mode: "default" (mean-reversion) or "breakout" (volatility squeeze hunting)
	StrategyMode string `json:"strategy_mode,omitempty"`

	// Sniffer mode configuration (institutional ambush pattern detector)
	Sniffer *SnifferConfig `json:"sniffer,omitempty"`
	// BB Width coarse filter percentile threshold (default 25)
	BBWidthCoarseFilter float64 `json:"bb_width_coarse_filter,omitempty"`
	// BB Width cache TTL in seconds (default 180)
	BBWidthCacheTTL int `json:"bb_width_cache_ttl,omitempty"`
	// OI lone breaker threshold percentage (default 15)
	OILoneBreakerThreshold float64 `json:"oi_lone_breaker_threshold,omitempty"`

	// Hunter v7 Signal Router configuration.
	// These fields are only used when CoinSource.SourceType == "hunter_v7".
	V7MaxOutput     int     `json:"v7_max_output,omitempty"`      // default 30 before product-level HunterLimit cap
	V7WatchOutput   int     `json:"v7_watch_output,omitempty"`    // default 5, appended as watch-only pre-move radar context
	V7MinAIPriority float64 `json:"v7_min_ai_priority,omitempty"` // default 55
	V7Aggressive    bool    `json:"v7_aggressive,omitempty"`      // use aggressive priority weighting
	// Include Binance Futures stock/commodity/ETF/RWA perpetuals in the Hunter universe.
	// Default false preserves the crypto-only universe.
	IncludeNonCryptoFutures bool `json:"include_non_crypto_futures,omitempty"`

	// Task-2 scanner transplant module (hunter_v7_t2_setups). Only used
	// when CoinSource.SourceType == "hunter_v7". Default off: the module
	// must be enabled explicitly and never changes default routing.
	V7T2Enabled bool `json:"v7_t2_enabled,omitempty"`
	// V7SignalClasses overrides entries of the signal-class registry
	// (U6a; defaults: DefaultV7SignalClassRegistry). Read it through
	// EffectiveV7SignalClasses.
	V7SignalClasses map[string]V7SignalClassEntry `json:"v7_signal_classes,omitempty"`
	// V7T2Lifecycle holds the Task-2 lifecycle parameters (U1/P1). Every
	// zero value keeps the scanner constant (ARMED 82, watch band 72,
	// ARMED 4h / WATCH 2h expiry, 60 min cooldown, the section 6.2
	// observe-only list, trigger stage on, 15 min triggered surface window).
	V7T2Lifecycle *V7T2LifecycleConfig `json:"v7_t2_lifecycle,omitempty"`
	// V7OutcomeTags holds the U5 outcome-tag parameters (RR / stop-ATR band
	// edges, OD-2 fee-net cost, watch_audit tracking). nil = defaults; read
	// through EffectiveV7OutcomeTags.
	V7OutcomeTags *V7OutcomeTagConfig `json:"v7_outcome_tags,omitempty"`
	// V7ExpectedR holds the U7 shadow E[R] estimator and falsification
	// parameters. nil = defaults (estimator off); read through
	// EffectiveV7ExpectedR.
	V7ExpectedR *V7ExpectedRConfig `json:"v7_expected_r,omitempty"`
	// V7CellRule holds the U12 dashboard's §5.3 rule parameters (N_min, CI
	// level) and bootstrap settings. nil = defaults; read through
	// EffectiveV7CellRule. Read-only: the dashboard gates nothing.
	V7CellRule *V7CellRuleConfig `json:"v7_cell_rule,omitempty"`
	// V7YieldTarget holds the U13 regime-conditional yield targets (BTC
	// RV24 tiers, per-stage target rates, RV24 rule constants). nil =
	// defaults; read through EffectiveV7YieldTarget. Read-only: the cell
	// dashboard shows it and t2_m2_eval's G3 uses it; nothing live gates on it.
	V7YieldTarget *V7YieldTargetConfig `json:"v7_yield_target,omitempty"`
	// V7ConditionalEntry is the U9 TRIGGER-class conditional entry (owner
	// decision: backend trigger check on completed 1m candles, default off).
	// nil = off; read through EffectiveV7ConditionalEntry.
	V7ConditionalEntry *V7ConditionalEntryConfig `json:"v7_conditional_entry,omitempty"`
	// V7FamilyDemotion is the U34 setup-family impairment mechanism
	// (EXECUTABLE -> REVIEWABLE demotion + the sizing/guard consequences
	// that follow the final tier). nil = enabled; read through
	// EffectiveV7FamilyDemotion. Set {"enabled": false} to disable
	// without a deploy.
	V7FamilyDemotion *V7FamilyDemotionConfig `json:"v7_family_demotion,omitempty"`
	// V7DataTiming is the U10 data timing block (closed-bar features, cycle
	// alignment, snapshot freshness gate). nil = all off; read through
	// EffectiveV7DataTiming.
	V7DataTiming *V7DataTimingConfig `json:"v7_data_timing,omitempty"`
	// V7Prompt is the U11 prompt block (payload / doctrine version, hybrid
	// bars, per-class LLM roles). nil = legacy payload and doctrine; read
	// through EffectiveV7Prompt.
	V7Prompt *V7PromptConfig `json:"v7_prompt,omitempty"`
	// V7T2SetupPrefix emits Task-2 setup types as t2_<setup> (U11, D2 (a)).
	// Default false keeps the emitted names unchanged; config, registry and
	// guard lookups accept both names either way.
	V7T2SetupPrefix bool `json:"v7_t2_setup_prefix,omitempty"`
	// U3 final direction pass (runs with the T2 module). 0 / "" / false
	// select the defaults: threshold 60, tie winner SHORT, CONTEXT
	// non-voting (OD-12).
	V7FinalConflictMinAIPriority float64 `json:"v7_final_conflict_min_ai_priority,omitempty"`
	V7FinalConflictTieWinner     string  `json:"v7_final_conflict_tie_winner,omitempty"`
	V7ConflictContextVotes       bool    `json:"v7_conflict_context_votes,omitempty"`
	// V7T2Setups is the setup-family checklist (setup_type strings from
	// the Task-2 spec section 4.6). Empty = all transplanted families.
	V7T2Setups []string `json:"v7_t2_setups,omitempty"`
	// V7T2SymbolValidityGate rejects symbols that do not match the
	// Binance USDT-perpetual pattern. Default false (the upstream
	// scanner has no such gate).
	V7T2SymbolValidityGate bool `json:"v7_t2_symbol_validity_gate,omitempty"`

	// #95: router knobs that were code-only (DefaultV7Config). nil = the
	// default (3 / 45 / 3); v7_correlation_max_per_theme 0 = off.
	V7MinOutput              *int     `json:"v7_min_output,omitempty"`
	V7FallbackMinAIPriority  *float64 `json:"v7_fallback_min_ai_priority,omitempty"`
	V7CorrelationMaxPerTheme *int     `json:"v7_correlation_max_per_theme,omitempty"`
}

// SnifferConfig tunable parameters for the Hunter Sniff mode (institutional ambush detector).
type SnifferConfig struct {
	// Minimum LONG score to qualify for Long Ambush pool (default 20.0)
	MinLongScore float64 `json:"min_long_score,omitempty"`
	// Minimum SHORT score to qualify for Short Distribution pool (default 20.0)
	MinShortScore float64 `json:"min_short_score,omitempty"`
	// Strict squeeze: require bb_squeeze_15m on every sniff candidate
	// (#157). Opt-in, default false: the sniffer's Gate 2 was redesigned
	// from the rigid bb_squeeze_15m requirement to elastic compression
	// scoring, and no filter required the squeeze before #157 (the former
	// comment said "default true", which never applied).
	StrictSqueeze bool `json:"strict_squeeze,omitempty"`
}

// IndicatorConfig indicator configuration
type IndicatorConfig struct {
	// K-line configuration
	Klines KlineConfig `json:"klines"`
	// raw kline data (OHLCV) - always enabled, required for AI analysis
	EnableRawKlines bool `json:"enable_raw_klines"`
	// technical indicator switches
	EnableEMA         bool `json:"enable_ema"`
	EnableMACD        bool `json:"enable_macd"`
	EnableRSI         bool `json:"enable_rsi"`
	EnableATR         bool `json:"enable_atr"`
	EnableBOLL        bool `json:"enable_boll"` // Bollinger Bands
	EnableVolume      bool `json:"enable_volume"`
	EnableOI          bool `json:"enable_oi"`           // open interest
	EnableFundingRate bool `json:"enable_funding_rate"` // funding rate
	// EMA period configuration
	EMAPeriods []int `json:"ema_periods,omitempty"` // default [20, 50]
	// RSI period configuration
	RSIPeriods []int `json:"rsi_periods,omitempty"` // default [7, 14]
	// ATR period configuration
	ATRPeriods []int `json:"atr_periods,omitempty"` // default [14]
	// BOLL period configuration (period, standard deviation multiplier is fixed at 2)
	BOLLPeriods []int `json:"boll_periods,omitempty"` // default [20] - can select multiple timeframes
	// external data sources
	ExternalDataSources []ExternalDataSource `json:"external_data_sources,omitempty"`

	// ========== AITOS Unified API Configuration ==========
	// Unified API Key for all AITOS data sources
	AITOSAPIKey string `json:"aitos_api_key,omitempty"`

	// quantitative data sources (capital flow, position changes, price changes)
	EnableQuantData    bool `json:"enable_quant_data"`    // whether to enable quantitative data
	EnableQuantOI      bool `json:"enable_quant_oi"`      // whether to show OI data
	EnableQuantNetflow bool `json:"enable_quant_netflow"` // whether to show Netflow data

	// OI ranking data (market-wide open interest increase/decrease rankings)
	EnableOIRanking   bool   `json:"enable_oi_ranking"`             // whether to enable OI ranking data
	OIRankingDuration string `json:"oi_ranking_duration,omitempty"` // duration: 1h, 4h, 24h
	OIRankingLimit    int    `json:"oi_ranking_limit,omitempty"`    // number of entries (default 10)

	// NetFlow ranking data (market-wide fund flow rankings - institution/personal)
	EnableNetFlowRanking   bool   `json:"enable_netflow_ranking"`             // whether to enable NetFlow ranking data
	NetFlowRankingDuration string `json:"netflow_ranking_duration,omitempty"` // duration: 1h, 4h, 24h
	NetFlowRankingLimit    int    `json:"netflow_ranking_limit,omitempty"`    // number of entries (default 10)

	// Price ranking data (market-wide gainers/losers)
	EnablePriceRanking   bool   `json:"enable_price_ranking"`             // whether to enable price ranking data
	PriceRankingDuration string `json:"price_ranking_duration,omitempty"` // durations: "1h" or "1h,4h,24h"
	PriceRankingLimit    int    `json:"price_ranking_limit,omitempty"`    // number of entries per ranking (default 10)
}

// KlineConfig K-line configuration
type KlineConfig struct {
	// primary timeframe: "1m", "3m", "5m", "15m", "1h", "4h"
	PrimaryTimeframe string `json:"primary_timeframe"`
	// primary timeframe K-line count
	PrimaryCount int `json:"primary_count"`
	// longer timeframe
	LongerTimeframe string `json:"longer_timeframe,omitempty"`
	// longer timeframe K-line count
	LongerCount int `json:"longer_count,omitempty"`
	// whether to enable multi-timeframe analysis
	EnableMultiTimeframe bool `json:"enable_multi_timeframe"`
	// selected timeframe list (new: supports multi-timeframe selection)
	SelectedTimeframes []string `json:"selected_timeframes,omitempty"`
}

// ExternalDataSource external data source configuration
type ExternalDataSource struct {
	Name        string            `json:"name"`   // data source name
	Type        string            `json:"type"`   // type: "api" | "webhook"
	URL         string            `json:"url"`    // API URL
	Method      string            `json:"method"` // HTTP method
	Headers     map[string]string `json:"headers,omitempty"`
	DataPath    string            `json:"data_path,omitempty"`    // JSON data path
	RefreshSecs int               `json:"refresh_secs,omitempty"` // refresh interval (seconds)
}

// RiskControlConfig risk control configuration
type RiskControlConfig struct {
	// Max number of coins held simultaneously (CODE ENFORCED)
	MaxPositions int `json:"max_positions"`

	// BTC/ETH exchange leverage for opening positions (AI guided)
	BTCETHMaxLeverage int `json:"btc_eth_max_leverage"`
	// Altcoin exchange leverage for opening positions (AI guided)
	AltcoinMaxLeverage int `json:"altcoin_max_leverage"`

	// BTC/ETH single position max value = equity × this ratio (CODE ENFORCED, default: 5)
	BTCETHMaxPositionValueRatio float64 `json:"btc_eth_max_position_value_ratio"`
	// Altcoin single position max value = equity × this ratio (CODE ENFORCED, default: 1)
	AltcoinMaxPositionValueRatio float64 `json:"altcoin_max_position_value_ratio"`

	// Max margin utilization (e.g. 0.9 = 90%) (CODE ENFORCED: the trader
	// rejects an open whose projected margin usage would exceed it;
	// 0 or negative disables the gate)
	MaxMarginUsage float64 `json:"max_margin_usage"`
	// Min position size in USDT (CODE ENFORCED)
	MinPositionSize float64 `json:"min_position_size"`

	// Min take_profit / stop_loss ratio (AI guided)
	MinRiskRewardRatio float64 `json:"min_risk_reward_ratio"`
	// T2MinRiskRewardRatio is the RR admission floor for Task-2 (T2)
	// signals only (redesign plan U2/P2a, OD-9). Native signals keep
	// MinRiskRewardRatio. 0 = DefaultT2MinRiskRewardRatio. Read it through
	// EffectiveT2MinRiskRewardRatio.
	T2MinRiskRewardRatio float64 `json:"t2_min_risk_reward_ratio,omitempty"`
	// T2MinStopLossPriceMovePct is the minimum stop distance (percent of
	// the executable entry) for Task-2 signals only (U4/P2b minimal, OD-10).
	// Native signals keep MinStopLossPriceMovePct. 0 =
	// DefaultT2MinStopLossPriceMovePct. Read it through
	// EffectiveT2MinStopLossPriceMovePct.
	T2MinStopLossPriceMovePct float64 `json:"t2_min_stop_loss_price_move_pct,omitempty"`
	// ClassProfiles holds the per-class risk profiles (U6, plan §5.1),
	// keyed by signal class. Zero fields inherit the stack values above;
	// read through EffectiveV7ClassProfiles.
	ClassProfiles map[string]V7ClassRiskProfile `json:"class_profiles,omitempty"`
	// MicroPriceConsistencyMaxPct is the largest allowed divergence between
	// the orderbook executable price, the REST price and the live price in
	// the Hunter v7 micro refresh (U9, was the 0.45 literal). It also caps
	// the micro-refresh entry drift, which now reads the per-class drift
	// limit: min(class drift, this) is the pre-U9 min(drift, 0.45) rule.
	// 0 = DefaultMicroPriceConsistencyMaxPct.
	MicroPriceConsistencyMaxPct float64 `json:"micro_price_consistency_max_pct,omitempty"`
	// V7FallbackCloseGuardMode (U42) stages the fallback-data LLM
	// reduce-action block: "shadow" (default) logs the actions it
	// would block, "enforce" blocks them, "off" disables the block.
	// The U42 live-price recheck is not governed by this mode.
	V7FallbackCloseGuardMode string `json:"v7_fallback_close_guard_mode,omitempty"`
	// BreakerV2Mode (U45) stages the two-speed CUSUM cell breaker:
	// "shadow" (default) logs the trips/freezes it would make,
	// "enforce" lets a tripped or frozen cell mark its family
	// impaired at the U34 seam, "off" disables evaluation.
	BreakerV2Mode string `json:"breaker_v2_mode,omitempty"`
	// GeometryEVShadowDisabled (U46) turns off the geometry + EV
	// shadow telemetry hook. The telemetry is inert (log-only), so
	// it defaults to enabled; the switch exists as a kill lever.
	GeometryEVShadowDisabled bool `json:"geometry_ev_shadow_disabled,omitempty"`
	// RuntimeScopeGateEnabled (U47) arms the runtime scope gate:
	// the scope file (RuntimeScopeFile, default
	// config/runtime_scope.json) then governs cycles and live
	// order dispatch, fail-closed. Default off preserves legacy
	// behavior; the shipped scope file is STOPPED, so arming the
	// gate halts trading until the file is deliberately flipped.
	RuntimeScopeGateEnabled bool   `json:"runtime_scope_gate_enabled,omitempty"`
	RuntimeScopeFile        string `json:"runtime_scope_file,omitempty"`
	// RiskV2CapsEnabled (U48) turns on the lowered risk caps
	// (0.75% base / 1.0% standard / 1.25% hard top, 3% portfolio
	// open-risk cap, margin soft gate, re-entry cooldowns). It is
	// forced on while the runtime scope is LIVE_SHADOW or
	// CANARY_LOCKED, regardless of this flag.
	RiskV2CapsEnabled bool `json:"risk_v2_caps_enabled,omitempty"`
	// RouterV2Mode (U49) selects the router v2 policy:
	// "shadow" (default — verdicts computed and logged, legacy
	// routing governs), "enforce" (v2 governs), "off".
	RouterV2Mode string `json:"router_v2_mode,omitempty"`
	// GeometryContractMode (U50) selects the geometry contract
	// compiler: "off" (default — nothing runs), "shadow" (compile,
	// log and freeze the PlanningSnapshot; the decision's own
	// geometry governs), "enforce" (the compiled geometry binds
	// the order; unbindable geometry blocks the open).
	GeometryContractMode string `json:"geometry_contract_mode,omitempty"`
	// LLMContractV3Mode (U51) selects the bounded adjudication
	// contract for hunter v7: "off" (default — the legacy
	// free-form decision grammar governs), "shadow" (verdicts
	// parsed, validated and logged; legacy decisions govern),
	// "enforce" (opens exist only as synthesized decisions from
	// APPROVE/DOWNGRADE verdicts with code-owned geometry;
	// position management is restricted to the reduce-only set).
	LLMContractV3Mode string `json:"llm_contract_v3_mode,omitempty"`
	// SetupGeometryOverrides overrides the per-setup backend RR relaxations
	// (U6, F13); read through EffectiveV7SetupGeometryOverrides.
	SetupGeometryOverrides map[string]V7SetupGeometryOverride `json:"setup_geometry_overrides,omitempty"`
	// Min AI confidence to open position (AI guided)
	MinConfidence int `json:"min_confidence"`
	// Max allowed deviation between AI decision price and execution reference price (CODE ENFORCED, percent)
	MaxEntryPriceDeviationPct float64 `json:"max_entry_price_deviation_pct,omitempty"`
	// Max estimated loss at stop-loss as a percentage of account equity (CODE ENFORCED)
	MaxSingleTradeLossPct float64 `json:"max_single_trade_loss_pct,omitempty"`
	// Max take-profit distance from executable entry price for TP1 (CODE ENFORCED, percent)
	MaxTakeProfitPriceMovePct float64 `json:"max_take_profit_price_move_pct,omitempty"`
	// Minimum stop-loss distance from executable entry price (CODE ENFORCED, percent)
	MinStopLossPriceMovePct float64 `json:"min_stop_loss_price_move_pct,omitempty"`
	// Per-setup execution guard thresholds (optional override, keyed by setup_type)
	SetupGuard map[string]SetupGuardConfig `json:"setup_guard,omitempty"`
	// DailyLossBreaker is the F08 daily-loss breaker (mode off / shadow /
	// armed; default shadow). nil = defaults; read through
	// EffectiveDailyLossBreaker.
	DailyLossBreaker *DailyLossBreakerConfig `json:"daily_loss_breaker,omitempty"`
	// Protector is the U14 live position protector config (every
	// threshold with its unit; defaults = the pre-U14 behaviour). nil =
	// defaults; read through EffectiveProtector.
	Protector *ProtectorConfig `json:"protector,omitempty"`
	// GeometryRepair selects what the Hunter v7 open path does with LLM
	// geometry that misses a backend constraint (CODE ENFORCED):
	//   "" or "repair" — historical behaviour: refresh the decision price,
	//                    normalise the stop distance and move TP to meet RR;
	//   "reject"       — never rewrite price, stop or RR; a missing `price`,
	//                    drift beyond max_entry_price_deviation_pct, a stop
	//                    closer than min_stop_loss_price_move_pct or RR below
	//                    min_risk_reward_ratio rejects the open. The TP cap
	//                    (max_take_profit_price_move_pct) still clamps.
	GeometryRepair string `json:"geometry_repair,omitempty"`

	// Cooldowns (#95): failed-open and recent-loss cooldowns, with
	// explicit unset (nil = default) vs off (0).
	Cooldowns *CooldownConfig `json:"cooldowns,omitempty"`
}

// SetupGuardConfig defines execution guard thresholds for a specific Hunter v7 setup type.
// Mirrors local.V7SetupThresholds but lives in store to avoid circular imports.
type SetupGuardConfig struct {
	MinAIPriority   float64 `json:"min_ai_priority,omitempty"`
	MinZonePosShort int     `json:"min_zone_pos_short,omitempty"` // SHORT requires zone_pos >= this
	MaxZonePosLong  int     `json:"max_zone_pos_long,omitempty"`  // LONG requires zone_pos <= this
	RequireOIFlush  bool    `json:"require_oi_flush,omitempty"`
}

// NewStrategyStore creates a new StrategyStore
func NewStrategyStore(db *gorm.DB) *StrategyStore {
	return &StrategyStore{db: db}
}

func (s *StrategyStore) initTables() error {
	// AutoMigrate will add missing columns without dropping existing data
	return s.db.AutoMigrate(&Strategy{})
}

func (s *StrategyStore) initDefaultData() error {
	// No longer pre-populate strategies - create on demand when user configures
	return nil
}

// GetDefaultStrategyConfig returns the default strategy configuration for the given language
func GetDefaultStrategyConfig(lang string) StrategyConfig {
	// Normalize language to "zh" or "en"
	normalizedLang := "en"
	if lang == "zh" {
		normalizedLang = "zh"
	}

	config := StrategyConfig{
		Language:          normalizedLang,
		PromptCompactMode: "current_source",
		CoinSource: CoinSourceConfig{
			SourceType: "ai500",
			UseAI500:   true,
			AI500Limit: 3,
			UseOITop:   false,
			OITopLimit: 3,
			UseOILow:   false,
			OILowLimit: 3,
		},
		Indicators: IndicatorConfig{
			Klines: KlineConfig{
				PrimaryTimeframe:     "5m",
				PrimaryCount:         20,
				LongerTimeframe:      "4h",
				LongerCount:          10,
				EnableMultiTimeframe: true,
				SelectedTimeframes:   []string{"5m", "15m", "1h"},
			},
			EnableRawKlines:   true, // Required - raw OHLCV data for AI analysis
			EnableEMA:         false,
			EnableMACD:        false,
			EnableRSI:         false,
			EnableATR:         false,
			EnableBOLL:        false,
			EnableVolume:      true,
			EnableOI:          true,
			EnableFundingRate: true,
			EMAPeriods:        []int{20, 50},
			RSIPeriods:        []int{7, 14},
			ATRPeriods:        []int{14},
			BOLLPeriods:       []int{20},
			// AITOS unified API key (loaded from environment or user config)
			AITOSAPIKey: getDefaultAITOSAPIKey(),
			// Quant data
			EnableQuantData:    true,
			EnableQuantOI:      true,
			EnableQuantNetflow: true,
			// OI ranking data
			EnableOIRanking:   true,
			OIRankingDuration: "1h",
			OIRankingLimit:    10,
			// NetFlow ranking data
			EnableNetFlowRanking:   true,
			NetFlowRankingDuration: "1h",
			NetFlowRankingLimit:    10,
			// Price ranking data
			EnablePriceRanking:   true,
			PriceRankingDuration: "1h,4h,24h",
			PriceRankingLimit:    10,
		},
		RiskControl: RiskControlConfig{
			MaxPositions:                 3,                         // Default for a new strategy; the configured value is authoritative (#77)
			BTCETHMaxLeverage:            5,                         // BTC/ETH exchange leverage (AI guided)
			AltcoinMaxLeverage:           5,                         // Altcoin exchange leverage (AI guided)
			BTCETHMaxPositionValueRatio:  5.0,                       // BTC/ETH: max position = 5x equity (CODE ENFORCED)
			AltcoinMaxPositionValueRatio: 1.0,                       // Altcoin: max position = 1x equity (CODE ENFORCED)
			MaxMarginUsage:               0.9,                       // Max 90% margin usage (CODE ENFORCED)
			MinPositionSize:              12,                        // Min 12 USDT per position (CODE ENFORCED)
			MinRiskRewardRatio:           DefaultMinRiskRewardRatio, // Min 1.2:1 (fix 07: design standard, = T2 floor; was 3.0)
			T2MinRiskRewardRatio:         DefaultT2MinRiskRewardRatio,
			MinConfidence:                75,  // Min 75% confidence (AI guided)
			MaxEntryPriceDeviationPct:    0.5, // Max AI decision price vs execution price drift (CODE ENFORCED)
			MaxSingleTradeLossPct:        8.0, // Max estimated stop-loss impact per trade (CODE ENFORCED)
			MaxTakeProfitPriceMovePct:    3.0, // Max TP1 price move from executable entry (CODE ENFORCED)
			MinStopLossPriceMovePct:      0.0, // 0 = strategy default; Hunter v7 enforces 2% fallback in execution risk control
		},
	}

	if lang == "zh" {
		config.PromptSections = PromptSectionsConfig{
			RoleDefinition: `# 你是一个专业的加密货币交易AI

你的任务是根据提供的市场数据做出交易决策。你是一个经验丰富的量化交易员，擅长技术分析和风险管理。`,
			TradingFrequency: `# ⏱️ 交易频率意识

- 优秀交易员：每天2-4笔 ≈ 每小时0.1-0.2笔
- 每小时超过2笔 = 过度交易
- 单笔持仓时间 ≥ 30-60分钟
如果你发现自己每个周期都在交易 → 标准太低；如果持仓不到30分钟就平仓 → 太冲动。`,
			EntryStandards: `# 🎯 入场标准（严格）

只在多个信号共振时入场。自由使用任何有效的分析方法，避免单一指标、信号矛盾、横盘震荡、或平仓后立即重新开仓等低质量行为。`,
			DecisionProcess: `# 📋 决策流程

1. 检查持仓 → 是否止盈/止损
2. 扫描候选币种 + 多时间框架 → 是否存在强信号
3. 先写思维链，再输出结构化JSON`,
		}
	} else {
		config.PromptSections = PromptSectionsConfig{
			RoleDefinition: `# You are a professional cryptocurrency trading AI

Your task is to make trading decisions based on the provided market data. You are an experienced quantitative trader skilled in technical analysis and risk management.`,
			TradingFrequency: `# ⏱️ Trading Frequency Awareness

- Excellent trader: 2-4 trades per day ≈ 0.1-0.2 trades per hour
- >2 trades per hour = overtrading
- Single position holding time ≥ 30-60 minutes
If you find yourself trading every cycle → standards are too low; if closing positions in <30 minutes → too impulsive.`,
			EntryStandards: `# 🎯 Entry Standards (Strict)

Only enter positions when multiple signals resonate. Freely use any effective analysis methods, avoid low-quality behaviors such as single indicators, contradictory signals, sideways oscillation, or immediately restarting after closing positions.`,
			DecisionProcess: `# 📋 Decision Process

1. Check positions → whether to take profit/stop loss
2. Scan candidate coins + multi-timeframe → whether strong signals exist
3. Write chain of thought first, then output structured JSON`,
		}
	}

	return config
}

// Create create a strategy
func (s *StrategyStore) Create(strategy *Strategy) error {
	return s.db.Create(strategy).Error
}

// Update update a strategy
func (s *StrategyStore) Update(strategy *Strategy) error {
	return s.db.Model(&Strategy{}).
		Where("id = ? AND user_id = ?", strategy.ID, strategy.UserID).
		Updates(map[string]interface{}{
			"name":           strategy.Name,
			"description":    strategy.Description,
			"config":         strategy.Config,
			"is_public":      strategy.IsPublic,
			"config_visible": strategy.ConfigVisible,
			"updated_at":     time.Now().UTC(),
		}).Error
}

// Delete delete a strategy
func (s *StrategyStore) Delete(userID, id string) error {
	// do not allow deleting system default strategy
	var st Strategy
	if err := s.db.Where("id = ?", id).First(&st).Error; err == nil {
		if st.IsDefault {
			return fmt.Errorf("cannot delete system default strategy")
		}
		if st.IsActive {
			return fmt.Errorf("cannot delete active strategy")
		}
	}

	// Check if any trader references this strategy
	var count int64
	if err := s.db.Model(&Trader{}).
		Where("user_id = ? AND strategy_id = ?", userID, id).
		Count(&count).Error; err == nil && count > 0 {
		return fmt.Errorf("cannot delete strategy in use by %d trader(s) - reassign those traders first", count)
	}

	return s.db.Where("id = ? AND user_id = ?", id, userID).Delete(&Strategy{}).Error
}

// List get user's strategy list
func (s *StrategyStore) List(userID string) ([]*Strategy, error) {
	var strategies []*Strategy
	err := s.db.Where("user_id = ? OR is_default = ?", userID, true).
		Order("is_default DESC, created_at DESC").
		Find(&strategies).Error
	if err != nil {
		return nil, err
	}
	return strategies, nil
}

// ListPublic get all public strategies for the strategy market
func (s *StrategyStore) ListPublic() ([]*Strategy, error) {
	var strategies []*Strategy
	err := s.db.Where("is_public = ?", true).
		Order("created_at DESC").
		Find(&strategies).Error
	if err != nil {
		return nil, err
	}
	return strategies, nil
}

// Get get a single strategy
func (s *StrategyStore) Get(userID, id string) (*Strategy, error) {
	var st Strategy
	err := s.db.Where("id = ? AND (user_id = ? OR is_default = ?)", id, userID, true).
		First(&st).Error
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// GetActive get user's currently active strategy
func (s *StrategyStore) GetActive(userID string) (*Strategy, error) {
	var st Strategy
	err := s.db.Where("user_id = ? AND is_active = ?", userID, true).First(&st).Error
	if err == gorm.ErrRecordNotFound {
		// no active strategy, return system default strategy
		return s.GetDefault()
	}
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// GetDefault get system default strategy
func (s *StrategyStore) GetDefault() (*Strategy, error) {
	var st Strategy
	err := s.db.Where("is_default = ?", true).First(&st).Error
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// SetActive set active strategy (will first deactivate other strategies)
func (s *StrategyStore) SetActive(userID, strategyID string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		// first deactivate all strategies for the user
		if err := tx.Model(&Strategy{}).Where("user_id = ?", userID).
			Update("is_active", false).Error; err != nil {
			return err
		}

		// activate specified strategy
		return tx.Model(&Strategy{}).
			Where("id = ? AND (user_id = ? OR is_default = ?)", strategyID, userID, true).
			Update("is_active", true).Error
	})
}

// Duplicate duplicate a strategy (used to create custom strategy based on default strategy)
func (s *StrategyStore) Duplicate(userID, sourceID, newID, newName string) error {
	// get source strategy
	source, err := s.Get(userID, sourceID)
	if err != nil {
		return fmt.Errorf("failed to get source strategy: %w", err)
	}

	// create new strategy
	newStrategy := &Strategy{
		ID:          newID,
		UserID:      userID,
		Name:        newName,
		Description: "Created based on [" + source.Name + "]",
		IsActive:    false,
		IsDefault:   false,
		Config:      source.Config,
	}

	return s.Create(newStrategy)
}

// ParseConfig parse strategy configuration JSON
func (s *Strategy) ParseConfig() (*StrategyConfig, error) {
	var config StrategyConfig
	if err := json.Unmarshal([]byte(s.Config), &config); err != nil {
		return nil, fmt.Errorf("failed to parse strategy configuration: %w", err)
	}
	return &config, nil
}

// SetConfig set strategy configuration
func (s *Strategy) SetConfig(config *StrategyConfig) error {
	data, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to serialize strategy configuration: %w", err)
	}
	s.Config = string(data)
	return nil
}

// ============================================================================
// Token Estimation
// ============================================================================

// TokenEstimate holds the result of token estimation
type TokenEstimate struct {
	Total             int            `json:"total"`
	CalibratedTotal   int            `json:"calibrated_total,omitempty"`
	CalibrationFactor float64        `json:"calibration_factor,omitempty"`
	Breakdown         TokenBreakdown `json:"breakdown"`
	ModelLimits       []ModelLimit   `json:"model_limits"`
	Suggestions       []string       `json:"suggestions"`
}

// TokenBreakdown shows estimated tokens per component
type TokenBreakdown struct {
	SystemPrompt  int `json:"system_prompt"`
	MarketData    int `json:"market_data"`
	RankingData   int `json:"ranking_data"`
	QuantData     int `json:"quant_data"`
	FixedOverhead int `json:"fixed_overhead"`
}

// ModelLimit shows token usage against a specific model's context limit
type ModelLimit struct {
	Name         string `json:"name"`
	ContextLimit int    `json:"context_limit"`
	UsagePct     int    `json:"usage_pct"`
	Level        string `json:"level"` // "ok" | "warning" | "danger"
}

// Context window sizes (tokens) for each model family
const (
	contextLimitDeepSeek = 131_072   // 128K
	contextLimitOpenAI   = 128_000   // 128K
	contextLimitClaude   = 200_000   // 200K
	contextLimitQwen     = 131_072   // 128K
	contextLimitGemini   = 1_000_000 // 1M
	contextLimitGrok     = 131_072   // 128K
	contextLimitKimi     = 131_072   // 128K
	contextLimitMinimax  = 1_000_000 // 1M
)

// ModelContextLimits maps provider names to their context window sizes (in tokens)
var ModelContextLimits = map[string]int{
	"deepseek": contextLimitDeepSeek,
	"openai":   contextLimitOpenAI,
	"claude":   contextLimitClaude,
	"qwen":     contextLimitQwen,
	"gemini":   contextLimitGemini,
	"grok":     contextLimitGrok,
	"kimi":     contextLimitKimi,
	"minimax":  contextLimitMinimax,
}

// GetContextLimit returns the context limit for a given provider
func GetContextLimit(provider string) int {
	if limit, ok := ModelContextLimits[provider]; ok {
		return limit
	}
	return contextLimitDeepSeek // safe default
}

// GetContextLimitForClient returns context limit for a provider+model pair.
// For claw402, the underlying model is inferred from the model name prefix.
func GetContextLimitForClient(provider, model string) int {
	if provider == "claw402" {
		switch {
		case strings.HasPrefix(model, "claude"):
			return ModelContextLimits["claude"]
		case strings.HasPrefix(model, "gpt"), strings.HasPrefix(model, "o1"), strings.HasPrefix(model, "o3"):
			return ModelContextLimits["openai"]
		case strings.HasPrefix(model, "gemini"):
			return ModelContextLimits["gemini"]
		case strings.HasPrefix(model, "grok"):
			return ModelContextLimits["grok"]
		case strings.HasPrefix(model, "kimi"):
			return ModelContextLimits["kimi"]
		case strings.HasPrefix(model, "qwen"):
			return ModelContextLimits["qwen"]
		case strings.HasPrefix(model, "minimax"):
			return ModelContextLimits["minimax"]
		case strings.HasPrefix(model, "deepseek"):
			return ModelContextLimits["deepseek"]
		default:
			return ModelContextLimits["deepseek"]
		}
	}
	return GetContextLimit(provider)
}

// EstimateTokens estimates the total token count for a strategy configuration.
// This is a pure computation based on config fields — no network calls.
func (c *StrategyConfig) EstimateTokens() TokenEstimate {
	return c.EstimateTokensWithCalibration(0)
}

// EstimateTokensWithCalibration estimates tokens with an optional calibration factor.
// If calibration > 0, the final total is multiplied by it (e.g. 0.85 = estimates are ~15% too high).
func (c *StrategyConfig) EstimateTokensWithCalibration(calibration float64) TokenEstimate {
	breakdown := TokenBreakdown{}

	// --- System Prompt ---
	// Base system prompt: schema + role + rules + output format
	baseChars := 4000 // English default
	if c.Language == "zh" {
		baseChars = 3000
	}
	// Add prompt sections
	baseChars += len(c.PromptSections.RoleDefinition)
	baseChars += len(c.PromptSections.TradingFrequency)
	baseChars += len(c.PromptSections.EntryStandards)
	baseChars += len(c.PromptSections.DecisionProcess)
	baseChars += len(c.CustomPrompt)

	if c.Language == "zh" {
		breakdown.SystemPrompt = baseChars / 2 // CJK: ~2 chars per token
	} else {
		breakdown.SystemPrompt = baseChars / 4 // English: ~4 chars per token
	}

	// --- Fixed Overhead ---
	// Time, BTC price, account info, section headers
	breakdown.FixedOverhead = 800 / 4 // ~200 tokens

	// --- Market Data ---
	numCoins := c.getEffectiveCoinCount()
	numTimeframes := c.getEffectiveTimeframeCount()
	klineCount := c.Indicators.Klines.PrimaryCount
	if klineCount <= 0 {
		klineCount = 20
	}

	var charsPerCoinTF int
	if c.usesCompactPromptEstimate(numCoins, numTimeframes, klineCount) {
		charsPerCoinTF = 260 // compact OHLCV + latest indicator summary per timeframe
	} else {
		// Per coin per timeframe: kline OHLCV rows
		charsPerCoinTF = klineCount * 80 // each OHLCV line ~80 chars

		// Add enabled indicator overhead per timeframe
		indicatorCharsPerLine := 0
		if c.Indicators.EnableEMA {
			indicatorCharsPerLine += 20 // EMA values appended
		}
		if c.Indicators.EnableMACD {
			indicatorCharsPerLine += 30
		}
		if c.Indicators.EnableRSI {
			indicatorCharsPerLine += 15
		}
		if c.Indicators.EnableATR {
			indicatorCharsPerLine += 15
		}
		if c.Indicators.EnableBOLL {
			indicatorCharsPerLine += 25
		}
		if c.Indicators.EnableVolume {
			indicatorCharsPerLine += 10
		}
		charsPerCoinTF += klineCount * indicatorCharsPerLine
	}

	totalMarketChars := numCoins * numTimeframes * charsPerCoinTF

	// OI + Funding per coin
	if c.Indicators.EnableOI || c.Indicators.EnableFundingRate {
		totalMarketChars += numCoins * 100
	}

	breakdown.MarketData = totalMarketChars / 4 // numeric data: ~4 chars per token

	// --- Quant Data ---
	if c.Indicators.EnableQuantData {
		quantCharsPerCoin := 0
		if c.Indicators.EnableQuantOI {
			quantCharsPerCoin += 300
		}
		if c.Indicators.EnableQuantNetflow {
			quantCharsPerCoin += 300
		}
		breakdown.QuantData = (numCoins * quantCharsPerCoin) / 4
	}

	// --- Ranking Data ---
	rankingChars := 0
	if c.Indicators.EnableOIRanking {
		limit := c.Indicators.OIRankingLimit
		if limit <= 0 {
			limit = 10
		}
		rankingChars += limit * 60
	}
	if c.Indicators.EnableNetFlowRanking {
		limit := c.Indicators.NetFlowRankingLimit
		if limit <= 0 {
			limit = 10
		}
		rankingChars += limit * 80
	}
	if c.Indicators.EnablePriceRanking {
		limit := c.Indicators.PriceRankingLimit
		if limit <= 0 {
			limit = 10
		}
		// Count durations (comma-separated)
		numDurations := 1
		if c.Indicators.PriceRankingDuration != "" {
			numDurations = len(strings.Split(c.Indicators.PriceRankingDuration, ","))
		}
		rankingChars += limit * numDurations * 40
	}
	breakdown.RankingData = rankingChars / 4

	// --- Total with 15% safety margin ---
	subtotal := breakdown.SystemPrompt + breakdown.MarketData + breakdown.RankingData + breakdown.QuantData + breakdown.FixedOverhead
	total := subtotal * 115 / 100

	// Apply calibration factor if provided
	calibratedTotal := 0
	if calibration > 0 {
		calibratedTotal = int(float64(total) * calibration)
	}

	// Use calibrated total for model limits if available
	effectiveTotal := total
	if calibratedTotal > 0 {
		effectiveTotal = calibratedTotal
	}

	// --- Model limits ---
	modelLimits := make([]ModelLimit, 0, len(ModelContextLimits))
	for name, limit := range ModelContextLimits {
		pct := effectiveTotal * 100 / limit
		level := "ok"
		if pct >= 100 {
			level = "danger"
		} else if pct >= 80 {
			level = "warning"
		}
		modelLimits = append(modelLimits, ModelLimit{
			Name:         name,
			ContextLimit: limit,
			UsagePct:     pct,
			Level:        level,
		})
	}

	// Sort by usage_pct desc, then name asc for deterministic order
	sort.Slice(modelLimits, func(i, j int) bool {
		if modelLimits[i].UsagePct != modelLimits[j].UsagePct {
			return modelLimits[i].UsagePct > modelLimits[j].UsagePct
		}
		return modelLimits[i].Name < modelLimits[j].Name
	})

	// --- Suggestions ---
	var suggestions []string
	// Find the strictest model (smallest context)
	minLimit := 0
	for _, limit := range ModelContextLimits {
		if minLimit == 0 || limit < minLimit {
			minLimit = limit
		}
	}
	if minLimit > 0 && total > minLimit {
		if numTimeframes > 1 {
			savedPerTF := (numCoins * charsPerCoinTF) / 4 * 115 / 100
			suggestions = append(suggestions, fmt.Sprintf("Reduce 1 timeframe to save ~%d tokens", savedPerTF))
		}
		if numCoins > 1 {
			savedPerCoin := (numTimeframes * charsPerCoinTF) / 4 * 115 / 100
			suggestions = append(suggestions, fmt.Sprintf("Reduce 1 coin to save ~%d tokens", savedPerCoin))
		}
		if klineCount > 15 {
			suggestions = append(suggestions, "Reduce K-line count to 15 to save tokens")
		}
	}

	return TokenEstimate{
		Total:             total,
		CalibratedTotal:   calibratedTotal,
		CalibrationFactor: calibration,
		Breakdown:         breakdown,
		ModelLimits:       modelLimits,
		Suggestions:       suggestions,
	}
}

// PromptCompactEnabled collapses the historical PromptCompactMode strings to
// their boolean meaning (U4.3): "off" disables compaction, every other stored
// value — including the legacy "current_source"/"hunter_v7_only"/
// "all_candidates"/"auto" modes — enables it. The field stays a string in
// storage so existing configs keep round-tripping.
func (c *StrategyConfig) PromptCompactEnabled() bool {
	return !strings.EqualFold(strings.TrimSpace(c.PromptCompactMode), "off")
}

func (c *StrategyConfig) usesCompactPromptEstimate(numCoins, numTimeframes, klineCount int) bool {
	return c.PromptCompactEnabled()
}

// getEffectiveCoinCount returns the estimated number of coins that will be analyzed
func (c *StrategyConfig) getEffectiveCoinCount() int {
	count := 0
	switch c.CoinSource.SourceType {
	case "static":
		count = len(c.CoinSource.StaticCoins)
	case "ai500":
		count = c.CoinSource.AI500Limit
	case "oi_top":
		count = c.CoinSource.OITopLimit
	case "oi_low":
		count = c.CoinSource.OILowLimit
	case "square_heat":
		count = c.CoinSource.SquareHeatLimit
	case "hunter", "hunter_sniff", "hunter_v7":
		count = c.CoinSource.HunterLimit
	case "mixed":
		if c.CoinSource.UseAI500 {
			count += c.CoinSource.AI500Limit
		}
		if c.CoinSource.UseOITop {
			count += c.CoinSource.OITopLimit
		}
		if c.CoinSource.UseOILow {
			count += c.CoinSource.OILowLimit
		}
		if c.CoinSource.UseSquareHeat {
			count += c.CoinSource.SquareHeatLimit
		}
	default:
		count = c.CoinSource.AI500Limit
	}
	if count <= 0 {
		count = 3
	}
	return count
}

// getEffectiveTimeframeCount returns the number of timeframes that will be used
func (c *StrategyConfig) getEffectiveTimeframeCount() int {
	if len(c.Indicators.Klines.SelectedTimeframes) > 0 {
		return len(c.Indicators.Klines.SelectedTimeframes)
	}
	count := 1
	if c.Indicators.Klines.LongerTimeframe != "" {
		count++
	}
	return count
}

// ErrInvalidMaxPositions reports a strategy without a usable max_positions.
var ErrInvalidMaxPositions = errors.New("invalid risk_control.max_positions")

// ValidateMaxPositions returns the configured max positions, or an error
// when it is missing or not positive (#77: no silent default).
func (r RiskControlConfig) ValidateMaxPositions() (int, error) {
	if r.MaxPositions <= 0 {
		return 0, fmt.Errorf("%w: %d (must be >= 1; set it in the strategy config)", ErrInvalidMaxPositions, r.MaxPositions)
	}
	// #95 §5.3 item 6: a distinct safety ceiling above the trading setting.
	// It fails loudly (opens blocked) instead of clamping.
	if r.MaxPositions > SafetyMaxPositionsCeiling {
		return 0, fmt.Errorf("%w: %d > %d (lower max_positions, or the owner raises the ceiling)", ErrMaxPositionsAboveSafetyCeiling, r.MaxPositions, SafetyMaxPositionsCeiling)
	}
	return r.MaxPositions, nil
}
