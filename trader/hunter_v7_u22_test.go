package trader

import (
	"math"
	"testing"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

// U22 (executor): repairHunterV7RiskReward compares and repairs against
// the fee-net RR under the strategy's effective OD-2 cost — the same
// resolution the outcome tracker uses (EffectiveV7OutcomeTags over
// CoinSource.Hunter.V7OutcomeTags; unset -> DefaultV7FeeNetCostPct).

func u22Trader(t *testing.T, tags *store.V7OutcomeTagConfig) *AutoTrader {
	t.Helper()
	cfg := &store.StrategyConfig{
		CoinSource: store.CoinSourceConfig{
			SourceType: "hunter_v7",
			Hunter:     &store.HunterConfig{V7OutcomeTags: tags},
		},
	}
	return &AutoTrader{config: AutoTraderConfig{StrategyConfig: cfg}}
}

func u22Decision(stop, tp float64) *kernel.Decision {
	return &kernel.Decision{
		Symbol:         "U22USDT",
		Action:         "open_long",
		StopLoss:       stop,
		TakeProfit:     tp,
		HunterV7MinRR:  1.2, // the candidate's own floor stamp
		HunterV7MaxTPPct: 10, // non-binding TP cap for the repair
	}
}

// Gross RR 1.22 clears the 1.2 floor (pre-U22: no repair); fee-net RR
// 1.0651 does not, so the TP must be extended to the fee-net-required
// reward: (1.2 + 0.03) * (risk + fee) + fee with fee = 100 * 0.0015.
func TestU22RepairRiskRewardFeeNet(t *testing.T) {
	at := u22Trader(t, nil) // unset cost -> default 0.0015
	d := u22Decision(98, 102.44)
	if !at.repairHunterV7RiskReward(d, 100, "long") {
		t.Fatalf("expected fee-net repair to trigger (gross 1.22 pass, fee-net 1.0651 fail)")
	}
	wantTP := 100 + (1.23*(2.0+0.15) + 0.15)
	if math.Abs(d.TakeProfit-wantTP) > 1e-9 {
		t.Fatalf("repaired take_profit = %.12f, want %.12f", d.TakeProfit, wantTP)
	}
}

// A geometry clearing the floor fee-net is left untouched.
func TestU22RepairRiskRewardFeeNetPassLeavesDecision(t *testing.T) {
	at := u22Trader(t, nil)
	d := u22Decision(98, 103.5) // fee-net (3.5-0.15)/(2+0.15) = 1.558 >= 1.2
	if at.repairHunterV7RiskReward(d, 100, "long") {
		t.Fatalf("fee-net-passing decision must not be repaired")
	}
	if d.TakeProfit != 103.5 {
		t.Fatalf("take_profit changed to %v", d.TakeProfit)
	}
}

// A configured (non-default) cost is honored: at cost 0.003 the fee is
// 0.30 and the required reward grows accordingly.
func TestU22RepairRiskRewardCustomCost(t *testing.T) {
	at := u22Trader(t, &store.V7OutcomeTagConfig{FeeNetCostPct: 0.003})
	if got := at.hunterV7FeeNetCostPct(); got != 0.003 {
		t.Fatalf("resolved cost = %v, want 0.003", got)
	}
	d := u22Decision(98, 102.44)
	if !at.repairHunterV7RiskReward(d, 100, "long") {
		t.Fatalf("expected repair at custom cost")
	}
	wantTP := 100 + (1.23*(2.0+0.30) + 0.30)
	if math.Abs(d.TakeProfit-wantTP) > 1e-9 {
		t.Fatalf("repaired take_profit = %.12f, want %.12f", d.TakeProfit, wantTP)
	}
}
