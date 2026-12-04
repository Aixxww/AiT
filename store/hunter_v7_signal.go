package store

import (
	"encoding/json"
	"sort"
	"time"

	"gorm.io/gorm"
)

// HunterV7SignalStore persists every Hunter v7 signal output per cycle,
// enabling full funnel attribution and win-rate analysis.
type HunterV7SignalStore struct {
	db *gorm.DB
}

// HunterV7SignalRecord is the GORM model for hunter_v7_signal_records.
type HunterV7SignalRecord struct {
	ID               int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	CycleNumber      int       `gorm:"column:cycle_number;not null;index:idx_v7sig_cycle" json:"cycle_number"`
	Timestamp        time.Time `gorm:"not null;index:idx_v7sig_ts,sort:desc" json:"timestamp"`
	Symbol           string    `gorm:"column:symbol;not null;index:idx_v7sig_symbol" json:"symbol"`
	Direction        string    `gorm:"column:direction;not null" json:"direction"`
	SetupType        string    `gorm:"column:setup_type;not null;index:idx_v7sig_setup" json:"setup_type"`
	Status           string    `gorm:"column:status;not null" json:"status"`
	ExecutionQuality string    `gorm:"column:execution_quality" json:"execution_quality"`
	ExecutionTier    string    `gorm:"column:execution_tier" json:"execution_tier"`
	// EntryMode (U45) is the signal's V7EntryMode at persistence
	// time; the breaker v2 cells key on it. Pre-U45 rows carry "".
	EntryMode         string     `gorm:"column:entry_mode" json:"entry_mode"`
	TierReason        string     `gorm:"column:tier_reason" json:"tier_reason"`
	AIPriority        float64    `gorm:"column:ai_priority" json:"ai_priority"`
	SetupScore        float64    `gorm:"column:setup_score" json:"setup_score"`
	TimingScore       float64    `gorm:"column:timing_score" json:"timing_score"`
	RiskScore         float64    `gorm:"column:risk_score" json:"risk_score"`
	LiquidityScore    float64    `gorm:"column:liquidity_score" json:"liquidity_score"`
	RegimeFitScore    float64    `gorm:"column:regime_fit_score" json:"regime_fit_score"`
	MarketRegime      string     `gorm:"column:market_regime" json:"market_regime"`
	ReasonCodes       string     `gorm:"column:reason_codes" json:"reason_codes"`
	RiskTags          string     `gorm:"column:risk_tags" json:"risk_tags"`
	EntryZoneLower    float64    `gorm:"column:entry_zone_lower" json:"entry_zone_lower"`
	EntryZoneUpper    float64    `gorm:"column:entry_zone_upper" json:"entry_zone_upper"`
	InvalidationPrice float64    `gorm:"column:invalidation_price" json:"invalidation_price"`
	Target1           float64    `gorm:"column:target_1" json:"target_1"`
	OIValue           float64    `gorm:"column:oi_value" json:"oi_value"`
	OIDelta1h         float64    `gorm:"column:oi_delta_1h" json:"oi_delta_1h"`
	OIDelta4h         float64    `gorm:"column:oi_delta_4h" json:"oi_delta_4h"`
	FundingRate       float64    `gorm:"column:funding_rate" json:"funding_rate"`
	TakerBuy15m       float64    `gorm:"column:taker_buy_15m" json:"taker_buy_15m"`
	Change1h          float64    `gorm:"column:change_1h" json:"change_1h"`
	Change4h          float64    `gorm:"column:change_4h" json:"change_4h"`
	Change24h         float64    `gorm:"column:change_24h" json:"change_24h"`
	ReadyScore        float64    `gorm:"column:ready_score" json:"ready_score"`
	WindowHealth      float64    `gorm:"column:window_health" json:"window_health"`
	DataQuality       string     `gorm:"column:data_quality" json:"data_quality"`
	TP0Price          float64    `gorm:"column:tp0_price" json:"tp0_price"`
	TP0RR             float64    `gorm:"column:tp0_rr" json:"tp0_rr"`
	TP1Price          float64    `gorm:"column:tp1_price" json:"tp1_price"`
	TP1RR             float64    `gorm:"column:tp1_rr" json:"tp1_rr"`
	TP2Price          float64    `gorm:"column:tp2_price" json:"tp2_price"`
	TP2RR             float64    `gorm:"column:tp2_rr" json:"tp2_rr"`
	ResonanceBonus    float64    `gorm:"column:resonance_bonus" json:"resonance_bonus"`
	BlockedGate       string     `gorm:"column:blocked_gate" json:"blocked_gate"`
	TrackStatus       string     `gorm:"column:track_status;index:idx_v7sig_track_status" json:"track_status"`
	TrackCurrentPrice float64    `gorm:"column:track_current_price" json:"track_current_price"`
	TrackExitPrice    float64    `gorm:"column:track_exit_price" json:"track_exit_price"`
	TrackStopPrice    float64    `gorm:"column:track_stop_price" json:"track_stop_price"`
	TrackPnLPct       float64    `gorm:"column:track_pnl_pct" json:"track_pnl_pct"`
	TrackTP0Done      bool       `gorm:"column:track_tp0_done" json:"track_tp0_done"`
	TrackTP1Done      bool       `gorm:"column:track_tp1_done" json:"track_tp1_done"`
	TrackTP2Done      bool       `gorm:"column:track_tp2_done" json:"track_tp2_done"`
	TrackRemaining    float64    `gorm:"column:track_remaining_ratio" json:"track_remaining_ratio"`
	TrackRealizedPnL  float64    `gorm:"column:track_realized_pnl_pct" json:"track_realized_pnl_pct"`
	TrackMFE          float64    `gorm:"column:track_mfe" json:"track_mfe"`
	TrackMAE          float64    `gorm:"column:track_mae" json:"track_mae"`
	TrackExitTime     *time.Time `gorm:"column:track_exit_time" json:"track_exit_time,omitempty"`
	TrackSnapshots    string     `gorm:"column:track_snapshots;type:text" json:"track_snapshots"`
	RawJSON           string     `gorm:"column:raw_json;type:text" json:"raw_json"`
	CreatedAt         time.Time  `json:"created_at"`

	// U5 outcome tags (redesign plan §5.4). Written at record creation,
	// except fee_net_r / fee_net_outcome / fee_net_entry /
	// drift_at_entry_pct, which the outcome tracker writes.
	Stack                    string   `gorm:"column:stack" json:"stack"`
	SignalClass              string   `gorm:"column:signal_class;index:idx_v7sig_class" json:"signal_class"`
	Family                   string   `gorm:"column:family" json:"family"`
	RRBand                   string   `gorm:"column:rr_band" json:"rr_band"`
	StopATRBand              string   `gorm:"column:stop_atr_band" json:"stop_atr_band"`
	CellStatus               string   `gorm:"column:cell_status" json:"cell_status"`
	ProfileVersion           string   `gorm:"column:profile_version" json:"profile_version"`
	CalibrationVersion       string   `gorm:"column:calibration_version" json:"calibration_version"`
	DoctrineVersion          string   `gorm:"column:doctrine_version" json:"doctrine_version"`
	PayloadVersion           string   `gorm:"column:payload_version" json:"payload_version"` // #111 S2
	StateCode                string   `gorm:"column:state_code" json:"state_code,omitempty"` // #111 S4: state code at execution_tier
	LifecycleStateAtDecision string   `gorm:"column:lifecycle_state_at_decision" json:"lifecycle_state_at_decision"`
	TriggerPrice             *float64 `gorm:"column:trigger_price" json:"trigger_price,omitempty"`
	T2EventID                string   `gorm:"column:t2_event_id" json:"t2_event_id,omitempty"` // fix 11: Task-2 lifecycle event id ("" = native)
	DriftAtEntryPct          *float64 `gorm:"column:drift_at_entry_pct" json:"drift_at_entry_pct,omitempty"`
	DecisionPath             string   `gorm:"column:decision_path" json:"decision_path"`
	FeeNetR                  *float64 `gorm:"column:fee_net_r" json:"fee_net_r,omitempty"`
	FeeNetOutcome            string   `gorm:"column:fee_net_outcome" json:"fee_net_outcome,omitempty"`
	FeeNetEntry              float64  `gorm:"column:fee_net_entry" json:"fee_net_entry,omitempty"`
	// U44 strict scoreboard: the same OD-2 walk over native 1m bars
	// only. Learning reads COALESCE(strict, legacy) and excludes
	// tainted rows (decision data came from the CoinAnk fallback).
	StrictFeeNetR       *float64 `gorm:"column:strict_fee_net_r" json:"strict_fee_net_r,omitempty"`
	StrictFeeNetOutcome string   `gorm:"column:strict_fee_net_outcome" json:"strict_fee_net_outcome,omitempty"`
	TaintedForLearning  bool     `gorm:"column:tainted_for_learning" json:"tainted_for_learning,omitempty"`
	// U50 PlanningSnapshot: the geometry contract's bound geometry,
	// frozen once at compile time (execution seam) and never
	// mutated afterwards. Empty disposition = never compiled.
	ContractDisposition string   `gorm:"column:contract_disposition" json:"contract_disposition,omitempty"`
	ContractEntry       float64  `gorm:"column:contract_entry" json:"contract_entry,omitempty"`
	ContractStop        float64  `gorm:"column:contract_stop" json:"contract_stop,omitempty"`
	ContractTP0         float64  `gorm:"column:contract_tp0" json:"contract_tp0,omitempty"`
	ContractTP1         float64  `gorm:"column:contract_tp1" json:"contract_tp1,omitempty"`
	ContractTP2         float64  `gorm:"column:contract_tp2" json:"contract_tp2,omitempty"`
	ContractRoom        *float64 `gorm:"column:contract_room" json:"contract_room,omitempty"`
	ContractPhi         *float64 `gorm:"column:contract_phi" json:"contract_phi,omitempty"`
	ContractSHat        *float64 `gorm:"column:contract_shat" json:"contract_shat,omitempty"`
	OutcomeSource       string   `gorm:"column:outcome_source;index:idx_v7sig_outcome_source" json:"outcome_source"`
	// U7 shadow E[R] (plan §2.4): logged, never gating. NULL when no
	// calibration was available for the record.
	ExpectedR      *float64 `gorm:"column:expected_r" json:"expected_r,omitempty"`
	ExpectedRLower *float64 `gorm:"column:expected_r_lower" json:"expected_r_lower,omitempty"`
	DataGaps       string   `gorm:"column:data_gaps" json:"data_gaps"`

	// Fix 12: the prompt-final tier (what the LLM saw, after the prompt-time
	// live re-check); execution_tier / tier_reason stay the assembled tier.
	// "" = not shown in a prompt (not a candidate, held position, no market
	// data) or written by a path that does not record it.
	PromptFinalTier       string `gorm:"column:prompt_final_tier" json:"prompt_final_tier,omitempty"`
	PromptFinalTierReason string `gorm:"column:prompt_final_tier_reason" json:"prompt_final_tier_reason,omitempty"`
}

