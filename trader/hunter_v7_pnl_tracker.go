package trader

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"

	"gorm.io/gorm"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Hunter v8 — Signal PnL Tracking Engine (P0-A)
// ============================================================================
// Tracks active signals using live price data to measure win/loss outcomes,
// MFE (Max Favorable Excursion), and MAE (Max Adverse Excursion).  Results
// feed back into setup-type expectancy scoring.

// TrackedStatus represents the lifecycle of a tracked signal.
type TrackedStatus string

const (
	TrackedActive        TrackedStatus = "ACTIVE"
	TrackedWinTP0        TrackedStatus = "WIN_TP0"
	TrackedWinTP1        TrackedStatus = "WIN_TP1"
	TrackedWinTP2        TrackedStatus = "WIN_TP2"
	TrackedStop          TrackedStatus = "STOP"
	TrackedProtectedStop TrackedStatus = "PROTECTED_STOP"
	// TrackedAmbiguousIntrabar means one 1m OHLC candle crossed both the active
	// stop and a target. Without trade-path data, classifying it as a loss or a
	// win would bias setup calibration, so it is terminal but excluded from both.
	TrackedAmbiguousIntrabar TrackedStatus = "BOTH_SAME_1M"
	TrackedTimeout           TrackedStatus = "TIMEOUT"
)

// PriceSnapshot captures a single point-in-time price observation.
type PriceSnapshot struct {
	T        time.Time `json:"t"`
	Price    float64   `json:"price"`
	High     float64   `json:"high,omitempty"`
	Low      float64   `json:"low,omitempty"`
	Volume   float64   `json:"volume,omitempty"`
	PnLPct   float64   `json:"pnl_pct"`
	StopUsed float64   `json:"stop_used,omitempty"`
}

// Candle provenance for TrackedCandle.Source (U44). The strict
// scoreboard walk consumes backfill bars only; snapshot bars are the
// hunter snapshot engine's view and can miss intrabar stop touches.
const (
	TrackedCandleSourceSnapshot = "snapshot"
	TrackedCandleSourceBackfill = "backfill"
)

// TrackedCandle captures one candle used for high/low TP/SL adjudication.
type TrackedCandle struct {
	T      time.Time `json:"t"`
	Open   float64   `json:"open"`
	High   float64   `json:"high"`
	Low    float64   `json:"low"`
	Close  float64   `json:"close"`
	Volume float64   `json:"volume"`
	// Source is the U44 provenance stamp ("" = unstamped legacy/test
	// bar; the strict walk ignores anything but "backfill").
	Source string `json:"source,omitempty"`
}

// TrackedOutcome is emitted whenever a signal receives a fresh tracking update.
type TrackedOutcome struct {
	RecordID                int64         `json:"record_id"`
	Status                  TrackedStatus `json:"status"`
	CurrentPrice            float64       `json:"current_price"`
	ExitPrice               float64       `json:"exit_price,omitempty"`
	StopUsed                float64       `json:"stop_used,omitempty"`
	MaxFavorable            float64       `json:"max_favorable"`
	MaxAdverse              float64       `json:"max_adverse"`
	PnLPct                  float64       `json:"pnl_pct"`
	TP0Done                 bool          `json:"tp0_done,omitempty"`
	TP1Done                 bool          `json:"tp1_done,omitempty"`
	TP2Done                 bool          `json:"tp2_done,omitempty"`
	RemainingRatio          float64       `json:"remaining_ratio,omitempty"`
	RealizedPnLPct          float64       `json:"realized_pnl_pct,omitempty"`
	MissedOpportunityAudit  bool          `json:"missed_opportunity_audit,omitempty"`
	MissedOpportunityReason string        `json:"missed_opportunity_reason,omitempty"`
	MissedOpportunityAt     *time.Time    `json:"missed_opportunity_at,omitempty"`
	SnapshotJSON            string        `json:"snapshot_json,omitempty"`
	ExitTime                *time.Time    `json:"exit_time,omitempty"`
	// U5 fee-net walk (OD-2); FeeNetOutcome "" while the walk is pending.
	FeeNetOutcome   string   `json:"fee_net_outcome,omitempty"`
	FeeNetR         *float64 `json:"fee_net_r,omitempty"`
	FeeNetEntry     float64  `json:"fee_net_entry,omitempty"`
	DriftAtEntryPct *float64 `json:"drift_at_entry_pct,omitempty"`
	// U44 strict scoreboard walk; StrictFeeNetOutcome "" while pending.
	StrictFeeNetOutcome string   `json:"strict_fee_net_outcome,omitempty"`
	StrictFeeNetR       *float64 `json:"strict_fee_net_r,omitempty"`
	// U44: the decision cycle's market data for this symbol fell back
	// to CoinAnk; learning consumers must exclude the row.
	TaintedForLearning bool `json:"tainted_for_learning,omitempty"`
}

// TrackedSignalMeta carries the U5 tags the tracker needs at registration.
type TrackedSignalMeta struct {
	OutcomeSource string  // store.V7OutcomeSource*; "" = pre-U5 caller (open review)
	TriggerPrice  float64 // drift reference; 0 = none
}

// TrackedSignal holds all state for a single signal being monitored.
type TrackedSignal struct {
	RecordID      int64           `json:"record_id"`
	Symbol        string          `json:"symbol"`
	Direction     string          `json:"direction"`
	SetupType     string          `json:"setup_type"`
	Tier          string          `json:"tier"`
	SignalTime    time.Time       `json:"signal_time"`
	SignalPrice   float64         `json:"signal_price"`
	StopPrice     float64         `json:"stop_price"`
	TP0Price      float64         `json:"tp0_price"`
	TP1Price      float64         `json:"tp1_price"`
	TP2Price      float64         `json:"tp2_price"`
	DynamicStop   float64         `json:"dynamic_stop,omitempty"`
	LastCandleAt  time.Time       `json:"last_candle_at,omitempty"`
	LastOutcomeAt time.Time       `json:"last_outcome_at,omitempty"`
	Status        TrackedStatus   `json:"status"`
	CurrentPrice  float64         `json:"current_price"`
	MaxFavorable  float64         `json:"max_favorable"` // MFE %
	MaxAdverse    float64         `json:"max_adverse"`   // MAE %
	ExitTime      *time.Time      `json:"exit_time,omitempty"`
	ExitPrice     float64         `json:"exit_price"`
	Snapshots     []PriceSnapshot `json:"snapshots,omitempty"`

	// Partial-exit state mirrors the live protector: TP0 realizes a slice,
	// moves the remaining thesis to breakeven, and must not end outcome
	// tracking before TP1/TP2 or the protected stop resolves it.
	TP0Done        bool    `json:"tp0_done,omitempty"`
	TP1Done        bool    `json:"tp1_done,omitempty"`
	TP2Done        bool    `json:"tp2_done,omitempty"`
	RemainingRatio float64 `json:"remaining_ratio,omitempty"`
	RealizedPnLPct float64 `json:"realized_pnl_pct,omitempty"`

	TP0TouchStreak          int        `json:"tp0_touch_streak,omitempty"`
	MissedOpportunityAudit  bool       `json:"missed_opportunity_audit,omitempty"`
	MissedOpportunityReason string     `json:"missed_opportunity_reason,omitempty"`
	MissedOpportunityAt     *time.Time `json:"missed_opportunity_at,omitempty"`

	// U5: outcome source and the OD-2 fee-net walk. The walk is independent
	// of the PnL path above (static plan stop, full exit at TP1, stop first
	// inside a bar), so a signal whose PnL outcome ended first stays in
	// feeNetPending until the walk resolves or the horizon ends.
	OutcomeSource   string   `json:"outcome_source,omitempty"`
	TriggerPrice    float64  `json:"trigger_price,omitempty"`
	PnLDone         bool     `json:"pnl_done,omitempty"`
	FeeNetAnchored  bool     `json:"fee_net_anchored,omitempty"`
	FeeNetEntry     float64  `json:"fee_net_entry,omitempty"`
	FeeNetOutcome   string   `json:"fee_net_outcome,omitempty"`
	FeeNetR         *float64 `json:"fee_net_r,omitempty"`
	DriftAtEntryPct *float64 `json:"drift_at_entry_pct,omitempty"`

	// U44 strict scoreboard: a second OD-2 walk fed ONLY by native
	// backfill 1m bars (see stepStrictFeeNet). The legacy walk above
	// stays for continuity; learning reads the strict columns.
	StrictAnchored     bool      `json:"strict_anchored,omitempty"`
	StrictEntry        float64   `json:"strict_entry,omitempty"`
	StrictOutcome      string    `json:"strict_outcome,omitempty"`
	StrictR            *float64  `json:"strict_r,omitempty"`
	StrictLastCandleAt time.Time `json:"strict_last_candle_at,omitempty"`
	StrictLastFetchAt  time.Time `json:"strict_last_fetch_at,omitempty"`
	// TaintedForLearning is set by MarkTainted when the decision
	// cycle's data for this symbol came from the CoinAnk fallback
	// (U42 stamps). Sticky: once set it is never cleared.
	TaintedForLearning bool `json:"tainted_for_learning,omitempty"`
	taintDirty         bool // taint flipped since the last emitted outcome
}

