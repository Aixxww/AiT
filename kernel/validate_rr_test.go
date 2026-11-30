package kernel

// Unit tests for P0-2a: RR validation must use the real entry price.
// The legacy formula (SL + 0.2*(TP-SL)) always yields exactly 4.0, making the
// RR>=3.0 gate dead code. These tests pin the fixed behavior.
// U22 (fix): the compared ratio is fee-net (default cost); gross values
// are kept in the comments.
import (
	"testing"

	"github.com/Aixxww/AiT/store"
)

func TestValidateDecisionRRUsesRealPrice(t *testing.T) {
	mk := func(sl, tp float64) *Decision {
		return &Decision{
			Symbol:          "BTCUSDT",
			Action:          "open_long",
			Leverage:        10,
			PositionSizeUSD: 100,
			StopLoss:        sl,
			TakeProfit:      tp,
			Confidence:      80,
			Reasoning:       "test",
		}
	}
	priceMap := map[string]float64{"BTCUSDT": 100.0}
	// #138 M9: the unset fallback is now the store default (1.2), so the
	// 3.0 floor this test pins is passed explicitly.

	// Real RR at market 100: risk 2% (SL 98), reward 4% (TP 104) ->
	// fee-net RR ≈1.79 (gross 2.0) < 3.0 -> reject.
	// (Legacy formula would compute exactly 4.0 and pass.)
	d := mk(98, 104)
	if err := validateDecision(d, 10000, 20, 10, 10.0, 1.5, nil, priceMap, FixedDecisionRRFloor(3.0), 0, store.DefaultV7FeeNetCostPct); err == nil {
		t.Errorf("expected rejection for fee-net RR ≈1.79 (gross 2.0, < 3.0), got pass (P0-2a regression)")
	}

	// Real RR: risk 2% (SL 98), reward 8% (TP 108) -> fee-net RR ≈3.65
	// (gross 4.0) >= 3.0 -> pass.
	d = mk(98, 108)
	if err := validateDecision(d, 10000, 20, 10, 10.0, 1.5, nil, priceMap, FixedDecisionRRFloor(3.0), 0, store.DefaultV7FeeNetCostPct); err != nil {
		t.Errorf("expected pass for fee-net RR ≈3.65 (gross 4.0), got %v", err)
	}

	// #106 / AUD-B5: the model's trigger is never the RR entry. Measured
	// from the model trigger 97.5 (below the stop) RR would be 0 and fail;
	// the check measures from the market price 100 instead (fee-net ≈3.65).
	d = mk(98, 108)
	d.Trigger = &DecisionTrigger{TriggerPrice: 97.5}
	if err := validateDecision(d, 10000, 20, 10, 10.0, 1.5, nil, priceMap, FixedDecisionRRFloor(3.0), 0, store.DefaultV7FeeNetCostPct); err != nil {
		t.Errorf("model trigger must be ignored; fee-net RR at the market price is ≈3.65, got %v", err)
	}

	// No price at all: the RR check fails (the fabricated 4.0 fallback is gone).
	d = mk(98, 104)
	if err := validateDecision(d, 10000, 20, 10, 10.0, 1.5, nil, nil, FixedDecisionRRFloor(3.0), 0, store.DefaultV7FeeNetCostPct); err == nil {
		t.Errorf("a decision with no real entry price must fail the RR check")
	}
}

// F07/D1: the kernel RR floor reads RiskControl.MinRiskRewardRatio.
func TestValidateDecisionRRUsesConfiguredMinimum(t *testing.T) {
	d := &Decision{Symbol: "BTCUSDT", Action: "open_long", Leverage: 10, PositionSizeUSD: 100,
		StopLoss: 98, TakeProfit: 104, Confidence: 80, Reasoning: "test"}
	priceMap := map[string]float64{"BTCUSDT": 100.0}
	// Fee-net RR ≈1.79 (gross 2.0) passes a configured 1.5 floor (t2 default) ...
	if err := validateDecision(d, 10000, 20, 10, 10.0, 1.5, nil, priceMap, FixedDecisionRRFloor(1.5), 0, store.DefaultV7FeeNetCostPct); err != nil {
		t.Fatalf("fee-net RR ≈1.79 (gross 2.0) must pass configured min 1.5, got %v", err)
	}
	// ... and fails a configured 2.5 floor.
	if err := validateDecision(d, 10000, 20, 10, 10.0, 1.5, nil, priceMap, FixedDecisionRRFloor(2.5), 0, store.DefaultV7FeeNetCostPct); err == nil {
		t.Fatalf("fee-net RR ≈1.79 (gross 2.0) must fail configured min 2.5")
	}
}
