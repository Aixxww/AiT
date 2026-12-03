package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/provider/aitos"
	"github.com/Aixxww/AiT/provider/hyperliquid"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/provider/square"
	"github.com/Aixxww/AiT/security"
	"github.com/Aixxww/AiT/store"
)

var snapshotReadyTimeout = 3 * time.Minute

// ============================================================================
// Type Definitions
// ============================================================================

// PositionInfo position information
type PositionInfo struct {
	Symbol           string  `json:"symbol"`
	Side             string  `json:"side"` // "long" or "short"
	EntryPrice       float64 `json:"entry_price"`
	MarkPrice        float64 `json:"mark_price"`
	Quantity         float64 `json:"quantity"`
	Leverage         int     `json:"leverage"`
	UnrealizedPnL    float64 `json:"unrealized_pnl"`
	UnrealizedPnLPct float64 `json:"unrealized_pnl_pct"`
	PeakPnLPct       float64 `json:"peak_pnl_pct"` // Historical peak profit percentage
	LiquidationPrice float64 `json:"liquidation_price"`
	MarginUsed       float64 `json:"margin_used"`
	StopLoss         float64 `json:"stop_loss,omitempty"`
	TakeProfit       float64 `json:"take_profit,omitempty"`
	UpdateTime       int64   `json:"update_time"` // Position update timestamp (milliseconds)
}

// AccountInfo account information
type AccountInfo struct {
	TotalEquity      float64 `json:"total_equity"`      // Account equity
	AvailableBalance float64 `json:"available_balance"` // Available balance
	UnrealizedPnL    float64 `json:"unrealized_pnl"`    // Unrealized profit/loss
	TotalPnL         float64 `json:"total_pnl"`         // Total profit/loss
	TotalPnLPct      float64 `json:"total_pnl_pct"`     // Total profit/loss percentage
	MarginUsed       float64 `json:"margin_used"`       // Used margin
	MarginUsedPct    float64 `json:"margin_used_pct"`   // Margin usage rate
	PositionCount    int     `json:"position_count"`    // Number of positions
}

// CandidateCoin candidate coin (from coin pool)
type CandidateCoin struct {
	Symbol         string                 `json:"symbol"`
	Sources        []string               `json:"sources"` // Sources: "ai500" and/or "oi_top"
	PreFetchedData *market.PreFetchedData `json:"-"`       // Hunter pre-fetched klines, not serialized
	Direction      string                 `json:"-"`       // Hunter direction: "LONG" or "SHORT"
	SignalTags     []string               `json:"-"`       // Hunter signal tags for AI context
	LongScore      float64                `json:"-"`       // Hunter LONG composite score
	ShortScore     float64                `json:"-"`       // Hunter SHORT composite score
	LongTags       []string               `json:"-"`       // Hunter LONG signal tags
	ShortTags      []string               `json:"-"`       // Hunter SHORT signal tags

	// Sniff mode fields (only set when source_type == "hunter_sniff")
	AmbushType    string   `json:"-"` // "LONG_AMBUSH" or "SHORT_DISTRIBUTION"
	AmbushReasons []string `json:"-"` // Sniff filter pass reasons

	// Capital confirmation tier (three-level gate)
	CapitalLevel int    `json:"-"` // 0=none, 1=weak, 2=moderate, 3=strong
	CapitalTier  string `json:"-"` // "Tier-S PRIME SIGNAL" / "Tier-A" / "Tier-B LOW CONFIDENCE" / "Untiered"

	// Hunter v7 structured signal context (set when source_type == "hunter_v7")
	V7SignalID         string                       `json:"-"`
	V7SetupType        string                       `json:"-"`
	V7Status           string                       `json:"-"`
	V7AIPriority       float64                      `json:"-"`
	V7SetupScore       float64                      `json:"-"`
	V7RiskScore        float64                      `json:"-"`
	V7LiquidityScore   float64                      `json:"-"`
	V7TimingScore      float64                      `json:"-"`
	V7RegimeFitScore   float64                      `json:"-"`
	V7RiskLevel        string                       `json:"-"`
	V7EntryMode        string                       `json:"-"`
	V7MarketShape      string                       `json:"-"`
	V7EntrySignal      string                       `json:"-"`
	V7ExecutionQuality string                       `json:"-"`
	V7MarketRegime     string                       `json:"-"`
	V7Confidence       string                       `json:"-"`
	V7ReasonCodes      []string                     `json:"-"`
	V7RiskTags         []string                     `json:"-"`
	V7RequiredConfirms []string                     `json:"-"`
	V7EntryZone        local.V7PriceZone            `json:"-"`
	V7Invalidation     local.V7InvalidationRule     `json:"-"`
	V7Targets          []local.V7Target             `json:"-"`
	V7ConfirmSummary   *local.V7ConfirmationSummary `json:"-"`
	V7PriceContext     *local.V7PriceContext        `json:"-"`
	V7DerivativesCtx   *local.V7DerivativesContext  `json:"-"`
	// v7AssumeMissingDataPasses is set only on the copy the tier classifier
	// evaluates to find the demotion target of a row with missing taker or
	// liquidity data (#103 / AUD-A3). It is never set on a live candidate.
	v7AssumeMissingDataPasses bool
	// v7AssumeConfirmationsPass is set only on the copy the tier classifier
	// evaluates for the single-missing-confirmation pass-through (#161), to
	// ask whether anything besides the missing confirmation would still
	// block the candidate. It is never set on a live candidate.
	v7AssumeConfirmationsPass bool
	V7DataFreshness           local.V7DataFreshness       `json:"-"`
	V7Readiness               *local.V7ExecutionReadiness `json:"-"`
	V7ExecutionContext        *local.V7ExecutionContext   `json:"-"`
	// V7ConfirmTimeframes (U5/M2b) holds strictly closed-bar 5m/15m summaries
	// used by confirmation evaluation (scoring -> live -> guard write-back).
	V7ConfirmTimeframes map[string]local.V7ExecutionTimeframeSummary `json:"-"`
	V7TP0Price          float64                                      `json:"-"`
	V7TP0RR             float64                                      `json:"-"`
	V7TP0TimeWindow     string                                       `json:"-"`
	V7TP0Method         string                                       `json:"-"`
	V7TP1Price          float64                                      `json:"-"`
	V7TP1RR             float64                                      `json:"-"`
	V7TP1TimeWindow     string                                       `json:"-"`
	V7TP1Method         string                                       `json:"-"`
	V7TP2Price          float64                                      `json:"-"`
	V7TP2RR             float64                                      `json:"-"`
	V7TP2TimeWindow     string                                       `json:"-"`
	V7TP2Method         string                                       `json:"-"`
	V7TPPlan            *local.V7TakeProfitPlan                      `json:"-"`
	V7VWAP15m           float64                                      `json:"-"`
	V7ExecutionTier     string                                       `json:"-"`
	V7TierReason        string                                       `json:"-"`
	// V7RRVerdict carries the structured backend-RR computation terms when
	// V7TierReason is backend_rr_infeasible, rr_below_floor, rr_unknown,
	// or stop_below_floor (U39). Nil otherwise. Observability only: never
	// read by gates or prompts.
	V7RRVerdict *store.HunterV7RRVerdictRecord `json:"-"`
	// V7RegimeVetoVerdict carries the structured U13 counter-trend market-open
	// veto record (stage + reason) when a candidate is open-reviewable
	// (EXECUTABLE/REVIEWABLE), non-stamped, and marked regime_against_direction.
	// Nil for all non-counter-trend or WATCH/REJECTED/stamped candidates.
	V7RegimeVetoVerdict *store.HunterV7RegimeVetoRecord `json:"-"`
	// V7ScanGuardBlocks carries advisory U14 scan-time-determined execution
	// guard failures for open-reviewable candidates so the LLM payload marks
	// them non-executable-now without altering tier, verdict, or execution guards.
	V7ScanGuardBlocks     []HunterV7ExecutionGuardBlock `json:"-"`
	v7ScanGuardsEvaluated bool
	// V7LivePriceTiming carries U15 structured live-price timing geometry
	// (ATR15m distance to zone edges, live RR, trigger drift, confirm-bar
	// close deviation) computed at scan time and refreshed at prompt build.
	V7LivePriceTiming *HunterV7LivePriceTiming `json:"-"`
	// V7AssembledTier / V7AssembledReason keep the assembly verdict after
	// FinalizeHunterV7Tiers has replaced V7ExecutionTier / V7TierReason with
	// the prompt-final verdict (#86). Empty until finalization; read only
	// for records and the assembled vs final comparison, never by gates.
	V7AssembledTier   string `json:"-"`
	V7AssembledReason string `json:"-"`
	// V7SwingHigh / V7SwingLow (U27) are the recent swing extremes across
	// the candidate's confirmation timeframe summaries (max RecentHigh3 /
	// min RecentLow3), computed at prompt build when the timeframe facts
	// exist. V7TPLevelCap, when > 0, is the failed-swing level an approved
	// open's take_profit may not exceed (long: swing high; short: swing
	// low) for extension-tagged candidates whose live price has not
	// reclaimed the level. Hydrated onto the decision and enforced by the
	// executor next to the TP distance cap.
	V7SwingHigh  float64 `json:"-"`
	V7SwingLow   float64 `json:"-"`
	V7TPLevelCap float64 `json:"-"`
	// V7CellStats (U28) is the candidate cell's recorded fee-net track
	// record, stamped at prompt build from the injected provider and
	// rendered into the payload as base-rate context. Prompt-only.
	V7CellStats *HunterV7CellStats `json:"-"`
	// V7FamilyImpairment (U34) is the candidate's setup-family impairment
	// verdict, stamped at prompt build from the injected provider. It
	// drives the prompt-final tier demotion and renders into the payload.
	V7FamilyImpairment *HunterV7FamilyImpairment `json:"-"`
	V7Stack            string                    `json:"-"` // "" native, local.V7StackT2 for Task-2 signals
	// V7GenericFallback (U18b) marks candidates emitted by the router's
	// generic directional-mover fallback classifier. It drives the
	// REVIEWABLE tier clamp and the U15 prompt-sort demotion.
	V7GenericFallback bool    `json:"-"`
	V7LifecycleState  string  `json:"-"` // Task-2 event state: WATCH / ARMED / TRIGGERED (U1)
	V7SignalClass     string  `json:"-"` // U6a registry class ("" = unassigned)
	V7ClassAdmission  string  `json:"-"` // U6a registry admission ("" = tradable)
	V7RequiredRR      float64 `json:"-"` // RR admission floor for this candidate when it differs from the strategy floor (T2: U2/P2a)
	V7RequiredMinStop float64 `json:"-"` // minimum stop distance (percent) for this candidate when it differs from the strategy floor (T2: U4/P2b)
	V7RequiredMaxTP   float64 `json:"-"` // TP1 distance cap (percent) for this candidate when its class profile or setup override differs from the strategy cap (U6)
	// V7RRReferencePrice (fix 06), when > 0, is the price the backend RR and
	// stop-distance checks measure from, read before V7PriceContext.Last.
	// Task-2 candidates set it at assembly to the entry-zone edge (LONG =
	// upper, SHORT = lower) so their RR geometry stays on the entry zone
	// now that PriceCtx.Last carries the scan price. 0 for native signals.
	V7RRReferencePrice float64 `json:"-"`
	// U7 shadow E[R] (plan §2.4): logged only; no tier, ranking, prompt or
	// execution path reads these.
	// U9 drift contract and conditional entry. V7TriggerPrice is the
	// signal's trigger level (T2: spec 5.3 entry); V7RequiredMaxDrift and
	// V7DriftReference are stamped only when the class profile differs from
	// the strategy drift contract; V7ConditionalEntry marks a candidate that
	// is reviewable only as a pending entry on the trigger cross.
	V7TriggerPrice float64 `json:"-"`
	// V7ATR15mPct carries the producer's ATR14(15m) as percent of price when
	// set (e.g. T2 signals); native signals carry it in V7ExecutionContext.
	V7ATR15mPct float64 `json:"-"`
	// V7PriceOutsideEntryZone (U10 / P1-2) marks candidates whose decision-time
	// price lies outside the band-expanded entry zone (marking only; never
	// changes tier, RR, or routing on its own).
	V7PriceOutsideEntryZone bool     `json:"-"`
	V7RequiredMaxDrift      float64  `json:"-"`
	V7DriftReference        string   `json:"-"`
	V7ConditionalEntry      bool     `json:"-"`
	V7ConditionalSource     string   `json:"-"`
	V7ExpectedR             *float64 `json:"-"`
	V7ExpectedRLower        *float64 `json:"-"`
	V7CalibrationVersion    string   `json:"-"`
	V7QuoteVolume24h        float64  `json:"-"` // 24h quote volume for adaptive OI threshold

	// IndicatorHub unified engine signal (set when using SnapshotEngine)
	TradeSignal interface{} `json:"-"` // *engine.TradeSignal when using SnapshotEngine
}

// OITopData open interest growth top data (for AI decision reference)
type OITopData struct {
	Rank              int     // OI Top ranking
	OIDeltaPercent    float64 // Open interest change percentage (1 hour)
	OIDeltaValue      float64 // Open interest change value
	PriceDeltaPercent float64 // Price change percentage
}

// TradingStats trading statistics (for AI input)
type TradingStats struct {
	TotalTrades    int     `json:"total_trades"`     // Total number of trades (closed)
	WinRate        float64 `json:"win_rate"`         // Win rate (%)
	ProfitFactor   float64 `json:"profit_factor"`    // Profit factor
	SharpeRatio    float64 `json:"sharpe_ratio"`     // Sharpe ratio
	TotalPnL       float64 `json:"total_pnl"`        // Total profit/loss
	AvgWin         float64 `json:"avg_win"`          // Average win
	AvgLoss        float64 `json:"avg_loss"`         // Average loss
	MaxDrawdownPct float64 `json:"max_drawdown_pct"` // Maximum drawdown (%)
}

// RecentOrder recently completed order (for AI input)
type RecentOrder struct {
	Symbol       string  `json:"symbol"`        // Trading pair
	Side         string  `json:"side"`          // long/short
	EntryPrice   float64 `json:"entry_price"`   // Entry price
	ExitPrice    float64 `json:"exit_price"`    // Exit price
	RealizedPnL  float64 `json:"realized_pnl"`  // Realized profit/loss
	PnLPct       float64 `json:"pnl_pct"`       // Profit/loss percentage
	EntryTime    string  `json:"entry_time"`    // Entry time
	ExitTime     string  `json:"exit_time"`     // Exit time
	HoldDuration string  `json:"hold_duration"` // Hold duration, e.g. "2h30m"
}

// Context trading context (complete information passed to AI)
type Context struct {
	CurrentTime        string                             `json:"current_time"`
	RuntimeMinutes     int                                `json:"runtime_minutes"`
	CallCount          int                                `json:"call_count"`
	IsDegraded         bool                               `json:"is_degraded,omitempty"`
	DegradationReasons []string                           `json:"degradation_reasons,omitempty"`
	AccountDataStale   bool                               `json:"account_data_stale,omitempty"`
	PositionDataStale  bool                               `json:"position_data_stale,omitempty"`
	DisableOpenOrders  bool                               `json:"disable_open_orders,omitempty"`
	Account            AccountInfo                        `json:"account"`
	Positions          []PositionInfo                     `json:"positions"`
	CandidateCoins     []CandidateCoin                    `json:"candidate_coins"`
	PromptVariant      string                             `json:"prompt_variant,omitempty"`
	TradingStats       *TradingStats                      `json:"trading_stats,omitempty"`
	RecentOrders       []RecentOrder                      `json:"recent_orders,omitempty"`
	MarketDataMap      map[string]*market.Data            `json:"-"`
	MultiTFMarket      map[string]map[string]*market.Data `json:"-"`
	OITopDataMap       map[string]*OITopData              `json:"-"`
	QuantDataMap       map[string]*QuantData              `json:"-"`
	OIRankingData      *aitos.OIRankingData               `json:"-"` // Market-wide OI ranking data
	NetFlowRankingData *aitos.NetFlowRankingData          `json:"-"` // Market-wide fund flow ranking data
	PriceRankingData   *aitos.PriceRankingData            `json:"-"` // Market-wide price gainers/losers
	// ExternalData (#157) holds this cycle's indicators.external_data_sources
	// values by source name (nil = none configured).
	ExternalData    map[string]interface{}    `json:"-"`
	BTCETHLeverage  int                       `json:"-"`
	AltcoinLeverage int                       `json:"-"`
	Timeframes      []string                  `json:"-"`
	MarketEnv       *market.MarketEnvironment `json:"-"` // Market regime (ADX-based)
	// PromptTime is the prompt build time: the hybrid_v2 payload (U11)
	// splits closed from unfinished bars at it. Zero = time.Now().
	PromptTime time.Time `json:"-"`

	// HunterV7PromptFinal (fix 12) is output only: BuildUserPrompt fills it
	// with the prompt-final tier of every Hunter v7 candidate it showed the
	// LLM (after the prompt-time reprice, live confirmation and readiness
	// re-check). Nil until a hunter_v7 prompt is built.
	HunterV7PromptFinal []HunterV7PromptFinalTier `json:"-"`

	// hunterV7Final holds the result of FinalizeHunterV7Tiers (#86, AUD-B7):
	// the prompt items computed once per round. BuildUserPrompt renders them
	// instead of re-tiering, so the LLM, the AI-skip check, the decision
	// validator and the execution gate all read the same verdict.
	hunterV7Final *hunterV7FinalTiers

	// HunterV7Finalists (#87 L4) is output only: the finalist refresh
	// outcome per symbol (refreshed, or snapshot fallback with its age).
	HunterV7Finalists []HunterV7FinalistRefresh `json:"-"`
}

// HunterV7PromptFinalTier is one candidate's prompt-final tier (fix 12).
// The three tier layers are distinct by design: the module status (the
// signal's own status), the assembled tier (persisted as execution_tier;
// kept on the candidate as V7AssembledTier after finalization) and this
// prompt-final tier, which is what the LLM sees. Since #86 the prompt-final
// tier is authoritative: FinalizeHunterV7Tiers writes it back to
// ctx.CandidateCoins[].V7ExecutionTier, which the AI-skip check, the
// decision validator and the execution gate read.
type HunterV7PromptFinalTier struct {
	Symbol     string `json:"symbol"`
	SetupType  string `json:"setup_type"`
	SignalID   string `json:"signal_id,omitempty"`
	Tier       string `json:"tier"`
	TierReason string `json:"tier_reason"`
	// AssembledTier / AssembledReason are the candidate's tier before the
	// prompt-time re-check, for the promoted / demoted comparison.
	AssembledTier   string `json:"assembled_tier"`
	AssembledReason string `json:"assembled_tier_reason"`
}

// HunterV7PromptFinalKey is the record-matching key of a candidate (the
// same Symbol|SetupType key the signal records use).
func HunterV7PromptFinalKey(symbol, setupType string) string { return symbol + "|" + setupType }

// Decision AI trading decision
type Decision struct {
	Symbol string `json:"symbol"`
	Action string `json:"action"` // Standard: "open_long", "open_short", "close_long", "close_short", "hold", "wait"
	// Position-management actions (U26, ported from upstream Nofx):
	// "update_stop_loss" (uses stop_loss), "update_take_profit" (uses
	// take_profit), "partial_close" (uses close_ratio).
	// Grid actions: "place_buy_limit", "place_sell_limit", "cancel_order", "cancel_all_orders", "pause_grid", "resume_grid", "adjust_grid"

	// Opening position parameters
	Leverage        int     `json:"leverage,omitempty"`
	PositionSizeUSD float64 `json:"position_size_usd,omitempty"`
	StopLoss        float64 `json:"stop_loss,omitempty"`
	TakeProfit      float64 `json:"take_profit,omitempty"`

	// CloseRatio is the fraction of the open position a partial_close
	// decision closes (0 < ratio < 1). U26.
	CloseRatio float64 `json:"close_ratio,omitempty"`

	// Grid trading parameters
	Price      float64 `json:"price,omitempty"`       // Limit order price (for grid)
	Quantity   float64 `json:"quantity,omitempty"`    // Order quantity (for grid)
	LevelIndex int     `json:"level_index,omitempty"` // Grid level index
	OrderID    string  `json:"order_id,omitempty"`    // Order ID (for cancel)

	// Common parameters
	Confidence               int     `json:"confidence,omitempty"` // Confidence level (0-100)
	RiskUSD                  float64 `json:"risk_usd,omitempty"`   // Maximum USD risk
	Reasoning                string  `json:"reasoning"`
	BlockedReasonCode        string  `json:"blocked_reason_code,omitempty"`          // Structured wait reason enum (hunter_v7)
	SelectedHunterV7SignalID string  `json:"selected_hunter_v7_signal_id,omitempty"` // Exact Hunter v7 signal selected for open.
	// HunterV7Verdict / HunterV7VerdictReason (U51) record the
	// bounded-contract adjudication that produced this decision
	// (APPROVE / DOWNGRADE + the model's reason code). Empty on
	// legacy-grammar decisions.
	HunterV7Verdict       string  `json:"hunter_v7_verdict,omitempty"`
	HunterV7VerdictReason string  `json:"hunter_v7_verdict_reason,omitempty"`
	SelectedHunterV7Tier  string  `json:"selected_hunter_v7_tier,omitempty"`
	SelectedHunterV7Setup string  `json:"selected_hunter_v7_setup,omitempty"`
	BlockedSignalSymbol   string  `json:"blocked_signal_symbol,omitempty"`
	EffectiveRRAfterCap   float64 `json:"effective_rr_after_cap,omitempty"`
	SignalAgeMs           int64   `json:"signal_age_ms,omitempty"`
	// WhyThisCouldFail (#111 S3) is the model's one-sentence failure case for
	// an open. Fail-soft: an unusable value decodes to "" and is stored as
	// NULL (see decision_why_this_could_fail.go).
	WhyThisCouldFail FailSoftText `json:"why_this_could_fail,omitempty"`
	// Server-derived execution plan. These fields are hydrated from the selected
	// Hunter v7 signal before response validation (#106); they are not LLM
	// inputs.
	HunterV7TP0Price float64          `json:"hunter_v7_tp0_price,omitempty"`
	HunterV7TP1Price float64          `json:"hunter_v7_tp1_price,omitempty"`
	HunterV7TP2Price float64          `json:"hunter_v7_tp2_price,omitempty"`
	Trigger          *DecisionTrigger `json:"trigger,omitempty"` // Structured wait trigger (hunter_v7)
	// F06: set by the backend when this decision failed response validation
	// and was demoted to wait. RejectedAction keeps the model's original
	// action for audit; ValidatorRejection carries the validator message.
	RejectedAction     string `json:"rejected_action,omitempty"`
	ValidatorRejection string `json:"validator_rejection,omitempty"`
	// HunterV7MinRR is the RR floor of the selected backend candidate when it
	// differs from the strategy floor (Task-2 candidates, U2/P2a). Set only
	// by hydrateHunterV7DecisionExecutionPlans; json "-" so a model response
	// can never supply it.
	HunterV7MinRR float64 `json:"-"`
	// HunterV7MinStopPct is the minimum stop distance (percent) of the
	// selected backend candidate when it differs from the strategy floor
	// (Task-2 candidates, U4/P2b). Same hydration and json "-" contract as
	// HunterV7MinRR.
	HunterV7MinStopPct float64 `json:"-"`
	// HunterV7MaxTPPct is the TP1 distance cap of the selected candidate
	// when its class profile or setup override differs from the strategy cap
	// (U6). Same hydration and json "-" contract as HunterV7MinRR.
	HunterV7MaxTPPct float64 `json:"-"`
	// U9, same hydration and json "-" contract: the selected candidate's
	// drift limit and reference when its class profile differs from the
	// strategy, its trigger price, and the conditional-entry plan.
	HunterV7MaxDriftPct       float64 `json:"-"`
	HunterV7DriftReference    string  `json:"-"`
	HunterV7TriggerPrice      float64 `json:"-"`
	HunterV7ConditionalEntry  bool    `json:"-"`
	HunterV7ConditionalSource string  `json:"-"`
	HunterV7InvalidationPrice float64 `json:"-"`
	// HunterV7TPLevelCap (U27) is the selected candidate's failed-swing TP
	// level cap (0 = none), hydrated like HunterV7MaxTPPct and enforced by
	// the executor's TP repair.
	HunterV7TPLevelCap float64 `json:"-"`
	// HunterV7HTFGate (#122) is the selected candidate's HTF gate family
	// (store.V7HTFFamily*) when it trades against its 1h/4h direction, else
	// "". Same hydration and json "-" contract as HunterV7MinRR.
	HunterV7HTFGate string `json:"-"`
	// HunterV7IntentKey overrides the per-cycle F04 open intent key; a
	// pending conditional entry carries the key of the cycle that approved
	// it, so its execution has one deterministic client order id.
	HunterV7IntentKey string `json:"-"`
	// HunterV7OriginalPrice is the LLM's own entry price, captured before any
	// backend repair (#92 / AUD-C1). Every repair pass measures entry drift
	// against it, so passes cannot stack.
	HunterV7OriginalPrice float64 `json:"-"`
	// HunterV7RiskSizingMultiplier tracks the cumulative risk-sizing multiplier
	// already applied by applyHunterV7RiskSizingPolicy (U11c N1) so repeated
	// guard passes (registration -> fire time) never stack reductions while
	// still allowing stricter fire-time risk tags to shrink further.
	HunterV7RiskSizingMultiplier float64 `json:"-"`
	// HunterV7ChosenRank (#94 / AUD-B8): for an open, the 1-based position
	// of its selected signal among the prompt's E+R candidates (prompt
	// order); -1 when the signal is not one of them, 0 for non-opens.
	HunterV7ChosenRank int `json:"-"`
}