// isAuditSource reports whether a tracked signal belongs to the
// watch_audit or shadow bucket (kept out of the real win-rate denominator).
func (s *TrackedSignal) isAuditSource() bool {
	return s != nil && (s.OutcomeSource == store.V7OutcomeSourceWatchAudit || s.OutcomeSource == store.V7OutcomeSourceShadow)
}

// SetupStats aggregates win/loss statistics per setup type.
type SetupStats struct {
	SetupType           string        `json:"setup_type"`
	Total               int           `json:"total"`
	Wins                int           `json:"wins"`
	Losses              int           `json:"losses"`
	Stops               int           `json:"stops"`
	Timeouts            int           `json:"timeouts"`
	TP0Wins             int           `json:"tp0_wins"`
	TP1Wins             int           `json:"tp1_wins"`
	TP2Wins             int           `json:"tp2_wins"`
	WinRate             float64       `json:"win_rate"`
	TP0WinRate          float64       `json:"tp0_win_rate"`
	TP1WinRate          float64       `json:"tp1_win_rate"`
	NoSLSurvivalRate    float64       `json:"no_sl_survival_rate"`
	AvgPnL              float64       `json:"avg_pnl"`
	AvgMFE              float64       `json:"avg_mfe"`
	AvgMAE              float64       `json:"avg_mae"`
	AvgDuration         time.Duration `json:"avg_duration"`
	MissedOpportunities int           `json:"missed_opportunities,omitempty"`
	// U5: audit-bucket count (watch_audit + shadow, not in Total) and the
	// OD-2 fee-net R over completed open-review signals with a resolved walk.
	AuditTracked int     `json:"audit_tracked,omitempty"`
	FeeNetN      int     `json:"fee_net_n,omitempty"`
	AvgFeeNetR   float64 `json:"avg_fee_net_r,omitempty"`
}

// TrackerConfig holds configuration for the signal outcome tracker.
type TrackerConfig struct {
	PollInterval                time.Duration // default 1 minute
	TimeoutDuration             time.Duration // default 8 hours
	MaxTracked                  int           // default 200
	SnapshotLimit               int           // default 480 = 8h @ 1m
	ActiveOutcomeInterval       time.Duration // default 5 minutes; terminal outcomes always emit
	DuplicateWindow             time.Duration // default 30 minutes; same symbol/setup/direction keeps latest active thesis only
	BreakevenMFEThreshold       float64       // default 0.60%; setup-specific breakeven protection after enough MFE
	EnableDynamicStop           bool          // default true
	ATRPercentile               float64       // default 50 when no volatility percentile is available
	MissedOpportunityMinTouches int           // default 2 consecutive TP0 touches for WATCH audit
	TrackPartialTargets         bool          // keep the TP0 remainder alive for TP1/TP2 outcome attribution
	FeeNetCostPct               float64       // U5 OD-2 round-trip cost (fraction of E); default store.DefaultV7FeeNetCostPct
	WatchAuditMaxTracked        int           // U5 cap for watch_audit / shadow rows, separate from MaxTracked
}

// DefaultTrackerConfig returns sensible defaults.
func DefaultTrackerConfig() *TrackerConfig {
	return &TrackerConfig{
		PollInterval:                1 * time.Minute,
		TimeoutDuration:             8 * time.Hour,
		MaxTracked:                  200,
		SnapshotLimit:               480,
		ActiveOutcomeInterval:       5 * time.Minute,
		DuplicateWindow:             30 * time.Minute,
		BreakevenMFEThreshold:       0.60,
		EnableDynamicStop:           true,
		ATRPercentile:               50,
		MissedOpportunityMinTouches: 2,
		TrackPartialTargets:         true,
		FeeNetCostPct:               store.DefaultV7FeeNetCostPct,
		WatchAuditMaxTracked:        store.DefaultV7WatchAuditMaxTracked,
	}
}

// SignalOutcomeTracker monitors active signals for TP/SL/timeout outcomes.
type SignalOutcomeTracker struct {
	db            *gorm.DB
	config        *TrackerConfig
	mu            sync.RWMutex
	activeSignals map[int64]*TrackedSignal
	activeThesis  map[string]int64
	feeNetPending map[int64]*TrackedSignal // PnL outcome done, fee-net walk still open (U5)
	priceFunc     func(symbol string) float64
	candleFunc    func(symbol string) *TrackedCandle
	candlesFunc   func(symbol string, since time.Time) []TrackedCandle
	backfillFunc  func(symbol string, from, to time.Time) []TrackedCandle
	// U44: the strict walk's own native-bar source, deliberately a
	// separate slot from backfillFunc — the legacy gap-fill contract
	// (fire only when history misses the window) is unchanged, and
	// the strict walk's throttled fetches never inflate its counts.
	strictBackfillFunc func(symbol string, from, to time.Time) []TrackedCandle
	outcomeFunc        func(TrackedOutcome)
	dynamicStop        *DynamicStopManager
	completed          []*TrackedSignal // archived after terminal state
}

// NewSignalOutcomeTracker creates a new tracker.  Pass nil db for in-memory only.
func NewSignalOutcomeTracker(cfg *TrackerConfig, priceFunc func(string) float64) *SignalOutcomeTracker {
	if cfg == nil {
		cfg = DefaultTrackerConfig()
	} else {
		cfg = normalizeTrackerConfig(cfg)
	}
	return &SignalOutcomeTracker{
		config:        cfg,
		activeSignals: make(map[int64]*TrackedSignal),
		activeThesis:  make(map[string]int64),
		priceFunc:     priceFunc,
		dynamicStop:   DefaultDynamicStopManager(),
	}
}

func normalizeTrackerConfig(cfg *TrackerConfig) *TrackerConfig {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Minute
	}
	if cfg.TimeoutDuration <= 0 {
		cfg.TimeoutDuration = 8 * time.Hour
	}
	if cfg.MaxTracked <= 0 {
		cfg.MaxTracked = 200
	}
	if cfg.SnapshotLimit <= 0 {
		cfg.SnapshotLimit = 480
	}
	if cfg.ActiveOutcomeInterval <= 0 {
		cfg.ActiveOutcomeInterval = 5 * time.Minute
	}
	if cfg.DuplicateWindow <= 0 {
		cfg.DuplicateWindow = 30 * time.Minute
	}
	if cfg.BreakevenMFEThreshold <= 0 {
		cfg.BreakevenMFEThreshold = 0.60
	}
	if cfg.ATRPercentile <= 0 {
		cfg.ATRPercentile = 50
	}
	if cfg.FeeNetCostPct <= 0 {
		cfg.FeeNetCostPct = store.DefaultV7FeeNetCostPct
	}
	if cfg.WatchAuditMaxTracked <= 0 {
		cfg.WatchAuditMaxTracked = store.DefaultV7WatchAuditMaxTracked
	}
	return cfg
}

