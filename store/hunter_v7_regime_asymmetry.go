package store

import "time"

const (
	// V7RiskTagRegimeAgainstDirection is the existing counter-trend marker
	// emitted by provider/local/hunter_v7_risk.go (AssessV7Risk:72-77) when a
	// LONG signal forms in trend_down or a SHORT signal forms in trend_up.
	V7RiskTagRegimeAgainstDirection = "regime_against_direction"

	// V7RiskTagHTFStructureConflict is the U34 deterministic
	// higher-timeframe conflict marker: the entry direction opposes the
	// 15m VWAP side or the 1h EMA20/EMA60 structure. Instrumentation
	// only — it prices nothing and gates nothing; the audit measures
	// the tagged cohort's outcomes before any consequence is attached.
	V7RiskTagHTFStructureConflict = "htf_structure_conflict"

	// V7BlockedReasonCounterTrendMarketOpenForbidden is the distinct, greppable
	// veto reason code for direct MARKET open attempts on candidates marked
	// counter-trend by regime_against_direction (U13).
	V7BlockedReasonCounterTrendMarketOpenForbidden = "counter_trend_market_open_forbidden"

	// V7BlockedReasonFallbackDataLLMClose is the U42 veto reason for
	// LLM reduce actions (close / partial close / SL-TP update) taken
	// on a cycle whose market data came from the CoinAnk fallback.
	// Enforced only when the fallback close guard mode is "enforce";
	// in "shadow" mode the same events are logged, never blocked.
	V7BlockedReasonFallbackDataLLMClose = "fallback_data_llm_close_blocked"

	// V7BlockedReasonLLMClosePriceDeviation is the U42 veto reason
	// when the freshly fetched live price deviates from the price the
	// LLM saw by more than the micro consistency bound, so the close
	// decision was taken on a stale snapshot.
	V7BlockedReasonLLMClosePriceDeviation = "llm_close_price_deviation"

	// V7BlockedReasonGeometryContract is the U50 veto reason: under
	// geometry_contract_mode=enforce the contract compiler could
	// not bind a tradable geometry for the open (unbindable
	// disposition, phi above the frozen cap, or bound room below
	// the frozen 1.15R floor).
	V7BlockedReasonGeometryContract = "geometry_contract_reject"

	// Stage values for HunterV7RegimeVetoRecord.Stage (same pattern as U1 RR
	// verdict records, extended to execution-side vetoes).
	V7RegimeVetoStageAssembly       = "assembly"
	V7RegimeVetoStagePromptFinal    = "prompt_final"
	V7RegimeVetoStageExecutionGuard = "execution_guard"
	V7RegimeVetoStageExecutionOrder = "execution_order"
)

// HunterV7RegimeVetoRecord persists structured diagnostics whenever a Hunter v7
// candidate marked counter-trend (regime_against_direction) has its direct
// MARKET open route closed at assembly/prompt-final or vetoed at execution.
// Mirrors HunterV7RRVerdictRecord (U1) so post-hoc scoring can count U13 vetoes
// by stage and reason.
type HunterV7RegimeVetoRecord struct {
	ID                      int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	CycleNumber             int       `gorm:"column:cycle_number;not null;index:idx_v7rv_cycle" json:"cycle_number"`
	Timestamp               time.Time `gorm:"column:timestamp;not null;index:idx_v7rv_ts,sort:desc" json:"timestamp"`
	Stage                   string    `gorm:"column:stage;not null;index:idx_v7rv_stage" json:"stage"` // "assembly" | "prompt_final" | "execution_guard" | "execution_order"
	Symbol                  string    `gorm:"column:symbol;not null;index:idx_v7rv_symbol" json:"symbol"`
	Direction               string    `gorm:"column:direction;not null" json:"direction"`
	SetupType               string    `gorm:"column:setup_type;not null;index:idx_v7rv_setup" json:"setup_type"`
	SignalID                string    `gorm:"column:signal_id" json:"signal_id"`
	Stack                   string    `gorm:"column:stack" json:"stack"`
	SignalClass             string    `gorm:"column:signal_class" json:"signal_class"`
	ExecutionTier           string    `gorm:"column:execution_tier" json:"execution_tier"`
	TierReason              string    `gorm:"column:tier_reason" json:"tier_reason"`
	MarketRegime            string    `gorm:"column:market_regime" json:"market_regime"`
	MarkerTag               string    `gorm:"column:marker_tag" json:"marker_tag"`
	ConditionalEntryEnabled bool      `gorm:"column:conditional_entry_enabled" json:"conditional_entry_enabled"`
	ConditionalCandidate    bool      `gorm:"column:conditional_candidate" json:"conditional_candidate"`
	Action                  string    `gorm:"column:action" json:"action"`
	Reason                  string    `gorm:"column:reason;not null;index:idx_v7rv_reason" json:"reason"`
	CreatedAt               time.Time `json:"created_at"`
}

// TableName implements GORM table naming.
func (HunterV7RegimeVetoRecord) TableName() string { return "hunter_v7_regime_veto_verdicts" }

// CreateRegimeVetoVerdict persists a single U13 counter-trend market-open veto record.
func (s *HunterV7SignalStore) CreateRegimeVetoVerdict(rec *HunterV7RegimeVetoRecord) error {
	if s == nil || s.db == nil || rec == nil {
		return nil
	}
	return s.db.Create(rec).Error
}

// CreateRegimeVetoVerdictBatch inserts multiple U13 veto records in one batch.
func (s *HunterV7SignalStore) CreateRegimeVetoVerdictBatch(records []HunterV7RegimeVetoRecord) error {
	if s == nil || s.db == nil || len(records) == 0 {
		return nil
	}
	return s.db.CreateInBatches(records, 200).Error
}

// QueryRegimeVetoVerdicts returns the most recent U13 regime-veto verdict records.
func (s *HunterV7SignalStore) QueryRegimeVetoVerdicts(limit int) ([]HunterV7RegimeVetoRecord, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	var records []HunterV7RegimeVetoRecord
	err := s.db.Order("timestamp DESC, id DESC").Limit(limit).Find(&records).Error
	return records, err
}

// QueryRegimeVetoVerdictsByCycle returns all U13 regime-veto verdict records for one cycle.
func (s *HunterV7SignalStore) QueryRegimeVetoVerdictsByCycle(cycleNumber int) ([]HunterV7RegimeVetoRecord, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	var records []HunterV7RegimeVetoRecord
	err := s.db.Where("cycle_number = ?", cycleNumber).Order("id ASC").Find(&records).Error
	return records, err
}
