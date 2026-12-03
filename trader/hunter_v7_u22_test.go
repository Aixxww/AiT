package trader

import (
	"testing"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

// U22 (executor) + U39: the executor's RR floor is evaluated fee-net
// under the strategy's effective OD-2 cost — the same resolution the
// outcome tracker uses (EffectiveV7OutcomeTags over
// CoinSource.Hunter.V7OutcomeTags; unset -> DefaultV7FeeNetCostPct).
// U39 changed the consequence of a shortfall: the take-profit is never
// extended to make the floor pass; validateOpenDecision rejects.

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
		Symbol:           "U22USDT",
		Action:           "open_long",
		Price:            100,
		Leverage:         5,
		PositionSizeUSD:  30,
		Confidence:       80,
		StopLoss:         stop,
		TakeProfit:       tp,
		HunterV7MinRR:    1.2, // the candidate's own floor stamp
		HunterV7MaxTPPct: 10,
	}
}

// Gross RR 1.22 clears the 1.2 floor; fee-net RR 1.0651 does not. Pre-U39
// the executor extended the TP to (1.2 + 0.03) * (risk + fee) + fee;
// now the decision is rejected and its prices are left untouched.
func TestU39ValidateRejectsFeeNetRRShortfall(t *testing.T) {
	at := u22Trader(t, nil) // unset cost -> default 0.0015
	d := u22Decision(98, 102.44)
	if err := at.validateOpenDecision(d, 100, "long"); err == nil {
		t.Fatalf("fee-net RR 1.0651 below the 1.2 floor must reject (gross 1.22 would pass)")
	}
	at.repairHunterV7OpenDecision(d, 100, "long")
	if d.TakeProfit != 102.44 || d.StopLoss != 98 {
		t.Fatalf("rejected geometry must not be repaired: tp=%v stop=%v", d.TakeProfit, d.StopLoss)
	}
}

// A geometry clearing the floor fee-net validates and is left untouched.
func TestU39ValidateFeeNetPassLeavesDecision(t *testing.T) {
	at := u22Trader(t, nil)
	d := u22Decision(98, 103.5) // fee-net (3.5-0.15)/(2+0.15) = 1.558 >= 1.2
	if err := at.validateOpenDecision(d, 100, "long"); err != nil {
		t.Fatalf("fee-net-passing decision must validate: %v", err)
	}
	at.repairHunterV7OpenDecision(d, 100, "long")
	if d.TakeProfit != 103.5 || d.StopLoss != 98 {
		t.Fatalf("passing geometry must not be repaired: tp=%v stop=%v", d.TakeProfit, d.StopLoss)
	}
}

// A configured (non-default) cost is honored: at cost 0.003 the fee is
// 0.30 and the same prices that failed at the default cost fail harder.
func TestU39ValidateFeeNetCustomCost(t *testing.T) {
	at := u22Trader(t, &store.V7OutcomeTagConfig{FeeNetCostPct: 0.003})
	if got := at.hunterV7FeeNetCostPct(); got != 0.003 {
		t.Fatalf("resolved cost = %v, want 0.003", got)
	}
	d := u22Decision(98, 102.44) // fee-net (2.44-0.30)/(2+0.30) = 0.930 < 1.2
	if err := at.validateOpenDecision(d, 100, "long"); err == nil {
		t.Fatalf("fee-net RR 0.930 at custom cost 0.003 must reject")
	}
}