// SetCandleSource registers a high/low candle source. When present, tracker
// adjudicates TP/SL with candle high/low instead of point price.
func (t *SignalOutcomeTracker) SetCandleSource(fn func(string) *TrackedCandle) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.candleFunc = fn
}

// SetCandleHistorySource registers a candle history source for replaying all
// unprocessed 1m candles since the signal was created. This closes the gap
// between signal creation and the first tracker tick.
func (t *SignalOutcomeTracker) SetCandleHistorySource(fn func(symbol string, since time.Time) []TrackedCandle) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.candlesFunc = fn
}

// SetCandleBackfillSource registers a fallback source for 1m REST backfill.
// It is used only when the history source does not cover the signal window.
func (t *SignalOutcomeTracker) SetCandleBackfillSource(fn func(symbol string, from, to time.Time) []TrackedCandle) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.backfillFunc = fn
}

// SetStrictBackfillSource registers the native 1m bar source for the
// U44 strict scoreboard walk. Separate from the legacy backfill
// source on purpose (see the field comment).
func (t *SignalOutcomeTracker) SetStrictBackfillSource(fn func(symbol string, from, to time.Time) []TrackedCandle) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.strictBackfillFunc = fn
}

// SetOutcomeCallback registers a callback for active and terminal tracking updates.
func (t *SignalOutcomeTracker) SetOutcomeCallback(fn func(TrackedOutcome)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.outcomeFunc = fn
}

// Register adds a new signal for tracking.
func (t *SignalOutcomeTracker) Register(
	recordID int64,
	symbol, direction, setupType, tier string,
	signalPrice, stopPrice, tp0, tp1, tp2 float64,
	signalTime ...time.Time,
) (bool, int64) {
	return t.RegisterWithMeta(TrackedSignalMeta{}, recordID, symbol, direction, setupType, tier, signalPrice, stopPrice, tp0, tp1, tp2, signalTime...)
}

// RegisterWithMeta is Register with the U5 outcome source and trigger
// price. Audit rows (watch_audit / shadow) use their own capacity and their
// own duplicate-thesis slot, so they never displace an open-review signal.
func (t *SignalOutcomeTracker) RegisterWithMeta(
	meta TrackedSignalMeta,
	recordID int64,
	symbol, direction, setupType, tier string,
	signalPrice, stopPrice, tp0, tp1, tp2 float64,
	signalTime ...time.Time,
) (bool, int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.activeThesis == nil {
		t.activeThesis = make(map[string]int64)
	}

	if _, exists := t.activeSignals[recordID]; exists {
		return false, 0 // already tracked
	}

	registeredAt := time.Now()
	if len(signalTime) > 0 && !signalTime[0].IsZero() {
		registeredAt = signalTime[0]
	}

	audit := meta.OutcomeSource == store.V7OutcomeSourceWatchAudit || meta.OutcomeSource == store.V7OutcomeSourceShadow
	replacedID := int64(0)
	key := trackedThesisKey(symbol, setupType, direction)
	if audit && key != "" {
		key += "\x00audit"
	}
	if t.config.DuplicateWindow > 0 && key != "" {
		if existingID, ok := t.activeThesis[key]; ok {
			if existing := t.activeSignals[existingID]; existing != nil {
				if !registeredAt.After(existing.SignalTime) {
					return false, 0
				}
				if registeredAt.Sub(existing.SignalTime) <= t.config.DuplicateWindow {
					delete(t.activeSignals, existingID)
					replacedID = existingID
				}
			}
		}
	}
	inBucket := 0
	for _, existing := range t.activeSignals {
		if existing.isAuditSource() == audit {
			inBucket++
		}
	}
	capacity := t.config.MaxTracked
	if audit {
		capacity = t.config.WatchAuditMaxTracked
	}
	if inBucket >= capacity {
		return false, 0 // at capacity; caller should evict oldest
	}

	t.activeSignals[recordID] = &TrackedSignal{
		RecordID:       recordID,
		Symbol:         symbol,
		Direction:      direction,
		SetupType:      setupType,
		Tier:           tier,
		SignalTime:     registeredAt,
		SignalPrice:    signalPrice,
		StopPrice:      stopPrice,
		TP0Price:       tp0,
		TP1Price:       tp1,
		TP2Price:       tp2,
		Status:         TrackedActive,
		RemainingRatio: 1,
		Snapshots:      make([]PriceSnapshot, 0, 8),
		OutcomeSource:  meta.OutcomeSource,
		TriggerPrice:   meta.TriggerPrice,
	}
	if key != "" {
		t.activeThesis[key] = recordID
	}
	return true, replacedID
}

func trackedThesisKey(symbol, setupType, direction string) string {
	if symbol == "" || setupType == "" || direction == "" {
		return ""
	}
	return symbol + "\x00" + setupType + "\x00" + direction
}

// TickNow runs one tracking cycle immediately. It is primarily used by tests
// and by callers that want an initial update without waiting for the ticker.
func (t *SignalOutcomeTracker) TickNow() {
	t.tick()
}

// Start launches a background goroutine that polls prices at the configured interval.
func (t *SignalOutcomeTracker) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(t.config.PollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				t.tick()
			}
		}
	}()
}

