package store

import (
	"math"
	"sort"
	"time"
)

// U45 — breaker v2: two-speed cell breaker over the strict
// scoreboard (U44). Cells key on (setup_type, direction,
// entry_mode); outcomes are resolved fee-net R with the strict
// verdict preferred and fallback-tainted rows excluded — the same
// population the U34 family stats read (EXECUTABLE/REVIEWABLE,
// epoch cycle floor), grouped by entry mode.
//
// Speeds:
//   - Speed 0 (freeze): two losing episodes whose deciding
//     outcomes land within 90 minutes freeze the cell for 90
//     minutes from the second loss.
//   - Speed 1 (CUSUM): one-sided loss CUSUM over episode R with
//     delta0 = 0.05 and H = 2.20, plus EarlyToxic (first three
//     episodes all near-full stops).
//   - Speed 2 (empirical Bayes): posterior win probability per
//     cell, computed and reported as telemetry only.
//
// Episodes: outcomes in one cell cluster into an episode while
// they land within 4h of the episode's first outcome; the episode
// R is sum(R_i)/sqrt(k) for k clustered outcomes (the finalized
// plan's cluster weight — the M7 replay's cruder first-per-4h
// dedup is superseded by this definition; the CUSUM constants are
// unchanged and frozen).
//
// Recovery after a trip is two-step: the first clean post-trip
// episode moves the cell to "shadow_clean", the second to
// "half_weight", the third consecutive clean episode clears the
// trip. Any losing post-trip episode re-anchors the trip at that
// episode. Both steps still count as impaired while they last.
//
// All constants below are frozen from the M7 replay; do not
// retune in this unit.
const (
	BreakerV2WindowDays     = 90
	breakerV2EpisodeWindow  = 4 * time.Hour
	breakerV2CUSUMDelta0    = 0.05
	breakerV2CUSUMH         = 2.20
	breakerV2EarlyToxicR    = -0.95
	breakerV2EarlyToxicN    = 3
	breakerV2FreezeWindow   = 90 * time.Minute
	breakerV2FreezeLosses   = 2
	breakerV2EBPriorAlpha   = 2.0
	breakerV2EBPriorBeta    = 2.0
	breakerV2RecoveryShadow = "shadow_clean"
	breakerV2RecoveryHalf   = "half_weight"
)

// BreakerV2Outcome is one resolved scored outcome feeding a cell.
type BreakerV2Outcome struct {
	At time.Time
	R  float64
}

// BreakerV2Episode is one deduplicated outcome cluster.
type BreakerV2Episode struct {
	StartAt time.Time
	LastAt  time.Time
	R       float64
	K       int
}

// BreakerV2CellVerdict is the evaluated state of one cell.
type BreakerV2CellVerdict struct {
	SetupType     string
	Direction     string
	EntryMode     string
	Episodes      int
	CUSUM         float64
	Tripped       bool
	TripReason    string // "cusum" | "early_toxic" | ""
	RecoveryStage string // "" | "shadow_clean" | "half_weight"
	Frozen        bool
	FrozenUntil   time.Time
	EBWinProb     float64
}

// ClusterBreakerV2Episodes groups time-ordered outcomes into 4h
// episodes anchored at each episode's first outcome.
func ClusterBreakerV2Episodes(outcomes []BreakerV2Outcome) []BreakerV2Episode {
	sorted := make([]BreakerV2Outcome, len(outcomes))
	copy(sorted, outcomes)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].At.Before(sorted[j].At) })
	var episodes []BreakerV2Episode
	var sum float64
	var k int
	flush := func() {
		if k == 0 {
			return
		}
		episodes[len(episodes)-1].R = sum / math.Sqrt(float64(k))
		episodes[len(episodes)-1].K = k
	}
	for _, o := range sorted {
		if k > 0 && o.At.Sub(episodes[len(episodes)-1].StartAt) >= breakerV2EpisodeWindow {
			flush()
			k = 0
			sum = 0
		}
		if k == 0 {
			episodes = append(episodes, BreakerV2Episode{StartAt: o.At})
		}
		episodes[len(episodes)-1].LastAt = o.At
		sum += o.R
		k++
	}
	flush()
	return episodes
}