// v7OpenReviewSourceFilter keeps only open-review outcomes (plus rows from
// before U5, which were tracked only when open-reviewable) in the real
// win-rate denominators.
const v7OpenReviewSourceFilter = "COALESCE(outcome_source, '') IN ('', '" + V7OutcomeSourcePromptOpenReview + "')"

// TableName implements GORM table naming.
func (HunterV7SignalRecord) TableName() string { return "hunter_v7_signal_records" }

// NewHunterV7SignalStore creates a new HunterV7SignalStore.
func NewHunterV7SignalStore(db *gorm.DB) *HunterV7SignalStore {
	return &HunterV7SignalStore{db: db}
}

// initTables creates the hunter_v7_signal_records, hunter_v7_rr_verdicts, and
// hunter_v7_regime_veto_verdicts tables if they don't exist.
func (s *HunterV7SignalStore) initTables() error {
	return s.db.AutoMigrate(&HunterV7SignalRecord{}, &HunterV7RRVerdictRecord{}, &HunterV7RegimeVetoRecord{})
}

// CreateBatch inserts multiple signal records in a single transaction.
func (s *HunterV7SignalStore) CreateBatch(records []HunterV7SignalRecord) error {
	if len(records) == 0 {
		return nil
	}
	return s.db.CreateInBatches(records, 200).Error
}