// tick updates all active signals and checks TP/SL/timeout. It also
// advances the U5 fee-net walk, including for signals whose PnL outcome has
// already ended (feeNetPending).
func (t *SignalOutcomeTracker) tick() {
	if t.priceFunc == nil && t.candleFunc == nil && t.candlesFunc == nil && t.backfillFunc == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	now := time.Now()
	var toArchive []*TrackedSignal
	var outcomes []TrackedOutcome

	for id, sig := range t.activeSignals {
		candles := t.candlesForSignal(sig, now)
		if len(candles) == 0 {
			continue
		}

		pnlPct := 0.0
		terminal := false
		processed := false
		auditChanged := false
		feeNetChanged := false
		for _, candle := range candles {
			if !sig.LastCandleAt.IsZero() && !candle.T.After(sig.LastCandleAt) {
				continue
			}
			price := candle.Close
			if price <= 0 {
				continue
			}

			sig.LastCandleAt = candle.T
			processed = true
			if t.stepFeeNet(sig, candle) {
				feeNetChanged = true
			}
			if sig.PnLDone {
				if sig.FeeNetOutcome != "" {
					break
				}
				continue
			}
			sig.CurrentPrice = price
			pnlPct = t.calcPnLPct(sig, price)
			mfePct, maePct := t.calcExcursionsPct(sig, candle)

			// Update MFE/MAE
			if mfePct > sig.MaxFavorable {
				sig.MaxFavorable = mfePct
			}
			if maePct < sig.MaxAdverse {
				sig.MaxAdverse = maePct
			}

			stopUsed := t.updateDynamicStop(sig, price, candle.T)
			t.appendSnapshot(sig, candle, pnlPct, stopUsed)
			if t.updateMissedOpportunityAudit(sig, candle) {
				auditChanged = true
			}

			var exitPrice float64
			terminal, exitPrice = t.checkTerminalWithCandle(sig, candle, stopUsed)
			if terminal {
				exitTime := candle.T
				sig.ExitTime = &exitTime
				sig.ExitPrice = exitPrice
				pnlPct = t.finalPnLPct(sig, sig.ExitPrice)
				sig.PnLDone = true
				if sig.FeeNetOutcome != "" {
					break
				}
			}
		}

		// Timeout check
		if !terminal && now.Sub(sig.SignalTime) > t.config.TimeoutDuration {
			sig.Status = TrackedTimeout
			sig.ExitTime = &now
			sig.ExitPrice = sig.CurrentPrice
			pnlPct = t.finalPnLPct(sig, sig.ExitPrice)
			terminal = true
			sig.PnLDone = true
		}
		if t.finishFeeNetAtHorizon(sig, now) {
			feeNetChanged = true
		}
		if !processed && !terminal && !feeNetChanged {
			continue
		}

		if terminal {
			toArchive = append(toArchive, sig)
			delete(t.activeSignals, id)
			key := sig.thesisKey()
			if t.activeThesis[key] == sig.RecordID {
				delete(t.activeThesis, key)
			}
			if sig.FeeNetOutcome == "" {
				if t.feeNetPending == nil {
					t.feeNetPending = make(map[int64]*TrackedSignal)
				}
				t.feeNetPending[id] = sig
			}
		}
		if !terminal {
			// A partial target may have been crossed during this pass. Report the
			// same blended value that a later terminal outcome will use, rather
			// than the stale full-position mark-to-market value.
			pnlPct = t.finalPnLPct(sig, sig.CurrentPrice)
		}

		if terminal || auditChanged || feeNetChanged || t.shouldEmitActiveOutcome(sig, now) {
			outcomes = append(outcomes, t.buildOutcome(sig, pnlPct))
			sig.LastOutcomeAt = now
		}
	}

	// Signals whose PnL outcome ended first: advance only the fee-net walk.
	for id, sig := range t.feeNetPending {
		if t.activeSignals[id] == sig {
			continue // ended this tick; already advanced above
		}
		changed := false
		for _, candle := range t.candlesForSignal(sig, now) {
			if !sig.LastCandleAt.IsZero() && !candle.T.After(sig.LastCandleAt) {
				continue
			}
			if candle.Close <= 0 {
				continue
			}
			sig.LastCandleAt = candle.T
			if t.stepFeeNet(sig, candle) {
				changed = true
			}
			if sig.FeeNetOutcome != "" {
				break
			}
		}
		if t.finishFeeNetAtHorizon(sig, now) {
			changed = true
		}
		if sig.FeeNetOutcome != "" {
			delete(t.feeNetPending, id)
		}
		if changed {
			outcomes = append(outcomes, t.buildOutcome(sig, t.finalPnLPct(sig, sig.ExitPrice)))
			sig.LastOutcomeAt = now
		}
	}

	// U44 strict scoreboard pass: advance every unresolved strict
	// walk from native bars (throttled, own source slot), and flush
	// taint flips. Runs after the legacy loops so a fresh
	// buildOutcome replaces any outcome already queued for the
	// same signal.
	{
		queued := make(map[int64]int, len(outcomes))
		for i, o := range outcomes {
			queued[o.RecordID] = i
		}
		emit := func(id int64, sig *TrackedSignal) {
			outcome := t.buildOutcome(sig, t.finalPnLPct(sig, sig.ExitPrice))
			if idx, ok := queued[id]; ok {
				outcomes[idx] = outcome
			} else {
				queued[id] = len(outcomes)
				outcomes = append(outcomes, outcome)
			}
			sig.LastOutcomeAt = now
		}
		union := make(map[int64]*TrackedSignal, len(t.activeSignals)+len(t.feeNetPending))
		for id, sig := range t.activeSignals {
			union[id] = sig
		}
		for id, sig := range t.feeNetPending {
			union[id] = sig
		}
		for id, sig := range union {
			changed := false
			if t.strictBackfillFunc != nil && sig.StrictOutcome == "" && (sig.StrictLastFetchAt.IsZero() || now.Sub(sig.StrictLastFetchAt) >= strictFetchInterval) {
				sig.StrictLastFetchAt = now
				from := sig.SignalTime
				if !sig.StrictLastCandleAt.IsZero() {
					from = sig.StrictLastCandleAt
				}
				for _, candle := range t.strictBackfillFunc(sig.Symbol, from, now) {
					if candle.Close <= 0 {
						continue
					}
					if !sig.StrictLastCandleAt.IsZero() && !candle.T.After(sig.StrictLastCandleAt) {
						continue
					}
					sig.StrictLastCandleAt = candle.T
					if t.stepStrictFeeNet(sig, candle) {
						changed = true
					}
					if sig.StrictOutcome != "" {
						break
					}
				}
				if t.finishStrictFeeNetAtHorizon(sig, now) {
					changed = true
				}
			}
			if sig.taintDirty {
				sig.taintDirty = false
				changed = true
			}
			if changed {
				emit(id, sig)
			}
		}
	}

	// Archive completed signals
	t.completed = append(t.completed, toArchive...)
	// Keep completed list bounded
	if len(t.completed) > 1000 {
		t.completed = t.completed[len(t.completed)-1000:]
	}

	outcomeFunc := t.outcomeFunc
	if outcomeFunc != nil {
		for _, outcome := range outcomes {
			outcomeFunc(outcome)
		}
	}
}

// thesisKey is the duplicate-thesis key; audit rows use their own slot.
func (s *TrackedSignal) thesisKey() string {
	key := trackedThesisKey(s.Symbol, s.SetupType, s.Direction)
	if key != "" && s.isAuditSource() {
		key += "\x00audit"
	}
	return key
}

// stepFeeNet advances the U5 OD-2 fee-net walk by one 1m candle (candle.T
// may be the open or the close time; the walk uses the minute it opened).
//   - Anchor: the first bar opening at or after the minute following the
//     signal minute. E = its close; drift_at_entry_pct is measured from the
//     trigger price. E at or beyond the stop or TP1 is degenerate (no R).
//   - Walk: bars after the anchor; stop first inside a bar; full exit.
//
// It returns true when the walk state changed in a way worth emitting.
func (t *SignalOutcomeTracker) stepFeeNet(sig *TrackedSignal, candle TrackedCandle) bool {
	if sig == nil || sig.FeeNetOutcome != "" || sig.StopPrice <= 0 || sig.TP1Price <= 0 {
		return false
	}
	open := candle.T.Truncate(time.Minute)
	placeMin := sig.SignalTime.Truncate(time.Minute).Add(time.Minute)
	if open.Before(placeMin) {
		return false
	}
	if open.After(sig.SignalTime.Add(t.config.TimeoutDuration)) {
		return t.finishFeeNet(sig)
	}
	long := sig.Direction == string(local.V7DirLong)
	if !sig.FeeNetAnchored {
		e := candle.Close
		sig.FeeNetAnchored, sig.FeeNetEntry = true, e
		if sig.TriggerPrice > 0 {
			d := (e - sig.TriggerPrice) / sig.TriggerPrice * 100
			if !long {
				d = -d
			}
			sig.DriftAtEntryPct = &d
		}
		switch {
		case (long && e <= sig.StopPrice) || (!long && e >= sig.StopPrice):
			sig.FeeNetOutcome = store.V7FeeNetDegenerateStop
		case (long && e >= sig.TP1Price) || (!long && e <= sig.TP1Price):
			sig.FeeNetOutcome = store.V7FeeNetDegenerateTP1
		}
		return true
	}
	hitStop := (long && candle.Low <= sig.StopPrice) || (!long && candle.High >= sig.StopPrice)
	hitTP := (long && candle.High >= sig.TP1Price) || (!long && candle.Low <= sig.TP1Price)
	switch {
	case hitStop:
		r := -1.0
		sig.FeeNetOutcome, sig.FeeNetR = store.V7FeeNetStop, &r
	case hitTP:
		r, _ := store.V7FeeNetRRAtTP1(sig.FeeNetEntry, sig.StopPrice, sig.TP1Price, t.config.FeeNetCostPct)
		sig.FeeNetOutcome, sig.FeeNetR = store.V7FeeNetTP1, &r
	default:
		return false
	}
	return true
}