type DecisionTrigger struct {
	TriggerPrice      float64 `json:"trigger_price,omitempty"`
	RequiredClose     string  `json:"required_close,omitempty"`
	ExpiresInBars     int     `json:"expires_in_bars,omitempty"`
	ActionIfTriggered string  `json:"action_if_triggered,omitempty"`
}

// UnmarshalJSON decodes a Decision, scoping wait-trigger scalar coercion to
// action == "wait" via store.UnmarshalDecisionTriggerList so kernel and store
// parse sites behave identically. All non-wait actions restore the original
// receiver and delegate to plain encoding/json so non-wait parsing stays
// strictly fail-closed.
func (d *Decision) UnmarshalJSON(data []byte) error {
	orig := *d
	type decisionAlias Decision
	aux := struct {
		*decisionAlias
		Trigger store.RawJSONList `json:"trigger,omitempty"`
	}{
		decisionAlias: (*decisionAlias)(d),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if d.Action != "wait" {
		*d = orig
		return json.Unmarshal(data, (*decisionAlias)(d))
	}
	if len(aux.Trigger) == 0 {
		return nil
	}
	tr, err := store.UnmarshalDecisionTriggerList(aux.Trigger, d.Action, d.Symbol)
	if err != nil {
		return err
	}
	if tr == nil {
		d.Trigger = nil
		return nil
	}
	d.Trigger = &DecisionTrigger{
		TriggerPrice:      tr.TriggerPrice,
		RequiredClose:     tr.RequiredClose,
		ExpiresInBars:     tr.ExpiresInBars,
		ActionIfTriggered: tr.ActionIfTriggered,
	}
	return nil
}

// FullDecision AI's complete decision (including chain of thought)
type FullDecision struct {
	SystemPrompt        string     `json:"system_prompt"`
	UserPrompt          string     `json:"user_prompt"`
	CoTTrace            string     `json:"cot_trace"`
	Decisions           []Decision `json:"decisions"`
	RawResponse         string     `json:"raw_response"`
	Timestamp           time.Time  `json:"timestamp"`
	AIRequestDurationMs int64      `json:"ai_request_duration_ms,omitempty"`
	PromptTokens        int        `json:"prompt_tokens,omitempty"`
	CompletionTokens    int        `json:"completion_tokens,omitempty"`
	TotalTokens         int        `json:"total_tokens,omitempty"`

	// #94 / AUD-B8 (X2 instrumentation). HunterV7ERCount is the number of
	// EXECUTABLE + REVIEWABLE candidates in the prompt this round.
	// HunterV7ChosenRank is the 1-based position of the first open's
	// selected signal among them, in prompt order; 0 = no open, -1 = the
	// open's signal is not an E/R candidate of this prompt.
	HunterV7ERCount    int `json:"hunter_v7_er_count,omitempty"`
	HunterV7ChosenRank int `json:"hunter_v7_chosen_rank,omitempty"`

	// AINotCalled (#111 S2) marks a round the backend decided without calling
	// the AI (the prompt contract stopped it). The trader books no AI charge
	// for it.
	AINotCalled bool `json:"ai_not_called,omitempty"`
}

// QuantData quantitative data structure (fund flow, position changes, price changes)
type QuantData struct {
	Symbol      string             `json:"symbol"`
	Price       float64            `json:"price"`
	Netflow     *NetflowData       `json:"netflow,omitempty"`
	OI          map[string]*OIData `json:"oi,omitempty"`
	PriceChange map[string]float64 `json:"price_change,omitempty"`
}

type NetflowData struct {
	Institution *FlowTypeData `json:"institution,omitempty"`
	Personal    *FlowTypeData `json:"personal,omitempty"`
}

type FlowTypeData struct {
	Future map[string]float64 `json:"future,omitempty"`
	Spot   map[string]float64 `json:"spot,omitempty"`
}

type OIData struct {
	CurrentOI float64                 `json:"current_oi"`
	Delta     map[string]*OIDeltaData `json:"delta,omitempty"`
}

type OIDeltaData struct {
	OIDelta        float64 `json:"oi_delta"`
	OIDeltaValue   float64 `json:"oi_delta_value"`
	OIDeltaPercent float64 `json:"oi_delta_percent"`
}

// ============================================================================
// StrategyEngine - Core Strategy Execution Engine
// ============================================================================

// StrategyEngine strategy execution engine
type StrategyEngine struct {
	config                     *store.StrategyConfig
	aitosClient                aitos.DataProvider
	squareClient               *square.Client                   // nil when square_heat not configured
	marketEnv                  *market.MarketEnvironment        // cached market regime classification (ADX-based)
	snapshotEngine             *SnapshotEngine                  // nil = use legacy coin sources
	v7SignalRecorder           local.V7SignalRecorder           // optional callback for funnel attribution
	v7RRVerdictRecorder        HunterV7RRVerdictRecorder        // optional callback for infeasible-RR verdict diagnostics
	v7CellStatsProvider        HunterV7CellStatsProvider        // optional U28 cell base-rate provider for the LLM payload
	v7FamilyImpairmentProvider HunterV7FamilyImpairmentProvider // optional U34 family impairment provider (tier demotion)
	v7GeometryShadowProvider   HunterV7GeometryShadowProvider   // optional U46 geometry+EV shadow telemetry (observes only)
	v7RegimeVetoRecorder       HunterV7RegimeVetoRecorder       // optional callback for U13 counter-trend market-open veto diagnostics
	v7ExpectedR                hunterV7ERState                  // U7 shadow E[R] calibration (nil = none)
	v7CycleCounter             int                              // incremented each scoring call for recorder
	v7CycleNumberProvider      func() int                       // U30: authoritative decision-cycle source (trader-owned, DB-seeded); wins over v7CycleCounter for record stamps
	v7WatchState               *local.V7SignalStateManager      // cross-cycle watch upgrade tracker
	v7T2Store                  *local.V7T2EventStore            // cross-cycle Task-2 trigger memory (isolated)
}

// NewStrategyEngine creates strategy execution engine.
// Uses local Binance-backed data provider by default.
func NewStrategyEngine(config *store.StrategyConfig) *StrategyEngine {
	// Use local data provider (Binance public APIs, no external dependencies)
	client := local.NewClient("")
	logger.Info("📊 Using local Binance-backed data provider (AI500/OI/NetFlow/Price)")

	e := &StrategyEngine{
		config:      config,
		aitosClient: client,
	}

	// Initialize Binance Square heat client when square_heat source is configured
	if config.CoinSource.SourceType == "square_heat" || config.CoinSource.UseSquareHeat {
		cfgURL := config.CoinSource.SquareHeatURL
		if cfgURL == "" {
			cfgURL = square.DefaultBaseURL
		}
		// SSRF validation: block internal/metadata IPs
		if err := security.ValidateURL(cfgURL); err != nil {
			logger.Warnf("⚠ SquareHeatURL rejected by SSRF check (%s): %v — using default %s", cfgURL, err, square.DefaultBaseURL)
			cfgURL = square.DefaultBaseURL
		}
		sq := square.NewClient(cfgURL)
		if config.CoinSource.SquareMinScore > 0 {
			sq.MinScore = config.CoinSource.SquareMinScore
		}
		e.squareClient = sq
		logger.Infof("🔥 Using Binance Square heat source (url=%s, minScore=%.1f)", cfgURL, sq.MinScore)
	}

	return e
}

// GetRiskControlConfig gets risk control configuration
func (e *StrategyEngine) GetRiskControlConfig() store.RiskControlConfig {
	return e.config.RiskControl
}

// GetLanguage returns the language from config or falls back to auto-detection
func (e *StrategyEngine) GetLanguage() Language {
	switch e.config.Language {
	case "zh":
		return LangChinese
	case "en":
		return LangEnglish
	default:
		// Fall back to auto-detection from prompt content for backward compatibility
		return detectLanguage(e.config.PromptSections.RoleDefinition)
	}
}

// GetConfig gets complete strategy configuration
func (e *StrategyEngine) GetConfig() *store.StrategyConfig {
	return e.config
}

// SetSnapshotEngine sets the unified IndicatorHub engine.
func (e *StrategyEngine) SetSnapshotEngine(se *SnapshotEngine) {
	e.snapshotEngine = se
}

// GetSnapshotEngine returns the current SnapshotEngine (may be nil).
func (e *StrategyEngine) GetSnapshotEngine() *SnapshotEngine {
	return e.snapshotEngine
}

// SetV7SignalRecorder sets the callback for persisting raw V7 signals.
func (e *StrategyEngine) SetV7SignalRecorder(recorder local.V7SignalRecorder) {
	e.v7SignalRecorder = recorder
}

// SetV7CycleNumberProvider installs the authoritative decision-cycle
// source for V7 record stamps (U30). The engine-local v7CycleCounter is
// a per-process counter that resets on every restart, which left
// hunter_v7_signal_records / rr verdict rows unstitchable to
// decision_records after any redeploy. The trader owns the persistent
// numbering (seeded from the DB at startup), so when a provider is
// installed its value wins over every local fallback.
func (e *StrategyEngine) SetV7CycleNumberProvider(provider func() int) {
	e.v7CycleNumberProvider = provider
}

// v7RecordCycle resolves the cycle number stamped on persisted V7
// records: the trader-provided decision cycle when available, else the
// given local fallback (engine counter / context call count).
func (e *StrategyEngine) v7RecordCycle(fallback int) int {
	if e != nil && e.v7CycleNumberProvider != nil {
		if n := e.v7CycleNumberProvider(); n > 0 {
			return n
		}
	}
	return fallback
}

// SetV7ExpectedRCalibration installs the U7 shadow E[R] calibration used to
// stamp candidates from the next cycle on (nil clears it).
func (e *StrategyEngine) SetV7ExpectedRCalibration(cal *HunterV7ERCalibration) {
	if e != nil {
		e.v7ExpectedR.set(cal)
	}
}

// V7ExpectedRCalibration returns the installed calibration (nil = none).
func (e *StrategyEngine) V7ExpectedRCalibration() *HunterV7ERCalibration {
	if e == nil {
		return nil
	}
	return e.v7ExpectedR.get()
}

// buildV7SignalRecords merges raw V7 signals with kernel tier classification.
// drops carries the router's exact drop reasons (U17b) and direction is the
// configured assembly direction ("" / "BOTH" = no direction filtering).
func (e *StrategyEngine) buildV7SignalRecords(signals []local.V7SignalOutput, candidates []CandidateCoin, drops []local.V7DroppedSignal, direction string) []local.V7SignalRecord {
	var cfg *store.StrategyConfig
	if e != nil {
		cfg = e.config
	}
	opts := HunterV7RecordTagOptionsFromConfig(cfg)
	opts.RouterDropReasons = hunterV7RouterDropReasonMap(drops)
	opts.HunterDirection = direction
	return BuildHunterV7SignalRecordsTagged(signals, candidates, opts)
}

// hunterV7RouterDropReasonMap indexes router drop reasons by signal key for
// the record builder (U17b).
func hunterV7RouterDropReasonMap(drops []local.V7DroppedSignal) map[string]string {
	if len(drops) == 0 {
		return nil
	}
	out := make(map[string]string, len(drops))
	for _, d := range drops {
		out[local.V7RouterDropKey(d.Signal)] = string(d.Reason)
	}
	return out
}

// HunterV7BlockedGate determines where a signal was blocked in the funnel.
func HunterV7BlockedGate(cc CandidateCoin) string {
	if cc.V7ExecutionQuality == "invalid_rr" {
		return "execution_invalid_rr"
	}
	if cc.V7ExecutionQuality == "chase_risk" {
		return "execution_chase_risk"
	}
	if cc.V7Status == "filtered" {
		return "router_filtered"
	}
	if cc.V7ExecutionTier == "REJECTED" {
		return "kernel_tier_rejected:" + cc.V7TierReason
	}
	if cc.V7ExecutionTier == "WATCH" {
		return "kernel_tier_watch:" + cc.V7TierReason
	}
	return ""
}

// GetCandidateCoinsWithSnapshot is the unified data source entry point.
// All scoring engines (Hunter/AI500/IndicatorHub) share a single datafetch.Snapshot
// fetched by DataCollector — zero duplicate API calls, <1s pure-CPU scoring.
func (e *StrategyEngine) GetCandidateCoinsWithSnapshot() ([]CandidateCoin, error) {
	if e.snapshotEngine == nil {
		return e.GetCandidateCoins() // no SnapshotEngine → legacy path
	}

	snap := e.snapshotEngine.GetSnapshot()
	if snap == nil || len(snap.Symbols) == 0 {
		logger.Info("📋 Snapshot 为空，等待 DataCollector 首轮快照")
		snap = e.snapshotEngine.WaitForSnapshot(snapshotReadyTimeout)
	}
	if snap == nil || len(snap.Symbols) == 0 {
		return nil, fmt.Errorf("snapshot not ready after waiting for initial DataCollector fetch")
	}
	maxAge := e.snapshotEngine.MaxSnapshotAge()
	if !snapshotIsFresh(snap, maxAge) {
		logger.Infof("📋 Snapshot 已过期(age=%s, max=%s)，等待 DataCollector 刷新", time.Since(snap.CreatedAt).Round(time.Second), maxAge)
		snap = e.snapshotEngine.WaitForFreshSnapshot(snapshotReadyTimeout, maxAge)
	}
	if !snapshotIsFresh(snap, maxAge) {
		return nil, fmt.Errorf("snapshot stale after waiting for DataCollector refresh")
	}

	return e.scoreFromSnapshot(snap)
}

// scoreFromSnapshot routes to the appropriate scorer based on source_type.
// Hunter/AI500 use snapshot-based pure-CPU scorers; IndicatorHub uses its own engine.
func (e *StrategyEngine) scoreFromSnapshot(snap *datafetch.Snapshot) ([]CandidateCoin, error) {
	coinSource := e.config.CoinSource
	var candidates []CandidateCoin

	switch coinSource.SourceType {
	case "hunter", "hunter_sniff":
		cfg := local.HunterSnapshotConfig{
			MinOIValue: 500_000,
			MaxSymbols: 50,
		}
		if coinSource.Hunter != nil && coinSource.Hunter.MinOIValue > 0 {
			cfg.MinOIValue = coinSource.Hunter.MinOIValue
		}
		params := local.ResolveHunterParams(coinSource.Hunter) // #155
		cfg.Params = &params
		scores := local.ScoreHunterFromSnapshot(snap, cfg)
		candidates = e.hunterScoresToCandidateCoins(scores, coinSource.HunterDirection)
		if coinSource.SourceType == "hunter_sniff" {
			candidates = e.filterSniffCandidates(candidates, coinSource.HunterSniffer)
		}

	case "hunter_v7":
		v7cfg := e.hunterV7RouterConfig() // #95: one resolver-backed build
		v7Result := local.ScoreHunterV7Detailed(snap, v7cfg)
		// U49 shadow telemetry: log the signals router v2 would
		// have demoted, while legacy routing still governs.
		if v7cfg.EffectiveRouterV2Mode() == local.RouterV2ModeShadow {
			for _, sig := range v7Result.Signals {
				if sig.RouterV2Stretched {
					logger.Infof("🧪 [U49-SHADOW] %s %s would demote to COND_PULLBACK (%s) room=%s",
						sig.Symbol, sig.SetupType, strings.Join(sig.RouterV2Reasons, ","), routerV2RoomText(sig))
				}
			}
		}
		signals := v7Result.Signals
		candidates = e.hunterV7SignalsToCandidateCoins(signals, coinSource.HunterDirection)
		// Record raw v7 signals for funnel attribution if recorder is set
		if e.v7SignalRecorder != nil {
			rawSignals := v7Result.RawSignals
			if len(rawSignals) == 0 {
				rawSignals = signals
			}
			e.v7SignalRecorder(e.v7RecordCycle(v7cfg.CycleNumber), e.buildV7SignalRecords(rawSignals, candidates, v7Result.DroppedSignals, coinSource.HunterDirection), v7Result.Regime)
		}

	case "ai500":
		limit := coinSource.AI500Limit
		if limit <= 0 {
			limit = 20
		}
		coins, err := local.ScoreAI500FromSnapshot(snap, limit)
		if err != nil {
			return nil, err
		}
		candidates = e.ai500CoinsToCandidateCoins(coins)

	default:
		// IndicatorHub: use the engine's own signals
		signals := e.snapshotEngine.GetTradeSignals()
		if len(signals) == 0 {
			logger.Info("📋 IndicatorHub 返回 0 信号")
			return nil, nil
		}
		candidates = e.snapshotEngine.ConvertSignalsToCandidateCoins(signals)
	}

	logger.Infof("📋 [Snapshot] %s → %d candidate coins", coinSource.SourceType, len(candidates))
	return e.filterExcludedCoins(candidates), nil
}

// hunterV7SignalsToCandidateCoins converts Hunter v7 structured signals into
// CandidateCoin while preserving the rich signal context for the AI prompt.
func (e *StrategyEngine) hunterV7SignalsToCandidateCoins(signals []local.V7SignalOutput, direction string) []CandidateCoin {
	cands := assembleHunterV7CandidateCoinsMode(signals, direction, e.hunterV7ExecutionGeometry(), e.routerV2Unified())
	now := time.Now().UTC()
	e.recordV7RRVerdicts(cands, HunterV7RRVerdictStageAssembly, e.v7RecordCycle(e.v7CycleCounter), now)
	e.recordV7RegimeVetoVerdicts(cands, store.V7RegimeVetoStageAssembly, e.v7RecordCycle(e.v7CycleCounter), now)
	// U7: shadow E[R] after tiering; nothing downstream reads it.
	if cal := e.V7ExpectedRCalibration(); cal != nil {
		HunterV7StampExpectedR(cands, cal, HunterV7RecordTagOptionsFromConfig(e.config).Tags)
	}
	return cands
}

// AssembleHunterV7CandidateCoins is the production signal→candidate assembly,
// exported so offline tooling (cmd/hunter_v7_validate) sees exactly what the
// live engine would build instead of maintaining a hand copy (U5.3).
func AssembleHunterV7CandidateCoins(signals []local.V7SignalOutput, direction string, geometry HunterV7ExecutionGeometry) []CandidateCoin {
	return assembleHunterV7CandidateCoinsMode(signals, direction, geometry, false)
}

// assembleHunterV7CandidateCoinsMode: unified=true (U49 router v2
// enforce) tiers Task-2 candidates by the native rules.
func assembleHunterV7CandidateCoinsMode(signals []local.V7SignalOutput, direction string, geometry HunterV7ExecutionGeometry, unified bool) []CandidateCoin {
	var candidates []CandidateCoin
	for _, sig := range signals {
		if sig.Direction == "" {
			continue
		}
		if direction != "" && direction != "BOTH" && string(sig.Direction) != direction {
			continue
		}

		tags := make([]string, 0, 2+len(sig.ReasonCodes)+len(sig.RiskTags))
		tags = append(tags, string(sig.SetupType), string(sig.Status))
		tags = append(tags, sig.ReasonCodes...)
		tags = append(tags, sig.RiskTags...)

		vwap15m := 0.0
		if sig.PriceCtx != nil {
			vwap15m = sig.PriceCtx.VWAP15m
		}

		cc := CandidateCoin{
			Symbol:     sig.Symbol,
			Sources:    []string{"hunter_v7"},
			Direction:  string(sig.Direction),
			SignalTags: tags,
			LongTags:   nil,
			ShortTags:  nil,

			V7SignalID:          sig.SignalID,
			V7Stack:             sig.Stack,
			V7GenericFallback:   sig.GenericFallback,
			V7LifecycleState:    sig.LifecycleState,
			V7TriggerPrice:      sig.TriggerPrice,
			V7ATR15mPct:         sig.ATR15mPct,
			V7SetupType:         string(sig.SetupType),
			V7Status:            string(sig.Status),
			V7AIPriority:        sig.AIPriority,
			V7SetupScore:        sig.SetupScore,
			V7RiskScore:         sig.RiskScore,
			V7LiquidityScore:    sig.LiquidityScore,
			V7TimingScore:       sig.TimingScore,
			V7RegimeFitScore:    sig.RegimeFitScore,
			V7RiskLevel:         string(sig.RiskLevel),
			V7EntryMode:         string(sig.EntryMode),
			V7MarketShape:       string(sig.MarketShape),
			V7EntrySignal:       string(sig.EntrySignal),
			V7ExecutionQuality:  string(sig.ExecutionQuality),
			V7MarketRegime:      string(sig.MarketRegime),
			V7Confidence:        sig.Confidence,
			V7ReasonCodes:       append([]string{}, sig.ReasonCodes...),
			V7RiskTags:          append([]string{}, sig.RiskTags...),
			V7RequiredConfirms:  append([]string{}, sig.RequiredConfirms...),
			V7EntryZone:         sig.EntryZone,
			V7Invalidation:      sig.Invalidation,
			V7Targets:           append([]local.V7Target{}, sig.Targets...),
			V7ConfirmSummary:    sig.ConfirmSummary.Clone(),
			V7PriceContext:      sig.PriceCtx,
			V7DerivativesCtx:    sig.DerivativesCtx,
			V7DataFreshness:     sig.DataFreshness,
			V7Readiness:         sig.ExecutionReadiness,
			V7ExecutionContext:  sig.ExecutionContext,
			V7ConfirmTimeframes: cloneV7TimeframeMap(sig.ConfirmTimeframes),
			V7TP0Price:          sig.TP0Price,
			V7TP0RR:             sig.TP0RR,
			V7TP0TimeWindow:     sig.TP0TimeWindow,
			V7TP0Method:         sig.TP0Method,
			V7TP1Price:          sig.TP1Price,
			V7TP1RR:             sig.TP1RR,
			V7TP1TimeWindow:     sig.TP1TimeWindow,
			V7TP1Method:         sig.TP1Method,
			V7TP2Price:          sig.TP2Price,
			V7TP2RR:             sig.TP2RR,
			V7TP2TimeWindow:     sig.TP2TimeWindow,
			V7TP2Method:         sig.TP2Method,
			V7TPPlan:            sig.TPPlan,
			V7VWAP15m:           vwap15m,
			V7QuoteVolume24h:    sig.QuoteVolume24h,
		}
		cc.V7RRReferencePrice = hunterV7T2RRReferencePrice(cc.V7Stack, cc.Direction, cc.V7EntryZone)
		if entry, ok := store.LookupV7Setup(hunterV7ClassRegistry(geometry), cc.V7SetupType); ok {
			cc.V7SignalClass, cc.V7ClassAdmission = entry.Class, entry.Admission
		}
		hunterV7StampCandidateRisk(&cc, geometry)
		assemblyGeom := geometry
		assemblyGeom.allowAssemblyReboundPromotion = true
		cc.V7ExecutionTier, cc.V7TierReason = classifyHunterV7CandidateTierWithGeometryMode(cc, assemblyGeom, unified)
		if isHunterV7RRInfeasibleReason(cc.V7TierReason) {
			rec := buildHunterV7RRVerdictRecord(cc, geometry, cc.V7TierReason, HunterV7RRVerdictStageAssembly, 0, time.Time{})
			cc.V7RRVerdict = &rec
		}
		// U9 conditional entries stamp here; #162 pass-through rows stamp
		// too, so an approved open on either is registered as a pending
		// entry on the trigger cross instead of being sent at market.
		cc.V7ConditionalEntry = cc.V7ExecutionTier == hunterV7T2MaxTier &&
			(cc.V7TierReason == hunterV7T2ConditionalReason(cc) || cc.V7TierReason == hunterV7T2AwaitingTriggerPassThroughReason(cc))
		// U11 / P1-1 (F5): native ladder rebound pullback conditional rows stamp
		// strictly at assembly when v7_conditional_entry.enabled is true.
		hunterV7StampLadderReboundConditionalAtAssembly(&cc, geometry)
		// U27: extension late-stage stamp — an EXECUTABLE native candidate
		// carrying directional-extension risk tags with timing < 70 is
		// routed to a fresh-leg conditional entry instead of a market open.
		hunterV7StampExtensionConditionalAtAssembly(&cc, geometry)
		// U13: surface counter-trend market-open veto verdict at assembly for
		// open-reviewable non-stamped candidates (tier stays unchanged so the
		// LLM still sees the candidate and may choose a conditional expression).
		if HunterV7CandidateHasMarketOpenRegimeVeto(cc) {
			rec := buildHunterV7RegimeVetoRecord(cc, geometry, store.V7RegimeVetoStageAssembly, 0, time.Time{})
			cc.V7RegimeVetoVerdict = &rec
		}
		// U10 / P1-2 assembly-layer out-of-zone marking (marking only: no
		// tier, RR, or routing change from this flag).
		if cc.V7PriceContext != nil && cc.V7PriceContext.Last > 0 {
			cc.V7PriceOutsideEntryZone = HunterV7CandidatePriceOutsideEntryZone(cc, cc.V7PriceContext.Last)
		}

		if sig.Direction == local.V7DirLong {
			cc.LongScore = sig.AIPriority
			cc.LongTags = tags
		} else {
			cc.ShortScore = sig.AIPriority
			cc.ShortTags = tags
		}
		cc.CapitalLevel, cc.CapitalTier = local.V7ConfidenceToCapitalLevel(sig.Confidence)
		candidates = append(candidates, cc)
	}
	// U14: evaluate scan-time-determined execution guards across the assembled
	// candidate pool (advisory annotation only; zero tier/verdict/guard changes).
	for i := range candidates {
		price := 0.0
		if candidates[i].V7PriceContext != nil {
			price = candidates[i].V7PriceContext.Last
		}
		candidates[i].V7ScanGuardBlocks = EvaluateHunterV7ScanGuardBlocks(candidates[i], price, candidates, geometry)
		candidates[i].v7ScanGuardsEvaluated = true
		candidates[i].V7LivePriceTiming = BuildHunterV7LivePriceTiming(candidates[i], price, geometry)
	}
	return candidates
}

type HunterV7ExecutionGeometry struct {
	MaxTPMovePct float64
	MinSLMovePct float64
	MaxDriftPct  float64
	MinRR        float64
	// T2MinRR is the RR admission floor for Task-2 candidates (U2/P2a),
	// from RiskControlConfig.EffectiveT2MinRiskRewardRatio. 0 falls back to
	// store.DefaultT2MinRiskRewardRatio, never to the native 1.5.
	T2MinRR float64
	// T2MinSLMovePct is the minimum stop distance for Task-2 candidates
	// (U4/P2b, OD-10), from RiskControlConfig.EffectiveT2MinStopLossPriceMovePct.
	// 0 falls back to store.DefaultT2MinStopLossPriceMovePct, never to the
	// native MinSLMovePct.
	T2MinSLMovePct float64
	// T2ReviewableStates maps a signal class to the T2 lifecycle states in
	// which a T2 candidate may reach REVIEWABLE (U4). nil means
	// store.DefaultV7T2ReviewableStates.
	T2ReviewableStates map[string][]string
	// Classes is the signal-class registry used at assembly (U6a). nil
	// means store.DefaultV7SignalClassRegistry.
	Classes map[string]store.V7SignalClassEntry
	// ClassProfiles are the per-class risk profiles (U6). nil means
	// store.DefaultV7ClassProfiles (every field inherits).
	ClassProfiles map[string]store.V7ClassRiskProfile
	// SetupOverrides are the per-setup backend RR relaxations (U6, F13).
	// nil means store.DefaultV7SetupGeometryOverrides.
	SetupOverrides map[string]store.V7SetupGeometryOverride
	// SetupGuards are the effective per-setup execution guard thresholds
	// (strategy overrides over store.BuiltinSetupGuards()) used for advisory
	// U14 scan-time hard-block annotations. nil falls back to BuiltinSetupGuards().
	SetupGuards map[string]store.SetupGuardConfig
	// ConditionalEntryEnabled reflects v7_conditional_entry.enabled (U11 / P1-1)
	// independently of ConditionalClasses so ladder rebound pullback eligibility
	// never widens classes=[TRIGGER].
	ConditionalEntryEnabled bool
	// FeeNetCostPct is the strategy's effective OD-2 round-trip cost
	// (fraction of entry) for the fee-net RR evaluation (U22), resolved
	// from CoinSource.Hunter.V7OutcomeTags via
	// store.EffectiveV7OutcomeTags — the same value the outcome tracker
	// uses. 0 = unset: the RR eval falls back to
	// store.DefaultV7FeeNetCostPct, the same fallback
	// EffectiveV7OutcomeTags applies.
	FeeNetCostPct float64
	// ConditionalClasses are the signal classes that may enter on the
	// trigger cross (U9; empty = conditional entry off).
	ConditionalClasses map[string]bool
	// allowAssemblyReboundPromotion gates U11 ladder rebound promotion strictly
	// to scan-time assembly (F4). Prompt-final re-tiering and runtime
	// classifiers leave this false so WATCH candidates never promote there.
	allowAssemblyReboundPromotion bool
	// retainAssemblyReboundConditional allows prompt-final re-tiering to
	// re-validate (retain or demote) a candidate already promoted at assembly
	// without ever newly promoting an unpromoted candidate (F4).
	retainAssemblyReboundConditional bool
}

func HunterV7EffectiveExecutionGeometry(maxTPMovePct, minSLMovePct, maxDriftPct, minRR float64, hunterV7 bool) HunterV7ExecutionGeometry {
	geometry := HunterV7ExecutionGeometry{
		MaxTPMovePct: maxTPMovePct,
		MinSLMovePct: minSLMovePct,
		MaxDriftPct:  maxDriftPct,
		MinRR:        minRR,
	}
	if !hunterV7 {
		return geometry
	}
	if geometry.MaxTPMovePct <= 0 {
		geometry.MaxTPMovePct = 3.0
	}
	if geometry.MinSLMovePct <= 0 {
		geometry.MinSLMovePct = 2.0
	}
	if geometry.MaxDriftPct <= 0 {
		geometry.MaxDriftPct = 0.5
	}
	if geometry.MinRR <= 0 {
		geometry.MinRR = store.DefaultMinRiskRewardRatio // #77: unset only
	}
	// U39: the former "feasibility raise" (lifting MaxTPMovePct to
	// (MinSL+MaxDrift)*MinRR + 0.25 whenever the configured cap made the
	// RR floor unreachable) is removed. Raising the cap so the floor
	// passes is the assembly-side twin of the executor's TP
	// extrapolation: it manufactures paper RR. The cap now stays exactly
	// as configured; a candidate whose capped reward cannot meet the
	// floor is rejected/demoted honestly instead.
	return geometry
}

// hunterV7T2MaxTier is the highest tier a Task-2 candidate may reach (OD-11:
// REVIEWABLE until its class x band cell is EARNED). No cell status exists
// yet (U5/U6), so the cap is unconditional.
const hunterV7T2MaxTier = "REVIEWABLE"

// classifyHunterV7CandidateTierWithGeometry applies the tier rules, then the
// OD-11 T2 cap (EXECUTABLE -> REVIEWABLE), then the U6a class admission cap:
// a shadow_only class never rises above WATCH.
func classifyHunterV7CandidateTierWithGeometry(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (string, string) {
	return classifyHunterV7CandidateTierWithGeometryMode(coin, geometry, false)
}

// classifyHunterV7CandidateTierWithGeometryMode is the U49-aware
// form: with unified=true (router v2 enforce), Task-2 candidates
// are tiered by the native rules — no T2 tier rule, no
// confirmation-wait exemption, no T2 EXECUTABLE cap.
func classifyHunterV7CandidateTierWithGeometryMode(coin CandidateCoin, geometry HunterV7ExecutionGeometry, unified bool) (string, string) {
	tier, reason := classifyHunterV7CandidateTierRulesMode(coin, geometry, unified)
	if !unified && coin.V7Stack == local.V7StackT2 && tier == "EXECUTABLE" {
		tier, reason = hunterV7T2MaxTier, "t2_tier_cap_reviewable"
	}
	// U18b: the generic fallback classifier's tier ceiling is REVIEWABLE.
	// The tier spec already withholds every EXECUTABLE path (no Ready /
	// NearConfirm rules); this clamp is defense in depth so no future
	// rule change can promote a fallback row to EXECUTABLE.
	if coin.V7GenericFallback && tier == "EXECUTABLE" {
		tier, reason = "REVIEWABLE", "generic_fallback_tier_cap_reviewable"
	}
	if coin.V7ClassAdmission == store.V7AdmissionShadowOnly && (tier == "EXECUTABLE" || tier == "REVIEWABLE") {
		return "WATCH", "class_shadow_only"
	}
	// #137: a correlation-backfilled row is context only. Whatever rule
	// promoted it, it never reaches EXECUTABLE/REVIEWABLE, so it is never
	// counted as open-review and the trader (which reads this tier) never
	// treats it as openable.
	if (tier == "EXECUTABLE" || tier == "REVIEWABLE") && containsStringValue(coin.V7RiskTags, local.V7CorrelationFloorContextTag) {
		return "WATCH", local.V7CorrelationFloorContextTag
	}
	// #122 (#111 Q2): against the candidate's own 1h/4h direction a trend
	// family never reaches open-review, and a counter-trend family is held
	// at REVIEWABLE (the downgrade channel; the validator adds the
	// confidence floor). Whatever rule promoted the row, this cap wins.
	tier, reason = hunterV7HTFTierCap(coin, tier, reason)
	// #113: RR admission, fail closed (after the class caps, so a
	// shadow_only row keeps class_shadow_only). Whatever rule promoted the row, an
	// EXECUTABLE or REVIEWABLE candidate is kept in WATCH when its backend
	// RR is below its configured floor (rr_below_floor) or cannot be
	// computed because the geometry is incomplete (rr_unknown), so it never
	// reaches the LLM as open-review.
	if tier == "EXECUTABLE" || tier == "REVIEWABLE" {
		rrCoin := coin
		if reason == HunterV7AltLadderShortReboundConditionalReason {
			if trig, ok := hunterV7AltLadderReboundDerivedTrigger(coin); ok {
				rrCoin.V7RRReferencePrice = trig
			}
		}
		res := hunterV7BackendCappedRREval(rrCoin, geometry, false)
		if !res.ok {
			return "WATCH", hunterV7RRUnknownReason
		}
		// U39: a raw stop below the executor's minimum can no longer be
		// repaired wider at execution, so the candidate is infeasible as
		// drawn — demote on that fact before its (inflated) RR is read.
		if res.minStopFloorApplied {
			return "WATCH", hunterV7StopBelowFloorReason
		}
		if res.rr < res.minRR {
			return "WATCH", hunterV7RRBelowFloorReason
		}
	}
	return tier, reason
}

// hunterV7TakerDataMissing: no derivatives context or no 15m taker ratio.
func hunterV7TakerDataMissing(coin CandidateCoin) bool {
	return coin.V7DerivativesCtx == nil || coin.V7DerivativesCtx.TakerBuy15m <= 0
}

// classifyHunterV7CandidateTierRules is the assembly tier (#103 / AUD-A3:
// missing data fails closed and demotes to REVIEWABLE, never REJECTED):
//   - every taker gate and the MinLiquidity floor fail closed on missing
//     data (no derivatives context / TakerBuy15m <= 0; liquidity score 0);
//   - a row with missing taker data is never EXECUTABLE: an EXECUTABLE
//     verdict is capped at REVIEWABLE (the prompt readiness pass already
//     caps missing-derivatives rows the same way, #89);
//   - a row that only fell below REVIEWABLE because a gate lacked data
//     (its verdict with missing data assumed passing is EXECUTABLE or
//     REVIEWABLE) is REVIEWABLE: the demotion target, at best.
func classifyHunterV7CandidateTierRules(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (string, string) {
	return classifyHunterV7CandidateTierRulesMode(coin, geometry, false)
}

// classifyHunterV7CandidateTierRulesMode: with unified=true (U49
// router v2 enforce) the Task-2 exemptions below are skipped —
// T2 candidates take the required-confirmation wait and the
// native tier rules like every other candidate.
func classifyHunterV7CandidateTierRulesMode(coin CandidateCoin, geometry HunterV7ExecutionGeometry, unified bool) (string, string) {
	coin.v7AssumeMissingDataPasses = false
	tier, reason := hunterV7TierRulesEvalMode(coin, geometry, unified)
	takerMissing := hunterV7TakerDataMissing(coin)
	liquidityMissing := coin.V7LiquidityScore <= 0
	if coin.V7SetupType == "" || (!takerMissing && !liquidityMissing) {
		return tier, reason
	}
	missing := "liquidity"
	if takerMissing {
		missing = "taker"
	}
	if tier == "EXECUTABLE" {
		if takerMissing {
			return "REVIEWABLE", "missing_taker_data_reviewable_cap"
		}
		return tier, reason
	}
	if tier == "REVIEWABLE" {
		return tier, reason
	}
	optimistic := coin
	optimistic.v7AssumeMissingDataPasses = true
	if ot, _ := hunterV7TierRulesEvalMode(optimistic, geometry, unified); ot == "EXECUTABLE" || ot == "REVIEWABLE" {
		return "REVIEWABLE", "missing_" + missing + "_data_reviewable_cap"
	}
	return tier, reason
}

func hunterV7TierRulesEval(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (string, string) {
	return hunterV7TierRulesEvalMode(coin, geometry, false)
}

// hunterV7TierRulesEvalMode carries the U49 unified flag into the
// rule chain (see classifyHunterV7CandidateTierRulesMode).
func hunterV7TierRulesEvalMode(coin CandidateCoin, geometry HunterV7ExecutionGeometry, unified bool) (string, string) {
	if coin.V7SetupType == "" {
		return "", ""
	}
	if coin.V7Status == "filtered" {
		return "REJECTED", "status_filtered"
	}
	// Alt-ladder extreme continuation stays visible as WATCH instead of being
	// rejected outright, so the review pool keeps strong-but-risky movers.
	if hunterV7AltLadderExtremeContinuationWatch(coin) {
		return "WATCH", "alt_ladder_extreme_continuation_watch"
	}
	if strings.EqualFold(coin.V7RiskLevel, "EXTREME") {
		return "REJECTED", "risk_extreme"
	}
	if coin.V7ExecutionQuality == "invalid_rr" {
		return "REJECTED", "invalid_rr"
	}
	for _, tag := range coin.V7RiskTags {
		if hunterV7StaleDisplacementRRTagMaskedByLiquidity(coin, tag, geometry.MinRR, hunterV7GeometryFeeNetCostPct(geometry)) {
			continue
		}
		if action, ok := local.HunterV7TagLLMAction(tag); ok && action == local.V7TagActionRejectOnly {
			return "REJECTED", tag
		}
		switch tag {
		case "risk_filtered", "liquidity_filtered", "extreme_volatility":
			return "REJECTED", tag
		}
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return "REJECTED", "liquidity_lt_50"
	}
	if coin.V7RiskScore >= 65 {
		return "REJECTED", "risk_score_gte_65"
	}

	// TA-1 kernel unit: Task-2 candidates skip the required-confirmation
	// wait. Their tier comes from the shared checks below plus the U4 class
	// lifecycle rule (hunterV7T2TierRule), whose reasons (t2_awaiting_trigger,
	// t2_observe_only, backend_rr_infeasible, ...) must not be replaced by
	// confirmation_missing_*. A T2 required confirmation is the lifecycle
	// trigger itself (price reaching the entry makes the event TRIGGERED);
	// it still reaches the LLM as must_confirm through the prompt payload.
	if unified || coin.V7Stack != local.V7StackT2 {
		if reason := hunterV7RequiredConfirmationWaitReason(coin); reason != "" {
			if hunterV7AltLadderShortReboundPending(coin, reason) {
				if ok, condReason := hunterV7AltLadderReboundConditionalPromotion(coin, reason, geometry); ok {
					return "REVIEWABLE", condReason
				}
				return "WATCH", "alt_ladder_short_rebound_pending"
			}
			if ok, reviewReason := hunterV7LiveConfirmableReviewableReason(coin, reason); ok {
				return "REVIEWABLE", reviewReason
			}
			// #161: exactly one missing required confirmation and no
			// other blocker — pass through to REVIEWABLE, flagged with
			// the missing code, and let the LLM adjudicate (the funnel
			// recalls; it does not decide).
			if ok, passReason := hunterV7SingleMissingConfirmationPassThrough(coin, geometry); ok {
				return "REVIEWABLE", passReason
			}
			return "WATCH", reason
		}
	}
	if reason := hunterV7ReadinessMissingExecutionWaitReason(coin); reason != "" {
		return "WATCH", reason
	}
	if hunterV7NonFundingCrowdedLongWait(coin) {
		return "WATCH", "crowding_extreme"
	}
	if coin.V7SetupType == "funding_reversal" &&
		containsStringValue(coin.V7RiskTags, "oi_building_no_flush") &&
		!hunterV7FundingShortMixedOIReviewAllowed(coin) {
		return "WATCH", "funding_reversal_oi_building"
	}
	if coin.V7SetupType == "funding_reversal" {
		if stopDistancePct := hunterV7StopDistancePct(coin); stopDistancePct > 0 && stopDistancePct < 2.0 {
			return "WATCH", "funding_reversal_stop_too_tight"
		}
		if hunterV7FundingShortWeakRetestFlush(coin) {
			return "WATCH", "funding_short_weak_4h_flush_retest_wait"
		}
	}
	if hunterV7LeaderMomentumLatePullbackWait(coin) {
		if ok, reason := hunterV7LeaderMomentumLatePullbackReviewable(coin); ok {
			return "REVIEWABLE", reason
		}
		return "WATCH", "momentum_late_pullback_zone_upper_wait"
	}
	if hunterV7LeaderMomentumUpperChaseWait(coin) {
		return "WATCH", "momentum_upper_zone_chase_wait"
	}
	if reason := hunterV7HighRiskSignalWaitReason(coin); reason != "" {
		// High RSI + volume expansion: REVIEWABLE with position_reduce instead of WATCH
		if ok, reviewReason := hunterV7HighRSIVolumeReviewable(coin); ok {
			return "REVIEWABLE", reviewReason + "|position_reduce"
		}
		return "WATCH", reason
	}
	if containsStringValue(coin.V7RiskTags, "do_not_open_until_confirmed") {
		return "WATCH", "watch_only_confirm_required"
	}
	if coin.V7ExecutionQuality == "chase_risk" {
		return "WATCH", "chase_risk_wait_reentry"
	}
	if coin.V7Status == "conflict_watch" {
		return "WATCH", "conflict_watch"
	}
	if strings.EqualFold(coin.V7RiskLevel, "HIGH") && hasHunterV7DangerRiskTag(coin.V7RiskTags) {
		return "WATCH", "risk_high_with_danger_tag"
	}
	if reason := hunterV7PanicReversalLowTimingWaitReason(coin); reason != "" {
		return "WATCH", reason
	}
	if reason := hunterV7PanicReversalTrendDownStructureWaitReason(coin); reason != "" {
		return "WATCH", reason
	}
	if reason := hunterV7CounterTrendConfirmationWaitReason(coin); reason != "" {
		return "WATCH", reason
	}
	if reason := hunterV7RangeExpansionLongFragileWaitReason(coin); reason != "" {
		return "WATCH", reason
	}
	if reason := hunterV7BackendCappedRRWaitReason(coin, geometry); reason != "" {
		return "WATCH", reason
	}
	// U4/P2c: Task-2 candidates are tiered by their class lifecycle rule,
	// not by the native setup tier specs, and never fall through to
	// needs_confirmation.
	if !unified && coin.V7Stack == local.V7StackT2 {
		return hunterV7T2TierRule(coin, geometry)
	}
	if ok, reason := hunterV7ReadinessReviewableReason(coin); ok {
		return "REVIEWABLE", reason
	}

	if ok, reason := hunterV7ExecutableCandidateReason(coin); ok {
		return "EXECUTABLE", reason
	}
	if ok, reason := hunterV7ReviewableCandidateReason(coin, geometry.MinRR, hunterV7GeometryFeeNetCostPct(geometry)); ok {
		return "REVIEWABLE", reason
	}
	// Fallback: confirmed breakout + aggressive taker → force REVIEWABLE for any setup type
	if coin.V7SetupType != "" && coin.V7RiskScore < 55 &&
		containsStringValue(coin.V7ReasonCodes, "confirmed_breakout") &&
		containsStringValue(coin.V7ReasonCodes, "flow_taker_buy_aggressive") &&
		hunterV7TakerBuyAtLeast(coin, 0.52) {
		return "REVIEWABLE", "confirmed_breakout_aggressive_taker_force_reviewable"
	}
	if containsStringValue(coin.V7RiskTags, "context_only_low_priority") {
		return "WATCH", "context_only_low_priority"
	}

	return "WATCH", "needs_confirmation"
}

func hunterV7RequiredConfirmationWaitReason(coin CandidateCoin) string {
	if coin.v7AssumeConfirmationsPass {
		// #161 pass-through probe copy: required confirmations are
		// assumed present so the rest of the rules can be evaluated.
		return ""
	}
	// #133: only machine-verified codes can make a candidate wait; LLM
	// checklist codes are for the prompt only.
	machine := local.V7MachineConfirms(coin.V7RequiredConfirms)
	if len(machine) == 0 {
		return ""
	}
	if coin.V7ConfirmSummary == nil {
		return "confirmation_missing_summary"
	}
	required := make(map[string]struct{}, len(machine))
	for _, code := range machine {
		required[code] = struct{}{}
	}
	if len(required) == 0 {
		return ""
	}
	for _, check := range coin.V7ConfirmSummary.MissingHard {
		if _, ok := required[check.Code]; ok {
			return "confirmation_missing_" + check.Code
		}
	}
	for _, check := range coin.V7ConfirmSummary.MissingReview {
		if _, ok := required[check.Code]; ok {
			return "confirmation_missing_" + check.Code
		}
	}
	for _, check := range coin.V7ConfirmSummary.ContextChecks {
		if _, ok := required[check.Code]; ok && !check.Passed {
			return "confirmation_missing_" + check.Code
		}
	}
	return ""
}

// hunterV7MissingRequiredConfirmations returns the machine-verified
// required confirmation codes the candidate is still missing, in the
// deterministic scan order of hunterV7RequiredConfirmationWaitReason
// (missing hard, then missing review, then failed context checks),
// de-duplicated. A nil summary counts nothing: without the summary the
// wait reason is confirmation_missing_summary, which names no code and
// can never pass through (#161).
func hunterV7MissingRequiredConfirmations(coin CandidateCoin) []string {
	machine := local.V7MachineConfirms(coin.V7RequiredConfirms)
	if len(machine) == 0 || coin.V7ConfirmSummary == nil {
		return nil
	}
	required := make(map[string]struct{}, len(machine))
	for _, code := range machine {
		required[code] = struct{}{}
	}
	var missing []string
	seen := make(map[string]struct{})
	add := func(code string) {
		if _, ok := required[code]; !ok {
			return
		}
		if _, dup := seen[code]; dup {
			return
		}
		seen[code] = struct{}{}
		missing = append(missing, code)
	}
	for _, check := range coin.V7ConfirmSummary.MissingHard {
		add(check.Code)
	}
	for _, check := range coin.V7ConfirmSummary.MissingReview {
		add(check.Code)
	}
	for _, check := range coin.V7ConfirmSummary.ContextChecks {
		if !check.Passed {
			add(check.Code)
		}
	}
	return missing
}

// hunterV7SingleMissingConfirmationPassThrough implements #161: a
// candidate whose only remaining blocker is exactly one missing required
// confirmation advances to REVIEWABLE, flagged
// "confirmation_passthrough_<code>" so the missing confirmation travels
// with it into the LLM payload (tier_reason, next to the confirmation
// summary that names the same code). Two or more missing confirmations
// stay in WATCH. "Only remaining blocker" is proven the #103 way: the
// rules are re-evaluated on a copy whose required confirmations are
// assumed present, and the pass-through fires only when that verdict is
// EXECUTABLE or REVIEWABLE — any other gate that would still hold the
// candidate (a later wait reason, a fall-through to needs_confirmation)
// keeps it in WATCH with its original confirmation_missing reason.
//
// Exclusions (each keeps the pre-#161 outcome byte-identical):
//   - The probe does not run inside the #103 missing-data optimistic
//     evaluation (v7AssumeMissingDataPasses): a row that also lacks
//     taker or liquidity data has a second blocker at this layer.
//   - Shadow-only rows never pass through, so their class_shadow_only
//     outcome stays byte-identical.
//   - Rows an outer cap in classifyHunterV7CandidateTierWithGeometry
//     would demote straight back to WATCH (correlation-floor context
//     tag; backend-capped RR below its floor or not computable):
//     promoting them only to be capped would rewrite their WATCH
//     reason to the cap's reason.
//   - Rows whose single missing code the decision-time refresh can
//     never satisfy (local.V7ConfirmRefreshSatisfiable false — which
//     is also what an unregistered code reports): REVIEWABLE would be
//     a trap, since the trader's refresh recheck rejects the open
//     unconditionally.
//   - Rows carrying an execution-contract hard block (a reason code or
//     risk tag whose catalog action is wait_only or reject_only, the
//     hunterV7HardBlockEntries set): hard_blocks is prompt-only
//     metadata — hybrid_v2 strips it and no post-LLM validator or
//     execution guard reads it — so promotion must not rely on the
//     LLM enforcing it.
func hunterV7SingleMissingConfirmationPassThrough(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (bool, string) {
	if coin.v7AssumeMissingDataPasses || coin.v7AssumeConfirmationsPass {
		return false, ""
	}
	if coin.V7ClassAdmission == store.V7AdmissionShadowOnly {
		return false, ""
	}
	if containsStringValue(coin.V7RiskTags, local.V7CorrelationFloorContextTag) {
		return false, ""
	}
	if rr, floor, ok := hunterV7BackendCappedRR(coin, geometry); !ok || rr < floor {
		return false, ""
	}
	missing := hunterV7MissingRequiredConfirmations(coin)
	if len(missing) != 1 {
		return false, ""
	}
	if !local.V7ConfirmRefreshSatisfiable(missing[0]) {
		return false, ""
	}
	if len(hunterV7HardBlockEntries(coin)) > 0 {
		return false, ""
	}
	optimistic := coin
	optimistic.v7AssumeConfirmationsPass = true
	optimistic.V7ConfirmSummary = hunterV7ProbeConfirmSummary(coin.V7ConfirmSummary, missing[0])
	optimistic.V7Readiness = hunterV7ProbeReadiness(coin, missing[0])
	if tier, _ := hunterV7TierRulesEval(optimistic, geometry); tier != "EXECUTABLE" && tier != "REVIEWABLE" {
		return false, ""
	}
	return true, "confirmation_passthrough_" + missing[0]
}

// hunterV7ProbeConfirmSummary returns a copy of the candidate's
// confirmation summary presenting the single missing code as present,
// for the #161 probe: several tier rules read PassedHard / PassedReview
// (and the check lists) directly, so silencing only the wait reason
// would leave the probe evaluating a summary that still says the
// confirmation failed. The failed check for the code leaves the missing
// lists (a passed hard/review check is recorded nowhere, mirroring
// EvaluateV7Confirmations' addCheck) or flips to passed in the context
// checks, and the two flags are recomputed from the remaining lists
// with the producer's semantics: a remaining failed hard check clears
// both flags, a remaining failed review check clears PassedReview,
// context checks clear neither. A missing code that was the only
// failure therefore raises both flags; any other failure — required or
// not — keeps its flag down exactly as a real re-evaluation would.
func hunterV7ProbeConfirmSummary(summary *local.V7ConfirmationSummary, code string) *local.V7ConfirmationSummary {
	if summary == nil {
		return nil
	}
	probe := *summary
	probe.MissingHard = removeHunterV7ConfirmCheck(probe.MissingHard, code)
	probe.MissingReview = removeHunterV7ConfirmCheck(probe.MissingReview, code)
	if len(probe.ContextChecks) > 0 {
		checks := append([]local.V7ConfirmationCheck{}, probe.ContextChecks...)
		for i := range checks {
			if checks[i].Code == code {
				checks[i].Passed = true
			}
		}
		probe.ContextChecks = checks
	}
	probe.PassedHard = len(probe.MissingHard) == 0
	probe.PassedReview = probe.PassedHard && len(probe.MissingReview) == 0
	return &probe
}

func removeHunterV7ConfirmCheck(checks []local.V7ConfirmationCheck, code string) []local.V7ConfirmationCheck {
	var out []local.V7ConfirmationCheck
	for _, check := range checks {
		if check.Code != code {
			out = append(out, check)
		}
	}
	return out
}

// hunterV7ProbeReadiness returns the readiness the #161 probe copy
// carries. CalculateV7ExecutionReadiness cannot be re-run in the
// kernel — it consumes the provider-side signal and symbol context,
// which the candidate does not retain — so the adjustment is
// deliberately narrow: it applies only when the stamped readiness is
// exactly the confirmation-missing verdict for the probe's single
// missing code (Tier WATCH, BlockedGate "confirmation_missing", Reason
// "confirmation_missing_<code>"), the one case where the missing
// confirmation is provably the sole reason readiness stopped at WATCH.
// The tier is then re-derived from the remaining readiness cascade
// inputs the candidate does carry, in the cascade's own order:
// risk_score_gte_65 still rejects (the stamped readiness is returned
// untouched, so that blocker is never masked), missing execution
// fields still cap at REVIEWABLE, and chase_risk / needs_confirmation
// outcomes stay WATCH. A readiness stamped for any other reason —
// including the needs_confirmation fall-through, which shares the
// BlockedGate value but not the Reason — is returned unchanged.
//
// Boundary: ReadyScore and WindowHealth keep their stamped values.
// With the confirmation actually present, WindowHealth would gain the
// PassedReview bonus (+10) and ReadyScore up to ~1.5 points, so a
// candidate sitting exactly on a score threshold can still
// under-promote in the probe; it can never over-promote.
func hunterV7ProbeReadiness(coin CandidateCoin, code string) *local.V7ExecutionReadiness {
	r := coin.V7Readiness
	if r == nil || r.Tier != local.V7ReadinessWatch || r.BlockedGate != "confirmation_missing" ||
		r.Reason != "confirmation_missing_"+code {
		return r
	}
	if coin.V7RiskScore >= 65 {
		return r
	}
	adjusted := *r
	switch {
	case len(adjusted.MissingExecution) > 0:
		adjusted.Tier = local.V7ReadinessReviewable
		adjusted.Reason = adjusted.MissingExecution[0] + "_missing"
	case coin.V7ExecutionQuality == "ready" && adjusted.ReadyScore >= 70 && adjusted.WindowHealth >= 60:
		adjusted.Tier = local.V7ReadinessExecutable
		adjusted.Reason = "readiness_ready"
	case (coin.V7ExecutionQuality == "ready" || coin.V7ExecutionQuality == "near_confirm") && adjusted.ReadyScore >= 55:
		adjusted.Tier = local.V7ReadinessReviewable
		adjusted.Reason = "readiness_reviewable"
	default:
		return r
	}
	return &adjusted
}

func hunterV7LiveConfirmableReviewableReason(coin CandidateCoin, waitReason string) (bool, string) {
	if waitReason == "" || !strings.HasPrefix(waitReason, "confirmation_missing_") {
		return false, ""
	}
	if coin.V7RiskScore >= 55 || hunterV7DangerRiskTagBlocksOpenReview(coin) {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false, ""
	}
	if !hunterV7EntryZoneReachable(coin) || !hunterV7TakerBuyAligned(coin) {
		return false, ""
	}
	missing := strings.TrimPrefix(waitReason, "confirmation_missing_")
	if ok, reason := hunterV7RangeExpansionLiveReviewableReason(coin, missing); ok {
		return true, reason
	}
	if coin.V7ConfirmSummary == nil || !coin.V7ConfirmSummary.PassedHard || len(coin.V7ConfirmSummary.MissingHard) > 0 {
		return false, ""
	}
	if coin.V7Readiness != nil && len(coin.V7Readiness.MissingHard) > 0 {
		return false, ""
	}
	if !hunterV7ConfirmationCanBeLiveReviewed(missing) {
		return false, ""
	}
	if !hunterV7OpenRateCandidateFloor(coin) {
		return false, ""
	}
	if coin.V7ExecutionQuality == "chase_risk" || containsStringValue(coin.V7RiskTags, "do_not_market_chase") {
		return false, ""
	}
	return true, "live_reviewable_" + missing
}

func hunterV7AltLadderShortReboundPending(coin CandidateCoin, waitReason string) bool {
	if coin.V7SetupType != "alt_ladder_breakdown_short" || !strings.EqualFold(coin.Direction, "SHORT") {
		return false
	}
	if hunterV7AltLadderShortLayeredReleaseOK(coin) {
		return false
	}
	return hunterV7AltLadderShortReboundMissingMatch(coin, waitReason)
}

func hunterV7ConfirmationPassed(coin CandidateCoin, code string) bool {
	if code == "" {
		return false
	}
	if containsStringValue(coin.V7ReasonCodes, code) {
		return true
	}
	if coin.V7ConfirmSummary == nil {
		return false
	}
	for _, check := range coin.V7ConfirmSummary.MissingHard {
		if check.Code == code {
			return false
		}
	}
	for _, check := range coin.V7ConfirmSummary.MissingReview {
		if check.Code == code {
			return false
		}
	}
	for _, check := range coin.V7ConfirmSummary.ContextChecks {
		if check.Code == code {
			return check.Passed
		}
	}
	if containsStringValue(coin.V7RequiredConfirms, code) {
		return coin.V7ConfirmSummary.PassedReview
	}
	return false
}

func hunterV7RangeExpansionLiveReviewableReason(coin CandidateCoin, missing string) (bool, string) {
	if coin.V7SetupType != "range_expansion_event" {
		return false, ""
	}
	switch missing {
	case "summary",
		"fresh_micro_confirmed",
		"15m_close_above_vwap_or_ema20_or_entry_zone_upper",
		"15m_close_below_vwap_or_ema20_or_entry_zone_lower",
		"taker_buy_15m_gt_0_52",
		"taker_buy_15m_lt_0_48",
		"no_new_low_after_reclaim",
		"no_new_high_after_rejection":
	default:
		return false, ""
	}
	if coin.V7AIPriority < 58 ||
		coin.V7SetupScore < 70 ||
		coin.V7TimingScore < 55 ||
		coin.V7RiskScore >= 35 {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 70 {
		return false, ""
	}
	if containsAnyStringValue(coin.V7RiskTags, []string{
		"funding_extreme",
		"high_volatility",
		"range_expansion_exhaustion",
		"micro_reversal_against_signal",
		"late_short_after_deep_drop",
		"short_after_fast_drop_without_flush",
	}) {
		return false, ""
	}
	if coin.V7Readiness != nil {
		if len(coin.V7Readiness.MissingHard) > 0 || len(coin.V7Readiness.MissingExecution) > 0 {
			return false, ""
		}
		if coin.V7Readiness.ReadyScore > 0 && coin.V7Readiness.ReadyScore < 75 {
			return false, ""
		}
		if coin.V7Readiness.WindowHealth > 0 && coin.V7Readiness.WindowHealth < 80 {
			return false, ""
		}
		if coin.V7Readiness.EntryZonePos > 0 && coin.V7Readiness.EntryZonePos > 70 {
			return false, ""
		}
	}
	if coin.V7ConfirmSummary != nil && (!coin.V7ConfirmSummary.PassedHard || len(coin.V7ConfirmSummary.MissingHard) > 0) {
		return false, ""
	}
	if !hunterV7EntryZoneReachable(coin) {
		return false, ""
	}
	if strings.EqualFold(coin.Direction, "SHORT") {
		if coin.V7Readiness != nil {
			if coin.V7Readiness.EntryZonePos > 60 {
				return false, ""
			}
			if coin.V7Readiness.PriceDeviation > 0.30 {
				return false, ""
			}
		}
		if !containsAnyStringValue(coin.V7ReasonCodes, []string{"range_expansion_retest", "retest_confirmed", "no_new_high_after_rejection"}) {
			return false, ""
		}
		if !containsAnyStringValue(coin.V7ReasonCodes, []string{"event_breakdown_short", "event_directional_followthrough", "range_expansion_continuation"}) ||
			!containsStringValue(coin.V7ReasonCodes, "flow_taker_sell_aligned") ||
			!hunterV7TakerBuyAtMost(coin, 0.48) {
			return false, ""
		}
		return true, "range_expansion_live_reviewable_short_" + missing
	}
	if !containsAnyStringValue(coin.V7ReasonCodes, []string{"event_continuation_long", "event_directional_followthrough", "range_expansion_continuation"}) ||
		!containsAnyStringValue(coin.V7ReasonCodes, []string{"flow_taker_buy_aligned", "flow_taker_buy_strong", "flow_taker_buy_aggressive"}) ||
		!hunterV7TakerBuyAtLeast(coin, 0.52) {
		return false, ""
	}
	return true, "range_expansion_live_reviewable_long_" + missing
}

// Tier reasons of the #122 HTF direction gate.
const (
	hunterV7HTFTrendBlockedReason = "htf_against_trend_family"
	hunterV7HTFCounterTrendReason = "htf_against_counter_trend_reviewable"
)

// hunterV7HTFGate returns the HTF gate family that applies to a candidate:
// its store.V7HTFFamily when the provider tagged it htf_against_direction,
// else "" (not against 1h/4h, or a setup the gate does not cover).
func hunterV7HTFGate(coin CandidateCoin) string {
	if !containsStringValue(coin.V7RiskTags, local.V7HTFAgainstDirectionTag) {
		return ""
	}
	return store.V7HTFFamily(coin.V7SetupType)
}

// hunterV7HTFTierCap applies the HTF gate to an open-review tier: a trend
// family against 1h/4h drops to WATCH, a counter-trend family is held at
// REVIEWABLE. Other tiers and ungated candidates pass through unchanged.
func hunterV7HTFTierCap(coin CandidateCoin, tier, reason string) (string, string) {
	if tier != "EXECUTABLE" && tier != "REVIEWABLE" {
		return tier, reason
	}
	switch hunterV7HTFGate(coin) {
	case store.V7HTFFamilyTrend:
		return "WATCH", hunterV7HTFTrendBlockedReason
	case store.V7HTFFamilyCounterTrend:
		if tier == "EXECUTABLE" {
			return "REVIEWABLE", hunterV7HTFCounterTrendReason
		}
	}
	return tier, reason
}

// HunterV7HTFGate is hunterV7HTFGate for the trader guard.
func HunterV7HTFGate(coin CandidateCoin) string { return hunterV7HTFGate(coin) }

func hunterV7ConfirmationCanBeLiveReviewed(code string) bool {
	return local.V7ConfirmLiveReviewable(code)
}

func hunterV7OpenRateCandidateFloor(coin CandidateCoin) bool {
	if spec, ok := hunterV7SetupTierSpecs[coin.V7SetupType]; ok && spec.OpenRateFloor != nil {
		matched, _ := hunterV7EvalTierRules(coin, spec.OpenRateFloor)
		return matched
	}
	// Shared default floor for setups without a dedicated OpenRateFloor.
	return coin.V7AIPriority >= 60 &&
		coin.V7SetupScore >= 55 &&
		coin.V7TimingScore >= 55 &&
		coin.V7RiskScore < 40
}

// ClassifyHunterV7CandidateTierForRuntime exposes the same prompt tiering rules
// to runtime filters so stale WAIT cooling and LLM prompt expansion stay aligned.
// Geometry is required so every caller classifies against the same configured
// execution constraints instead of silently falling back to defaults.
func ClassifyHunterV7CandidateTierForRuntime(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (string, string) {
	return classifyHunterV7CandidateTierWithGeometry(coin, geometry)
}

func hunterV7StaleDisplacementRRTagMaskedByLiquidity(coin CandidateCoin, tag string, minRR float64, feeNetCostPct float64) bool {
	if tag != "displacement_rr_insufficient" || coin.V7SetupType != "displacement_momentum_long" {
		return false
	}
	if coin.V7LiquidityScore <= 0 || coin.V7LiquidityScore >= 50 {
		return false
	}
	rr, ok := hunterV7FinalConfirmationRR(coin, feeNetCostPct)
	return ok && rr >= minRR
}

func hunterV7NonFundingCrowdedLongWait(coin CandidateCoin) bool {
	return strings.EqualFold(coin.Direction, "LONG") &&
		coin.V7SetupType != "funding_reversal" &&
		containsStringValue(coin.V7RiskTags, "crowding_extreme")
}

func hunterV7AltLadderExtremeContinuationWatch(coin CandidateCoin) bool {
	return coin.V7SetupType == "alt_ladder_momentum_long" &&
		containsStringValue(coin.V7RiskTags, "alt_ladder_extreme_continuation_watch") &&
		containsStringValue(coin.V7ReasonCodes, "alt_ladder_stage_extreme")
}

func hunterV7StopTightenedNeedsReview(coin CandidateCoin) bool {
	if !containsStringValue(coin.V7RiskTags, "execution_stop_tightened") {
		return false
	}
	switch coin.V7SetupType {
	case "alt_ladder_momentum_long", "alt_ladder_breakdown_short", "mms_trend_ride_long":
	default:
		return false
	}
	if coin.V7AIPriority < 80 || coin.V7TimingScore < 70 || coin.V7RiskScore >= 20 {
		return true
	}
	if strings.EqualFold(coin.Direction, "LONG") {
		return !hunterV7TakerBuyAtLeast(coin, 0.56)
	}
	if strings.EqualFold(coin.Direction, "SHORT") {
		return !hunterV7TakerBuyAtMost(coin, 0.44)
	}
	return true
}

// hunterV7FinalConfirmationRR is the candidate's confirmation RR: the
// router's confirmation-summary RR when present (fee-net since U22 via
// provider/local), else a fallback recomputation from the reference
// price, invalidation and targets. The fallback applies the same U22
// fee-net transform as hunterV7BackendCappedRREval when feeNetCostPct
// > 0 (callers pass hunterV7GeometryFeeNetCostPct(geometry), i.e. the
// already-resolved effective cost); 0 keeps the price-only value.
func hunterV7FinalConfirmationRR(coin CandidateCoin, feeNetCostPct float64) (float64, bool) {
	if coin.V7ConfirmSummary != nil && coin.V7ConfirmSummary.RR > 0 {
		return coin.V7ConfirmSummary.RR, true
	}
	price := hunterV7ReferencePrice(coin)
	if price <= 0 || coin.V7Invalidation.Price <= 0 || len(coin.V7Targets) == 0 {
		return 0, false
	}
	risk := 0.0
	if strings.EqualFold(coin.Direction, "SHORT") {
		risk = coin.V7Invalidation.Price - price
	} else if strings.EqualFold(coin.Direction, "LONG") {
		risk = price - coin.V7Invalidation.Price
	}
	if risk <= 0 {
		return 0, false
	}
	bestReward := 0.0
	for _, target := range coin.V7Targets {
		reward := hunterV7DirectionalRewardPct(price, target.Price, coin.Direction)
		if reward > bestReward {
			bestReward = reward
		}
	}
	if bestReward <= 0 {
		return 0, false
	}
	riskPct := risk / price * 100
	if feeNetCostPct > 0 {
		feePct := feeNetCostPct * 100
		return (bestReward - feePct) / (riskPct + feePct), true
	}
	return bestReward / riskPct, true
}

func hunterV7ExecutableCandidateReason(coin CandidateCoin) (bool, string) {
	if coin.V7RiskScore >= 65 || hunterV7DangerRiskTagBlocksOpenReview(coin) {
		return false, ""
	}
	if coin.V7Readiness != nil && len(coin.V7Readiness.MissingExecution) > 0 {
		return false, ""
	}
	if hunterV7DirectOpenWaitOnlyReason(coin) != "" {
		return false, ""
	}
	if hunterV7StopTightenedNeedsReview(coin) || hunterV7DisplacementReviewOnlyRisk(coin) {
		return false, ""
	}
	if coin.V7SetupType == "funding_reversal" && containsStringValue(coin.V7RiskTags, "oi_building_no_flush") {
		return false, ""
	}
	if coin.V7ExecutionQuality == "ready" {
		return hunterV7ReadyExecutableReason(coin)
	}
	if coin.V7EntrySignal == "entry_open_now" {
		return hunterV7ReadyExecutableReason(coin)
	}
	if coin.V7ExecutionQuality == "near_confirm" || coin.V7Status == "candidate" {
		return hunterV7NearConfirmExecutableReason(coin)
	}
	return false, ""
}

func hunterV7ReadyExecutableReason(coin CandidateCoin) (bool, string) {
	if spec, ok := hunterV7SetupTierSpecs[coin.V7SetupType]; ok {
		return hunterV7EvalTierRules(coin, spec.Ready)
	}
	// Unregistered (future) setups fall back to the generic ready floor until
	// their spec lands.
	if coin.V7AIPriority >= 60 && coin.V7TimingScore >= 60 && coin.V7RiskScore < 55 {
		return true, "execution_quality_ready"
	}
	return false, ""
}

func hunterV7NearConfirmExecutableReason(coin CandidateCoin) (bool, string) {
	if spec, ok := hunterV7SetupTierSpecs[coin.V7SetupType]; ok {
		return hunterV7EvalTierRules(coin, spec.NearConfirm)
	}
	return false, ""
}

func hunterV7ReviewableCandidateReason(coin CandidateCoin, minRR float64, feeNetCostPct float64) (bool, string) {
	if coin.V7RiskScore >= 65 || hunterV7DangerRiskTagBlocksOpenReview(coin) {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false, ""
	}
	if coin.V7ExecutionQuality == "near_confirm" &&
		coin.V7AIPriority >= 45 &&
		coin.V7SetupScore >= 45 &&
		coin.V7TimingScore >= 45 &&
		coin.V7RiskScore < 45 &&
		hunterV7TakerBuyAligned(coin) &&
		hunterV7ConfirmationSummaryReviewPassed(coin) {
		return true, "near_confirm_reviewable_micro_confirmed"
	}
	if containsStringValue(coin.V7ReasonCodes, "trigger_memory_confirmed") &&
		(coin.V7SetupType == "trend_breakout_long" || coin.V7SetupType == "accumulation_breakout_long") &&
		coin.V7AIPriority >= 45 &&
		coin.V7SetupScore >= 50 &&
		coin.V7RiskScore < 55 &&
		(coin.V7LiquidityScore == 0 || coin.V7LiquidityScore >= 70) &&
		hunterV7TakerBuyAligned(coin) {
		return true, "breakout_trigger_memory_confirmed_reviewable"
	}
	if coin.V7EntrySignal == "entry_trigger_near" &&
		(coin.V7SetupType == "trend_breakout_long" || coin.V7SetupType == "accumulation_breakout_long") &&
		coin.V7SetupScore >= 78 &&
		coin.V7AIPriority >= 45 &&
		coin.V7RiskScore < 55 &&
		(coin.V7LiquidityScore == 0 || coin.V7LiquidityScore >= 70) &&
		hunterV7TakerBuyAligned(coin) {
		return true, "breakout_trigger_near_reviewable"
	}
	if hunterV7BreakoutTriggerNearFlowReviewable(coin, minRR, feeNetCostPct) {
		return true, "breakout_trigger_near_flow_reviewable"
	}
	if spec, ok := hunterV7SetupTierSpecs[coin.V7SetupType]; ok {
		return hunterV7EvalTierRules(coin, spec.Reviewable)
	}
	return false, ""
}

func hunterV7PanicReversalCoreFlowOK(coin CandidateCoin) bool {
	if containsStringValue(coin.V7ReasonCodes, "low_timing_watch_only") ||
		coin.V7TimingScore <= 40 ||
		coin.V7ExecutionQuality == "watch_only" {
		return hunterV7TakerBuyConfirmedAtLeast(coin, 0.52)
	}
	return hunterV7TakerBuyAtLeast(coin, 0.50)
}

func hunterV7ReadinessReviewableReason(coin CandidateCoin) (bool, string) {
	if coin.V7Readiness == nil || coin.V7Readiness.Tier != local.V7ReadinessReviewable {
		return false, ""
	}
	if coin.V7RiskScore >= 55 || hunterV7DangerRiskTagBlocksOpenReview(coin) {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false, ""
	}
	if !hunterV7EntryZoneReachable(coin) || !hunterV7TakerBuyAligned(coin) {
		return false, ""
	}
	if len(coin.V7Readiness.MissingHard) > 0 {
		return false, ""
	}
	minReady := 62.0
	switch coin.V7SetupType {
	case "trend_breakout_long", "accumulation_breakout_long", "displacement_momentum_long", "leader_momentum_long":
		minReady = 60
	case "panic_reversal_long", "funding_reversal", "range_reversion":
		minReady = 68
	}
	if coin.V7Readiness.ReadyScore > 0 && coin.V7Readiness.ReadyScore < minReady {
		return false, ""
	}
	if coin.V7Readiness.BlockedGate == "execution_geometry" || coin.V7Readiness.BlockedGate == "prompt_data_quality" {
		return false, ""
	}
	return true, "readiness_reviewable_" + coin.V7Readiness.Reason
}

func hunterV7ReadinessMissingExecutionWaitReason(coin CandidateCoin) string {
	if coin.V7Readiness == nil || len(coin.V7Readiness.MissingExecution) == 0 {
		return ""
	}
	return "missing_execution_" + coin.V7Readiness.MissingExecution[0]
}

func hunterV7DirectOpenWaitOnlyReason(coin CandidateCoin) string {
	for _, tag := range coin.V7ReasonCodes {
		switch tag {
		case "chase_high_protection", "chase_low_protection":
			if hunterV7ConfirmedRangeExpansionContinuation(coin, true) {
				continue
			}
			if action, ok := local.HunterV7TagLLMAction(tag); ok && action == local.V7TagActionWaitOnly {
				return "wait_only_reason_" + tag
			}
		case "no_pullback_still_running", "momentum_rsi_overheated_wait":
			if action, ok := local.HunterV7TagLLMAction(tag); ok && action == local.V7TagActionWaitOnly {
				return "wait_only_reason_" + tag
			}
		}
	}
	for _, tag := range coin.V7RiskTags {
		switch tag {
		case "momentum_confirmation_missing", "momentum_overheated", "momentum_chase_risk", "do_not_market_chase":
			if action, ok := local.HunterV7TagLLMAction(tag); ok && action == local.V7TagActionWaitOnly {
				return "wait_only_risk_" + tag
			}
		}
	}
	return ""
}

func hunterV7ConfirmedRangeExpansionContinuation(coin CandidateCoin, executable bool) bool {
	if coin.V7SetupType != "range_expansion_event" {
		return false
	}
	if reason := hunterV7RangeExpansionLongFragileWaitReason(coin); reason != "" {
		return false
	}
	if coin.V7Readiness == nil || !hunterV7ConfirmationSummaryReviewPassed(coin) {
		return false
	}
	if len(coin.V7Readiness.MissingHard) > 0 || len(coin.V7Readiness.MissingExecution) > 0 {
		return false
	}
	if executable {
		if coin.V7Readiness.Tier != local.V7ReadinessExecutable {
			return false
		}
		if coin.V7Readiness.ReadyScore > 0 && coin.V7Readiness.ReadyScore < 75 {
			return false
		}
		if coin.V7Readiness.EntryZonePos > 0 && coin.V7Readiness.EntryZonePos > 80 {
			return false
		}
	} else {
		if coin.V7Readiness.Tier != local.V7ReadinessExecutable && coin.V7Readiness.Tier != local.V7ReadinessReviewable {
			return false
		}
		if coin.V7Readiness.ReadyScore > 0 && coin.V7Readiness.ReadyScore < 68 {
			return false
		}
		if coin.V7Readiness.EntryZonePos > 0 && coin.V7Readiness.EntryZonePos > 90 {
			return false
		}
	}
	if hunterV7DangerRiskTagBlocksOpenReview(coin) {
		return false
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false
	}
	if !hunterV7EntryZoneReachable(coin) {
		return false
	}
	if strings.EqualFold(coin.Direction, "SHORT") {
		return hunterV7TakerBuyConfirmedAtMost(coin, 0.48)
	}
	return hunterV7TakerBuyConfirmedAtLeast(coin, 0.52)
}

func hunterV7RangeExpansionLongFragileWaitReason(coin CandidateCoin) string {
	if coin.V7SetupType != "range_expansion_event" || !strings.EqualFold(coin.Direction, "LONG") {
		return ""
	}
	if coin.V7DerivativesCtx == nil || coin.V7DerivativesCtx.OIChange1h >= 0 {
		return ""
	}
	if entryZonePos, ok := hunterV7EntryZonePositionPct(coin); !ok || entryZonePos <= 60 {
		return ""
	}
	if containsAnyStringValue(coin.V7ReasonCodes, []string{
		"oi_confirms_new_longs",
		"oi_building",
		"oi_increasing",
	}) {
		return ""
	}
	return "range_expansion_long_negative_oi_high_zone_wait"
}

func hunterV7LeaderMomentumFlexibleReviewableReason(coin CandidateCoin) (bool, string) {
	if coin.V7SetupType != "leader_momentum_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return false, ""
	}
	if coin.V7ExecutionQuality == "chase_risk" ||
		containsAnyStringValue(coin.V7RiskTags, []string{"momentum_confirmation_missing", "momentum_overheated", "momentum_chase_risk"}) ||
		containsStringValue(coin.V7ReasonCodes, "momentum_rsi_overheated_wait") {
		return false, ""
	}
	if coin.V7RiskScore >= 55 || hunterV7DangerRiskTagBlocksOpenReview(coin) {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false, ""
	}
	if containsAnyStringValue(coin.V7RiskTags, []string{"do_not_market_chase", "momentum_crowded_long", "funding_extreme"}) {
		return false, ""
	}
	if coin.V7Invalidation.Price <= 0 || len(coin.V7Targets) == 0 || coin.V7Targets[0].Price <= 0 {
		return false, ""
	}
	if containsStringValue(coin.V7ReasonCodes, "flow_taker_buy_weak") || !hunterV7EntryZoneReachable(coin) {
		return false, ""
	}

	evidence := hunterV7LeaderMomentumEvidenceCount(coin)
	if evidence < 3 {
		return false, ""
	}
	score := hunterV7LeaderMomentumReviewScore(coin, evidence)
	if score < 62 {
		return false, ""
	}
	if coin.V7AIPriority < 50 && coin.V7SetupScore < 70 {
		return false, ""
	}
	if coin.V7TimingScore < 50 && !containsAnyStringValue(coin.V7ReasonCodes, []string{"accelerating_1h", "holding_1h", "shallow_pullback", "micro_pullback"}) {
		return false, ""
	}
	if !hunterV7TakerBuyAligned(coin) {
		return false, ""
	}
	return true, "momentum_reviewable_flexible_score"
}

func hunterV7LeaderMomentumEvidenceCount(coin CandidateCoin) int {
	evidence := 0
	for _, code := range coin.V7ReasonCodes {
		switch code {
		case "strong_24h_momentum", "solid_24h_momentum", "moderate_24h_momentum",
			"strong_4h_momentum", "solid_4h_momentum",
			"accelerating_1h", "holding_1h",
			"oi_healthy_growth", "oi_moderate_growth", "oi_explosive_growth",
			"flow_taker_buy_sustained", "flow_taker_buy_aggressive", "flow_taker_buy_neutral",
			"volume_expansion", "confirmed_breakout",
			"micro_pullback", "shallow_pullback", "shallow_pullback_1h":
			evidence++
		}
	}
	if strings.EqualFold(coin.V7Confidence, "A") || strings.EqualFold(coin.V7Confidence, "B") {
		evidence++
	}
	return evidence
}

func hunterV7LeaderMomentumReviewScore(coin CandidateCoin, evidence int) float64 {
	flow := 50.0
	if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.TakerBuy15m > 0 {
		flow = 50 + (coin.V7DerivativesCtx.TakerBuy15m-0.50)*160
		if flow < 35 {
			flow = 35
		}
		if flow > 100 {
			flow = 100
		}
	}
	score := coin.V7SetupScore*0.24 + coin.V7TimingScore*0.20 + coin.V7AIPriority*0.18 +
		coin.V7RegimeFitScore*0.10 + coin.V7LiquidityScore*0.06 + flow*0.10 + float64(evidence)*3.0
	score -= maxFloat64(0, coin.V7RiskScore-35) * 0.45
	if coin.V7ExecutionQuality == "ready" {
		score += 4
	}
	if coin.V7ExecutionQuality == "chase_risk" {
		score -= 4
	}
	if coin.V7ConfirmSummary != nil && coin.V7ConfirmSummary.PassedHard {
		score += 3
	}
	return score
}

func hunterV7WatchUpgradedReviewable(coin CandidateCoin) bool {
	if coin.V7ExecutionQuality != "near_confirm" &&
		!containsStringValue(coin.V7ReasonCodes, "watch_upgraded_reviewable") {
		return false
	}
	if !containsStringValue(coin.V7ReasonCodes, "multi_cycle_confirmation") {
		return false
	}
	if coin.V7AIPriority < 40 || coin.V7SetupScore < 35 || coin.V7TimingScore < 25 || coin.V7RiskScore >= 55 {
		return false
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false
	}
	if strings.EqualFold(coin.Direction, "SHORT") {
		return hunterV7TakerBuyAtMost(coin, 0.50)
	}
	return hunterV7TakerBuyAtLeast(coin, 0.50)
}

func hunterV7ChaseRiskReviewableReason(coin CandidateCoin) (bool, string) {
	if coin.V7RiskScore >= 35 || hasHunterV7DangerRiskTag(coin.V7RiskTags) {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false, ""
	}
	if coin.V7SetupType == "leader_momentum_long" && hunterV7LeaderMomentumOverheatedOrUnconfirmed(coin) {
		return hunterV7LeaderMomentumFlexibleReviewableReason(coin)
	}
	switch coin.V7SetupType {
	case "leader_momentum_long":
		if coin.V7AIPriority >= 45 &&
			coin.V7SetupScore >= 90 &&
			coin.V7TimingScore >= 45 &&
			hunterV7TakerBuyAtLeast(coin, 0.50) &&
			!containsStringValue(coin.V7ReasonCodes, "flow_taker_buy_weak") {
			return true, "momentum_chase_risk_reviewable_pullback_only"
		}
	case "displacement_momentum_long":
		if coin.V7AIPriority >= 45 &&
			coin.V7SetupScore >= 55 &&
			coin.V7TimingScore >= 40 &&
			hunterV7TakerBuyAtLeast(coin, 0.50) {
			return true, "displacement_chase_risk_reviewable_entry_valid"
		}
	}
	// General chase-risk reviewable: entry zone still reachable + taker flow aligned
	if coin.V7AIPriority >= 50 &&
		coin.V7SetupScore >= 55 &&
		coin.V7TimingScore >= 40 &&
		coin.V7RiskScore < 30 &&
		hunterV7EntryZoneReachable(coin) &&
		hunterV7TakerBuyAligned(coin) {
		return true, "chase_risk_reviewable_entry_zone_wait"
	}
	return false, ""
}

func hunterV7LeaderMomentumOverheatedOrUnconfirmed(coin CandidateCoin) bool {
	if containsStringValue(coin.V7RiskTags, "momentum_overheated") ||
		containsStringValue(coin.V7ReasonCodes, "momentum_rsi_overheated_wait") {
		return true
	}
	if coin.V7ConfirmSummary != nil && !coin.V7ConfirmSummary.PassedReview {
		return true
	}
	return false
}

// hunterV7EntryZoneReachable checks if price is within or near the entry zone.
func hunterV7EntryZoneReachable(coin CandidateCoin) bool {
	if coin.V7PriceContext == nil || coin.V7EntryZone.Lower <= 0 {
		return false
	}
	price := coin.V7PriceContext.Last
	if price <= 0 {
		return false
	}
	// Price within 3% above entry zone upper or within zone
	if strings.EqualFold(coin.Direction, "LONG") {
		return price <= coin.V7EntryZone.Upper*1.03
	}
	// SHORT: price within 3% below entry zone lower or within zone
	return price >= coin.V7EntryZone.Lower*0.97
}

// hunterV7TakerBuyAligned checks if taker flow is aligned with direction.
func hunterV7TakerBuyAligned(coin CandidateCoin) bool {
	if hunterV7TakerDataMissing(coin) {
		return coin.v7AssumeMissingDataPasses // #103 / AUD-A3: no data is not alignment
	}
	tb := coin.V7DerivativesCtx.TakerBuy15m
	if strings.EqualFold(coin.Direction, "LONG") {
		return tb >= 0.50
	}
	return tb <= 0.50
}

// hunterV7HighRSIVolumeReviewable checks if a high-RSI signal qualifies for
// REVIEWABLE with position_reduce due to volume/OI expansion continuation.
func hunterV7HighRSIVolumeReviewable(coin CandidateCoin) (bool, string) {
	if coin.V7RiskScore >= 55 || hasHunterV7DangerRiskTag(coin.V7RiskTags) {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false, ""
	}
	if coin.V7AIPriority < 48 || coin.V7SetupScore < 50 {
		return false, ""
	}
	// Require volume/OI expansion confirmation
	hasVolumeExpansion := containsStringValue(coin.V7ReasonCodes, "volume_expansion") ||
		containsStringValue(coin.V7ReasonCodes, "oi_massive_flush") ||
		containsStringValue(coin.V7ReasonCodes, "oi_heavy_flush")
	if !hasVolumeExpansion {
		return false, ""
	}
	// Require taker flow aligned
	if !hunterV7TakerBuyAligned(coin) {
		return false, ""
	}
	return true, "high_rsi_volume_expansion_trailing_entry"
}

func hunterV7PanicReversalHasHighWinReclaim(coin CandidateCoin) bool {
	reclaim := containsAnyStringValue(coin.V7ReasonCodes, []string{
		"strong_reclaim",
		"solid_reclaim",
		"early_reclaim",
	})
	if !reclaim {
		return false
	}

	confirmations := 0
	for _, reason := range coin.V7ReasonCodes {
		switch reason {
		case "flow_taker_buy_aggressive", "flow_taker_buy_strong", "flow_taker_buy_recovering",
			"selling_exhaustion", "selling_decelerating",
			"oi_massive_flush", "oi_heavy_flush", "oi_flush", "oi_declining",
			"1h_green_shoot", "rsi_recovering_from_extreme":
			confirmations++
		}
	}
	if strings.EqualFold(coin.V7Confidence, "A") || strings.EqualFold(coin.V7Confidence, "B") {
		confirmations++
	}
	return confirmations >= 3
}

func hunterV7PanicReversalLowTimingWaitReason(coin CandidateCoin) string {
	if coin.V7SetupType != "panic_reversal_long" {
		return ""
	}
	if coin.V7ExecutionQuality == "ready" && coin.V7TimingScore >= 45 &&
		!containsStringValue(coin.V7ReasonCodes, "low_timing_watch_only") {
		return ""
	}
	lowTiming := coin.V7TimingScore <= 30 ||
		coin.V7ExecutionQuality == "watch_only" ||
		containsStringValue(coin.V7ReasonCodes, "low_timing_watch_only")
	if !lowTiming {
		return ""
	}
	if hunterV7PanicReversalLowTimingImpulseOK(coin) {
		return ""
	}
	if containsAnyStringValue(coin.V7RiskTags, []string{"regime_against_direction", "high_volatility"}) {
		return "panic_reversal_low_timing_confirmation_wait"
	}
	if coin.V7Status == "wait_confirm" {
		return "panic_reversal_low_timing_confirmation_wait"
	}
	return ""
}

func hunterV7PanicReversalLowTimingImpulseOK(coin CandidateCoin) bool {
	if !hunterV7TakerBuyConfirmedAtLeast(coin, 0.62) {
		return false
	}
	if coin.V7PriceContext == nil || coin.V7DerivativesCtx == nil {
		return false
	}
	if coin.V7PriceContext.Change1h < 2.0 || coin.V7PriceContext.Change1h > 8.0 {
		return false
	}
	if coin.V7DerivativesCtx.OIChange1h > 0 || coin.V7DerivativesCtx.OIChange4h >= 0 {
		return false
	}
	return hunterV7EntryZoneReachable(coin)
}

func hunterV7PanicReversalTrendDownStructureWaitReason(coin CandidateCoin) string {
	if coin.V7SetupType != "panic_reversal_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return ""
	}
	if coin.V7PriceContext == nil {
		return ""
	}
	if coin.V7TimingScore > 45 {
		return ""
	}
	if !strings.EqualFold(coin.V7MarketRegime, "trend_down") &&
		!containsStringValue(coin.V7RiskTags, "regime_against_direction") {
		return ""
	}
	if coin.V7PriceContext.Change24h > -20 || coin.V7PriceContext.Change4h >= 0 {
		return ""
	}
	if hunterV7TrendDownPanicReversalStrongEnough(coin) {
		return ""
	}
	return "panic_reversal_trend_down_structure_wait"
}

func hunterV7CounterTrendConfirmationWaitReason(coin CandidateCoin) string {
	if !containsStringValue(coin.V7RiskTags, "regime_against_direction") {
		return ""
	}
	if coin.V7ConfirmSummary == nil || coin.V7ConfirmSummary.PassedReview {
		return ""
	}
	return "countertrend_confirmation_wait"
}

func hunterV7TrendDownPanicReversalStrongEnough(coin CandidateCoin) bool {
	if !hunterV7TakerBuyConfirmedAtLeast(coin, 0.62) {
		return false
	}
	if coin.V7PriceContext == nil || coin.V7PriceContext.Change1h < 3.0 {
		return false
	}
	if coin.V7PriceContext.Change4h <= -1.0 {
		return false
	}
	if !containsStringValue(coin.V7ReasonCodes, "strong_reclaim") {
		return false
	}
	if !containsAnyStringValue(coin.V7ReasonCodes, []string{"selling_decelerating", "selling_exhaustion"}) {
		return false
	}
	return containsAnyStringValue(coin.V7ReasonCodes, []string{"oi_declining", "oi_flush", "oi_heavy_flush", "oi_massive_flush"})
}

func hunterV7FundingShortMixedOIReviewAllowed(coin CandidateCoin) bool {
	if !strings.EqualFold(coin.Direction, "SHORT") {
		return false
	}
	if hunterV7FundingReversalOIStateForTier(coin) != "mixed" {
		return false
	}
	if coin.V7AIPriority < 55 || coin.V7TimingScore < 55 || coin.V7RiskScore >= 55 {
		return false
	}
	if !hunterV7TakerBuyConfirmedAtMost(coin, 0.42) {
		return false
	}
	return containsAnyStringValue(coin.V7ReasonCodes, []string{
		"strong_taker_sell_reversal",
	}) && containsAnyStringValue(coin.V7ReasonCodes, []string{
		"extreme_long_crowding",
		"heavy_long_crowding",
		"long_crowding",
	})
}

func hunterV7FundingShortWeakRetestFlush(coin CandidateCoin) bool {
	if coin.V7SetupType != "funding_reversal" || !strings.EqualFold(coin.Direction, "SHORT") {
		return false
	}
	if !strings.EqualFold(coin.V7Confidence, "C") && coin.V7AIPriority >= 60 {
		return false
	}
	return containsStringValue(coin.V7RiskTags, "not_near_short_retest_zone") &&
		(containsStringValue(coin.V7RiskTags, "weak_4h_oi_flush") ||
			containsStringValue(coin.V7ReasonCodes, "funding_short_weak_4h_flush_wait"))
}

func hunterV7FundingReversalOIStateForTier(coin CandidateCoin) string {
	if coin.V7DerivativesCtx == nil {
		return ""
	}
	oi1h := coin.V7DerivativesCtx.OIChange1h
	oi4h := coin.V7DerivativesCtx.OIChange4h
	if oi1h < -0.2 && oi4h <= 0 {
		return "flush"
	}
	if oi1h <= 0 && oi4h < -0.5 {
		return "failed_rebuild_or_declining"
	}
	if oi1h > 0 && oi4h < 0 {
		return "mixed"
	}
	if oi1h > 0 && oi4h >= 0 {
		return "building"
	}
	return "neutral"
}

func hunterV7LeaderMomentumHasCleanPullback(coin CandidateCoin) bool {
	if containsStringValue(coin.V7ReasonCodes, "flow_taker_buy_weak") {
		return false
	}
	for _, tag := range coin.V7RiskTags {
		switch tag {
		case "funding_extreme", "momentum_crowded_long", "momentum_overheated", "momentum_chase_risk", "squeeze_chase_risk", "do_not_market_chase":
			return false
		}
	}
	for _, reason := range coin.V7ReasonCodes {
		switch reason {
		case "micro_pullback", "shallow_pullback", "shallow_pullback_1h", "holding_1h", "accelerating_1h":
			return true
		}
	}
	return false
}

func hunterV7ConfirmationSummaryReviewPassed(coin CandidateCoin) bool {
	if coin.V7ConfirmSummary == nil {
		return false
	}
	return coin.V7ConfirmSummary.PassedHard && coin.V7ConfirmSummary.PassedReview
}

func hunterV7LeaderMomentumLatePullbackWait(coin CandidateCoin) bool {
	if coin.V7SetupType != "leader_momentum_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return false
	}
	if coin.V7PriceContext == nil {
		return false
	}
	pos, ok := local.V7ZonePositionPctClamped(coin.V7EntryZone, coin.V7PriceContext.Last)
	if !ok || pos < 70 {
		return false
	}
	pullback := coin.V7PriceContext.Change1h < 0 ||
		containsAnyStringValue(coin.V7ReasonCodes, []string{"micro_pullback", "shallow_pullback", "shallow_pullback_1h"})
	if !pullback {
		return false
	}
	if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.TakerBuy15m >= 0.58 {
		return false
	}
	return true
}

func hunterV7LeaderMomentumLatePullbackReviewable(coin CandidateCoin) (bool, string) {
	if coin.V7AIPriority < 70 || coin.V7SetupScore < 75 || coin.V7TimingScore < 55 || coin.V7RiskScore >= 35 {
		return false, ""
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false, ""
	}
	if containsStringValue(coin.V7ReasonCodes, "flow_taker_buy_weak") ||
		containsStringValue(coin.V7RiskTags, "momentum_confirmation_missing") {
		return false, ""
	}
	if !hunterV7EntryZoneReachable(coin) || !hunterV7TakerBuyAtLeast(coin, 0.52) {
		return false, ""
	}
	if !containsAnyStringValue(coin.V7ReasonCodes, []string{"strong_4h_momentum", "flow_taker_buy_sustained", "flow_taker_buy_aggressive"}) {
		return false, ""
	}
	return true, "momentum_late_pullback_reviewable_trailing_entry"
}

func hunterV7HighRiskSignalWaitReason(coin CandidateCoin) string {
	switch coin.V7SetupType {
	case "panic_reversal_long":
		if containsStringValue(coin.V7RiskTags, "no_reclaim_signal") {
			return "panic_reversal_no_reclaim_wait"
		}
		if containsStringValue(coin.V7RiskTags, "oi_up_price_down") {
			return "panic_reversal_oi_up_price_down_wait"
		}
	case "funding_reversal":
		if strings.EqualFold(coin.Direction, "SHORT") &&
			containsStringValue(coin.V7RiskTags, "not_near_short_retest_zone") {
			return "funding_short_retest_zone_wait"
		}
		if strings.EqualFold(coin.Direction, "LONG") &&
			containsStringValue(coin.V7RiskTags, "not_near_long_reclaim_zone") {
			return "funding_long_reclaim_zone_wait"
		}
		if containsAnyStringValue(coin.V7RiskTags, []string{
			"late_short_after_deep_drop",
			"short_after_fast_drop_without_flush",
			"late_long_after_deep_pump",
			"long_after_fast_pump_without_flush",
		}) {
			return "funding_reversal_late_chase_no_flush"
		}
	case "short_squeeze_long":
		if containsAnyStringValue(coin.V7RiskTags, []string{
			"already_pumped_24h",
			"lsr_extreme_long",
			"funding_expensive",
		}) {
			return "short_squeeze_crowded_or_exhausted_wait"
		}
	case "accumulation_breakout_long":
		if containsStringValue(coin.V7RiskTags, "taker_sell_during_accumulation") {
			return "accumulation_sell_flow_wait"
		}
	case "pullback_reversal_long":
		if containsStringValue(coin.V7RiskTags, "not_near_long_reclaim_zone") {
			return "pullback_long_reclaim_zone_wait"
		}
	case "distribution_short", "long_squeeze_short", "range_reversion":
		if containsStringValue(coin.V7RiskTags, "not_near_short_retest_zone") {
			return "short_reversion_retest_zone_wait"
		}
	}
	return ""
}

func hunterV7TakerBuyAtLeast(coin CandidateCoin, threshold float64) bool {
	if hunterV7TakerDataMissing(coin) {
		return coin.v7AssumeMissingDataPasses // #103 / AUD-A3: fail closed
	}
	return coin.V7DerivativesCtx.TakerBuy15m >= threshold
}

func hunterV7TakerBuyConfirmedAtLeast(coin CandidateCoin, threshold float64) bool {
	if coin.V7DerivativesCtx == nil || coin.V7DerivativesCtx.TakerBuy15m <= 0 {
		return false
	}
	return coin.V7DerivativesCtx.TakerBuy15m >= threshold
}

func hunterV7TakerBuyConfirmedAtMost(coin CandidateCoin, threshold float64) bool {
	if coin.V7DerivativesCtx == nil || coin.V7DerivativesCtx.TakerBuy15m <= 0 {
		return false
	}
	return coin.V7DerivativesCtx.TakerBuy15m <= threshold
}

func hunterV7TakerBuyAtMost(coin CandidateCoin, threshold float64) bool {
	if hunterV7TakerDataMissing(coin) {
		return coin.v7AssumeMissingDataPasses // #103 / AUD-A3: fail closed
	}
	return coin.V7DerivativesCtx.TakerBuy15m <= threshold
}

func hunterV7StopDistancePct(coin CandidateCoin) float64 {
	if coin.V7Invalidation.Price <= 0 {
		return 0
	}
	price := coin.V7RRReferencePrice
	if price <= 0 && coin.V7PriceContext != nil && coin.V7PriceContext.Last > 0 {
		price = coin.V7PriceContext.Last
	}
	if price <= 0 {
		if strings.EqualFold(coin.Direction, "SHORT") && coin.V7EntryZone.Lower > 0 {
			price = coin.V7EntryZone.Lower
		}
		if strings.EqualFold(coin.Direction, "LONG") && coin.V7EntryZone.Upper > 0 {
			price = coin.V7EntryZone.Upper
		}
	}
	if price <= 0 {
		return 0
	}
	switch {
	case strings.EqualFold(coin.Direction, "SHORT"):
		return (coin.V7Invalidation.Price - price) / price * 100
	case strings.EqualFold(coin.Direction, "LONG"):
		return (price - coin.V7Invalidation.Price) / price * 100
	default:
		return 0
	}
}

const (
	hunterV7BackendMinStopPct = 2.0
)

// hunterV7RRBelowFloorReason is the WATCH tier reason of a candidate that a
// rule promoted to EXECUTABLE/REVIEWABLE but whose backend RR is below its
// configured floor (#113).
const hunterV7RRBelowFloorReason = "rr_below_floor"

// hunterV7RRUnknownReason is the WATCH tier reason of a promoted candidate
// whose backend RR cannot be computed (no reference price, stop or target;
// #113 owner decision: fail closed). Kept distinct from rr_below_floor.
const hunterV7RRUnknownReason = "rr_unknown"

// hunterV7StopBelowFloorReason is the WATCH tier reason of a promoted
// candidate whose raw stop distance is below the executor's minimum
// (U39: the executor no longer widens such stops at execution, so the
// geometry is infeasible as drawn). Kept distinct from rr_below_floor
// because a sub-floor stop inflates, not deflates, the raw RR.
const hunterV7StopBelowFloorReason = "stop_below_floor"

func hunterV7BackendCappedRRWaitReason(coin CandidateCoin, geometry HunterV7ExecutionGeometry) string {
	if rr, floor, ok := hunterV7BackendCappedRR(coin, geometry); ok && rr < floor {
		return "backend_rr_infeasible"
	}
	return ""
}

// hunterV7BackendCappedRR is the candidate's RR as the backend would execute
// it, and the floor it must reach. The geometry is the prompt-assembly
// reference: entry at hunterV7ReferencePrice (V7RRReferencePrice, else the
// live price, else the entry-zone edge), the stop at the candidate's raw
// invalidation (U39: no widening fiction — a sub-floor stop demotes at
// admission via stop_below_floor and is rejected by the executor), and
// the best target capped at the TP distance cap. The floor and caps are the
// candidate's own values (hunterV7CandidateRisk: the strategy's configured
// RR floor, or the T2 / class-profile / per-setup value derived from the
// strategy), i.e. the values the validator receives through the candidate
// stamps. ok is false when the geometry is incomplete (no price, stop or
// target).
func hunterV7BackendCappedRR(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (rr, floor float64, ok bool) {
	res := hunterV7BackendCappedRREval(coin, geometry, false)
	if !res.ok {
		return 0, 0, false
	}
	return res.rr, res.minRR, true
}

func hunterV7SetupExecutionGeometry(coin CandidateCoin, geometry HunterV7ExecutionGeometry) HunterV7ExecutionGeometry {
	overrides := geometry.SetupOverrides
	if overrides == nil {
		overrides = store.DefaultV7SetupGeometryOverrides()
	}
	o, ok := store.LookupV7Setup(overrides, coin.V7SetupType)
	if !ok {
		return geometry
	}
	if o.MinRRCap > 0 && (geometry.MinRR <= 0 || geometry.MinRR > o.MinRRCap) {
		geometry.MinRR = o.MinRRCap
	}
	if o.MaxTPFloorPct > 0 && (geometry.MaxTPMovePct <= 0 || geometry.MaxTPMovePct < o.MaxTPFloorPct) {
		geometry.MaxTPMovePct = o.MaxTPFloorPct
	}
	return geometry
}

func hunterV7ReferencePrice(coin CandidateCoin) float64 {
	price, _ := hunterV7ReferencePriceWithSource(coin)
	return price
}

// hunterV7T2RRReferencePrice is a Task-2 candidate's RR reference price
// (fix 06): the entry-zone edge, exactly the value the RR checks fell back
// to while T2 PriceCtx.Last was 0. 0 for native signals or an unset edge.
func hunterV7T2RRReferencePrice(stack, direction string, zone local.V7PriceZone) float64 {
	if stack != local.V7StackT2 {
		return 0
	}
	switch {
	case strings.EqualFold(direction, "SHORT") && zone.Lower > 0:
		return zone.Lower
	case strings.EqualFold(direction, "LONG") && zone.Upper > 0:
		return zone.Upper
	}
	return 0
}

func hunterV7DirectionalRewardPct(price, target float64, direction string) float64 {
	if price <= 0 || target <= 0 {
		return 0
	}
	if strings.EqualFold(direction, "SHORT") {
		return (price - target) / price * 100
	}
	if strings.EqualFold(direction, "LONG") {
		return (target - price) / price * 100
	}
	return 0
}

func hasHunterV7DangerRiskTag(tags []string) bool {
	for _, tag := range tags {
		if action, ok := local.HunterV7TagLLMAction(tag); ok && action == local.V7TagActionRejectOnly {
			return true
		}
		switch tag {
		case "do_not_market_chase", "wash_volume_high", "funding_extreme", "oi_anomaly", "extreme_volatility",
			"already_pumped_24h", "lsr_extreme_long", "funding_expensive",
			"late_short_after_deep_drop", "short_after_fast_drop_without_flush",
			"late_long_after_deep_pump", "long_after_fast_pump_without_flush",
			"taker_sell_during_accumulation", "no_reclaim_signal", "oi_up_price_down",
			"not_near_long_reclaim_zone":
			return true
		}
	}
	return false
}

func hunterV7DangerRiskTagBlocksOpenReview(coin CandidateCoin) bool {
	for _, tag := range coin.V7RiskTags {
		if action, ok := local.HunterV7TagLLMAction(tag); ok && action == local.V7TagActionRejectOnly {
			return true
		}
		switch tag {
		case "funding_extreme":
			if hunterV7FundingExtremePanicReversalReviewAllowed(coin) {
				continue
			}
			return true
		case "do_not_market_chase", "wash_volume_high", "oi_anomaly", "extreme_volatility",
			"already_pumped_24h", "lsr_extreme_long", "funding_expensive",
			"late_short_after_deep_drop", "short_after_fast_drop_without_flush",
			"late_long_after_deep_pump", "long_after_fast_pump_without_flush",
			"taker_sell_during_accumulation", "no_reclaim_signal", "oi_up_price_down",
			"not_near_long_reclaim_zone":
			return true
		}
	}
	return false
}

func hunterV7FundingExtremePanicReversalReviewAllowed(coin CandidateCoin) bool {
	if coin.V7SetupType != "panic_reversal_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return false
	}
	if coin.V7ExecutionQuality != "ready" || coin.V7Status != "candidate" {
		return false
	}
	if coin.V7RiskScore >= 55 || coin.V7AIPriority < 55 || coin.V7SetupScore < 55 || coin.V7TimingScore < 45 {
		return false
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 50 {
		return false
	}
	if !hunterV7TakerBuyConfirmedAtLeast(coin, 0.52) {
		return false
	}
	return containsStringValue(coin.V7ReasonCodes, "strong_reclaim") &&
		containsAnyStringValue(coin.V7ReasonCodes, []string{"selling_decelerating", "selling_exhaustion"}) &&
		containsAnyStringValue(coin.V7ReasonCodes, []string{"oi_declining", "oi_flush", "oi_heavy_flush", "oi_massive_flush"})
}

func containsAnyStringValue(values []string, wants []string) bool {
	for _, want := range wants {
		if containsStringValue(values, want) {
			return true
		}
	}
	return false
}

func maxFloat64(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// hunterScoresToCandidateCoins converts snapshot Hunter scores to CandidateCoin format.
func (e *StrategyEngine) hunterScoresToCandidateCoins(scores []local.HunterCoinScore, direction string) []CandidateCoin {
	var candidates []CandidateCoin
	for _, s := range scores {
		if s.Direction == "" {
			continue
		}
		cc := CandidateCoin{
			Symbol:     s.Symbol,
			Sources:    []string{"hunter"},
			Direction:  s.Direction,
			LongScore:  s.LongFinalScore,
			ShortScore: s.ShortFinalScore,
			LongTags:   s.LongTags,
			ShortTags:  s.ShortTags,
			SignalTags: s.Tags,
		}
		cc.CapitalLevel, cc.CapitalTier = local.ClassifyCapitalLevel(cc.SignalTags, cc.LongScore+cc.ShortScore)
		if direction != "" && direction != "BOTH" && cc.Direction != direction {
			continue
		}
		candidates = append(candidates, cc)
	}
	return candidates
}

// ai500CoinsToCandidateCoins converts snapshot AI500 results to CandidateCoin format.
func (e *StrategyEngine) ai500CoinsToCandidateCoins(coins []aitos.CoinData) []CandidateCoin {
	var candidates []CandidateCoin
	for _, c := range coins {
		candidates = append(candidates, CandidateCoin{
			Symbol:  c.Pair,
			Sources: []string{"ai500"},
		})
	}
	return candidates
}

// filterSniffCandidates applies the 3-condition resonance filter for hunter_sniff mode.
// For snapshot mode, this is a simplified version that filters by score thresholds.
func (e *StrategyEngine) filterSniffCandidates(candidates []CandidateCoin, snifferCfg *store.SnifferConfig) []CandidateCoin {
	if snifferCfg == nil {
		return candidates
	}
	var filtered []CandidateCoin
	for _, cc := range candidates {
		if cc.Direction == "LONG" && cc.LongScore >= snifferCfg.MinLongScore {
			cc.AmbushType = "LONG_AMBUSH"
			cc.AmbushReasons = []string{"snapshot_long_score_above_threshold"}
			filtered = append(filtered, cc)
		} else if cc.Direction == "SHORT" && cc.ShortScore >= snifferCfg.MinShortScore {
			cc.AmbushType = "SHORT_DISTRIBUTION"
			cc.AmbushReasons = []string{"snapshot_short_score_above_threshold"}
			filtered = append(filtered, cc)
		}
	}
	logger.Infof("🔍 Hunter Sniff (snapshot): %d/%d candidates passed threshold", len(filtered), len(candidates))
	return applySniffStrictSqueeze(filtered, snifferCfg)
}

// applySniffStrictSqueeze is the opt-in hunter_sniffer.strict_squeeze gate
// (#157): with it on, a sniff candidate must carry bb_squeeze_15m on its
// direction's tags (or its signal tags). Off (default) = unchanged.
func applySniffStrictSqueeze(candidates []CandidateCoin, snifferCfg *store.SnifferConfig) []CandidateCoin {
	if snifferCfg == nil || !snifferCfg.StrictSqueeze {
		return candidates
	}
	kept := candidates[:0:0]
	for _, cc := range candidates {
		tags := cc.LongTags
		if cc.Direction == "SHORT" {
			tags = cc.ShortTags
		}
		if containsStringValue(tags, "bb_squeeze_15m") || containsStringValue(cc.SignalTags, "bb_squeeze_15m") {
			kept = append(kept, cc)
		}
	}
	logger.Infof("🔍 Hunter Sniff strict_squeeze: %d/%d candidates carry bb_squeeze_15m", len(kept), len(candidates))
	return kept
}

// ============================================================================
// Candidate Coins
// ============================================================================

// GetCandidateCoins gets candidate coins based on strategy configuration
func (e *StrategyEngine) GetCandidateCoins() ([]CandidateCoin, error) {
	var candidates []CandidateCoin
	symbolSources := make(map[string][]string)

	coinSource := e.config.CoinSource

	switch coinSource.SourceType {
	case "static":
		for _, symbol := range coinSource.StaticCoins {
			symbol = market.Normalize(symbol)
			candidates = append(candidates, CandidateCoin{
				Symbol:  symbol,
				Sources: []string{"static"},
			})
		}

		return e.filterExcludedCoins(candidates), nil

	case "ai500":
		// Check use_ai500 flag; if false, fall back to static coins
		if !coinSource.UseAI500 {
			logger.Infof("⚠️  source_type is 'ai500' but use_ai500 is false, falling back to static coins")
			for _, symbol := range coinSource.StaticCoins {
				symbol = market.Normalize(symbol)
				candidates = append(candidates, CandidateCoin{
					Symbol:  symbol,
					Sources: []string{"static"},
				})
			}
			return e.filterExcludedCoins(candidates), nil
		}
		coins, err := e.getAI500Coins(coinSource.AI500Limit)
		if err != nil {
			return nil, err
		}
		// Empty list is a normal condition, return directly
		return e.filterExcludedCoins(coins), nil

	case "oi_top":
		// Check use_oi_top flag; if false, fall back to static coins
		if !coinSource.UseOITop {
			logger.Infof("⚠️  source_type is 'oi_top' but use_oi_top is false, falling back to static coins")
			for _, symbol := range coinSource.StaticCoins {
				symbol = market.Normalize(symbol)
				candidates = append(candidates, CandidateCoin{
					Symbol:  symbol,
					Sources: []string{"static"},
				})
			}
			return e.filterExcludedCoins(candidates), nil
		}
		coins, err := e.getOITopCoins(coinSource.OITopLimit)
		if err != nil {
			return nil, err
		}
		// Empty list is a normal condition, return directly
		return e.filterExcludedCoins(coins), nil

	case "oi_low":
		// OI decrease ranking, suitable for short positions
		if !coinSource.UseOILow {
			logger.Infof("⚠️  source_type is 'oi_low' but use_oi_low is false, falling back to static coins")
			for _, symbol := range coinSource.StaticCoins {
				symbol = market.Normalize(symbol)
				candidates = append(candidates, CandidateCoin{
					Symbol:  symbol,
					Sources: []string{"static"},
				})
			}
			return e.filterExcludedCoins(candidates), nil
		}
		coins, err := e.getOILowCoins(coinSource.OILowLimit)
		if err != nil {
			return nil, err
		}
		// Empty list is a normal condition, return directly
		return e.filterExcludedCoins(coins), nil

	case "hyper_all":
		// All Hyperliquid perp coins
		if !coinSource.UseHyperAll {
			logger.Infof("⚠️  source_type is 'hyper_all' but use_hyper_all is false, falling back to static coins")
			for _, symbol := range coinSource.StaticCoins {
				symbol = market.Normalize(symbol)
				candidates = append(candidates, CandidateCoin{
					Symbol:  symbol,
					Sources: []string{"static"},
				})
			}
			return e.filterExcludedCoins(candidates), nil
		}
		coins, err := e.getHyperAllCoins()
		if err != nil {
			return nil, err
		}
		return e.filterExcludedCoins(coins), nil

	case "hyper_main":
		// Top N Hyperliquid coins by 24h volume
		if !coinSource.UseHyperMain {
			logger.Infof("⚠️  source_type is 'hyper_main' but use_hyper_main is false, falling back to static coins")
			for _, symbol := range coinSource.StaticCoins {
				symbol = market.Normalize(symbol)
				candidates = append(candidates, CandidateCoin{
					Symbol:  symbol,
					Sources: []string{"static"},
				})
			}
			return e.filterExcludedCoins(candidates), nil
		}
		coins, err := e.getHyperMainCoins(coinSource.HyperMainLimit)
		if err != nil {
			return nil, err
		}
		return e.filterExcludedCoins(coins), nil

	case "square_heat":
		// Binance Square social heat + on-chain signal scoring
		if e.squareClient == nil {
			return nil, fmt.Errorf("square_heat source not configured (squareClient is nil)")
		}
		limit := coinSource.SquareHeatLimit
		if limit <= 0 {
			limit = 10
		}
		symbols, err := e.squareClient.GetSquareHeatSymbols(limit)
		if err != nil || len(symbols) == 0 {
			reason := "0 items returned"
			if err != nil {
				reason = err.Error()
			}
			logger.Warnf("⚠ Square Heat unavailable (%s), falling back to ai500", reason)
			coins, fbErr := e.getAI500Coins(coinSource.AI500Limit)
			if fbErr != nil {
				return nil, fmt.Errorf("square_heat fallback also failed: %w", fbErr)
			}
			for i := range coins {
				coins[i].Sources = []string{"square_heat:ai500_fallback"}
			}
			return e.filterExcludedCoins(coins), nil
		}
		for _, sym := range symbols {
			normalized := market.Normalize(sym)
			candidates = append(candidates, CandidateCoin{
				Symbol:  normalized,
				Sources: []string{"square_heat"},
			})
		}
		logger.Infof("🔥 Square Heat: loaded %d candidates (limit=%d)", len(candidates), limit)
		return e.filterExcludedCoins(candidates), nil

	case "hunter":
		coins, err := e.getHunterCoins(coinSource.HunterLimit, coinSource.HunterDirection)
		if err != nil {
			return nil, err
		}
		return e.filterExcludedCoins(coins), nil

	case "hunter_sniff":
		coins, err := e.getHunterSniffCoins(coinSource.HunterLimit, coinSource.HunterSniffer)
		if err != nil {
			return nil, err
		}
		return e.filterExcludedCoins(coins), nil

	case "hunter_v7":
		coins, err := e.getHunterV7Coins()
		if err != nil {
			return nil, err
		}
		return e.filterExcludedCoins(coins), nil

	case "mixed":
		// Market environment pre-classifier: detect ranging vs trending before source assembly
		if coinSource.EnableADXPreClassifier {
			e.classifyMarketEnvironment(coinSource)
		}

		if coinSource.UseAI500 {
			poolCoins, err := e.getAI500Coins(coinSource.AI500Limit)
			if err != nil {
				logger.Infof("⚠️  Failed to get AI500 coins: %v", err)
			} else {
				for _, coin := range poolCoins {
					symbolSources[coin.Symbol] = append(symbolSources[coin.Symbol], "ai500")
				}
			}
		}

		if coinSource.UseOITop {
			oiCoins, err := e.getOITopCoins(coinSource.OITopLimit)
			if err != nil {
				logger.Infof("⚠️  Failed to get OI Top: %v", err)
			} else {
				for _, coin := range oiCoins {
					symbolSources[coin.Symbol] = append(symbolSources[coin.Symbol], "oi_top")
				}
			}
		}

		if coinSource.UseOILow {
			oiLowCoins, err := e.getOILowCoins(coinSource.OILowLimit)
			if err != nil {
				logger.Infof("⚠️  Failed to get OI Low: %v", err)
			} else {
				for _, coin := range oiLowCoins {
					symbolSources[coin.Symbol] = append(symbolSources[coin.Symbol], "oi_low")
				}
			}
		}

		if coinSource.UseHyperAll {
			hyperCoins, err := e.getHyperAllCoins()
			if err != nil {
				logger.Infof("⚠️  Failed to get Hyperliquid All coins: %v", err)
			} else {
				for _, coin := range hyperCoins {
					symbolSources[coin.Symbol] = append(symbolSources[coin.Symbol], "hyper_all")
				}
			}
		}

		if coinSource.UseHyperMain {
			hyperMainCoins, err := e.getHyperMainCoins(coinSource.HyperMainLimit)
			if err != nil {
				logger.Infof("⚠️  Failed to get Hyperliquid Main coins: %v", err)
			} else {
				for _, coin := range hyperMainCoins {
					symbolSources[coin.Symbol] = append(symbolSources[coin.Symbol], "hyper_main")
				}
			}
		}

		if coinSource.UseSquareHeat && e.squareClient != nil {
			limit := coinSource.SquareHeatLimit
			if limit <= 0 {
				limit = 10
			}
			symbols, err := e.squareClient.GetSquareHeatSymbols(limit)
			if err != nil {
				logger.Warnf("⚠ Square Heat unavailable in mixed mode: %v", err)
			} else {
				for _, sym := range symbols {
					sym = market.Normalize(sym)
					symbolSources[sym] = append(symbolSources[sym], "square_heat")
				}
				logger.Infof("🔥 Square Heat (mixed): contributed %d symbols", len(symbols))
			}
		}

		if coinSource.UseHunter {
			if limit := coinSource.HunterLimit; limit > 0 {
				if localClient, ok := e.aitosClient.(*local.Client); ok {
					symbols, err := localClient.GetHunterTopRatedCoins(limit, coinSource.Hunter)
					if err != nil {
						logger.Warnf("⚠ Hunter unavailable in mixed mode: %v", err)
					} else {
						for _, sym := range symbols {
							symbolSources[sym] = append(symbolSources[sym], "hunter")
						}
						logger.Infof("🎯 Hunter (mixed): contributed %d symbols", len(symbols))
					}
				}
			}
		}

		for _, symbol := range coinSource.StaticCoins {
			symbol = market.Normalize(symbol)
			if _, exists := symbolSources[symbol]; !exists {
				symbolSources[symbol] = []string{"static"}
			} else {
				symbolSources[symbol] = append(symbolSources[symbol], "static")
			}
		}

		for symbol, sources := range symbolSources {
			candidates = append(candidates, CandidateCoin{
				Symbol:  symbol,
				Sources: sources,
			})
		}
		return e.filterExcludedCoins(candidates), nil

	default:
		return nil, fmt.Errorf("unknown coin source type: %s", coinSource.SourceType)
	}
}

// filterExcludedCoins removes excluded coins from the candidates list
func (e *StrategyEngine) filterExcludedCoins(candidates []CandidateCoin) []CandidateCoin {
	if len(e.config.CoinSource.ExcludedCoins) == 0 {
		return candidates
	}

	// Build excluded set for O(1) lookup
	excluded := make(map[string]bool)
	for _, coin := range e.config.CoinSource.ExcludedCoins {
		normalized := market.Normalize(coin)
		excluded[normalized] = true
	}

	// Filter out excluded coins
	filtered := make([]CandidateCoin, 0, len(candidates))
	for _, c := range candidates {
		if !excluded[c.Symbol] {
			filtered = append(filtered, c)
		} else {
			logger.Infof("🚫 Excluded coin: %s", c.Symbol)
		}
	}

	return filtered
}

// classifyMarketEnvironment fetches BTC klines and classifies the current market regime
// using ADX (Average Directional Index). Called at the start of mixed mode to determine
// whether to favor mean-reversion (ranging) or trend-following (trending) sources.
func (e *StrategyEngine) classifyMarketEnvironment(coinSource store.CoinSourceConfig) {
	symbol := coinSource.ADXRegimeSymbol
	if symbol == "" {
		symbol = "BTCUSDT"
	}
	tf := coinSource.ADXRegimeTimeframe
	if tf == "" {
		tf = "4h"
	}
	bars := coinSource.ADXRegimeBars
	if bars <= 0 {
		bars = 100
	}
	period := coinSource.ADXPeriod
	if period <= 0 {
		period = 14
	}

	// Use market package's APIClient to fetch klines
	apiClient := market.NewAPIClient()
	klines, err := apiClient.GetKlines(symbol, tf, bars)
	if err != nil {
		logger.Warnf("⚠️  ADX pre-classifier: failed to fetch %s %s klines: %v", symbol, tf, err)
		return
	}
	if len(klines) < period*2+1 {
		logger.Warnf("⚠️  ADX pre-classifier: insufficient klines (%d < %d)", len(klines), period*2+1)
		return
	}

	e.marketEnv = market.ClassifyMarketRegime(klines, period, symbol)
	logger.Infof("📊 Market Environment: %s (ADX=%.1f, +DI=%.1f, -DI=%.1f)",
		e.marketEnv.Regime, e.marketEnv.ADX, e.marketEnv.PlusDI, e.marketEnv.MinusDI)
}

// ValidateDirectionWithADX checks if a coin's Hunter direction conflicts with the ADX market regime.
// Returns a confidence multiplier (0.80-1.15) and a warning string for AI prompt injection.
// Only activates when ADX > 20 (trending market) and |DI difference| > 5.
func ValidateDirectionWithADX(direction string, adx, plusDI, minusDI float64) (confidenceMultiplier float64, warning string) {
	if adx < 20 {
		return 1.0, "" // Ranging market — no direction validation
	}

	diDiff := plusDI - minusDI

	switch direction {
	case "SHORT":
		if diDiff > 5.0 {
			return 0.80, "ADX_DIRECTION_CONFLICT: SHORT against bullish trend (+DI dominant)"
		} else if diDiff < -5.0 {
			return 1.15, "" // Trend-aligned short, boost
		}
	case "LONG":
		if diDiff < -5.0 {
			return 0.80, "ADX_DIRECTION_CONFLICT: LONG against bearish trend (-DI dominant)"
		} else if diDiff > 5.0 {
			return 1.15, "" // Trend-aligned long, boost
		}
	}
	return 1.0, "" // |DI diff| ≤ 5, direction ambiguous
}

func (e *StrategyEngine) getAI500Coins(limit int) ([]CandidateCoin, error) {
	if limit <= 0 {
		limit = 30
	}

	symbols, err := e.aitosClient.GetTopRatedCoins(limit)
	if err != nil {
		return nil, err
	}

	var candidates []CandidateCoin
	for _, symbol := range symbols {
		candidates = append(candidates, CandidateCoin{
			Symbol:  symbol,
			Sources: []string{"ai500"},
		})
	}
	return candidates, nil
}

func (e *StrategyEngine) getHunterCoins(limit int, direction string) ([]CandidateCoin, error) {
	if limit <= 0 {
		limit = 10
	}
	localClient, ok := e.aitosClient.(*local.Client)
	if !ok {
		return nil, fmt.Errorf("hunter source requires local.Client, got %T", e.aitosClient)
	}
	symbols, preFetched, coinMeta, err := localClient.GetHunterCoinsWithData(limit, e.config.CoinSource.Hunter)
	if err != nil {
		return nil, err
	}
	var candidates []CandidateCoin
	for _, symbol := range symbols {
		cc := CandidateCoin{
			Symbol:         symbol,
			Sources:        []string{"hunter"},
			PreFetchedData: preFetched[symbol],
		}
		if meta, ok := coinMeta[symbol]; ok {
			cc.Direction = meta.Direction
			cc.SignalTags = meta.SignalTags
			cc.LongScore = meta.LongScore
			cc.ShortScore = meta.ShortScore
			cc.LongTags = meta.LongTags
			cc.ShortTags = meta.ShortTags
			// Classify capital confirmation level (three-level gate)
			cc.CapitalLevel, cc.CapitalTier = local.ClassifyCapitalLevel(cc.SignalTags, cc.LongScore+cc.ShortScore)
		}
		// Filter by direction if specified (LONG or SHORT)
		if direction != "" && direction != "BOTH" && cc.Direction != direction {
			continue
		}
		candidates = append(candidates, cc)
	}
	return candidates, nil
}

// getHunterV7Coins scores Hunter v7 signals for callers without a live trader loop.
// Prefer a hot/shared SnapshotEngine when attached (test-run attaches live/shared
// snapshots). Cold path uses a lighter TopN + higher parallelism than the old
// one-shot defaults so AI test-run stays under ~1–2 minutes without changing
// live DataCollector defaults (TopN=100/MaxWorkers=50 in collector).
func (e *StrategyEngine) getHunterV7Coins() ([]CandidateCoin, error) {
	if e.snapshotEngine != nil {
		snap := e.snapshotEngine.GetSnapshot()
		maxAge := e.snapshotEngine.MaxSnapshotAge()
		if !snapshotIsFresh(snap, maxAge) && snap != nil && len(snap.Symbols) > 0 {
			// Brief wait only — do not block test-run for snapshotReadyTimeout (3m).
			snap = e.snapshotEngine.WaitForFreshSnapshot(5*time.Second, maxAge)
		}
		if snapshotIsFresh(snap, maxAge) {
			candidates, err := e.scoreFromSnapshot(snap)
			if err == nil {
				logger.Infof("🎯 Hunter v7 (hot snapshot): %d candidates (age=%s, symbols=%d)",
					len(candidates), time.Since(snap.CreatedAt).Round(time.Second), len(snap.Symbols))
				return candidates, nil
			}
			logger.Warnf("🎯 Hunter v7: hot snapshot score failed (%v); falling back to one-shot fetch", err)
		} else if e.snapshotEngine.GetSnapshot() != nil {
			logger.Infof("🎯 Hunter v7: attached snapshot stale/empty; using optimized one-shot fetch")
		}
	}

	includeNonCrypto := false
	includeT2Inputs := false
	if e.config.CoinSource.Hunter != nil {
		includeNonCrypto = e.config.CoinSource.Hunter.IncludeNonCryptoFutures
		includeT2Inputs = e.config.CoinSource.Hunter.V7T2Enabled
	}

	// Test-run / ephemeral cold path only. Live traders use DataCollector defaults.
	// TopN 100 matches live collector default (old test-run used 220 → ~3–4m).
	// Tradeoff: slightly fewer detailed symbols vs live TopN=100 parity; scoring
	// quality remains aligned with production collector depth.
	fetcher := datafetch.NewDataFetcher(datafetch.FetcherConfig{
		TopNForDetail:           100,
		MaxWorkers:              32,
		Timeout:                 15 * time.Second,
		IncludeNonCryptoFutures: includeNonCrypto,
		IncludeT2Inputs:         includeT2Inputs,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	fetchStart := time.Now()
	snap, err := fetcher.Fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("hunter_v7: fetch snapshot failed: %w", err)
	}
	logger.Infof("🎯 Hunter v7 cold fetch done in %s (symbols=%d)", time.Since(fetchStart).Round(time.Millisecond), len(snap.Symbols))

	// Keep the one-shot snapshot on the engine so prompt market-data can reuse
	// klines/OI instead of sequential GetWithTimeframes (+ CoinAnk fallback).
	e.SetSnapshotEngine(NewOneShotSnapshotEngine(snap))

	coinSource := e.config.CoinSource
	v7cfg := e.hunterV7RouterConfig() // #95: one resolver-backed build

	v7Result := local.ScoreHunterV7Detailed(snap, v7cfg)
	candidates := e.hunterV7SignalsToCandidateCoins(v7Result.Signals, coinSource.HunterDirection)
	logger.Infof("🎯 Hunter v7 (cold/test-run): %d candidates from one-shot snapshot (TopN=100, workers=32)", len(candidates))
	return candidates, nil
}

// getHunterSniffCoins returns coins filtered through the Hunter Sniff mode
// (institutional ambush pattern detector). It fetches raw Hunter scores,
// applies the 3-condition resonance filter, and returns only high-conviction
// LONG_AMBUSH and SHORT_DISTRIBUTION candidates.
func (e *StrategyEngine) getHunterSniffCoins(limit int, snifferCfg *store.SnifferConfig) ([]CandidateCoin, error) {
	if limit <= 0 {
		limit = 10
	}
	localClient, ok := e.aitosClient.(*local.Client)
	if !ok {
		return nil, fmt.Errorf("hunter_sniff source requires local.Client, got %T", e.aitosClient)
	}

	// Step 1: Get raw scored coins from Hunter
	allCoins, err := localClient.GetHunterList()
	if err != nil {
		return nil, fmt.Errorf("hunter_sniff: GetHunterList failed: %w", err)
	}

	// Step 2: Get coin meta (direction, scores, tags) + pre-fetched klines
	_, preFetched, coinMeta, err := localClient.GetHunterCoinsWithData(limit, e.config.CoinSource.Hunter)
	if err != nil {
		return nil, fmt.Errorf("hunter_sniff: GetHunterCoinsWithData failed: %w", err)
	}

	// Step 3: Apply sniff filter (3-condition resonance)
	snifferResult := localClient.FilterAmbushCandidates(allCoins, coinMeta)

	if len(snifferResult.LongAmbush) == 0 && len(snifferResult.ShortDist) == 0 {
		logger.Infof("🔍 Hunter Sniff: 0 ambush candidates from %d scanned (watch mode)", snifferResult.Stats.TotalScanned)
		return nil, nil
	}

	// Step 4: Merge Long Ambush + Short Distribution into CandidateCoins
	var candidates []CandidateCoin
	for _, amb := range append(snifferResult.LongAmbush, snifferResult.ShortDist...) {
		sym := market.Normalize(amb.Symbol)
		cc := CandidateCoin{
			Symbol:         sym,
			Sources:        []string{"hunter_sniff"},
			AmbushType:     string(amb.AmbushType),
			AmbushReasons:  amb.Reasons,
			PreFetchedData: preFetched[sym],
		}
		if meta, ok := coinMeta[sym]; ok {
			cc.Direction = meta.Direction
			cc.SignalTags = meta.SignalTags
			cc.LongScore = meta.LongScore
			cc.ShortScore = meta.ShortScore
			cc.LongTags = meta.LongTags
			cc.ShortTags = meta.ShortTags
		}
		candidates = append(candidates, cc)
	}

	logger.Infof("🔍 Hunter Sniff: %d candidates (LONG_AMBUSH: %d, SHORT_DIST: %d) from %d scanned",
		len(candidates), snifferResult.Stats.LongPassed, snifferResult.Stats.ShortPassed, snifferResult.Stats.TotalScanned)

	return applySniffStrictSqueeze(candidates, snifferCfg), nil
}

func (e *StrategyEngine) getOITopCoins(limit int) ([]CandidateCoin, error) {
	if limit <= 0 {
		limit = 10
	}

	positions, err := e.aitosClient.GetOITopPositions()
	if err != nil {
		return nil, err
	}

	var candidates []CandidateCoin
	for i, pos := range positions {
		if i >= limit {
			break
		}
		symbol := market.Normalize(pos.Symbol)
		candidates = append(candidates, CandidateCoin{
			Symbol:  symbol,
			Sources: []string{"oi_top"},
		})
	}
	return candidates, nil
}

func (e *StrategyEngine) getOILowCoins(limit int) ([]CandidateCoin, error) {
	if limit <= 0 {
		limit = 10
	}

	positions, err := e.aitosClient.GetOILowPositions()
	if err != nil {
		return nil, err
	}

	var candidates []CandidateCoin
	for i, pos := range positions {
		if i >= limit {
			break
		}
		symbol := market.Normalize(pos.Symbol)
		candidates = append(candidates, CandidateCoin{
			Symbol:  symbol,
			Sources: []string{"oi_low"},
		})
	}
	return candidates, nil
}

// getHyperAllCoins returns all available Hyperliquid perpetual coins
func (e *StrategyEngine) getHyperAllCoins() ([]CandidateCoin, error) {
	ctx := context.Background()
	symbols, err := hyperliquid.GetAllCoinSymbols(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get Hyperliquid coins: %w", err)
	}

	var candidates []CandidateCoin
	for _, symbol := range symbols {
		// Add USDT suffix for compatibility
		normalizedSymbol := market.Normalize(symbol + "USDT")
		candidates = append(candidates, CandidateCoin{
			Symbol:  normalizedSymbol,
			Sources: []string{"hyper_all"},
		})
	}
	logger.Infof("✅ Loaded %d Hyperliquid coins (hyper_all)", len(candidates))
	return candidates, nil
}

// getHyperMainCoins returns top N Hyperliquid coins by 24h volume
func (e *StrategyEngine) getHyperMainCoins(limit int) ([]CandidateCoin, error) {
	if limit <= 0 {
		limit = 20
	}

	ctx := context.Background()
	symbols, err := hyperliquid.GetMainCoinSymbols(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to get Hyperliquid main coins: %w", err)
	}

	var candidates []CandidateCoin
	for _, symbol := range symbols {
		// Add USDT suffix for compatibility
		normalizedSymbol := market.Normalize(symbol + "USDT")
		candidates = append(candidates, CandidateCoin{
			Symbol:  normalizedSymbol,
			Sources: []string{"hyper_main"},
		})
	}
	logger.Infof("✅ Loaded %d Hyperliquid main coins (hyper_main) by 24h volume", len(candidates))
	return candidates, nil
}

// ============================================================================
// External & Quant Data
// ============================================================================

// FetchMarketData fetches market data based on strategy configuration
func (e *StrategyEngine) FetchMarketData(symbol string) (*market.Data, error) {
	return market.GetWithExchange(symbol, "binance", e.IndicatorPeriodsOption())
}

// FetchExternalData fetches external data sources
func (e *StrategyEngine) FetchExternalData() (map[string]interface{}, error) {
	externalData := make(map[string]interface{})

	for _, source := range e.config.Indicators.ExternalDataSources {
		data, err := e.fetchSingleExternalSource(source)
		if err != nil {
			logger.Infof("⚠️  Failed to fetch external data source [%s]: %v", source.Name, err)
			continue
		}
		externalData[source.Name] = data
	}

	return externalData, nil
}

func (e *StrategyEngine) fetchSingleExternalSource(source store.ExternalDataSource) (interface{}, error) {
	// SSRF Protection: Validate URL before making request
	if err := security.ValidateURL(source.URL); err != nil {
		return nil, fmt.Errorf("external source URL validation failed: %w", err)
	}

	timeout := time.Duration(source.RefreshSecs) * time.Second
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	// Use SSRF-safe HTTP client
	client := security.SafeHTTPClient(timeout)

	req, err := http.NewRequest(source.Method, source.URL, nil)
	if err != nil {
		return nil, err
	}

	for k, v := range source.Headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var result interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	if source.DataPath != "" {
		result = extractJSONPath(result, source.DataPath)
	}

	return result, nil
}

func extractJSONPath(data interface{}, path string) interface{} {
	parts := strings.Split(path, ".")
	current := data

	for _, part := range parts {
		if m, ok := current.(map[string]interface{}); ok {
			current = m[part]
		} else {
			return nil
		}
	}

	return current
}

// FetchQuantData fetches quantitative data for a single coin
func (e *StrategyEngine) FetchQuantData(symbol string) (*QuantData, error) {
	if !e.config.Indicators.EnableQuantData {
		return nil, nil
	}

	// Use aitos client with unified API key
	include := "oi,price"
	if e.config.Indicators.EnableQuantNetflow {
		include = "netflow,oi,price"
	}

	aitosData, err := e.aitosClient.GetCoinData(symbol, include)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch quant data: %w", err)
	}

	if aitosData == nil {
		return nil, nil
	}

	// Convert aitos.QuantData to kernel.QuantData
	quantData := &QuantData{
		Symbol:      aitosData.Symbol,
		Price:       aitosData.Price,
		PriceChange: aitosData.PriceChange,
	}

	// Convert OI data
	if aitosData.OI != nil {
		quantData.OI = make(map[string]*OIData)
		for exchange, oiData := range aitosData.OI {
			if oiData != nil {
				kData := &OIData{
					CurrentOI: oiData.CurrentOI,
				}
				if oiData.Delta != nil {
					kData.Delta = make(map[string]*OIDeltaData)
					for dur, delta := range oiData.Delta {
						if delta != nil {
							kData.Delta[dur] = &OIDeltaData{
								OIDelta:        delta.OIDelta,
								OIDeltaValue:   delta.OIDeltaValue,
								OIDeltaPercent: delta.OIDeltaPercent,
							}
						}
					}
				}
				quantData.OI[exchange] = kData
			}
		}
	}

	// Convert Netflow data
	if aitosData.Netflow != nil {
		quantData.Netflow = &NetflowData{}
		if aitosData.Netflow.Institution != nil {
			quantData.Netflow.Institution = &FlowTypeData{
				Future: aitosData.Netflow.Institution.Future,
				Spot:   aitosData.Netflow.Institution.Spot,
			}
		}
		if aitosData.Netflow.Personal != nil {
			quantData.Netflow.Personal = &FlowTypeData{
				Future: aitosData.Netflow.Personal.Future,
				Spot:   aitosData.Netflow.Personal.Spot,
			}
		}
	}

	return quantData, nil
}

// FetchQuantDataBatch batch fetches quantitative data
func (e *StrategyEngine) FetchQuantDataBatch(symbols []string) map[string]*QuantData {
	result := make(map[string]*QuantData)

	if !e.config.Indicators.EnableQuantData {
		return result
	}

	for _, symbol := range symbols {
		data, err := e.FetchQuantData(symbol)
		if err != nil {
			logger.Infof("⚠️  Failed to fetch quantitative data for %s: %v", symbol, err)
			continue
		}
		if data != nil {
			result[symbol] = data
		}
	}

	return result
}

// FetchOIRankingData fetches market-wide OI ranking data
func (e *StrategyEngine) FetchOIRankingData() *aitos.OIRankingData {
	indicators := e.config.Indicators
	if !indicators.EnableOIRanking {
		return nil
	}

	duration := indicators.OIRankingDuration
	if duration == "" {
		duration = "1h"
	}

	limit := indicators.OIRankingLimit
	if limit <= 0 {
		limit = 10
	}

	logger.Infof("📊 Fetching OI ranking data (duration: %s, limit: %d)", duration, limit)

	data, err := e.aitosClient.GetOIRanking(duration, limit)
	if err != nil {
		logger.Warnf("⚠️  Failed to fetch OI ranking data: %v", err)
		return nil
	}

	logger.Infof("✓ OI ranking data ready: %d top, %d low positions",
		len(data.TopPositions), len(data.LowPositions))

	return data
}

// FetchNetFlowRankingData fetches market-wide NetFlow ranking data
func (e *StrategyEngine) FetchNetFlowRankingData() *aitos.NetFlowRankingData {
	indicators := e.config.Indicators
	if !indicators.EnableNetFlowRanking {
		return nil
	}

	duration := indicators.NetFlowRankingDuration
	if duration == "" {
		duration = "1h"
	}

	limit := indicators.NetFlowRankingLimit
	if limit <= 0 {
		limit = 10
	}

	logger.Infof("💰 Fetching NetFlow ranking data (duration: %s, limit: %d)", duration, limit)

	data, err := e.aitosClient.GetNetFlowRanking(duration, limit)
	if err != nil {
		logger.Warnf("⚠️  Failed to fetch NetFlow ranking data: %v", err)
		return nil
	}

	logger.Infof("✓ NetFlow ranking data ready: inst_in=%d, inst_out=%d, retail_in=%d, retail_out=%d",
		len(data.InstitutionFutureTop), len(data.InstitutionFutureLow),
		len(data.PersonalFutureTop), len(data.PersonalFutureLow))

	return data
}

// FetchPriceRankingData fetches market-wide price ranking data (gainers/losers)
func (e *StrategyEngine) FetchPriceRankingData() *aitos.PriceRankingData {
	indicators := e.config.Indicators
	if !indicators.EnablePriceRanking {
		return nil
	}

	durations := indicators.PriceRankingDuration
	if durations == "" {
		durations = "1h"
	}

	limit := indicators.PriceRankingLimit
	if limit <= 0 {
		limit = 10
	}

	logger.Infof("📈 Fetching Price ranking data (durations: %s, limit: %d)", durations, limit)

	data, err := e.aitosClient.GetPriceRanking(durations, limit)
	if err != nil {
		logger.Warnf("⚠️  Failed to fetch Price ranking data: %v", err)
		return nil
	}

	logger.Infof("✓ Price ranking data ready for %d durations", len(data.Durations))

	return data
}

// ============================================================================
// Helper Functions
// ============================================================================

// detectLanguage detects language from text content
// Returns LangChinese if text contains Chinese characters, otherwise LangEnglish
func detectLanguage(text string) Language {
	for _, r := range text {
		if r >= 0x4E00 && r <= 0x9FFF {
			return LangChinese
		}
	}
	return LangEnglish
}

func hunterV7AltLadderLateLongNeedsFreshFlow(coin CandidateCoin) bool {
	if coin.V7SetupType != "alt_ladder_momentum_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return false
	}
	late := containsStringValue(coin.V7ReasonCodes, "alt_ladder_stage_late") ||
		containsStringValue(coin.V7RiskTags, "alt_ladder_late_chase_risk") ||
		containsStringValue(coin.V7RiskTags, "high_volatility")
	if !late {
		return false
	}
	if coin.V7DerivativesCtx == nil {
		return true
	}
	freshOI := coin.V7DerivativesCtx.OIChange1h > 0.5
	freshParticipation := containsStringValue(coin.V7ReasonCodes, "alt_ladder_volume_expansion") ||
		hunterV7TakerBuyConfirmedAtLeast(coin, 0.60)
	return !(freshOI && freshParticipation)
}

func hunterV7AltLadderLongExecutable(coin CandidateCoin) bool {
	// Same-direction OI participation is missing on both 1h and 4h; taker flow
	// alone is not enough to make this executable.
	if containsStringValue(coin.V7RiskTags, "fresh_oi_absent") {
		return false
	}
	if coin.V7AIPriority < 58 ||
		coin.V7SetupScore < 58 ||
		coin.V7TimingScore < 60 ||
		coin.V7RiskScore >= 55 ||
		!hunterV7PriceInsideEntryZone(coin) {
		return false
	}
	if !hunterV7TakerBuyConfirmedAtLeast(coin, 0.55) {
		return false
	}
	if !containsStringValue(coin.V7ReasonCodes, "alt_ladder_taker_buy") {
		return false
	}
	if !containsAnyStringValue(coin.V7ReasonCodes, []string{"alt_ladder_oi_inflow", "alt_ladder_volume_expansion"}) {
		return false
	}
	if containsAnyStringValue(coin.V7RiskTags, []string{"alt_ladder_late_chase_risk", "high_volatility"}) &&
		!containsStringValue(coin.V7ReasonCodes, "alt_ladder_oi_inflow") {
		return false
	}
	if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.OIChange4h < -3 &&
		!containsStringValue(coin.V7ReasonCodes, "alt_ladder_oi_inflow") {
		return false
	}
	if containsStringValue(coin.V7ReasonCodes, "alt_ladder_stage_mid") &&
		!containsStringValue(coin.V7ReasonCodes, "alt_ladder_taker_buy") {
		return false
	}
	if hunterV7AltLadderLateLongNeedsFreshFlow(coin) {
		return false
	}
	if containsStringValue(coin.V7RiskTags, "execution_stop_tightened") {
		if !hunterV7TakerBuyConfirmedAtLeast(coin, 0.58) {
			return false
		}
		if !containsStringValue(coin.V7ReasonCodes, "alt_ladder_oi_inflow") &&
			(coin.V7DerivativesCtx == nil || coin.V7DerivativesCtx.OIChange1h < 0) {
			return false
		}
	}
	return true
}

func hunterV7AltLadderShortReviewableClassicOK(coin CandidateCoin) bool {
	if coin.V7SetupType != "alt_ladder_breakdown_short" || !strings.EqualFold(coin.Direction, "SHORT") {
		return false
	}
	// Soft-release is table-driven (altLadderShortSoftRelease*); classic
	// reviewable still requires rebound-failure confirmation.
	if !hunterV7ConfirmationPassed(coin, "no_new_high_after_rejection") {
		return false
	}
	hasFlowLeg := containsAnyStringValue(coin.V7ReasonCodes, []string{
		"alt_ladder_new_shorts",
		"alt_ladder_long_flush",
		"alt_ladder_sell_volume",
	})
	if !hasFlowLeg {
		return false
	}
	hasCloseThrough := containsAnyStringValue(coin.V7ReasonCodes, []string{
		"alt_ladder_multi_cycle_close_through",
		"trigger_memory_confirmed",
	})
	hasTakerSell := containsStringValue(coin.V7ReasonCodes, "alt_ladder_taker_sell")
	late := containsStringValue(coin.V7ReasonCodes, "alt_ladder_downshift_late") ||
		containsStringValue(coin.V7RiskTags, "alt_ladder_late_short_risk")
	if late {
		return hasCloseThrough &&
			hasTakerSell &&
			!containsStringValue(coin.V7RiskTags, "alt_ladder_late_short_risk") &&
			hunterV7TakerBuyConfirmedAtMost(coin, 0.46)
	}
	if hasCloseThrough {
		return hunterV7TakerBuyConfirmedAtMost(coin, 0.48)
	}
	return hasTakerSell && hunterV7TakerBuyConfirmedAtMost(coin, 0.46)
}

// Deprecated name kept as alias for any residual call sites / tests.
func hunterV7AltLadderShortReviewableOK(coin CandidateCoin) bool {
	if hunterV7TierRuleMatches(coin, &altLadderShortSoftReleaseStandard) ||
		hunterV7TierRuleMatches(coin, &altLadderShortSoftReleaseStrong) {
		return true
	}
	return hunterV7AltLadderShortReviewableClassicOK(coin)
}

func hunterV7AltLadderShortLayeredReleaseOK(coin CandidateCoin) bool {
	if coin.V7SetupType != "alt_ladder_breakdown_short" || !strings.EqualFold(coin.Direction, "SHORT") {
		return false
	}
	return hunterV7TierRuleMatches(coin, &altLadderShortSoftReleaseStandard) ||
		hunterV7TierRuleMatches(coin, &altLadderShortSoftReleaseStrong)
}

func hunterV7AltLadderShortLayeredReleaseHardBlock(coin CandidateCoin) bool {
	if containsAnyStringValue(coin.V7RiskTags, []string{
		"high_volatility",
		"extreme_volatility",
		"alt_ladder_late_short_risk",
	}) || hasHunterV7DangerRiskTag(coin.V7RiskTags) {
		return true
	}
	if containsStringValue(coin.V7RiskTags, "funding_elevated") &&
		containsStringValue(coin.V7RiskTags, "execution_stop_tightened") {
		return true
	}
	late := containsStringValue(coin.V7ReasonCodes, "alt_ladder_downshift_late")
	closeThrough := containsAnyStringValue(coin.V7ReasonCodes, []string{
		"alt_ladder_multi_cycle_close_through",
		"trigger_memory_confirmed",
	})
	if late && !closeThrough {
		return true
	}
	return coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.TakerBuy15m > 0.42
}

// hunterV7EntryZonePositionPct is the kernel's reader of the canonical
// zone_position (#134: local.V7ZonePositionPctClamped, from the lower edge,
// clamped to [0,100], direction-independent). The provider stamps that value
// on both V7Readiness.EntryZonePos and V7ConfirmSummary.EntryZonePosition with
// the same helper at the same price; the reader takes the stamped copy and
// otherwise computes it from the entry zone and the last price. A stamped 0 is
// indistinguishable from "unset" on these structs, so it falls through to the
// computation, which returns 0 again for a price at/below the lower edge.
func hunterV7EntryZonePositionPct(coin CandidateCoin) (float64, bool) {
	if coin.V7Readiness != nil && coin.V7Readiness.EntryZonePos > 0 {
		return coin.V7Readiness.EntryZonePos, true
	}
	if coin.V7ConfirmSummary != nil && coin.V7ConfirmSummary.EntryZonePosition > 0 {
		return coin.V7ConfirmSummary.EntryZonePosition, true
	}
	if coin.V7PriceContext == nil {
		return 0, false
	}
	return local.V7ZonePositionPctClamped(coin.V7EntryZone, coin.V7PriceContext.Last)
}

func hunterV7BreakoutTriggerNearFlowReviewable(coin CandidateCoin, minRR float64, feeNetCostPct float64) bool {
	if coin.V7EntrySignal != "entry_trigger_near" {
		return false
	}
	if coin.V7SetupType != "trend_breakout_long" && coin.V7SetupType != "accumulation_breakout_long" {
		return false
	}
	if coin.V7SetupScore < 74 || coin.V7AIPriority < 45 || coin.V7RiskScore >= 35 {
		return false
	}
	if coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 70 {
		return false
	}
	if !hunterV7TakerBuyAtLeast(coin, 0.58) {
		return false
	}
	if !containsStringValue(coin.V7ReasonCodes, "clear_air_above") {
		return false
	}
	if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.OIChange1h < 0 {
		return false
	}
	rr, ok := hunterV7FinalConfirmationRR(coin, feeNetCostPct)
	return ok && rr >= minRR
}

func hunterV7DisplacementReviewOnlyRisk(coin CandidateCoin) bool {
	if coin.V7SetupType != "displacement_momentum_long" {
		return false
	}
	return containsAnyStringValue(coin.V7RiskTags, []string{
		"displacement_rr_insufficient",
		"displacement_rr_repaired_needs_review",
		"displacement_chase_risk_overextended",
		"displacement_chase_risk_extreme_1h_move",
	})
}

// hunterV7LeaderMomentumUpperChaseWait consumes the upper-zone chase verdict
// the provider already voted on at signal time (leaderMomentumUpperZoneChaseRisk,
// 5 weak-signal votes over RSI/taker, OI, volume burst, VWAP distance and BB
// proximity). The kernel used to re-run a drifted 3-vote copy of that formula
// when the tags were absent; the provider verdict is now the single authority
// (U3.5).
func hunterV7LeaderMomentumUpperChaseWait(coin CandidateCoin) bool {
	if coin.V7SetupType != "leader_momentum_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return false
	}
	return containsAnyStringValue(coin.V7RiskTags, []string{"momentum_upper_zone_chase", "do_not_market_chase"}) ||
		containsStringValue(coin.V7ReasonCodes, "leader_momentum_upper_chase_wait")
}

func hunterV7MMSLongExecutableChaseBlock(coin CandidateCoin) bool {
	if coin.V7SetupType != "mms_trend_ride_long" && coin.V7SetupType != "mms_squeeze_engine_long" {
		return false
	}
	if containsStringValue(coin.V7RiskTags, "mms_weak_continuation_review_only") {
		return true
	}
	if !strings.EqualFold(coin.Direction, "LONG") || coin.V7PriceContext == nil {
		return false
	}
	if coin.V7PriceContext.Change24h < 18 || coin.V7PriceContext.VWAP15m <= 0 || coin.V7PriceContext.Last <= 0 {
		return false
	}
	vwapDistancePct := (coin.V7PriceContext.Last - coin.V7PriceContext.VWAP15m) / coin.V7PriceContext.VWAP15m * 100
	if vwapDistancePct < 4 {
		return false
	}
	return coin.V7DerivativesCtx == nil || coin.V7DerivativesCtx.OIChange4h < 0
}

func hunterV7MMSLongExecutableFreshEnough(coin CandidateCoin) bool {
	if coin.V7SetupType != "mms_trend_ride_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return true
	}
	if !hunterV7PriceInsideEntryZone(coin) {
		return false
	}
	if coin.V7PriceContext != nil && coin.V7PriceContext.Change1h <= 0 && coin.V7PriceContext.Change4h <= 0 {
		return false
	}
	if coin.V7DerivativesCtx != nil &&
		coin.V7DerivativesCtx.OIChange1h < 0 &&
		coin.V7DerivativesCtx.OIChange4h <= 0 &&
		!containsStringValue(coin.V7ReasonCodes, "mms_trend_continuation") {
		return false
	}
	return true
}

func hunterV7MMSLongLiveSupportOK(coin CandidateCoin) bool {
	if coin.V7SetupType != "mms_trend_ride_long" || !strings.EqualFold(coin.Direction, "LONG") {
		return true
	}
	if coin.V7ExecutionContext == nil {
		return true
	}
	tf, ok := coin.V7ExecutionContext.Timeframes["5m"]
	if !ok || tf.CandleCount == 0 {
		return true
	}
	weakVWAP := tf.HasVWAP20 && tf.CloseVsVWAP20Pct < 0
	weakEMA := tf.HasEMA20 && tf.CloseVsEMA20Pct < 0
	thinRetest := tf.VolumeVsAvg5 > 0 && tf.VolumeVsAvg5 < 0.8
	return !(weakVWAP && weakEMA && thinRetest)
}

// HunterV7CandidateATR15m resolves a candidate's own absolute ATR14(15m) from
// V7ExecutionContext or V7ATR15mPct. Missing/zero ATR returns 0 so callers fail
// closed to the raw entry zone / no-trigger.
func HunterV7CandidateATR15m(coin CandidateCoin) float64 {
	fallbackPrice := 0.0
	if coin.V7PriceContext != nil {
		fallbackPrice = coin.V7PriceContext.Last
	}
	return local.V7ATR15mFromMetadata(coin.V7EntryZone, coin.V7ExecutionContext, coin.V7ATR15mPct, fallbackPrice)
}

// HunterV7CandidateInsideEntryZone checks entry-zone membership via the single
// shared tolerance-band helper local.V7PriceInsideEntryZone (U10 / P1-2).
func HunterV7CandidateInsideEntryZone(coin CandidateCoin, price float64) bool {
	return local.V7PriceInsideEntryZone(
		price,
		coin.V7EntryZone,
		local.V7Direction(strings.ToUpper(strings.TrimSpace(coin.Direction))),
		local.V7SetupType(coin.V7SetupType),
		HunterV7CandidateATR15m(coin),
	)
}

// HunterV7CandidateInBreakoutBand reports whether price lies strictly beyond
// the raw breakout edge of the candidate's entry zone AND inside its effective
// continuation tolerance band (U10b Fix 1 & Fix 5).
func HunterV7CandidateInBreakoutBand(coin CandidateCoin, price float64) bool {
	return local.V7PriceInContinuationBreakoutBand(
		price,
		coin.V7EntryZone,
		local.V7Direction(strings.ToUpper(strings.TrimSpace(coin.Direction))),
		local.V7SetupType(coin.V7SetupType),
		HunterV7CandidateATR15m(coin),
	)
}

// HunterV7CandidatePriceOutsideEntryZone reports whether price is validly
// outside the candidate's band-expanded entry zone (U10 / P1-2). Returns false
// when price or zone is missing/invalid so unpopulated candidates are never
// falsely marked out-of-zone.
func HunterV7CandidatePriceOutsideEntryZone(coin CandidateCoin, price float64) bool {
	if price <= 0 || coin.V7EntryZone.Lower <= 0 || coin.V7EntryZone.Upper <= 0 {
		return false
	}
	return !HunterV7CandidateInsideEntryZone(coin, price)
}

// HunterV7DisplayTriggerPrice returns the candidate's explicit V7TriggerPrice
// when set, otherwise derives the continuation trigger via
// local.V7DeriveContinuationTriggerPrice for display/payload purposes only.
// It never mutates V7TriggerPrice and never registers conditional entries.
func HunterV7DisplayTriggerPrice(coin CandidateCoin) float64 {
	if coin.V7TriggerPrice > 0 {
		return coin.V7TriggerPrice
	}
	if trig, ok := local.V7DeriveContinuationTriggerPrice(
		coin.V7EntryZone,
		local.V7Direction(strings.ToUpper(strings.TrimSpace(coin.Direction))),
		local.V7SetupType(coin.V7SetupType),
		HunterV7CandidateATR15m(coin),
	); ok {
		return trig
	}
	return 0
}

func hunterV7PriceInsideEntryZone(coin CandidateCoin) bool {
	if coin.V7PriceContext == nil || coin.V7PriceContext.Last <= 0 ||
		coin.V7EntryZone.Lower <= 0 || coin.V7EntryZone.Upper <= 0 {
		return true
	}
	return HunterV7CandidateInsideEntryZone(coin, coin.V7PriceContext.Last)
}

func hunterV7TrendBreakoutStrongFlowReviewable(coin CandidateCoin) bool {
	if coin.V7SetupType != "trend_breakout_long" && coin.V7SetupType != "accumulation_breakout_long" {
		return false
	}
	if coin.V7AIPriority < 35 ||
		coin.V7SetupScore < 48 ||
		coin.V7RiskScore >= 35 ||
		(coin.V7LiquidityScore > 0 && coin.V7LiquidityScore < 30) {
		return false
	}
	if !containsStringValue(coin.V7ReasonCodes, "clear_air_above") {
		return false
	}
	if !containsAnyStringValue(coin.V7ReasonCodes, []string{"approaching_breakout", "confirmed_breakout", "strong_breakout", "breakout_attempt"}) {
		return false
	}
	flowOK := containsAnyStringValue(coin.V7ReasonCodes, []string{"flow_taker_buy_aggressive", "flow_taker_buy_strong", "flow_taker_buy_moderate"})
	contextOK := coin.V7RiskScore < 16 &&
		containsAnyStringValue(coin.V7ReasonCodes, []string{"oi_increasing", "oi_stable_breakout"}) &&
		containsAnyStringValue(coin.V7ReasonCodes, []string{"volume_expansion", "volume_adequate", "volume_decent"})
	structureOnlyOK := coin.V7RiskScore < 25 &&
		!containsAnyStringValue(coin.V7ReasonCodes, []string{"some_resistance_overhead", "low_liquidity"})
	if !flowOK && !contextOK && !structureOnlyOK {
		return false
	}
	if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.TakerBuy15m > 0 && coin.V7DerivativesCtx.TakerBuy15m < 0.52 {
		return false
	}
	if coin.V7DerivativesCtx != nil && coin.V7DerivativesCtx.OIChange1h < -0.5 &&
		!containsAnyStringValue(coin.V7ReasonCodes, []string{"volume_expansion", "volume_adequate"}) {
		return false
	}
	return true
}

// hunterV7T2MinRR returns the Task-2 RR admission floor carried by the
// execution geometry, falling back to the store default (never to the
// native 1.5 literal).
func hunterV7T2MinRR(geometry HunterV7ExecutionGeometry) float64 {
	if geometry.T2MinRR > 0 {
		return geometry.T2MinRR
	}
	return store.DefaultT2MinRiskRewardRatio
}

// hunterV7T2MinSLMovePct returns the Task-2 minimum stop distance carried
// by the execution geometry, falling back to the store default (never to
// the native 2.0).
func hunterV7T2MinSLMovePct(geometry HunterV7ExecutionGeometry) float64 {
	if geometry.T2MinSLMovePct > 0 {
		return geometry.T2MinSLMovePct
	}
	return store.DefaultT2MinStopLossPriceMovePct
}

// hunterV7CandidateRisk is the single per-candidate risk accessor (plan
// overlaps O-1 / O-3, now a class profile lookup): RR floor, minimum stop
// distance and TP1 cap. The stack values (native strategy geometry, or the
// T2 floors) apply unless the candidate's class profile sets a field. A
// profile TP cap is raised to the feasible minimum for the profile's own
// stop and RR, the same rule HunterV7EffectiveExecutionGeometry applies to
// the strategy cap. The per-setup relaxation (setup_geometry_overrides)
// applies last, so the kernel RR check, the validator and the executor all
// see the same per-setup values.
func hunterV7CandidateRisk(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (minRR, minSL, maxTP float64) {
	minRR, minSL, maxTP, _, _, _ = hunterV7CandidateRiskWithSources(coin, geometry)
	return minRR, minSL, maxTP
}

// hunterV7StampCandidateRisk stamps the candidate's own risk values for the
// validator, the executor and the prompt contract. T2 candidates always
// carry their RR floor and minimum stop (U2, U4); any candidate carries a
// value that its class profile or per-setup override makes differ from the
// strategy geometry (U6).
func hunterV7StampCandidateRisk(cc *CandidateCoin, geometry HunterV7ExecutionGeometry) {
	minRR, minSL, maxTP := hunterV7CandidateRisk(*cc, geometry)
	if cc.V7Stack == local.V7StackT2 || minRR != geometry.MinRR {
		cc.V7RequiredRR = minRR
	}
	if cc.V7Stack == local.V7StackT2 || minSL != geometry.MinSLMovePct {
		cc.V7RequiredMinStop = minSL
	}
	if maxTP != geometry.MaxTPMovePct {
		cc.V7RequiredMaxTP = maxTP
	}
	maxDrift, ref := hunterV7CandidateDrift(*cc, geometry)
	if maxDrift != geometry.MaxDriftPct {
		cc.V7RequiredMaxDrift = maxDrift
	}
	if ref == store.V7DriftReferenceTrigger {
		cc.V7DriftReference = ref
	}
}

// hunterV7CandidateDrift is the U9 per-class drift contract: the entry
// drift limit (class profile, else the strategy MaxDriftPct) and the price
// it is measured from (class profile, else "decision", the owner default).
// A "trigger" reference needs a trigger price on the candidate; without one
// it falls back to "decision".
func hunterV7CandidateDrift(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (maxDrift float64, ref string) {
	maxDrift, ref = geometry.MaxDriftPct, store.V7DriftReferenceDecision
	stack := store.V7StackNative
	if coin.V7Stack == local.V7StackT2 {
		stack = store.V7StackT2
	}
	profiles := geometry.ClassProfiles
	if profiles == nil {
		profiles = store.DefaultV7ClassProfiles()
	}
	p := profiles[coin.V7SignalClass].ForStack(stack)
	if p.MaxEntryPriceDeviationPct > 0 {
		maxDrift = p.MaxEntryPriceDeviationPct
	}
	if p.DriftReference == store.V7DriftReferenceTrigger && coin.V7TriggerPrice > 0 {
		ref = store.V7DriftReferenceTrigger
	}
	return maxDrift, ref
}

// hunterV7T2ReviewableStates returns the per-class T2 reachability rule.
func hunterV7T2ReviewableStates(geometry HunterV7ExecutionGeometry) map[string][]string {
	if geometry.T2ReviewableStates != nil {
		return geometry.T2ReviewableStates
	}
	return store.DefaultV7T2ReviewableStates()
}

// hunterV7T2TierRule is the U4 tier rule for Task-2 candidates, keyed on
// the U6a signal class (overlap O-4), not on the setup-string prefix. It
// runs after the shared reject / wait checks and the backend RR check.
//   - no class: WATCH t2_unclassified
//   - observe-only setup (OD-5): WATCH t2_observe_only
//   - missing liquidity (U6b / M5): WATCH t2_liquidity_missing (fail-closed)
//   - class with no reviewable state (CONTEXT): WATCH t2_class_not_reviewable
//   - lifecycle state reviewable for the class: REVIEWABLE t2_<class>_<state>
//   - conditional class before its trigger (U9, when enabled for the
//     class): REVIEWABLE t2_<class>_conditional_<state>
//   - otherwise: WATCH t2_awaiting_trigger — except the #162 pass-through
//     (hunterV7T2AwaitingTriggerPassThrough): a sole-reason pre-trigger
//     row of a price-trigger class advances to REVIEWABLE flagged
//     t2_awaiting_trigger_passthrough_<class>_<state>, stamped as a
//     conditional entry so its open stays gated on the trigger cross.
//
// The result is at most REVIEWABLE (OD-11).
func hunterV7T2TierRule(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (string, string) {
	if coin.V7SignalClass == "" {
		return "WATCH", "t2_unclassified"
	}
	if containsStringValue(coin.V7RiskTags, "t2_observe_only") {
		return "WATCH", "t2_observe_only"
	}
	if coin.V7LiquidityScore <= 0 {
		return "WATCH", "t2_liquidity_missing"
	}
	states := hunterV7T2ReviewableStates(geometry)[coin.V7SignalClass]
	if len(states) == 0 {
		return "WATCH", "t2_class_not_reviewable"
	}
	for _, state := range states {
		if strings.EqualFold(state, coin.V7LifecycleState) {
			return hunterV7T2MaxTier, "t2_" + strings.ToLower(coin.V7SignalClass) + "_" + strings.ToLower(coin.V7LifecycleState)
		}
	}
	// U9: a conditional class before its trigger is reviewable as a pending
	// entry on the trigger cross (only when conditional entry is enabled).
	if hunterV7T2ConditionalEligible(coin, geometry) {
		return hunterV7T2MaxTier, hunterV7T2ConditionalReason(coin)
	}
	// #162: a candidate whose ONLY remaining blocker is the pending
	// trigger advances to REVIEWABLE flagged, so the LLM can adjudicate
	// the setup while execution stays gated on the trigger cross.
	if ok, passReason := hunterV7T2AwaitingTriggerPassThrough(coin, geometry); ok {
		return hunterV7T2MaxTier, passReason
	}
	return "WATCH", "t2_awaiting_trigger"
}

// hunterV7T2ConditionalEligible reports whether a T2 candidate may be
// reviewed as a conditional entry: its class is enabled for it, it carries
// a trigger price, and its event has not triggered yet (WATCH or ARMED).
func hunterV7T2ConditionalEligible(coin CandidateCoin, geometry HunterV7ExecutionGeometry) bool {
	if !geometry.ConditionalClasses[coin.V7SignalClass] || coin.V7TriggerPrice <= 0 {
		return false
	}
	return strings.EqualFold(coin.V7LifecycleState, store.V7T2StateWatch) || strings.EqualFold(coin.V7LifecycleState, store.V7T2StateArmed)
}

// hunterV7T2ConditionalReason is the tier reason of a conditional entry.
func hunterV7T2ConditionalReason(coin CandidateCoin) string {
	return "t2_" + strings.ToLower(coin.V7SignalClass) + "_conditional_" + strings.ToLower(coin.V7LifecycleState)
}

// hunterV7T2AwaitingTriggerPassThroughReason is the tier reason (the
// payload flag) of a #162 pass-through: it names the mechanism, the
// signal class and the pending lifecycle state, so records and the LLM
// payload can tell a pre-trigger pass-through apart from a U9
// conditional entry and from a natively reviewable row.
func hunterV7T2AwaitingTriggerPassThroughReason(coin CandidateCoin) string {
	return "t2_awaiting_trigger_passthrough_" + strings.ToLower(coin.V7SignalClass) + "_" + strings.ToLower(coin.V7LifecycleState)
}

// hunterV7T2AwaitingTriggerPassThrough implements #162: a Task-2
// candidate whose ONLY remaining blocker is its pending trigger (the
// tier rules reached the end of hunterV7T2TierRule: every shared
// reject / wait check passed, the class is classified and not
// observe-only, and no reviewable lifecycle state matched) advances to
// REVIEWABLE, flagged "t2_awaiting_trigger_passthrough_<class>_<state>",
// so the LLM adjudicates the setup instead of never seeing it.
//
// Why the promotion cannot open early (verified, not assumed — the
// #161 lesson): nothing downstream re-reads the lifecycle state (the
// trader never references V7LifecycleState, and T2 candidates carry no
// required confirmations for the execution guard to recheck), so a
// plain REVIEWABLE verdict would be opened at market the moment the
// LLM approves it. The one trigger-enforcing channel is the U9
// conditional-entry machinery, and it engages only for candidates
// stamped V7ConditionalEntry. The assembly stamp therefore also
// accepts this pass-through reason (see AssembleHunterV7CandidateCoins):
// the candidate's execution contract reads "conditional_on_trigger"
// with its trigger price, an approved open is registered as a pending
// entry that fires only on a completed 1m close through the trigger
// (invalidation touch cancels, MaxPendingMinutes expires, the execution
// guard re-runs at fire time), and while conditional entry is disabled
// in the strategy config the registration fails closed — the open is
// rejected, never sent at market.
//
// Bounds (each keeps the pre-#162 outcome byte-identical):
//   - Price-trigger classes only (TRIGGER, REVERSAL): their pending
//     condition is a price level the conditional machinery can enforce
//     (coin.V7TriggerPrice, the recorded entry). IMPULSE is excluded:
//     its WATCH state is a score admission gate (the alert score), not
//     a price trigger, and U9 conditional entry is a TRIGGER-class
//     design; CONTEXT never reaches this branch.
//   - Pre-trigger lifecycle states only (WATCH, ARMED). A TRIGGERED row
//     held only because a strategy override narrowed the class's
//     reviewable states is not passed through: its trigger already
//     fired, so a conditional deferral would be wrong.
//   - A trigger price must be present; without one the conditional
//     registration cannot engage, so the row stays WATCH.
//   - Shadow-only rows never pass through, so their outcomes
//     (class_shadow_only when promoted by a reviewable state,
//     t2_awaiting_trigger otherwise) stay byte-identical.
//   - Rows an outer cap in classifyHunterV7CandidateTierWithGeometry
//     would demote straight back to WATCH (correlation-floor context
//     tag; backend-capped RR below its floor or not computable):
//     promoting them only to be capped would rewrite their WATCH
//     reason to the cap's reason. (The HTF cap needs no such guard:
//     Task-2 setup types are not in the HTF family table, so it can
//     never touch a T2 row.)
//   - The probe hygiene of #161: never inside the #103 missing-data
//     optimistic evaluation or the #161 confirmations probe.
func hunterV7T2AwaitingTriggerPassThrough(coin CandidateCoin, geometry HunterV7ExecutionGeometry) (bool, string) {
	if coin.v7AssumeMissingDataPasses || coin.v7AssumeConfirmationsPass {
		return false, ""
	}
	if coin.V7ClassAdmission == store.V7AdmissionShadowOnly {
		return false, ""
	}
	if containsStringValue(coin.V7RiskTags, local.V7CorrelationFloorContextTag) {
		return false, ""
	}
	if rr, floor, ok := hunterV7BackendCappedRR(coin, geometry); !ok || rr < floor {
		return false, ""
	}
	if coin.V7SignalClass != store.V7ClassTrigger && coin.V7SignalClass != store.V7ClassReversal {
		return false, ""
	}
	if !strings.EqualFold(coin.V7LifecycleState, store.V7T2StateWatch) && !strings.EqualFold(coin.V7LifecycleState, store.V7T2StateArmed) {
		return false, ""
	}
	if coin.V7TriggerPrice <= 0 {
		return false, ""
	}
	return true, hunterV7T2AwaitingTriggerPassThroughReason(coin)
}

// hunterV7ClassRegistry returns the assembly's class registry (U6a).
func hunterV7ClassRegistry(geometry HunterV7ExecutionGeometry) map[string]store.V7SignalClassEntry {
	if geometry.Classes != nil {
		return geometry.Classes
	}
	return store.DefaultV7SignalClassRegistry()
}

// hunterV7T2ModuleConfig is the Task-2 module config of a strategy with
// the module enabled (both scan paths build it here).
func hunterV7T2ModuleConfig(h *store.HunterConfig) *local.V7T2Config {
	return &local.V7T2Config{
		Enabled:            true,
		EnabledSetups:      h.V7T2Setups,
		SymbolValidityGate: h.V7T2SymbolValidityGate,
		SetupPrefix:        h.V7T2SetupPrefix,
		Lifecycle:          hunterV7T2Lifecycle(h.V7T2Lifecycle),
	}
}

// hunterV7ClosedBarFeatures reports whether the strategy opted into
// closed-bar features (U10, v7_data_timing.feature_bars = closed).
func hunterV7ClosedBarFeatures(h *store.HunterConfig) bool {
	return h != nil && store.EffectiveV7DataTiming(h.V7DataTiming).FeatureBars == store.V7FeatureBarsClosed
}

// HunterV7FinalConflictConfigFor exposes the production final-pass config to
// offline tools (U8 conflict re-measure) so they never rebuild it by hand.
func HunterV7FinalConflictConfigFor(h *store.HunterConfig) local.V7FinalConflictConfig {
	return hunterV7FinalConflictConfig(h)
}

// hunterV7FinalConflictConfig builds the U3 final direction pass config:
// threshold and tie winner from strategy config, CONTEXT setups from the
// U6a class registry.
func hunterV7FinalConflictConfig(h *store.HunterConfig) local.V7FinalConflictConfig {
	ctxSetups := map[string]bool{}
	for setup, entry := range h.EffectiveV7SignalClasses() {
		if entry.Class == store.V7ClassContext {
			ctxSetups[setup] = true
		}
	}
	return local.V7FinalConflictConfig{
		Enabled:          true,
		MinAIPriority:    h.EffectiveV7FinalConflictMinAIPriority(),
		TieWinner:        local.V7Direction(h.EffectiveV7FinalConflictTieWinner()),
		ContextNonVoting: h.V7ContextNonVoting(),
		ContextSetups:    ctxSetups,
	}
}

// hunterV7T2Lifecycle maps the strategy-config lifecycle block (U1/P1).
func hunterV7T2Lifecycle(c *store.V7T2LifecycleConfig) local.V7T2LifecycleParams {
	if c == nil {
		return local.V7T2LifecycleParams{}
	}
	return local.V7T2LifecycleParams{
		MinAlertScore: c.MinAlertScore, MinWatchScore: c.MinWatchScore,
		ArmedExpiryHours: c.ArmedExpiryHours, WatchExpiryHours: c.WatchExpiryHours,
		CooldownMinutes: c.CooldownMinutes, ObserveOnlyOverride: c.ObserveOnlyOverride,
		ObserveOnlySetups: append([]string(nil), c.ObserveOnlySetups...), DisableTrigger: c.DisableTrigger,
		TriggeredSurfaceMinutes: c.TriggeredSurfaceMinutes,
	}
}
