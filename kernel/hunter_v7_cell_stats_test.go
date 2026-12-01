package kernel

import (
	"encoding/json"
	"strings"
	"testing"
)

// U28: stage extraction, provider stamping, and payload rendering of the
// cell base-rate fields.
func TestU28CellStats(t *testing.T) {
	if got := hunterV7CellStageCode([]string{"alt_ladder_momentum_long", "alt_ladder_stage_mid", "shape_clean_momentum"}); got != "alt_ladder_stage_mid" {
		t.Fatalf("stage code = %q, want alt_ladder_stage_mid", got)
	}
	if got := hunterV7CellStageCode([]string{"btc_lead_downshift_mid"}); got != "btc_lead_downshift_mid" {
		t.Fatalf("downshift code = %q, want btc_lead_downshift_mid", got)
	}
	if got := hunterV7CellStageCode([]string{"shape_clean_momentum"}); got != "" {
		t.Fatalf("stage code = %q, want empty", got)
	}

	e := &StrategyEngine{}
	e.SetV7CellStatsProvider(func(setupType, direction, stageCode string) (HunterV7CellStats, bool) {
		if setupType == "alt_ladder_momentum_long" && direction == "LONG" && stageCode == "alt_ladder_stage_mid" {
			return HunterV7CellStats{N: 42, WinRatePct: 38.1, AvgFeeNetR: -0.21}, true
		}
		return HunterV7CellStats{}, false
	})
	coin := CandidateCoin{
		Symbol:        "USELESSUSDT",
		Direction:     "LONG",
		V7SetupType:   "alt_ladder_momentum_long",
		V7ReasonCodes: []string{"alt_ladder_stage_mid"},
	}
	e.hunterV7ApplyCellStats(&coin)
	if coin.V7CellStats == nil || coin.V7CellStats.N != 42 {
		t.Fatalf("cell stats not stamped: %+v", coin.V7CellStats)
	}

	payload := buildHunterV7PromptPayload(coin)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	for _, want := range []string{`"cell_n":42`, `"cell_win_rate_pct":38.1`, `"cell_avg_fee_net_r":-0.21`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("payload missing %s: %s", want, raw)
		}
	}

	// No provider sample -> fields stay absent.
	plain := CandidateCoin{Symbol: "XUSDT", Direction: "LONG", V7SetupType: "other_setup"}
	e.hunterV7ApplyCellStats(&plain)
	if plain.V7CellStats != nil {
		t.Fatalf("unexpected stats for unsampled cell")
	}
	raw, err = json.Marshal(buildHunterV7PromptPayload(plain))
	if err != nil {
		t.Fatalf("marshal plain payload: %v", err)
	}
	if strings.Contains(string(raw), "cell_n") {
		t.Fatalf("unsampled payload must omit cell fields: %s", raw)
	}
}