// finishFeeNetAtHorizon closes an open walk once the tracking horizon has
// passed in wall-clock time (no bar beyond it may arrive).
func (t *SignalOutcomeTracker) finishFeeNetAtHorizon(sig *TrackedSignal, now time.Time) bool {
	if sig == nil || sig.FeeNetOutcome != "" || !now.After(sig.SignalTime.Add(t.config.TimeoutDuration)) {
		return false
	}
	return t.finishFeeNet(sig)
}

// finishFeeNet ends an open walk: R = 0 ("none") after an anchor, no R
// without one.
func (t *SignalOutcomeTracker) finishFeeNet(sig *TrackedSignal) bool {
	if sig.StopPrice <= 0 || sig.TP1Price <= 0 {
		return false
	}
	if !sig.FeeNetAnchored {
		sig.FeeNetOutcome = store.V7FeeNetNoAnchor
		return true
	}
	r := 0.0
	sig.FeeNetOutcome, sig.FeeNetR = store.V7FeeNetNone, &r
	return true
}

// strictFetchInterval throttles native-bar backfill fetches for the
// strict walk; bars are 1m and the walk tolerates a few minutes of lag.
const strictFetchInterval = 5 * time.Minute

// stepStrictFeeNet is the U44 strict twin of stepFeeNet: identical
// OD-2 conventions (same anchor rule, stop first inside a bar, full
// exit at TP1), but it consumes ONLY native backfill bars and keys
// them by OPEN time — the backfill adapter stamps T with the bar's
// close time, so the open is T-1m. Snapshot bars never advance this
// walk: the snapshot feed is sparse and missed intrabar stop
// touches the native bars caught (the +20.7R scoreboard inflation
// over the 244-signal replay). TestU44StrictWalkMirrorsLegacy pins
// the two walks to identical verdicts on identical native bars;
// keep them in lockstep.
func (t *SignalOutcomeTracker) stepStrictFeeNet(sig *TrackedSignal, candle TrackedCandle) bool {
	if sig == nil || sig.StrictOutcome != "" || sig.StopPrice <= 0 || sig.TP1Price <= 0 {
		return false
	}
	if candle.Source != TrackedCandleSourceBackfill {
		return false
	}
	open := candle.T.Add(-time.Minute).Truncate(time.Minute)
	placeMin := sig.SignalTime.Truncate(time.Minute).Add(time.Minute)
	if open.Before(placeMin) {
		return false
	}
	if open.After(sig.SignalTime.Add(t.config.TimeoutDuration)) {
		return t.finishStrictFeeNet(sig)
	}
	long := sig.Direction == string(local.V7DirLong)
	if !sig.StrictAnchored {
		e := candle.Close
		sig.StrictAnchored, sig.StrictEntry = true, e
		switch {
		case (long && e <= sig.StopPrice) || (!long && e >= sig.StopPrice):
			sig.StrictOutcome = store.V7FeeNetDegenerateStop
		case (long && e >= sig.TP1Price) || (!long && e <= sig.TP1Price):
			sig.StrictOutcome = store.V7FeeNetDegenerateTP1
		}
		return true
	}
	hitStop := (long && candle.Low <= sig.StopPrice) || (!long && candle.High >= sig.StopPrice)
	hitTP := (long && candle.High >= sig.TP1Price) || (!long && candle.Low <= sig.TP1Price)
	switch {
	case hitStop:
		r := -1.0
		sig.StrictOutcome, sig.StrictR = store.V7FeeNetStop, &r
	case hitTP:
		r, _ := store.V7FeeNetRRAtTP1(sig.StrictEntry, sig.StopPrice, sig.TP1Price, t.config.FeeNetCostPct)
		sig.StrictOutcome, sig.StrictR = store.V7FeeNetTP1, &r
	default:
		return false
	}
	return true
}

// finishStrictFeeNet mirrors finishFeeNet on the strict fields.
func (t *SignalOutcomeTracker) finishStrictFeeNet(sig *TrackedSignal) bool {
	if sig.StopPrice <= 0 || sig.TP1Price <= 0 {
		return false
	}
	if !sig.StrictAnchored {
		sig.StrictOutcome = store.V7FeeNetNoAnchor
		return true
	}
	r := 0.0
	sig.StrictOutcome, sig.StrictR = store.V7FeeNetNone, &r
	return true
}

// finishStrictFeeNetAtHorizon mirrors finishFeeNetAtHorizon.
func (t *SignalOutcomeTracker) finishStrictFeeNetAtHorizon(sig *TrackedSignal, now time.Time) bool {
	if sig == nil || sig.StrictOutcome != "" || !now.After(sig.SignalTime.Add(t.config.TimeoutDuration)) {
		return false
	}
	return t.finishStrictFeeNet(sig)
}

// MarkTainted flags tracks registered at or after `since` whose
// symbol's decision-cycle market data came from a fallback source.
// Called by the trader after each context build with the U42 stamps
// (market.Data.HasFallbackTimeframe). The flag is sticky and is
// persisted on the next emitted outcome.
func (t *SignalOutcomeTracker) MarkTainted(symbols map[string]bool, since time.Time) {
	if len(symbols) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	mark := func(sig *TrackedSignal) {
		if sig == nil || sig.TaintedForLearning || !symbols[sig.Symbol] {
			return
		}
		if sig.SignalTime.Before(since) {
			return
		}
		sig.TaintedForLearning = true
		sig.taintDirty = true
	}
	for _, sig := range t.activeSignals {
		mark(sig)
	}
	for _, sig := range t.feeNetPending {
		mark(sig)
	}
}

func (t *SignalOutcomeTracker) finalPnLPct(sig *TrackedSignal, exitPrice float64) float64 {
	if sig == nil {
		return 0
	}
	remaining := sig.RemainingRatio
	if remaining <= 0 || remaining > 1 {
		remaining = 1
	}
	return sig.RealizedPnLPct + remaining*t.calcPnLPct(sig, exitPrice)
}

// FinalPnLPctForReport exposes the tracker-consistent blended result for
// validation reporting without duplicating partial-exit arithmetic in callers.
func (t *SignalOutcomeTracker) FinalPnLPctForReport(sig *TrackedSignal) float64 {
	if sig == nil {
		return 0
	}
	price := sig.ExitPrice
	if price <= 0 {
		price = sig.CurrentPrice
	}
	return t.finalPnLPct(sig, price)
}

func (t *SignalOutcomeTracker) shouldEmitActiveOutcome(sig *TrackedSignal, now time.Time) bool {
	if sig == nil {
		return false
	}
	if sig.LastOutcomeAt.IsZero() {
		return true
	}
	interval := t.config.ActiveOutcomeInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	return now.Sub(sig.LastOutcomeAt) >= interval
}

func (t *SignalOutcomeTracker) latestCandle(symbol string) TrackedCandle {
	if t.candleFunc != nil {
		if candle := t.candleFunc(symbol); candle != nil && candle.Close > 0 {
			if candle.T.IsZero() {
				candle.T = time.Now()
			}
			if candle.High <= 0 {
				candle.High = candle.Close
			}
			if candle.Low <= 0 {
				candle.Low = candle.Close
			}
			return *candle
		}
	}
	return TrackedCandle{}
}