// HunterV7SignalTrackUpdate carries the latest tracking outcome for a signal.
type HunterV7SignalTrackUpdate struct {
	Status       string
	CurrentPrice float64
	ExitPrice    float64
	StopPrice    float64
	PnLPct       float64
	TP0Done      bool
	TP1Done      bool
	TP2Done      bool
	Remaining    float64
	RealizedPnL  float64
	MFE          float64
	MAE          float64
	ExitTime     *time.Time
	Snapshots    string
	// U5 fee-net walk (OD-2). FeeNetOutcome "" leaves the four columns
	// untouched (walk still pending).
	FeeNetOutcome   string
	FeeNetR         *float64
	FeeNetEntry     float64
	DriftAtEntryPct *float64
	// U44 strict walk. StrictFeeNetOutcome "" leaves the strict
	// columns untouched; TaintedForLearning only ever sets the flag.
	StrictFeeNetOutcome string
	StrictFeeNetR       *float64
	TaintedForLearning  bool
}

// HunterV7OutcomeWindowStats summarizes terminal tracking outcomes in a time window.
type HunterV7OutcomeWindowStats struct {
	WindowName     string  `json:"window_name"`
	WindowDuration string  `json:"window_duration"`
	Total          int     `json:"total"`
	Wins           int     `json:"wins"`
	Protected      int     `json:"protected_exits"`
	Stops          int     `json:"stops"`
	Timeouts       int     `json:"timeouts"`
	WinRate        float64 `json:"win_rate"`
	AvgPnL         float64 `json:"avg_pnl"`
	AvgMFE         float64 `json:"avg_mfe"`
	AvgMAE         float64 `json:"avg_mae"`
}

