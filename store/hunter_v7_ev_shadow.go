package store

import "time"

// U46 — Ŝ: the M5 replay's walk-forward cell success prior with
// eta = 5 strong shrinkage (frozen). S = (w + eta*m) / (n + eta)
// per (setup_type, direction) cell, where w/n are the cell's
// resolved outcomes strictly before `at` and m is the global
// success rate before `at`. Success = OD-2 tp1 verdict, read off
// the strict scoreboard (U44: strict preferred, tainted excluded,
// same tier population as the family stats).
//
// M5's verdict stands: Brier improves with shrinkage (0.1689 at
// eta=5) but discrimination is near zero — Ŝ is a coarse prior,
// telemetry only until multi-regime calibration exists. Nothing
// may gate on it.

const SHatEta = 5.0

// HunterV7CellSHat returns the shrunken success prior for one cell
// as of `at`, plus the cell's sample size. ok=false on query
// failure or when no global history exists yet.
func (s *Store) HunterV7CellSHat(setupType, direction string, at time.Time) (float64, int, bool) {
	if s == nil || s.DB() == nil || setupType == "" || direction == "" {
		return 0, 0, false
	}
	count := func(where string, args ...interface{}) (wins, n int, err error) {
		row := s.DB().QueryRow(
			`SELECT COALESCE(SUM(CASE WHEN COALESCE(NULLIF(strict_fee_net_outcome, ''), fee_net_outcome) = ? THEN 1 ELSE 0 END), 0), COUNT(*) FROM hunter_v7_signal_records
			 WHERE cycle_number >= ?
			   AND timestamp < ?
			   AND COALESCE(NULLIF(strict_fee_net_outcome, ''), fee_net_outcome) IN (?, ?)
			   AND COALESCE(tainted_for_learning, 0) = 0
			   AND execution_tier IN ('EXECUTABLE', 'REVIEWABLE')`+where,
			append([]interface{}{V7FeeNetTP1, V7FamilyStatsEpochCycle, at, V7FeeNetTP1, V7FeeNetStop}, args...)...)
		err = row.Scan(&wins, &n)
		return wins, n, err
	}
	gw, gn, err := count("")
	if err != nil || gn == 0 {
		return 0, 0, false
	}
	cw, cn, err := count(" AND setup_type = ? AND direction = ?", setupType, direction)
	if err != nil {
		return 0, 0, false
	}
	m := float64(gw) / float64(gn)
	sHat := (float64(cw) + SHatEta*m) / (float64(cn) + SHatEta)
	return sHat, cn, true
}