func (t *SignalOutcomeTracker) candlesForSignal(sig *TrackedSignal, now time.Time) []TrackedCandle {
	var candles []TrackedCandle
	since := sig.SignalTime
	if !sig.LastCandleAt.IsZero() {
		since = sig.LastCandleAt
	}
	if t.candlesFunc != nil {
		for _, candle := range t.candlesFunc(sig.Symbol, since) {
			if normalized, ok := normalizeTrackedCandle(candle, now); ok {
				candles = append(candles, normalized)
			}
		}
	}
	if t.backfillFunc != nil && shouldBackfillCandles(sig, candles, since) {
		for _, candle := range t.backfillFunc(sig.Symbol, since, now) {
			if normalized, ok := normalizeTrackedCandle(candle, now); ok {
				candles = append(candles, normalized)
			}
		}
	}
	if len(candles) == 0 {
		candle := t.latestCandle(sig.Symbol)
		if normalized, ok := normalizeTrackedCandle(candle, now); ok {
			candles = append(candles, normalized)
		}
	}
	if len(candles) == 0 && t.priceFunc != nil {
		price := t.priceFunc(sig.Symbol)
		if price > 0 {
			candles = append(candles, TrackedCandle{T: now, High: price, Low: price, Close: price})
		}
	}
	sort.Slice(candles, func(i, j int) bool {
		return candles[i].T.Before(candles[j].T)
	})
	return candles
}

func shouldBackfillCandles(sig *TrackedSignal, candles []TrackedCandle, since time.Time) bool {
	if sig == nil {
		return false
	}
	if !sig.LastCandleAt.IsZero() {
		return false
	}
	if len(candles) == 0 {
		return true
	}
	first := candles[0].T
	for _, candle := range candles[1:] {
		if candle.T.Before(first) {
			first = candle.T
		}
	}
	if since.IsZero() {
		since = sig.SignalTime
	}
	return first.After(since.Add(90 * time.Second))
}

func normalizeTrackedCandle(candle TrackedCandle, fallbackTime time.Time) (TrackedCandle, bool) {
	if candle.Close <= 0 {
		return TrackedCandle{}, false
	}
	if candle.T.IsZero() {
		candle.T = fallbackTime
	}
	if candle.High <= 0 {
		candle.High = candle.Close
	}
	if candle.Low <= 0 {
		candle.Low = candle.Close
	}
	if candle.Open <= 0 {
		candle.Open = candle.Close
	}
	return candle, true
}

func (t *SignalOutcomeTracker) appendSnapshot(sig *TrackedSignal, candle TrackedCandle, pnlPct, stopUsed float64) {
	if t.config.SnapshotLimit <= 0 {
		t.config.SnapshotLimit = 480
	}
	if len(sig.Snapshots) >= t.config.SnapshotLimit {
		return
	}
	sig.Snapshots = append(sig.Snapshots, PriceSnapshot{
		T:        candle.T,
		Price:    candle.Close,
		High:     candle.High,
		Low:      candle.Low,
		Volume:   candle.Volume,
		PnLPct:   pnlPct,
		StopUsed: stopUsed,
	})
}

func (t *SignalOutcomeTracker) updateDynamicStop(sig *TrackedSignal, currentPrice float64, now time.Time) float64 {
	stopUsed := sig.StopPrice
	if t.config == nil || !t.config.EnableDynamicStop || t.dynamicStop == nil {
		if sig.DynamicStop > 0 {
			return sig.DynamicStop
		}
		return stopUsed
	}
	isLong := sig.Direction == string(local.V7DirLong)
	maxFavorableDelta := sig.MaxFavorable / 100 * sig.SignalPrice
	if maxFavorableDelta < 0 {
		maxFavorableDelta = 0
	}
	atrPercentile := t.config.ATRPercentile
	if atrPercentile <= 0 {
		atrPercentile = 50
	}
	dyn := t.dynamicStop.CalcDynamicStop(sig.SignalPrice, sig.StopPrice, currentPrice, maxFavorableDelta, now.Sub(sig.SignalTime), atrPercentile, isLong)
	if dyn <= 0 {
		return stopUsed
	}
	if isLong {
		if sig.DynamicStop <= 0 || dyn > sig.DynamicStop {
			sig.DynamicStop = dyn
		}
	} else if sig.DynamicStop <= 0 || dyn < sig.DynamicStop {
		sig.DynamicStop = dyn
	}
	if protected := t.breakevenStop(sig); protected > 0 {
		if isLong {
			if sig.DynamicStop <= 0 || protected > sig.DynamicStop {
				sig.DynamicStop = protected
			}
		} else if sig.DynamicStop <= 0 || protected < sig.DynamicStop {
			sig.DynamicStop = protected
		}
	}
	if sig.DynamicStop > 0 {
		stopUsed = sig.DynamicStop
	}
	return stopUsed
}

func (t *SignalOutcomeTracker) breakevenStop(sig *TrackedSignal) float64 {
	if sig == nil || sig.SignalPrice <= 0 {
		return 0
	}
	threshold := 0.60
	if t.config != nil && t.config.BreakevenMFEThreshold > 0 {
		threshold = t.config.BreakevenMFEThreshold
	}
	if sig.MaxFavorable < threshold {
		return 0
	}
	if hunterV7ContinuationBreakevenEligible(sig) {
		return sig.SignalPrice
	}
	return 0
}

func hunterV7ContinuationBreakevenEligible(sig *TrackedSignal) bool {
	if sig == nil {
		return false
	}
	switch sig.Direction {
	case string(local.V7DirShort):
		switch sig.SetupType {
		case string(local.V7SetupAltLadderShort),
			string(local.V7SetupBreakdownShort),
			string(local.V7SetupRelativeWeaknessShort),
			string(local.V7SetupRangeExpansion):
			return true
		}
	case string(local.V7DirLong):
		switch sig.SetupType {
		case string(local.V7SetupAltLadderLong),
			"displacement_momentum_long",
			"whale_flow_reversal",
			string(local.V7SetupRangeExpansion):
			return true
		}
	}
	return false
}

func (t *SignalOutcomeTracker) updateMissedOpportunityAudit(sig *TrackedSignal, candle TrackedCandle) bool {
	if sig == nil || sig.Tier != "WATCH" || sig.TP0Price <= 0 || sig.MissedOpportunityAudit {
		return false
	}
	touched := false
	switch sig.Direction {
	case string(local.V7DirLong):
		touched = candle.High >= sig.TP0Price
	case string(local.V7DirShort):
		touched = candle.Low <= sig.TP0Price
	}
	if !touched {
		sig.TP0TouchStreak = 0
		return false
	}
	sig.TP0TouchStreak++
	minTouches := 2
	if t.config != nil && t.config.MissedOpportunityMinTouches > 0 {
		minTouches = t.config.MissedOpportunityMinTouches
	}
	if sig.TP0TouchStreak < minTouches {
		return false
	}
	auditAt := candle.T
	sig.MissedOpportunityAudit = true
	sig.MissedOpportunityAt = &auditAt
	sig.MissedOpportunityReason = "watch_mfe_reached_tp0_threshold"
	return true
}