// HunterV7LatestCycleSummary is an auditable summary of the latest persisted
// cycle. It intentionally does not claim full-market coverage: only a cycle
// metadata recorder can provide that denominator.
type HunterV7LatestCycleSummary struct {
	Timestamp     *time.Time              `json:"timestamp,omitempty"`
	CycleNumber   int                     `json:"cycle_number"`
	Records       int                     `json:"persisted_records"`
	TierCounts    map[string]int          `json:"tier_counts"`
	StatusCounts  map[string]int          `json:"status_counts"`
	QualityCounts map[string]int          `json:"data_quality_counts"`
	TopVetoes     []HunterV7CountedReason `json:"top_vetoes"`
	// RouterDroppedCounts separates router-dropped rows from module-rejected
	// ones (U17b): reason -> count. Router-dropped rows still count under
	// TierCounts["REJECTED"] (their tier), this map is the separation.
	RouterDroppedCounts map[string]int `json:"router_dropped_counts"`
	RouterDroppedTotal  int            `json:"router_dropped_total"`
}

type HunterV7CountedReason struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// HunterV7SetupRegimeOutcomeStats summarizes outcomes per setup×regime cell.
type HunterV7SetupRegimeOutcomeStats struct {
	SetupType    string  `json:"setup_type"`
	MarketRegime string  `json:"market_regime"`
	Total        int     `json:"total"`
	Wins         int     `json:"wins"`
	Stops        int     `json:"stops"`
	Timeouts     int     `json:"timeouts"`
	WinRate      float64 `json:"win_rate"`
	AvgPnL       float64 `json:"avg_pnl"`
	AvgMFE       float64 `json:"avg_mfe"`
	AvgMAE       float64 `json:"avg_mae"`
}

// UpdateTrackOutcome updates PnL tracking fields for one persisted signal record.
func (s *HunterV7SignalStore) UpdateTrackOutcome(recordID int64, update HunterV7SignalTrackUpdate) error {
	if recordID <= 0 {
		return nil
	}
	values := map[string]interface{}{
		"track_status":           update.Status,
		"track_current_price":    update.CurrentPrice,
		"track_exit_price":       update.ExitPrice,
		"track_stop_price":       update.StopPrice,
		"track_pnl_pct":          update.PnLPct,
		"track_tp0_done":         update.TP0Done,
		"track_tp1_done":         update.TP1Done,
		"track_tp2_done":         update.TP2Done,
		"track_remaining_ratio":  update.Remaining,
		"track_realized_pnl_pct": update.RealizedPnL,
		"track_mfe":              update.MFE,
		"track_mae":              update.MAE,
		"track_exit_time":        update.ExitTime,
	}
	if update.Snapshots != "" {
		values["track_snapshots"] = update.Snapshots
	}
	if update.FeeNetOutcome != "" {
		values["fee_net_outcome"] = update.FeeNetOutcome
		values["fee_net_r"] = update.FeeNetR
		values["fee_net_entry"] = update.FeeNetEntry
		values["drift_at_entry_pct"] = update.DriftAtEntryPct
	}
	if update.StrictFeeNetOutcome != "" {
		values["strict_fee_net_outcome"] = update.StrictFeeNetOutcome
		values["strict_fee_net_r"] = update.StrictFeeNetR
	}
	if update.TaintedForLearning {
		values["tainted_for_learning"] = true
	}
	return s.db.Model(&HunterV7SignalRecord{}).Where("id = ?", recordID).Updates(values).Error
}

