package trader

import (
	"testing"

	"github.com/Aixxww/AiT/kernel"
)

func t2StopTrader() *AutoTrader {
	at := testRiskAutoTrader()
	at.config.StrategyConfig.CoinSource.SourceType = "hunter_v7"
	at.config.StrategyConfig.RiskControl.MinRiskRewardRatio = 1.5
	at.config.StrategyConfig.RiskControl.MinStopLossPriceMovePct = 2.0
	at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 4.0
	at.config.StrategyConfig.RiskControl.MaxEntryPriceDeviationPct = 0.5
	return at
}

func t2StopDecision(stop, tp, minStop float64) *kernel.Decision {
	return &kernel.Decision{Symbol: "SOLUSDT", Action: "open_long", Leverage: 5, PositionSizeUSD: 30, Price: 100,
		StopLoss: stop, TakeProfit: tp, Confidence: 80, HunterV7MinRR: 1.2, HunterV7MinStopPct: minStop}
}

// U4/P2b: validateOpenDecision applies the hydrated T2 stop floor; without
// it the strategy floor applies as before.
func TestValidateOpenDecisionUsesHydratedT2StopFloor(t *testing.T) {
	at := t2StopTrader()
	if err := at.validateOpenDecision(t2StopDecision(99, 101.8, 0.5), 100, "long"); err != nil {
		t.Fatalf("T2 1%% stop must pass the 0.5%% floor: %v", err)
	}
	if err := at.validateOpenDecision(t2StopDecision(99, 101.8, 0), 100, "long"); err == nil {
		t.Fatalf("decision without a hydrated floor must keep the 2%% strategy floor")
	}
	if err := at.validateOpenDecision(t2StopDecision(99.7, 101, 0.5), 100, "long"); err == nil {
		t.Fatalf("T2 0.3%% stop must fail the 0.5%% floor")
	}
	if got := at.decisionMinStopLossPriceMovePct(t2StopDecision(99, 101.8, 0)); got != 2.0 {
		t.Fatalf("strategy floor = %.2f, want 2", got)
	}
}

// U39: the stop repair is deleted. repairHunterV7OpenDecision never
// widens an edge miss to a floor and never narrows a wide stop; a
// sub-floor stop is rejected by validateOpenDecision instead (see
// TestValidateOpenDecisionUsesHydratedT2StopFloor above).
func TestU39OpenRepairNeverTouchesStop(t *testing.T) {
	at := t2StopTrader()

	cases := []struct {
		name    string
		stop    float64
		tp      float64
		minStop float64
	}{
		{"T2 1% stop above its 0.5% floor", 99, 101.8, 0.5},
		{"native 1% stop (pre-U39 widened to 2.1%)", 99, 101.8, 0},
		{"T2 0.3% stop below its floor (pre-U39 widened to 0.6%)", 99.7, 101, 0.5},
		{"wide 2.5% stop (pre-U39 narrowed to 2.1%)", 97.5, 106, 0.5},
		{"1.5% stop inside both bands", 98.5, 103, 0.5},
	}
	for _, tc := range cases {
		d := t2StopDecision(tc.stop, tc.tp, tc.minStop)
		at.repairHunterV7OpenDecision(d, 100, "long")
		if d.StopLoss != tc.stop {
			t.Fatalf("%s: stop_loss mutated to %.4f, want untouched %.4f", tc.name, d.StopLoss, tc.stop)
		}
		if d.TakeProfit != tc.tp {
			t.Fatalf("%s: take_profit mutated to %.4f, want untouched %.4f", tc.name, d.TakeProfit, tc.tp)
		}
	}
}