func (t *SignalOutcomeTracker) checkTerminalWithCandle(sig *TrackedSignal, candle TrackedCandle, stopUsed float64) (bool, float64) {
	if sig.Tier == "WATCH" {
		return false, 0
	}
	if v7CandleHasStopAndTarget(sig, candle, stopUsed) {
		sig.Status = TrackedAmbiguousIntrabar
		return true, candle.Close
	}
	if !t.partialTargetTrackingEnabled() {
		return checkTerminalWithCandleLegacyTargets(sig, candle, stopUsed)
	}
	switch sig.Direction {
	case string(local.V7DirLong):
		if stopUsed > 0 && candle.Low <= stopUsed {
			sig.Status = trackedStopStatus(sig, stopUsed)
			return true, stopUsed
		}
		if !sig.TP0Done && sig.TP0Price > 0 && candle.High >= sig.TP0Price {
			if t.recordPartialTarget(sig, 0) {
				if sig.TP1Price > 0 && candle.High >= sig.TP1Price {
					t.recordPartialTarget(sig, 1)
				}
				if sig.TP2Price > 0 && candle.High >= sig.TP2Price {
					t.recordPartialTarget(sig, 2)
				}
				return false, 0
			}
			sig.Status = TrackedWinTP0
			return true, sig.TP0Price
		}
		if !sig.TP1Done && sig.TP1Price > 0 && candle.High >= sig.TP1Price {
			if t.recordPartialTarget(sig, 1) {
				return false, 0
			}
			sig.Status = TrackedWinTP1
			return true, sig.TP1Price
		}
		if !sig.TP2Done && sig.TP2Price > 0 && candle.High >= sig.TP2Price {
			if t.recordPartialTarget(sig, 2) {
				return false, 0
			}
			sig.Status = TrackedWinTP2
			return true, sig.TP2Price
		}
	case string(local.V7DirShort):
		if stopUsed > 0 && candle.High >= stopUsed {
			sig.Status = trackedStopStatus(sig, stopUsed)
			return true, stopUsed
		}
		if !sig.TP0Done && sig.TP0Price > 0 && candle.Low <= sig.TP0Price {
			if t.recordPartialTarget(sig, 0) {
				if sig.TP1Price > 0 && candle.Low <= sig.TP1Price {
					t.recordPartialTarget(sig, 1)
				}
				if sig.TP2Price > 0 && candle.Low <= sig.TP2Price {
					t.recordPartialTarget(sig, 2)
				}
				return false, 0
			}
			sig.Status = TrackedWinTP0
			return true, sig.TP0Price
		}
		if !sig.TP1Done && sig.TP1Price > 0 && candle.Low <= sig.TP1Price {
			if t.recordPartialTarget(sig, 1) {
				return false, 0
			}
			sig.Status = TrackedWinTP1
			return true, sig.TP1Price
		}
		if !sig.TP2Done && sig.TP2Price > 0 && candle.Low <= sig.TP2Price {
			if t.recordPartialTarget(sig, 2) {
				return false, 0
			}
			sig.Status = TrackedWinTP2
			return true, sig.TP2Price
		}
	}
	return false, 0
}

func (t *SignalOutcomeTracker) partialTargetTrackingEnabled() bool {
	return t != nil && t.config != nil && t.config.TrackPartialTargets
}

// checkTerminalWithCandleLegacyTargets preserves the historical all-at-target
// outcome semantics when callers explicitly disable partial target tracking.
func checkTerminalWithCandleLegacyTargets(sig *TrackedSignal, candle TrackedCandle, stopUsed float64) (bool, float64) {
	if sig == nil {
		return false, 0
	}
	switch sig.Direction {
	case string(local.V7DirLong):
		if stopUsed > 0 && candle.Low <= stopUsed {
			sig.Status = trackedStopStatus(sig, stopUsed)
			return true, stopUsed
		}
		if sig.TP2Price > 0 && candle.High >= sig.TP2Price {
			sig.Status = TrackedWinTP2
			return true, sig.TP2Price
		}
		if sig.TP1Price > 0 && candle.High >= sig.TP1Price {
			sig.Status = TrackedWinTP1
			return true, sig.TP1Price
		}
		if sig.TP0Price > 0 && candle.High >= sig.TP0Price {
			sig.Status = TrackedWinTP0
			return true, sig.TP0Price
		}
	case string(local.V7DirShort):
		if stopUsed > 0 && candle.High >= stopUsed {
			sig.Status = trackedStopStatus(sig, stopUsed)
			return true, stopUsed
		}
		if sig.TP2Price > 0 && candle.Low <= sig.TP2Price {
			sig.Status = TrackedWinTP2
			return true, sig.TP2Price
		}
		if sig.TP1Price > 0 && candle.Low <= sig.TP1Price {
			sig.Status = TrackedWinTP1
			return true, sig.TP1Price
		}
		if sig.TP0Price > 0 && candle.Low <= sig.TP0Price {
			sig.Status = TrackedWinTP0
			return true, sig.TP0Price
		}
	}
	return false, 0
}

func v7CandleHasStopAndTarget(sig *TrackedSignal, candle TrackedCandle, stop float64) bool {
	if sig == nil || stop <= 0 {
		return false
	}
	if sig.Direction == string(local.V7DirLong) {
		if candle.Low > stop {
			return false
		}
		return (!sig.TP2Done && sig.TP2Price > 0 && candle.High >= sig.TP2Price) ||
			(!sig.TP1Done && sig.TP1Price > 0 && candle.High >= sig.TP1Price) ||
			(!sig.TP0Done && sig.TP0Price > 0 && candle.High >= sig.TP0Price)
	}
	if sig.Direction == string(local.V7DirShort) {
		if candle.High < stop {
			return false
		}
		return (!sig.TP2Done && sig.TP2Price > 0 && candle.Low <= sig.TP2Price) ||
			(!sig.TP1Done && sig.TP1Price > 0 && candle.Low <= sig.TP1Price) ||
			(!sig.TP0Done && sig.TP0Price > 0 && candle.Low <= sig.TP0Price)
	}
	return false
}

// recordPartialTarget mirrors the live protector's sequential scale-out
// ratios. Ratios are applied to the then-current remaining position, exactly
// as protectionCloseQuantity receives the post-partial exchange quantity.
func (t *SignalOutcomeTracker) recordPartialTarget(sig *TrackedSignal, target int) bool {
	if sig == nil || t.config == nil || !t.config.TrackPartialTargets {
		return false
	}
	price, ratio := 0.0, 0.0
	switch target {
	case 0:
		if sig.TP0Done || sig.TP0Price <= 0 {
			return false
		}
		price, ratio, sig.TP0Done = sig.TP0Price, 0.35, true
	case 1:
		if sig.TP1Done || sig.TP1Price <= 0 {
			return false
		}
		price, ratio, sig.TP1Done = sig.TP1Price, 0.40, true
	case 2:
		if sig.TP2Done || sig.TP2Price <= 0 {
			return false
		}
		price, ratio, sig.TP2Done = sig.TP2Price, 0.50, true
	default:
		return false
	}
	if sig.RemainingRatio <= 0 || sig.RemainingRatio > 1 {
		sig.RemainingRatio = 1
	}
	sig.RealizedPnLPct += sig.RemainingRatio * ratio * t.calcPnLPct(sig, price)
	sig.RemainingRatio *= 1 - ratio
	// Every planned scale-out has a no-loss floor on the remaining runner.
	// DynamicStop only moves toward protection and cannot widen the original SL.
	sig.DynamicStop = sig.SignalPrice
	return true
}

func trackedStopStatus(sig *TrackedSignal, stopPrice float64) TrackedStatus {
	if sig == nil || sig.SignalPrice <= 0 || stopPrice <= 0 {
		return TrackedStop
	}
	switch sig.Direction {
	case string(local.V7DirLong):
		if stopPrice >= sig.SignalPrice {
			return TrackedProtectedStop
		}
	case string(local.V7DirShort):
		if stopPrice <= sig.SignalPrice {
			return TrackedProtectedStop
		}
	}
	return TrackedStop
}