// PromptFinalTierStamp is one candidate's prompt-final tier for
// the live persistence path (U51): the tier the LLM actually saw,
// as opposed to the assembly tier stored at record creation.
type PromptFinalTierStamp struct {
	Symbol    string
	SetupType string
	Tier      string
	Reason    string
}

// ApplyPromptFinalTiers stamps prompt-final tiers onto a cycle's
// already-persisted signal records, matched by (cycle, symbol,
// setup). Returns the number of rows updated and the stamps that
// matched no record row (U57: stamp misses used to be silent —
// e.g. the U51 stamp pass ran one cycle behind the recorder, so
// most stamps landed on the previous cycle's rows or nowhere).
func (s *HunterV7SignalStore) ApplyPromptFinalTiers(cycleNumber int, finals []PromptFinalTierStamp) (int, []PromptFinalTierStamp, error) {
	updated := 0
	var missed []PromptFinalTierStamp
	for _, f := range finals {
		res := s.db.Model(&HunterV7SignalRecord{}).
			Where("cycle_number = ? AND symbol = ? AND setup_type = ?", cycleNumber, f.Symbol, f.SetupType).
			Updates(map[string]interface{}{
				"prompt_final_tier":        f.Tier,
				"prompt_final_tier_reason": f.Reason,
			})
		if res.Error != nil {
			return updated, missed, res.Error
		}
		if res.RowsAffected == 0 {
			missed = append(missed, f)
		}
		updated += int(res.RowsAffected)
	}
	return updated, missed, nil
}

// GeometryContractSnapshot is the U50 PlanningSnapshot: the
// geometry the contract compiler bound at the execution seam.
type GeometryContractSnapshot struct {
	Disposition string
	Entry       float64
	Stop        float64
	TP0         float64
	TP1         float64
	TP2         float64
	Room        *float64
	Phi         *float64
	SHat        *float64
}

