package store

import (
	"math"
)

// ============================================================================
// U34 — setup-family impairment (demotion) statistics
// ============================================================================
// The funnel's tiering had no feedback from realized outcomes: a setup
// family could fail dozens of times and still be stamped EXECUTABLE at
// full size (postmortem 2026-12-02: alt_ladder_momentum_long scored
// 38 times at ~-0.90R average while its risk score stayed near zero).
// U28 surfaced per-CELL base rates to the LLM as context only; U34 adds a
// coarser, family-level (setup_type x direction) aggregate that DOES feed
// tiering and sizing — deliberately, under its own kill switch
// (v7_family_demotion) and a statistically conservative criterion:
//
//   - sample: the last V7FamilyStatsWindowN scored records of the family
//     (fee_net outcome tp1/stop, assembled tier EXECUTABLE or REVIEWABLE,
//     cycle >= V7FamilyStatsEpochCycle). A count-based window, so a family
//     recovers by producing fresh scored signals, never by calendar time.
//   - impaired iff N >= V7FamilyImpairMinN AND the Wilson 90% upper bound
//     of the win rate is below V7FamilyImpairMaxWilsonUpper AND the mean
//     fee-net R is at most V7FamilyImpairMaxAvgR. The Wilson bound keeps
//     small or merely unlucky samples out: a family with a true 30% win
//     rate needs a long, bad run before its upper bound falls under 35%.
//
// The verdict is computed from the ASSEMBLED tier column on purpose:
// demotion changes only the prompt-final tier, so the statistic can never
// contaminate its own input.

// V7FamilyDemotionConfig is the U34 kill switch and tuning block, carried
// on the Hunter strategy config (v7_family_demotion).
type V7FamilyDemotionConfig struct {
	// Enabled gates the whole mechanism. nil (unset) = enabled: the
	// mechanism ships on; set false to disable without a deploy.
	Enabled *bool `json:"enabled,omitempty"`
}

// EffectiveV7FamilyDemotion resolves the config with defaults applied.
func EffectiveV7FamilyDemotion(c *V7FamilyDemotionConfig) V7FamilyDemotionConfig {
	out := V7FamilyDemotionConfig{}
	if c != nil {
		out = *c
	}
	if out.Enabled == nil {
		enabled := true
		out.Enabled = &enabled
	}
	return out
}

// Family impairment statistic constants (U34).
const (
	// V7FamilyStatsWindowN is the number of most-recent scored records
	// per family the verdict is computed from.
	V7FamilyStatsWindowN = 30
	// V7FamilyStatsEpochCycle is the first cycle whose records count:
	// the fee-net tracker epoch the 2026-12 audits are based on.
	V7FamilyStatsEpochCycle = 140
	// V7FamilyImpairMinN is the minimum scored sample before a family
	// can be judged impaired.
	V7FamilyImpairMinN = 15
	// V7FamilyImpairWilsonZ is the z-value of the Wilson bound (90%).
	V7FamilyImpairWilsonZ = 1.2816
	// V7FamilyImpairMaxWilsonUpper caps the Wilson upper bound of the
	// win rate for an impaired verdict.
	V7FamilyImpairMaxWilsonUpper = 0.35
	// V7FamilyImpairMaxAvgR caps the mean fee-net R for an impaired
	// verdict.
	V7FamilyImpairMaxAvgR = -0.50
)

// V7FamilyOutcomeStats is one family's recent fee-net track record.
type V7FamilyOutcomeStats struct {
	N          int
	Wins       int
	AvgFeeNetR float64
}

// WilsonUpperBound returns the upper bound of the Wilson score interval
// for a binomial proportion at the given z. n <= 0 yields 1.
func WilsonUpperBound(wins, n int, z float64) float64 {
	if n <= 0 {
		return 1
	}
	p := float64(wins) / float64(n)
	z2 := z * z
	denom := 1 + z2/float64(n)
	centre := p + z2/(2*float64(n))
	margin := z * math.Sqrt(p*(1-p)/float64(n)+z2/(4*float64(n)*float64(n)))
	return (centre + margin) / denom
}

// V7FamilyImpaired applies the U34 impairment criterion to a family's
// recent track record.
func V7FamilyImpaired(stats V7FamilyOutcomeStats) bool {
	if stats.N < V7FamilyImpairMinN {
		return false
	}
	if WilsonUpperBound(stats.Wins, stats.N, V7FamilyImpairWilsonZ) >= V7FamilyImpairMaxWilsonUpper {
		return false
	}
	return stats.AvgFeeNetR <= V7FamilyImpairMaxAvgR
}

// HunterV7FamilyOutcomeStats aggregates the family's most recent scored
// fee-net outcomes (see the U34 header for the sample definition).
// ok=false is reserved for query failure / no store, so callers can tell
// "no verdict" apart from "family is fine" (N=0, ok=true).
func (s *Store) HunterV7FamilyOutcomeStats(setupType, direction string) (V7FamilyOutcomeStats, bool) {
	if s == nil || s.DB() == nil || setupType == "" || direction == "" {
		return V7FamilyOutcomeStats{}, false
	}
	// U44: strict verdict wins where present (an unresolved strict
	// walk — empty outcome — must not shadow a resolved legacy one);
	// fallback-tainted rows never feed family learning.
	rows, err := s.DB().Query(
		`SELECT COALESCE(NULLIF(strict_fee_net_outcome, ''), fee_net_outcome), COALESCE(strict_fee_net_r, fee_net_r) FROM hunter_v7_signal_records
		 WHERE setup_type = ? AND direction = ?
		   AND cycle_number >= ?
		   AND COALESCE(NULLIF(strict_fee_net_outcome, ''), fee_net_outcome) IN (?, ?)
		   AND COALESCE(strict_fee_net_r, fee_net_r) IS NOT NULL
		   AND COALESCE(tainted_for_learning, 0) = 0
		   AND execution_tier IN ('EXECUTABLE', 'REVIEWABLE')
		 ORDER BY cycle_number DESC, id DESC
		 LIMIT ?`,
		setupType, direction, V7FamilyStatsEpochCycle, V7FeeNetTP1, V7FeeNetStop, V7FamilyStatsWindowN)
	if err != nil {
		return V7FamilyOutcomeStats{}, false
	}
	defer rows.Close()
	var stats V7FamilyOutcomeStats
	var sumR float64
	for rows.Next() {
		var outcome string
		var feeNetR float64
		if err := rows.Scan(&outcome, &feeNetR); err != nil {
			return V7FamilyOutcomeStats{}, false
		}
		stats.N++
		if outcome == V7FeeNetTP1 {
			stats.Wins++
		}
		sumR += feeNetR
	}
	if err := rows.Err(); err != nil {
		return V7FamilyOutcomeStats{}, false
	}
	if stats.N > 0 {
		stats.AvgFeeNetR = sumR / float64(stats.N)
	}
	return stats, true
}