func (t *SignalOutcomeTracker) buildOutcome(sig *TrackedSignal, pnlPct float64) TrackedOutcome {
	exitPrice := sig.ExitPrice
	if exitPrice <= 0 {
		exitPrice = sig.CurrentPrice
	}
	snapshotJSON := ""
	if len(sig.Snapshots) > 0 {
		b, _ := json.Marshal(sig.Snapshots)
		snapshotJSON = string(b)
	}
	return TrackedOutcome{
		RecordID:                sig.RecordID,
		Status:                  sig.Status,
		CurrentPrice:            sig.CurrentPrice,
		ExitPrice:               exitPrice,
		StopUsed:                sig.DynamicStop,
		MaxFavorable:            sig.MaxFavorable,
		MaxAdverse:              sig.MaxAdverse,
		PnLPct:                  pnlPct,
		TP0Done:                 sig.TP0Done,
		TP1Done:                 sig.TP1Done,
		TP2Done:                 sig.TP2Done,
		RemainingRatio:          sig.RemainingRatio,
		RealizedPnLPct:          sig.RealizedPnLPct,
		MissedOpportunityAudit:  sig.MissedOpportunityAudit,
		MissedOpportunityReason: sig.MissedOpportunityReason,
		MissedOpportunityAt:     sig.MissedOpportunityAt,
		SnapshotJSON:            snapshotJSON,
		ExitTime:                sig.ExitTime,
		FeeNetOutcome:           sig.FeeNetOutcome,
		FeeNetR:                 sig.FeeNetR,
		FeeNetEntry:             sig.FeeNetEntry,
		DriftAtEntryPct:         sig.DriftAtEntryPct,
		StrictFeeNetOutcome:     sig.StrictOutcome,
		StrictFeeNetR:           sig.StrictR,
		TaintedForLearning:      sig.TaintedForLearning,
	}
}

// GetActive returns all currently active tracked signals.
func (t *SignalOutcomeTracker) GetActive() []*TrackedSignal {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]*TrackedSignal, 0, len(t.activeSignals))
	for _, sig := range t.activeSignals {
		out = append(out, sig)
	}
	return out
}

// GetByStatus returns all tracked signals (active + completed) matching a status.
func (t *SignalOutcomeTracker) GetByStatus(status TrackedStatus) []*TrackedSignal {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var out []*TrackedSignal
	for _, sig := range t.activeSignals {
		if sig.Status == status {
			out = append(out, sig)
		}
	}
	for _, sig := range t.completed {
		if sig.Status == status {
			out = append(out, sig)
		}
	}
	return out
}

// GetStatsBySetupType computes aggregate win/loss/MFE/MAE per setup type.
func (t *SignalOutcomeTracker) GetStatsBySetupType() map[string]SetupStats {
	t.mu.RLock()
	defer t.mu.RUnlock()

	buckets := make(map[string]*SetupStats)
	all := make([]*TrackedSignal, 0, len(t.activeSignals)+len(t.completed))
	for _, sig := range t.activeSignals {
		all = append(all, sig)
	}
	all = append(all, t.completed...)

	for _, sig := range all {
		if sig.Tier == "WATCH" || sig.isAuditSource() {
			// watch_audit / shadow bucket (U5): never in Total or WinRate.
			st, ok := buckets[sig.SetupType]
			if !ok {
				st = &SetupStats{SetupType: sig.SetupType}
				buckets[sig.SetupType] = st
			}
			st.AuditTracked++
			if sig.MissedOpportunityAudit {
				st.MissedOpportunities++
			}
			continue
		}
		if sig.Status == TrackedActive {
			continue // only count completed
		}
		if sig.Status == TrackedAmbiguousIntrabar {
			continue // do not calibrate setup expectancy from unknown intra-candle path
		}
		st, ok := buckets[sig.SetupType]
		if !ok {
			st = &SetupStats{SetupType: sig.SetupType}
			buckets[sig.SetupType] = st
		}
		st.Total++
		pnl := t.finalPnLPct(sig, sig.ExitPrice)
		switch sig.Status {
		case TrackedWinTP0:
			st.Wins++
			st.TP0Wins++
		case TrackedWinTP1:
			st.Wins++
			st.TP0Wins++
			st.TP1Wins++
		case TrackedWinTP2:
			st.Wins++
			st.TP0Wins++
			st.TP1Wins++
			st.TP2Wins++
		case TrackedProtectedStop:
			st.Wins++
		case TrackedAmbiguousIntrabar:
			// Excluded from wins/losses; OHLC cannot establish which level traded first.
		case TrackedStop:
			st.Losses++
			st.Stops++
		case TrackedTimeout:
			st.Timeouts++
		}
		// With partial-target tracking enabled, target touches do not end the
		// thesis. Count those touches from state instead of relying on the final
		// terminal status (normally PROTECTED_STOP or TIMEOUT for the last runner).
		if sig.TP0Done && sig.Status != TrackedWinTP0 && sig.Status != TrackedWinTP1 && sig.Status != TrackedWinTP2 {
			st.TP0Wins++
		}
		if sig.TP1Done && sig.Status != TrackedWinTP1 && sig.Status != TrackedWinTP2 {
			st.TP1Wins++
		}
		if sig.TP2Done && sig.Status != TrackedWinTP2 {
			st.TP2Wins++
		}
		if sig.FeeNetR != nil {
			st.FeeNetN++
			st.AvgFeeNetR += *sig.FeeNetR
		}
		st.AvgPnL += pnl
		st.AvgMFE += sig.MaxFavorable
		st.AvgMAE += sig.MaxAdverse
		if sig.ExitTime != nil {
			st.AvgDuration += sig.ExitTime.Sub(sig.SignalTime)
		}
	}

	result := make(map[string]SetupStats, len(buckets))
	for k, st := range buckets {
		if st.Total > 0 {
			st.WinRate = float64(st.Wins) / float64(st.Total) * 100
			st.TP0WinRate = float64(st.TP0Wins) / float64(st.Total) * 100
			st.TP1WinRate = float64(st.TP1Wins) / float64(st.Total) * 100
			st.NoSLSurvivalRate = float64(st.Total-st.Stops) / float64(st.Total) * 100
			st.AvgPnL /= float64(st.Total)
			st.AvgMFE /= float64(st.Total)
			st.AvgMAE /= float64(st.Total)
			st.AvgDuration /= time.Duration(st.Total)
		}
		if st.FeeNetN > 0 {
			st.AvgFeeNetR /= float64(st.FeeNetN)
		}
		result[k] = *st
	}
	return result
}

// GetTrackedSignalsJSON returns a JSON string of all active + completed signals
// suitable for API consumption.
func (t *SignalOutcomeTracker) GetTrackedSignalsJSON() string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	all := make([]*TrackedSignal, 0, len(t.activeSignals)+len(t.completed))
	for _, sig := range t.activeSignals {
		all = append(all, sig)
	}
	all = append(all, t.completed...)

	b, _ := json.Marshal(all)
	return string(b)
}

// calcPnLPct computes the PnL percentage for a tracked signal at a given price.
func (t *SignalOutcomeTracker) calcPnLPct(sig *TrackedSignal, price float64) float64 {
	if sig.SignalPrice <= 0 {
		return 0
	}
	switch sig.Direction {
	case string(local.V7DirLong):
		return (price - sig.SignalPrice) / sig.SignalPrice * 100
	case string(local.V7DirShort):
		return (sig.SignalPrice - price) / sig.SignalPrice * 100
	}
	return 0
}

func (t *SignalOutcomeTracker) calcExcursionsPct(sig *TrackedSignal, candle TrackedCandle) (float64, float64) {
	if sig.SignalPrice <= 0 {
		return 0, 0
	}
	high := candle.High
	low := candle.Low
	if high <= 0 {
		high = candle.Close
	}
	if low <= 0 {
		low = candle.Close
	}
	switch sig.Direction {
	case string(local.V7DirLong):
		mfe := (high - sig.SignalPrice) / sig.SignalPrice * 100
		mae := (low - sig.SignalPrice) / sig.SignalPrice * 100
		return mfe, mae
	case string(local.V7DirShort):
		mfe := (sig.SignalPrice - low) / sig.SignalPrice * 100
		mae := (sig.SignalPrice - high) / sig.SignalPrice * 100
		return mfe, mae
	}
	return 0, 0
}