// FreezeGeometryContract writes the PlanningSnapshot onto the
// newest not-yet-frozen signal record for (symbol, setupType) at
// or before notAfter. The freeze is write-once: the WHERE clause
// only matches rows whose contract_disposition is still empty,
// so a second compile for the same signal can never rewrite
// history. Returns false when no row matched (nothing to freeze —
// bookkeeping only, never an execution input).
func (s *HunterV7SignalStore) FreezeGeometryContract(symbol, setupType string, notAfter time.Time, snap GeometryContractSnapshot) (bool, error) {
	var rec HunterV7SignalRecord
	err := s.db.Model(&HunterV7SignalRecord{}).
		Where("symbol = ? AND setup_type = ? AND timestamp <= ? AND (contract_disposition IS NULL OR contract_disposition = '')", symbol, setupType, notAfter).
		Order("timestamp DESC, id DESC").First(&rec).Error
	if err != nil {
		return false, nil // no matching record: nothing to freeze
	}
	res := s.db.Model(&HunterV7SignalRecord{}).
		Where("id = ? AND (contract_disposition IS NULL OR contract_disposition = '')", rec.ID).
		Updates(map[string]interface{}{
			"contract_disposition": snap.Disposition,
			"contract_entry":       snap.Entry,
			"contract_stop":        snap.Stop,
			"contract_tp0":         snap.TP0,
			"contract_tp1":         snap.TP1,
			"contract_tp2":         snap.TP2,
			"contract_room":        snap.Room,
			"contract_phi":         snap.Phi,
			"contract_shat":        snap.SHat,
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// OutcomeWindowStats returns terminal tracking stats for records whose exit
// happened within maxDuration after their signal timestamp. Use this for P1
// metrics such as 30m TP0 and 2h TP1 win rates.
func (s *HunterV7SignalStore) OutcomeWindowStats(from, to time.Time, maxDuration time.Duration, winStatuses []string, windowName string) (HunterV7OutcomeWindowStats, error) {
	stats := HunterV7OutcomeWindowStats{
		WindowName:     windowName,
		WindowDuration: maxDuration.String(),
	}
	if len(winStatuses) == 0 {
		winStatuses = []string{"WIN_TP0", "WIN_TP1", "WIN_TP2"}
	}
	var records []HunterV7SignalRecord
	// PROTECTED_STOP is a terminal, non-loss outcome after the protection plan
	// has moved the runner to breakeven or better. BOTH_SAME_1M deliberately
	// stays out: OHLC data cannot establish its path and must not calibrate.
	terminalStatuses := []string{"WIN_TP0", "WIN_TP1", "WIN_TP2", "PROTECTED_STOP", "STOP", "TIMEOUT"}
	err := s.db.Where("timestamp BETWEEN ? AND ? AND track_status IN ?", from, to, terminalStatuses).
		Where(v7OpenReviewSourceFilter).
		Find(&records).Error
	if err != nil {
		return stats, err
	}
	winSet := make(map[string]struct{}, len(winStatuses))
	for _, status := range winStatuses {
		winSet[status] = struct{}{}
	}
	for _, rec := range records {
		if rec.TrackExitTime == nil {
			continue
		}
		if maxDuration > 0 && rec.TrackExitTime.Sub(rec.Timestamp) > maxDuration {
			continue
		}
		stats.Total++
		if rec.TrackStatus == "PROTECTED_STOP" {
			stats.Protected++
		} else if _, ok := winSet[rec.TrackStatus]; ok {
			stats.Wins++
		}
		switch rec.TrackStatus {
		case "STOP":
			stats.Stops++
		case "TIMEOUT":
			stats.Timeouts++
		}
		stats.AvgPnL += rec.TrackPnLPct
		stats.AvgMFE += rec.TrackMFE
		stats.AvgMAE += rec.TrackMAE
	}
	if stats.Total > 0 {
		stats.WinRate = float64(stats.Wins) / float64(stats.Total) * 100
		stats.AvgPnL /= float64(stats.Total)
		stats.AvgMFE /= float64(stats.Total)
		stats.AvgMAE /= float64(stats.Total)
	}
	return stats, nil
}

// SetupRegimeOutcomeStats returns terminal tracking stats grouped by setup type
// and market regime. These aggregates are the DB-backed input for adaptive
// regime weighting.
func (s *HunterV7SignalStore) SetupRegimeOutcomeStats(from, to time.Time, minSamples int) ([]HunterV7SetupRegimeOutcomeStats, error) {
	var records []HunterV7SignalRecord
	terminalStatuses := []string{"WIN_TP0", "WIN_TP1", "WIN_TP2", "PROTECTED_STOP", "STOP", "TIMEOUT"}
	err := s.db.Where("timestamp BETWEEN ? AND ? AND track_status IN ?", from, to, terminalStatuses).
		Where(v7OpenReviewSourceFilter).
		Find(&records).Error
	if err != nil {
		return nil, err
	}
	type bucket struct {
		HunterV7SetupRegimeOutcomeStats
	}
	buckets := make(map[string]*bucket)
	for _, rec := range records {
		key := rec.SetupType + "\x00" + rec.MarketRegime
		b := buckets[key]
		if b == nil {
			b = &bucket{HunterV7SetupRegimeOutcomeStats: HunterV7SetupRegimeOutcomeStats{
				SetupType:    rec.SetupType,
				MarketRegime: rec.MarketRegime,
			}}
			buckets[key] = b
		}
		b.Total++
		switch rec.TrackStatus {
		case "WIN_TP0", "WIN_TP1", "WIN_TP2":
			b.Wins++
		case "STOP":
			b.Stops++
		case "TIMEOUT":
			b.Timeouts++
		}
		b.AvgPnL += rec.TrackPnLPct
		b.AvgMFE += rec.TrackMFE
		b.AvgMAE += rec.TrackMAE
	}
	out := make([]HunterV7SetupRegimeOutcomeStats, 0, len(buckets))
	for _, b := range buckets {
		if minSamples > 0 && b.Total < minSamples {
			continue
		}
		if b.Total > 0 {
			b.WinRate = float64(b.Wins) / float64(b.Total) * 100
			b.AvgPnL /= float64(b.Total)
			b.AvgMFE /= float64(b.Total)
			b.AvgMAE /= float64(b.Total)
		}
		out = append(out, b.HunterV7SetupRegimeOutcomeStats)
	}
	return out, nil
}

// hunterV7RouterDropReasons is the U17b router-drop reason set, mirrored
// from provider/local V7RouterDropReasons. store cannot import local (local
// imports store), so the strings are duplicated here; the kernel
// cross-check test asserts the two sets agree.
var hunterV7RouterDropReasons = map[string]bool{
	"router_min_priority":       true,
	"router_correlation_cap":    true,
	"router_max_output_cap":     true,
	"router_final_conflict":     true,
	"router_direction_filtered": true,
}

// IsRouterDropped reports whether a persisted record is a router-dropped
// row: one of the five U17b reasons, or a legacy BLANK row (pre-U17b
// ExecutionTier "" — the audit proved 100% of BLANK rows are router
// drops). Module-rejected and post-tier REJECTED rows are not router drops.
func (r HunterV7SignalRecord) IsRouterDropped() bool {
	if r.ExecutionTier == "" {
		return true
	}
	return hunterV7RouterDropReasons[r.TierReason] || hunterV7RouterDropReasons[r.BlockedGate]
}

// LatestCycleSummary returns explainable counts for the newest persisted
// timestamp. It is safe for the dashboard and deliberately labels its scope
// so a partial database page cannot be mistaken for a full exchange scan.
func (s *HunterV7SignalStore) LatestCycleSummary() (HunterV7LatestCycleSummary, error) {
	summary := HunterV7LatestCycleSummary{
		TierCounts: map[string]int{}, StatusCounts: map[string]int{},
		QualityCounts: map[string]int{}, RouterDroppedCounts: map[string]int{},
	}
	var latest HunterV7SignalRecord
	if err := s.db.Order("timestamp DESC").Limit(1).Find(&latest).Error; err != nil {
		return summary, err
	}
	if latest.Timestamp.IsZero() {
		return summary, nil
	}
	var records []HunterV7SignalRecord
	if err := s.db.Where("timestamp = ?", latest.Timestamp).Order("ai_priority DESC").Find(&records).Error; err != nil {
		return summary, err
	}
	stamp := latest.Timestamp
	summary.Timestamp, summary.CycleNumber, summary.Records = &stamp, latest.CycleNumber, len(records)
	vetoes := map[string]int{}
	for _, record := range records {
		tier := record.ExecutionTier
		if tier == "" {
			tier = "REJECTED"
		}
		summary.TierCounts[tier]++
		summary.StatusCounts[record.Status]++
		quality := record.DataQuality
		if quality == "" {
			quality = "UNREPORTED"
		}
		summary.QualityCounts[quality]++
		// U17b: router-dropped rows are counted separately by exact reason
		// instead of being conflated with module-rejected rows.
		if record.IsRouterDropped() {
			reason := record.TierReason
			if reason == "" {
				reason = record.BlockedGate
			}
			if reason == "" {
				reason = "router_dropped"
			}
			summary.RouterDroppedCounts[reason]++
			summary.RouterDroppedTotal++
		}
		if record.BlockedGate != "" {
			vetoes[record.BlockedGate]++
		} else if tier == "REJECTED" && record.TierReason != "" {
			vetoes[record.TierReason]++
		}
	}
	for code, count := range vetoes {
		summary.TopVetoes = append(summary.TopVetoes, HunterV7CountedReason{Code: code, Count: count})
	}
	sort.Slice(summary.TopVetoes, func(i, j int) bool {
		if summary.TopVetoes[i].Count == summary.TopVetoes[j].Count {
			return summary.TopVetoes[i].Code < summary.TopVetoes[j].Code
		}
		return summary.TopVetoes[i].Count > summary.TopVetoes[j].Count
	})
	if len(summary.TopVetoes) > 8 {
		summary.TopVetoes = summary.TopVetoes[:8]
	}
	return summary, nil
}

// QueryBySymbol returns signal records for a given symbol within a time range.
func (s *HunterV7SignalStore) QueryBySymbol(symbol string, from, to time.Time) ([]HunterV7SignalRecord, error) {
	var records []HunterV7SignalRecord
	err := s.db.Where("symbol = ? AND timestamp BETWEEN ? AND ?", symbol, from, to).
		Order("timestamp ASC").
		Find(&records).Error
	return records, err
}

// QueryByCycle returns all signal records for a given cycle number.
func (s *HunterV7SignalStore) QueryByCycle(cycleNumber int) ([]HunterV7SignalRecord, error) {
	var records []HunterV7SignalRecord
	err := s.db.Where("cycle_number = ?", cycleNumber).
		Order("ai_priority DESC").
		Find(&records).Error
	return records, err
}

// RecentSignals returns the newest signal records with actionable rows first
// inside each timestamp. Validator cycles persist raw rows, including
// module_no_match diagnostics; priority ordering keeps small dashboard limits
// from being filled only by rejected tail rows.
func (s *HunterV7SignalStore) RecentSignals(limit int) ([]HunterV7SignalRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	var records []HunterV7SignalRecord
	err := s.db.
		Order("timestamp DESC").
		// U17b: legacy "" rows (pre-U17b BLANK) rank as REJECTED, never
		// below it; new router-dropped rows already carry Tier REJECTED.
		Order("CASE execution_tier WHEN 'EXECUTABLE' THEN 1 WHEN 'REVIEWABLE' THEN 2 WHEN 'WATCH' THEN 3 WHEN 'REJECTED' THEN 4 WHEN '' THEN 4 ELSE 5 END").
		Order("ai_priority DESC").
		Order("id DESC").
		Limit(limit).
		Find(&records).Error
	return records, err
}

// QueryByDateRange returns all signal records within a date range.
func (s *HunterV7SignalStore) QueryByDateRange(from, to time.Time) ([]HunterV7SignalRecord, error) {
	var records []HunterV7SignalRecord
	err := s.db.Where("timestamp BETWEEN ? AND ?", from, to).
		Order("timestamp ASC").
		Find(&records).Error
	return records, err
}

// QueryMatrixSource returns persisted signal records for regime×setup matrix
// diagnostics. It includes both confirmed and rejected records because the
// matrix is intended to expose funnel shape, not only final outcomes.
func (s *HunterV7SignalStore) QueryMatrixSource(from, to time.Time, regime string) ([]HunterV7SignalRecord, error) {
	var records []HunterV7SignalRecord
	q := s.db.Where("timestamp BETWEEN ? AND ?", from, to)
	if regime != "" {
		q = q.Where("market_regime = ?", regime)
	}
	err := q.Order("market_regime ASC, setup_type ASC, ai_priority DESC").
		Find(&records).Error
	return records, err
}

// FirstSeenAt returns the earliest timestamp a symbol appeared in signals.
func (s *HunterV7SignalStore) FirstSeenAt(symbol string, from, to time.Time) *time.Time {
	var ts time.Time
	err := s.db.Model(&HunterV7SignalRecord{}).
		Where("symbol = ? AND timestamp BETWEEN ? AND ?", symbol, from, to).
		Order("timestamp ASC").
		Select("timestamp").
		Limit(1).
		Scan(&ts).Error
	if err != nil || ts.IsZero() {
		return nil
	}
	return &ts
}

// BestTierForSymbol returns the best execution_tier a symbol reached in the given range.
// Tier priority: EXECUTABLE > REVIEWABLE > WATCH > REJECTED > ""
func (s *HunterV7SignalStore) BestTierForSymbol(symbol string, from, to time.Time) (string, string) {
	var records []HunterV7SignalRecord
	s.db.Where("symbol = ? AND timestamp BETWEEN ? AND ?", symbol, from, to).
		Order("timestamp ASC").
		Find(&records)

	bestTier := ""
	bestReason := ""
	for _, r := range records {
		if tierPriority(r.ExecutionTier) > tierPriority(bestTier) {
			bestTier = r.ExecutionTier
			bestReason = r.TierReason
		}
	}
	return bestTier, bestReason
}

func tierPriority(tier string) int {
	switch tier {
	case "EXECUTABLE":
		return 4
	case "REVIEWABLE":
		return 3
	case "WATCH":
		return 2
	case "REJECTED":
		return 1
	default:
		return 0
	}
}

// BlockedGateForSymbol returns the most common blocked_gate for a symbol.
func (s *HunterV7SignalStore) BlockedGateForSymbol(symbol string, from, to time.Time) string {
	type gateCount struct {
		BlockedGate string
		Cnt         int
	}
	var result gateCount
	s.db.Model(&HunterV7SignalRecord{}).
		Select("blocked_gate, COUNT(*) as cnt").
		Where("symbol = ? AND timestamp BETWEEN ? AND ? AND blocked_gate != ''", symbol, from, to).
		Group("blocked_gate").
		Order("cnt DESC").
		Limit(1).
		Scan(&result)
	return result.BlockedGate
}

// ToJSON is a helper to serialize reason codes / risk tags slices.
func ToJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}
