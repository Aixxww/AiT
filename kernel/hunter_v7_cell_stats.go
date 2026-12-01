package kernel

import "strings"

// ============================================================================
// U28 — cell base rates in the LLM payload
// ============================================================================
// The LLM adjudicates each candidate from the current snapshot alone; it
// has no prior for the idea it is judging (postmortem 2026-12-01: a
// mid-stage alt-ladder long was opened at confidence 78 with no record of
// what that cell historically earns). The trader injects a provider that
// resolves the recorded fee-net track record of the candidate's own cell
// (setup x direction x stage); the payload builder stamps it as
// cell_n / cell_win_rate_pct / cell_avg_fee_net_r. Context only: nothing
// here gates admission, tiering or sizing.

// HunterV7CellStats is one signal cell's recorded fee-net track record.
type HunterV7CellStats struct {
	N          int
	WinRatePct float64
	AvgFeeNetR float64
}

// HunterV7CellStatsProvider resolves the track record for one cell.
// stageCode may be "" when the signal carries no stage refinement.
type HunterV7CellStatsProvider func(setupType, direction, stageCode string) (HunterV7CellStats, bool)

// SetV7CellStatsProvider installs the optional cell-stats provider.
func (e *StrategyEngine) SetV7CellStatsProvider(provider HunterV7CellStatsProvider) {
	if e != nil {
		e.v7CellStatsProvider = provider
	}
}

// hunterV7CellStageCode extracts the stage reason code that refines the
// cell (ladder stage, downshift stage), or "" when the signal has none.
func hunterV7CellStageCode(reasonCodes []string) string {
	for _, code := range reasonCodes {
		if strings.Contains(code, "_stage_") || strings.Contains(code, "_downshift_") {
			return code
		}
	}
	return ""
}

// Payload field accessors (U28): nil stats render as absent fields.
func hunterV7CellN(coin CandidateCoin) int {
	if coin.V7CellStats == nil {
		return 0
	}
	return coin.V7CellStats.N
}

func hunterV7CellWinRatePtr(coin CandidateCoin) *float64 {
	if coin.V7CellStats == nil {
		return nil
	}
	v := coin.V7CellStats.WinRatePct
	return &v
}

func hunterV7CellAvgFeeNetRPtr(coin CandidateCoin) *float64 {
	if coin.V7CellStats == nil {
		return nil
	}
	v := coin.V7CellStats.AvgFeeNetR
	return &v
}

// hunterV7ApplyCellStats stamps the candidate's cell track record from
// the injected provider. No-op without a provider or sample.
func (e *StrategyEngine) hunterV7ApplyCellStats(coin *CandidateCoin) {
	if e == nil || coin == nil || e.v7CellStatsProvider == nil || coin.V7CellStats != nil {
		return
	}
	stats, ok := e.v7CellStatsProvider(coin.V7SetupType, coin.Direction, hunterV7CellStageCode(coin.V7ReasonCodes))
	if !ok {
		return
	}
	coin.V7CellStats = &stats
}