// EvaluateBreakerV2Cell runs the frozen breaker math over one
// cell's episode series. Pure: the same series always yields the
// same verdict.
func EvaluateBreakerV2Cell(setupType, direction, entryMode string, episodes []BreakerV2Episode, now time.Time) BreakerV2CellVerdict {
	v := BreakerV2CellVerdict{SetupType: setupType, Direction: direction, EntryMode: entryMode, Episodes: len(episodes)}

	// Empirical-Bayes win probability (telemetry only).
	wins := 0
	for _, ep := range episodes {
		if ep.R > 0 {
			wins++
		}
	}
	v.EBWinProb = (breakerV2EBPriorAlpha + float64(wins)) / (breakerV2EBPriorAlpha + breakerV2EBPriorBeta + float64(len(episodes)))

	// Speed 0: freeze on two losing episodes decided within the
	// freeze window; the freeze runs from the second loss.
	for i := 0; i+breakerV2FreezeLosses-1 < len(episodes); i++ {
		first := episodes[i]
		second := episodes[i+breakerV2FreezeLosses-1]
		if first.R < 0 && second.R < 0 && second.LastAt.Sub(first.LastAt) <= breakerV2FreezeWindow {
			until := second.LastAt.Add(breakerV2FreezeWindow)
			if until.After(v.FrozenUntil) {
				v.FrozenUntil = until
			}
		}
	}
	v.Frozen = !v.FrozenUntil.IsZero() && now.Before(v.FrozenUntil)

	// Speed 1: trip detection. The CUSUM walks the whole series;
	// EarlyToxic is checked on the first three episodes. The trip
	// anchors at the earliest tripping episode of either rule.
	cusumIdx := -1
	s := 0.0
	for i, ep := range episodes {
		s += -ep.R - breakerV2CUSUMDelta0
		if s < 0 {
			s = 0
		}
		if cusumIdx < 0 && s >= breakerV2CUSUMH {
			cusumIdx = i
		}
	}
	v.CUSUM = s
	tripIdx := cusumIdx
	if tripIdx >= 0 {
		v.TripReason = "cusum"
	}
	if len(episodes) >= breakerV2EarlyToxicN {
		toxic := true
		for _, ep := range episodes[:breakerV2EarlyToxicN] {
			if ep.R > breakerV2EarlyToxicR {
				toxic = false
				break
			}
		}
		if toxic && (tripIdx < 0 || breakerV2EarlyToxicN-1 < tripIdx) {
			tripIdx = breakerV2EarlyToxicN - 1
			v.TripReason = "early_toxic"
		}
	}
	// A losing episode after the trip re-anchors it (the recovery
	// clock restarts from the latest loss).
	if tripIdx >= 0 {
		for i := tripIdx + 1; i < len(episodes); i++ {
			if episodes[i].R < 0 {
				tripIdx = i
			}
		}
	}
	if tripIdx < 0 {
		return v
	}
	// Recovery: consecutive clean episodes after the (re-anchored)
	// trip walk the two steps; the third clears the trip.
	clean := 0
	for _, ep := range episodes[tripIdx+1:] {
		if ep.R > 0 {
			clean++
		} else {
			clean = 0
		}
	}
	switch {
	case clean >= 3:
		v.Tripped = false
		v.TripReason = ""
	case clean == 2:
		v.Tripped = true
		v.RecoveryStage = breakerV2RecoveryHalf
	case clean == 1:
		v.Tripped = true
		v.RecoveryStage = breakerV2RecoveryShadow
	default:
		v.Tripped = true
	}
	return v
}

// HunterV7BreakerV2CellVerdicts evaluates every entry-mode cell of
// one family from the strict scoreboard. ok=false means the query
// failed / no store, so callers can fail open like U34 does.
func (s *Store) HunterV7BreakerV2CellVerdicts(setupType, direction string, now time.Time) ([]BreakerV2CellVerdict, bool) {
	if s == nil || s.DB() == nil || setupType == "" || direction == "" {
		return nil, false
	}
	since := now.AddDate(0, 0, -BreakerV2WindowDays)
	rows, err := s.DB().Query(
		`SELECT COALESCE(entry_mode, ''), timestamp, COALESCE(strict_fee_net_r, fee_net_r) FROM hunter_v7_signal_records
		 WHERE setup_type = ? AND direction = ?
		   AND cycle_number >= ?
		   AND timestamp >= ?
		   AND COALESCE(NULLIF(strict_fee_net_outcome, ''), fee_net_outcome) IN (?, ?)
		   AND COALESCE(strict_fee_net_r, fee_net_r) IS NOT NULL
		   AND COALESCE(tainted_for_learning, 0) = 0
		   AND execution_tier IN ('EXECUTABLE', 'REVIEWABLE')
		 ORDER BY timestamp ASC, id ASC`,
		setupType, direction, V7FamilyStatsEpochCycle, since, V7FeeNetTP1, V7FeeNetStop)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	byMode := map[string][]BreakerV2Outcome{}
	var modes []string
	for rows.Next() {
		var mode string
		var ts time.Time
		var r float64
		if err := rows.Scan(&mode, &ts, &r); err != nil {
			return nil, false
		}
		if _, seen := byMode[mode]; !seen {
			modes = append(modes, mode)
		}
		byMode[mode] = append(byMode[mode], BreakerV2Outcome{At: ts, R: r})
	}
	if err := rows.Err(); err != nil {
		return nil, false
	}
	sort.Strings(modes)
	verdicts := make([]BreakerV2CellVerdict, 0, len(modes))
	for _, mode := range modes {
		episodes := ClusterBreakerV2Episodes(byMode[mode])
		verdicts = append(verdicts, EvaluateBreakerV2Cell(setupType, direction, mode, episodes, now))
	}
	return verdicts, true
}
