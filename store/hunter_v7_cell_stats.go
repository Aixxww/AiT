package store

import (
	"database/sql"
	"time"
)

// ============================================================================
// U28 — per-cell base rates for the LLM payload
// ============================================================================
// The recorded fee-net track record of one Hunter v7 signal cell (setup x
// direction, optionally refined by a stage reason code), computed from
// hunter_v7_signal_records. U12 built the cell tables for dashboards and
// calibration under the rule that nothing there feeds admission, tiering
// or sizing; that boundary stands. U28 only surfaces the aggregate to the
// LLM as base-rate context for its own adjudication (postmortem
// 2026-12-01: the LLM opened a mid-stage alt-ladder long with no idea what
// that cell's recorded expectancy was).

// V7CellOutcomeStats is one cell's fee-net track record.
type V7CellOutcomeStats struct {
	N          int
	WinRatePct float64
	AvgFeeNetR float64
}

// V7CellOutcomeStatsMinSamples is the smallest sample reported to the
// LLM; below it the cell is treated as unproven instead of quoting noise.
const V7CellOutcomeStatsMinSamples = 10

// V7CellOutcomeStatsWindowDays is the lookback window for the track
// record.
const V7CellOutcomeStatsWindowDays = 90

// HunterV7CellOutcomeStats aggregates the fee-net outcomes of one cell
// over the trailing window. stageCode ("" = no refinement) matches
// against the JSON reason_codes list. Returns ok=false when the sample
// is too small or the query fails.
func (s *Store) HunterV7CellOutcomeStats(setupType, direction, stageCode string, now time.Time) (V7CellOutcomeStats, bool) {
	if s == nil || s.DB() == nil || setupType == "" || direction == "" {
		return V7CellOutcomeStats{}, false
	}
	cutoff := now.AddDate(0, 0, -V7CellOutcomeStatsWindowDays).Unix()
	// U44: the scoreboard is strict — prefer the native-bar walk,
	// fall back to the legacy walk only where strict has no verdict,
	// and never learn from fallback-tainted rows.
	query := `SELECT COUNT(*), AVG(CASE WHEN COALESCE(strict_fee_net_r, fee_net_r) > 0 THEN 100.0 ELSE 0.0 END), AVG(COALESCE(strict_fee_net_r, fee_net_r))
		FROM hunter_v7_signal_records
		WHERE setup_type = ? AND direction = ? AND COALESCE(strict_fee_net_r, fee_net_r) IS NOT NULL AND COALESCE(tainted_for_learning, 0) = 0 AND unixepoch(timestamp) >= ?`
	args := []interface{}{setupType, direction, cutoff}
	if stageCode != "" {
		query += ` AND reason_codes LIKE ?`
		args = append(args, "%\""+stageCode+"\"%")
	}
	var n int
	var winRatePct, avgFeeNetR sql.NullFloat64
	if err := s.DB().QueryRow(query, args...).Scan(&n, &winRatePct, &avgFeeNetR); err != nil {
		return V7CellOutcomeStats{}, false
	}
	if n < V7CellOutcomeStatsMinSamples || !winRatePct.Valid || !avgFeeNetR.Valid {
		return V7CellOutcomeStats{}, false
	}
	return V7CellOutcomeStats{N: n, WinRatePct: winRatePct.Float64, AvgFeeNetR: avgFeeNetR.Float64}, true
}
