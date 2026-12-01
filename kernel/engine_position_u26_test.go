package kernel

import (
	"strings"
	"testing"

	"github.com/Aixxww/AiT/store"
)

// U26: the three position-management actions validate on their own
// parameters; side/level correctness against a live position is an
// execution-time concern.
func TestU26PositionActionValidation(t *testing.T) {
	prices := map[string]float64{"AAAUSDT": 100}
	call := func(d *Decision) error {
		return validateDecision(d, 1000, 20, 20, 10, 10, nil, prices, FixedDecisionRRFloor(1.2), 0, store.DefaultV7FeeNetCostPct)
	}

	if err := call(&Decision{Symbol: "AAAUSDT", Action: "update_stop_loss", StopLoss: 95}); err != nil {
		t.Fatalf("update_stop_loss with stop: %v", err)
	}
	if err := call(&Decision{Symbol: "AAAUSDT", Action: "update_stop_loss"}); err == nil || !strings.Contains(err.Error(), "stop_loss") {
		t.Fatalf("update_stop_loss without stop: err=%v", err)
	}
	if err := call(&Decision{Symbol: "AAAUSDT", Action: "update_take_profit", TakeProfit: 110}); err != nil {
		t.Fatalf("update_take_profit with tp: %v", err)
	}
	if err := call(&Decision{Symbol: "AAAUSDT", Action: "update_take_profit"}); err == nil || !strings.Contains(err.Error(), "take_profit") {
		t.Fatalf("update_take_profit without tp: err=%v", err)
	}
	if err := call(&Decision{Symbol: "AAAUSDT", Action: "partial_close", CloseRatio: 0.4}); err != nil {
		t.Fatalf("partial_close 0.4: %v", err)
	}
	for _, bad := range []float64{0, -0.2, 1, 1.5} {
		if err := call(&Decision{Symbol: "AAAUSDT", Action: "partial_close", CloseRatio: bad}); err == nil || !strings.Contains(err.Error(), "close_ratio") {
			t.Fatalf("partial_close ratio %v: err=%v", bad, err)
		}
	}
}
