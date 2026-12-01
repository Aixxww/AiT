package trader

import "testing"

// U27: the failed-swing TP level cap applies independently of the TP
// distance cap, under the same repair/reject contract.
func TestU27TakeProfitLevelCap(t *testing.T) {
	// Repair mode: long TP beyond the level cap is pulled back to it even
	// with a wide-open distance cap.
	at := rejectModeTrader("")
	at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 50
	d := rmDecision(100, 97, 110)
	d.HunterV7TPLevelCap = 105
	capped, err := at.capTakeProfitToTP1(d, 100, "long")
	if err != nil || !capped || d.TakeProfit != 105 {
		t.Fatalf("long level cap: capped=%v err=%v tp=%.4f, want capped to 105", capped, err, d.TakeProfit)
	}

	// Short mirror: TP below the swing-low cap is raised to it.
	at2 := rejectModeTrader("")
	at2.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 50
	d2 := rmDecision(100, 103, 90)
	d2.HunterV7TPLevelCap = 95
	capped, err = at2.capTakeProfitToTP1(d2, 100, "short")
	if err != nil || !capped || d2.TakeProfit != 95 {
		t.Fatalf("short level cap: capped=%v err=%v tp=%.4f, want capped to 95", capped, err, d2.TakeProfit)
	}

	// Reject mode: a TP beyond the level cap rejects, never rewrites.
	r := rejectModeTrader("reject")
	r.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 50
	rd := rmDecision(100, 97, 110)
	rd.HunterV7TPLevelCap = 105
	capped, err = r.capTakeProfitToTP1(rd, 100, "long")
	if err == nil || capped || rd.TakeProfit != 110 {
		t.Fatalf("reject mode: capped=%v err=%v tp=%.4f, want rejection with tp untouched", capped, err, rd.TakeProfit)
	}

	// No level cap hydrated: behavior unchanged.
	at3 := rejectModeTrader("")
	at3.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct = 50
	d3 := rmDecision(100, 97, 110)
	capped, err = at3.capTakeProfitToTP1(d3, 100, "long")
	if err != nil || capped || d3.TakeProfit != 110 {
		t.Fatalf("no level cap: capped=%v err=%v tp=%.4f, want untouched", capped, err, d3.TakeProfit)
	}
}
