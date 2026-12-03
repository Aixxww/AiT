package store

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gorm.io/gorm"
)

// U52 — Live-Shadow ledger and the Q5 graduation evaluator.
//
// Under the U47 LIVE_SHADOW scope the full decision chain runs
// (router, LLM, U48 caps, U50 contract, sizing) but the order
// dispatch is replaced by a shadow fill recorded here. A shadow
// RUN is one frozen-configuration window: the operator starts a
// new run after any config change, and Q5 evaluates exactly one
// run. Zero real money ever moves.

// HunterV7ShadowRun opens a Q5 evaluation window.
type HunterV7ShadowRun struct {
	ID        int64     `gorm:"primaryKey" json:"id"`
	StartedAt time.Time `gorm:"index" json:"started_at"`
	Note      string    `json:"note,omitempty"`
}

func (HunterV7ShadowRun) TableName() string { return "hunter_v7_shadow_runs" }

// HunterV7ShadowTrade is one simulated fill plus its ladder
// outcome once the walker closes it.
type HunterV7ShadowTrade struct {
	ID          int64     `gorm:"primaryKey" json:"id"`
	RunID       int64     `gorm:"index" json:"run_id"`
	Symbol      string    `gorm:"index" json:"symbol"`
	Direction   string    `json:"direction"` // LONG / SHORT
	SetupType   string    `json:"setup_type"`
	EntryMode   string    `json:"entry_mode"`
	EntryPrice  float64   `json:"entry_price"`
	EntryAt     time.Time `gorm:"index" json:"entry_at"`
	StopPrice   float64   `json:"stop_price"`
	TP1Price    float64   `json:"tp1_price"`
	StopDistPct float64   `json:"stop_dist_pct"`       // d: |entry-stop|/entry
	Status      string    `gorm:"index" json:"status"` // open / closed
	ExitPrice   float64   `json:"exit_price,omitempty"`
	ExitAt      time.Time `json:"exit_at,omitempty"`
	RealizedR   float64   `json:"realized_r,omitempty"` // fee-net ladder R
	TP0Hit      bool      `json:"tp0_hit,omitempty"`
	TP1Hit      bool      `json:"tp1_hit,omitempty"`
	FullStop    bool      `json:"full_stop,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (HunterV7ShadowTrade) TableName() string { return "hunter_v7_shadow_trades" }

// HunterV7ShadowStore persists shadow runs and trades.
type HunterV7ShadowStore struct {
	db *gorm.DB
}

func NewHunterV7ShadowStore(db *gorm.DB) *HunterV7ShadowStore {
	return &HunterV7ShadowStore{db: db}
}

func (s *HunterV7ShadowStore) initTables() error {
	return s.db.AutoMigrate(&HunterV7ShadowRun{}, &HunterV7ShadowTrade{})
}

// StartRun opens a new evaluation window.
func (s *HunterV7ShadowStore) StartRun(note string, at time.Time) (*HunterV7ShadowRun, error) {
	run := &HunterV7ShadowRun{StartedAt: at, Note: note}
	if err := s.db.Create(run).Error; err != nil {
		return nil, err
	}
	return run, nil
}

// CurrentRun returns the most recent run, creating the first
// one on demand.
func (s *HunterV7ShadowStore) CurrentRun(at time.Time) (*HunterV7ShadowRun, error) {
	var run HunterV7ShadowRun
	err := s.db.Order("id DESC").First(&run).Error
	if err == gorm.ErrRecordNotFound {
		return s.StartRun("auto-created on first shadow fill", at)
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// CreateTrade records a shadow fill.
func (s *HunterV7ShadowStore) CreateTrade(t *HunterV7ShadowTrade) error {
	return s.db.Create(t).Error
}

// OpenTrades lists a run's open trades.
func (s *HunterV7ShadowStore) OpenTrades(runID int64) ([]HunterV7ShadowTrade, error) {
	var out []HunterV7ShadowTrade
	err := s.db.Where("run_id = ? AND status = ?", runID, "open").Order("entry_at ASC").Find(&out).Error
	return out, err
}

// CloseTrade writes the walker's outcome.
func (s *HunterV7ShadowStore) CloseTrade(id int64, exitPrice float64, exitAt time.Time, realizedR float64, tp0, tp1, fullStop bool) error {
	return s.db.Model(&HunterV7ShadowTrade{}).Where("id = ? AND status = ?", id, "open").Updates(map[string]interface{}{
		"status": "closed", "exit_price": exitPrice, "exit_at": exitAt,
		"realized_r": realizedR, "tp0_hit": tp0, "tp1_hit": tp1, "full_stop": fullStop,
	}).Error
}

// TradesForRun lists all trades of a run (any status).
func (s *HunterV7ShadowStore) TradesForRun(runID int64) ([]HunterV7ShadowTrade, error) {
	var out []HunterV7ShadowTrade
	err := s.db.Where("run_id = ?", runID).Order("entry_at ASC").Find(&out).Error
	return out, err
}

// RunByID loads one run.
func (s *HunterV7ShadowStore) RunByID(id int64) (*HunterV7ShadowRun, error) {
	var run HunterV7ShadowRun
	if err := s.db.First(&run, id).Error; err != nil {
		return nil, err
	}
	return &run, nil
}

// WindowRegimes returns the distinct market regimes on signal
// records since the run started (Q5 coverage evidence).
func (s *HunterV7ShadowStore) WindowRegimes(since time.Time) (map[string]bool, error) {
	var regimes []string
	err := s.db.Model(&HunterV7SignalRecord{}).
		Where("timestamp >= ? AND market_regime <> ''", since).
		Distinct("market_regime").Pluck("market_regime", &regimes).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(regimes))
	for _, r := range regimes {
		out[r] = true
	}
	return out, nil
}

// WindowEvidence returns the window's reject_snapwide share
// among frozen contract dispositions (-1 when none were frozen)
// and the strict OD-2 mean R over untainted tracked signals.
func (s *HunterV7ShadowStore) WindowEvidence(since time.Time) (snapwideShare float64, od2Mean float64, od2OK bool, err error) {
	var total, snap int64
	base := s.db.Model(&HunterV7SignalRecord{}).Where("timestamp >= ? AND contract_disposition <> ''", since)
	if err = base.Count(&total).Error; err != nil {
		return -1, 0, false, err
	}
	if total == 0 {
		snapwideShare = -1
	} else {
		if err = s.db.Model(&HunterV7SignalRecord{}).
			Where("timestamp >= ? AND contract_disposition = ?", since, "reject_snapwide").
			Count(&snap).Error; err != nil {
			return -1, 0, false, err
		}
		snapwideShare = float64(snap) / float64(total)
	}
	var avg *float64
	row := s.db.Model(&HunterV7SignalRecord{}).
		Where("timestamp >= ? AND strict_fee_net_r IS NOT NULL AND tainted_for_learning = ?", since, false).
		Select("AVG(strict_fee_net_r)")
	if err = row.Scan(&avg).Error; err != nil {
		return snapwideShare, 0, false, err
	}
	if avg != nil {
		return snapwideShare, *avg, true, nil
	}
	return snapwideShare, 0, false, nil
}

// ----------------------------------------------------------------
// Q5 evaluator (pure). Gates per the final plan / audit synthesis:
// >= 14 days, >= 3 regimes, >= 80 deduplicated episodes, >= 20
// symbols, episode net mean >= +0.10R with LCB90 > +0.02R, OD-2
// mean > 0, PF >= 1.25, TP0 >= 48%, TP1 >= 28%, full stops
// <= 45%, shadow drawdown <= 12R, reject_snapwide share < 20%,
// BH FDR q <= 0.10 across cells. Missing evidence fails closed.
// ----------------------------------------------------------------

// Q5 frozen thresholds.
const (
	Q5MinDays          = 14.0
	Q5MinRegimes       = 3
	Q5MinEpisodes      = 80
	Q5MinSymbols       = 20
	Q5MinMeanR         = 0.10
	Q5MinLCB90         = 0.02
	Q5MinPF            = 1.25
	Q5MinTP0Rate       = 0.48
	Q5MinTP1Rate       = 0.28
	Q5MaxFullStopRate  = 0.45
	Q5MaxDrawdownR     = 12.0
	Q5MaxSnapwideShare = 0.20
	Q5FDRQ             = 0.10
)

// Q5Input carries everything the evaluator needs; the caller
// (cmd/q5eval, tests) assembles it from the DB.
type Q5Input struct {
	RunStartedAt  time.Time
	Now           time.Time
	ClosedTrades  []HunterV7ShadowTrade
	Regimes       map[string]bool // regimes observed in the window
	SnapwideShare float64         // reject_snapwide / all frozen dispositions; -1 = none frozen
	OD2MeanR      float64         // strict OD-2 mean over the window's signals
	OD2Available  bool
}

// Q5Gate is one gate's verdict with its measured value.
type Q5Gate struct {
	Name  string `json:"name"`
	Pass  bool   `json:"pass"`
	Value string `json:"value"`
}

// Q5Report is the full evaluation.
type Q5Report struct {
	Pass        bool     `json:"pass"`
	Gates       []Q5Gate `json:"gates"`
	Trades      int      `json:"trades"`
	Episodes    int      `json:"episodes"`
	Symbols     int      `json:"symbols"`
	MeanR       float64  `json:"mean_r"`
	LCB90       float64  `json:"lcb90"`
	PF          float64  `json:"pf"`
	MaxDrawdown float64  `json:"max_drawdown_r"`
	TP0Rate     float64  `json:"tp0_rate"`
	TP1Rate     float64  `json:"tp1_rate"`
	StopRate    float64  `json:"full_stop_rate"`
}

// q5Episodes dedups trades into episodes per cell using the
// U45 clustering rule (4h gap, R = sum/sqrt(k)).
func q5Episodes(trades []HunterV7ShadowTrade) []BreakerV2Episode {
	byCell := make(map[string][]BreakerV2Outcome)
	for _, t := range trades {
		cell := t.SetupType + "|" + t.Direction + "|" + t.EntryMode
		byCell[cell] = append(byCell[cell], BreakerV2Outcome{At: t.EntryAt, R: t.RealizedR})
	}
	var out []BreakerV2Episode
	for _, outcomes := range byCell {
		out = append(out, ClusterBreakerV2Episodes(outcomes)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartAt.Before(out[j].StartAt) })
	return out
}

func q5MeanSD(xs []float64) (mean, sd float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	for _, x := range xs {
		mean += x
	}
	mean /= float64(len(xs))
	if len(xs) < 2 {
		return mean, 0
	}
	var ss float64
	for _, x := range xs {
		ss += (x - mean) * (x - mean)
	}
	return mean, math.Sqrt(ss / float64(len(xs)-1))
}

func q5Phi(z float64) float64 { return 0.5 * (1 + math.Erf(z/math.Sqrt2)) }

// EvaluateQ5 runs every gate over one run's evidence.
func EvaluateQ5(in Q5Input) Q5Report {
	rep := Q5Report{Trades: len(in.ClosedTrades)}
	gate := func(name string, pass bool, value string) {
		rep.Gates = append(rep.Gates, Q5Gate{Name: name, Pass: pass, Value: value})
	}

	days := in.Now.Sub(in.RunStartedAt).Hours() / 24
	gate("window_days>=14", days >= Q5MinDays, fmt.Sprintf("%.1f", days))
	gate("regimes>=3", len(in.Regimes) >= Q5MinRegimes, fmt.Sprintf("%d", len(in.Regimes)))

	episodes := q5Episodes(in.ClosedTrades)
	rep.Episodes = len(episodes)
	gate("episodes>=80", len(episodes) >= Q5MinEpisodes, fmt.Sprintf("%d", len(episodes)))

	symbols := make(map[string]bool)
	for _, t := range in.ClosedTrades {
		symbols[t.Symbol] = true
	}
	rep.Symbols = len(symbols)
	gate("symbols>=20", len(symbols) >= Q5MinSymbols, fmt.Sprintf("%d", len(symbols)))

	rs := make([]float64, len(episodes))
	for i, e := range episodes {
		rs[i] = e.R
	}
	mean, sd := q5MeanSD(rs)
	rep.MeanR = mean
	if len(rs) > 0 && sd > 0 {
		rep.LCB90 = mean - 1.2816*sd/math.Sqrt(float64(len(rs)))
	} else {
		rep.LCB90 = mean
	}
	gate("mean_r>=+0.10", mean >= Q5MinMeanR, fmt.Sprintf("%.4f", mean))
	gate("lcb90>+0.02", rep.LCB90 > Q5MinLCB90, fmt.Sprintf("%.4f", rep.LCB90))
	gate("od2_mean>0", in.OD2Available && in.OD2MeanR > 0, fmt.Sprintf("%.4f", in.OD2MeanR))

	var pos, neg float64
	for _, r := range rs {
		if r > 0 {
			pos += r
		} else {
			neg -= r
		}
	}
	if neg > 0 {
		rep.PF = pos / neg
	} else if pos > 0 {
		rep.PF = math.Inf(1)
	}
	gate("pf>=1.25", rep.PF >= Q5MinPF, fmt.Sprintf("%.4f", rep.PF))

	// Drawdown over the episode equity curve (time order).
	equity, peak := 0.0, 0.0
	for _, r := range rs {
		equity += r
		if equity > peak {
			peak = equity
		}
		if peak-equity > rep.MaxDrawdown {
			rep.MaxDrawdown = peak - equity
		}
	}
	gate("drawdown<=12R", rep.MaxDrawdown <= Q5MaxDrawdownR, fmt.Sprintf("%.4f", rep.MaxDrawdown))

	if len(in.ClosedTrades) > 0 {
		var tp0, tp1, stops int
		for _, t := range in.ClosedTrades {
			if t.TP0Hit {
				tp0++
			}
			if t.TP1Hit {
				tp1++
			}
			if t.FullStop {
				stops++
			}
		}
		n := float64(len(in.ClosedTrades))
		rep.TP0Rate = float64(tp0) / n
		rep.TP1Rate = float64(tp1) / n
		rep.StopRate = float64(stops) / n
	}
	gate("tp0>=48%", rep.TP0Rate >= Q5MinTP0Rate, fmt.Sprintf("%.4f", rep.TP0Rate))
	gate("tp1>=28%", rep.TP1Rate >= Q5MinTP1Rate, fmt.Sprintf("%.4f", rep.TP1Rate))
	gate("full_stop<=45%", rep.StopRate <= Q5MaxFullStopRate && len(in.ClosedTrades) > 0, fmt.Sprintf("%.4f", rep.StopRate))
	gate("snapwide<20%", in.SnapwideShare >= 0 && in.SnapwideShare < Q5MaxSnapwideShare, fmt.Sprintf("%.4f", in.SnapwideShare))

	// BH FDR across cells (one-sided, positive mean required).
	gate("bh_fdr_q<=0.10", q5BHSignificant(in.ClosedTrades), "")

	rep.Pass = true
	for _, g := range rep.Gates {
		if !g.Pass {
			rep.Pass = false
			break
		}
	}
	return rep
}

// q5BHSignificant applies Benjamini-Hochberg at q=Q5FDRQ to
// per-cell episode-mean p-values and reports whether at least
// one positive-mean cell survives.
func q5BHSignificant(trades []HunterV7ShadowTrade) bool {
	byCell := make(map[string][]HunterV7ShadowTrade)
	for _, t := range trades {
		cell := t.SetupType + "|" + t.Direction + "|" + t.EntryMode
		byCell[cell] = append(byCell[cell], t)
	}
	type cellP struct {
		p    float64
		mean float64
	}
	var cells []cellP
	for _, ts := range byCell {
		eps := q5Episodes(ts)
		if len(eps) < 5 {
			continue
		}
		rs := make([]float64, len(eps))
		for i, e := range eps {
			rs[i] = e.R
		}
		mean, sd := q5MeanSD(rs)
		p := 1.0
		if sd > 0 {
			p = 1 - q5Phi(mean/(sd/math.Sqrt(float64(len(rs)))))
		} else if mean > 0 {
			p = 0
		}
		cells = append(cells, cellP{p: p, mean: mean})
	}
	if len(cells) == 0 {
		return false
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].p < cells[j].p })
	m := float64(len(cells))
	for k := len(cells); k >= 1; k-- {
		if cells[k-1].p <= float64(k)/m*Q5FDRQ {
			// Largest rejected index k: any rejected cell with a
			// positive mean satisfies the gate.
			for i := 0; i < k; i++ {
				if cells[i].mean > 0 {
					return true
				}
			}
			return false
		}
	}
	return false
}
