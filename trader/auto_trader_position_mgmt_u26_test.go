package trader

import (
	"strings"
	"testing"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

// U26 execution tests: a scoped-cancel exchange (Binance-shaped) with one
// live long position.
type u26Trader struct {
	rebuildTestTrader
	closeLongQty  []float64
	closeShortQty []float64
	tpCalls       []tpCall
}

type tpCall struct {
	symbol, positionSide string
	quantity, price      float64
}

func (t *u26Trader) CloseLong(symbol string, quantity float64) (map[string]interface{}, error) {
	t.closeLongQty = append(t.closeLongQty, quantity)
	return map[string]interface{}{"orderId": int64(42)}, nil
}
func (t *u26Trader) CloseShort(symbol string, quantity float64) (map[string]interface{}, error) {
	t.closeShortQty = append(t.closeShortQty, quantity)
	return map[string]interface{}{"orderId": int64(43)}, nil
}
func (t *u26Trader) SetTakeProfit(symbol, positionSide string, quantity, price float64) error {
	t.tpCalls = append(t.tpCalls, tpCall{symbol, positionSide, quantity, price})
	return nil
}

func u26Position() map[string]interface{} {
	return map[string]interface{}{
		"symbol": "AAAUSDT", "side": "long", "positionAmt": 10.0,
		"entryPrice": 100.0, "markPrice": 110.0, "leverage": 10.0,
	}
}

func newU26AutoTrader(ft *u26Trader, state *positionProtectionState) *AutoTrader {
	ft.positionReads = [][]map[string]interface{}{{u26Position()}}
	at := &AutoTrader{trader: ft, id: "u26-test-trader"}
	if state != nil {
		at.protectionState = map[string]*positionProtectionState{"AAAUSDT_long": state}
	}
	return at
}

func TestU26StopUpdateViolation(t *testing.T) {
	eff := store.EffectiveProtector(nil)
	state := &positionProtectionState{PlannedStopLossROEPct: -21} // plan stop 97.9 @10x from 100
	// Tighten into profit: allowed.
	if v := llmStopUpdateViolation("long", 100, 110, 105, 10, state, eff); v != "" {
		t.Fatalf("tighten to 105: %s", v)
	}
	// Within the original plan: allowed.
	if v := llmStopUpdateViolation("long", 100, 110, 98, 10, state, eff); v != "" {
		t.Fatalf("stop 98 within plan: %s", v)
	}
	// Wider than the original plan: rejected.
	if v := llmStopUpdateViolation("long", 100, 110, 96, 10, state, eff); !strings.Contains(v, "widens planned risk") {
		t.Fatalf("stop 96 beyond plan: %q", v)
	}
	// Wrong side of the mark: rejected.
	if v := llmStopUpdateViolation("long", 100, 110, 115, 10, state, eff); !strings.Contains(v, "below the live mark") {
		t.Fatalf("stop 115 above mark: %q", v)
	}
	// No plan on record: the hard backstop (-12% ROE) is the cap.
	if v := llmStopUpdateViolation("long", 100, 110, 98.5, 10, nil, eff); !strings.Contains(v, "widens planned risk") {
		t.Fatalf("stop 98.5 without plan: %q", v)
	}
	if v := llmStopUpdateViolation("long", 100, 110, 99, 10, nil, eff); v != "" {
		t.Fatalf("stop 99 without plan: %s", v)
	}
	// Short mirror: widen beyond plan rejected, tighten allowed.
	if v := llmStopUpdateViolation("short", 100, 90, 104, 10, state, eff); !strings.Contains(v, "widens planned risk") {
		t.Fatalf("short stop 104 beyond plan: %q", v)
	}
	if v := llmStopUpdateViolation("short", 100, 90, 95, 10, state, eff); v != "" {
		t.Fatalf("short stop 95 into profit: %s", v)
	}
}

func TestU26UpdateStopLossExecutes(t *testing.T) {
	ft := &u26Trader{}
	state := &positionProtectionState{ActiveStopLoss: 97.9, PlannedStopLossROEPct: -21}
	at := newU26AutoTrader(ft, state)
	rec := &store.DecisionAction{}
	err := at.executeUpdateStopLossWithRecord(&kernel.Decision{Symbol: "AAAUSDT", Action: "update_stop_loss", StopLoss: 105}, rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(ft.ownedCancels) != 1 || ft.ownedCancels[0] != (ownedCancelCall{"AAAUSDT", "LONG", true}) {
		t.Fatalf("owned cancels = %+v, want one LONG stops-only", ft.ownedCancels)
	}
	if len(ft.stopLossCalls) != 1 || ft.stopLossCalls[0].stopPrice != 105 || ft.stopLossCalls[0].quantity != 10 {
		t.Fatalf("stop placements = %+v", ft.stopLossCalls)
	}
	if state.ActiveStopLoss != 105 || state.PlannedStopLossROEPct != 50 {
		t.Fatalf("state after update: stop=%v plannedROE=%v, want 105/+50", state.ActiveStopLoss, state.PlannedStopLossROEPct)
	}
}

func TestU26UpdateStopLossWideningRejected(t *testing.T) {
	ft := &u26Trader{}
	state := &positionProtectionState{ActiveStopLoss: 97.9, PlannedStopLossROEPct: -21}
	at := newU26AutoTrader(ft, state)
	err := at.executeUpdateStopLossWithRecord(&kernel.Decision{Symbol: "AAAUSDT", Action: "update_stop_loss", StopLoss: 96}, &store.DecisionAction{})
	if err == nil || !strings.Contains(err.Error(), "widens planned risk") {
		t.Fatalf("err = %v", err)
	}
	if len(ft.stopLossCalls) != 0 || len(ft.ownedCancels) != 0 {
		t.Fatalf("exchange touched on a rejected update: stops=%v cancels=%v", ft.stopLossCalls, ft.ownedCancels)
	}
}

func TestU26UpdateTakeProfitExecutes(t *testing.T) {
	ft := &u26Trader{}
	state := &positionProtectionState{ActiveStopLoss: 97.9, PlannedStopLossROEPct: -21, ExchangeTakeProfit: 120}
	at := newU26AutoTrader(ft, state)
	err := at.executeUpdateTakeProfitWithRecord(&kernel.Decision{Symbol: "AAAUSDT", Action: "update_take_profit", TakeProfit: 130}, &store.DecisionAction{})
	if err != nil {
		t.Fatal(err)
	}
	// Scoped path: owned stop+TP cancelled, stop re-placed, then new TP.
	if len(ft.ownedCancels) != 1 || ft.ownedCancels[0] != (ownedCancelCall{"AAAUSDT", "LONG", false}) {
		t.Fatalf("owned cancels = %+v, want one LONG full cancel", ft.ownedCancels)
	}
	if len(ft.stopLossCalls) != 1 || ft.stopLossCalls[0].stopPrice != 97.9 {
		t.Fatalf("stop re-place = %+v", ft.stopLossCalls)
	}
	if len(ft.tpCalls) != 1 || ft.tpCalls[0].price != 130 || ft.tpCalls[0].quantity != 10 {
		t.Fatalf("tp calls = %+v", ft.tpCalls)
	}
	if state.ExchangeTakeProfit != 130 || state.PlannedTakeProfit != 130 {
		t.Fatalf("state TP = %v/%v", state.PlannedTakeProfit, state.ExchangeTakeProfit)
	}
	// Wrong side of the mark is rejected before touching the exchange.
	ft2 := &u26Trader{}
	at2 := newU26AutoTrader(ft2, &positionProtectionState{ActiveStopLoss: 97.9})
	if err := at2.executeUpdateTakeProfitWithRecord(&kernel.Decision{Symbol: "AAAUSDT", Action: "update_take_profit", TakeProfit: 105}, &store.DecisionAction{}); err == nil {
		t.Fatal("TP below mark accepted")
	}
}

func TestU26PartialCloseExecutes(t *testing.T) {
	ft := &u26Trader{}
	state := &positionProtectionState{ActiveStopLoss: 97.9, PlannedStopLossROEPct: -21, ExchangeTakeProfit: 120}
	at := newU26AutoTrader(ft, state)
	err := at.executePartialCloseWithRecord(&kernel.Decision{Symbol: "AAAUSDT", Action: "partial_close", CloseRatio: 0.4}, &store.DecisionAction{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ft.closeLongQty) != 1 || ft.closeLongQty[0] != 4 {
		t.Fatalf("close quantities = %v, want [4]", ft.closeLongQty)
	}
	// Remainder re-protected: stop resized to 6 at the same price, TP kept.
	if len(ft.stopLossCalls) != 1 || ft.stopLossCalls[0].quantity != 6 || ft.stopLossCalls[0].stopPrice != 97.9 {
		t.Fatalf("stop re-place = %+v", ft.stopLossCalls)
	}
	if len(ft.tpCalls) != 1 || ft.tpCalls[0].quantity != 6 || ft.tpCalls[0].price != 120 {
		t.Fatalf("tp re-place = %+v", ft.tpCalls)
	}
}

func TestU26PartialCloseNoStopRejected(t *testing.T) {
	ft := &u26Trader{}
	at := newU26AutoTrader(ft, nil)
	err := at.executePartialCloseWithRecord(&kernel.Decision{Symbol: "AAAUSDT", Action: "partial_close", CloseRatio: 0.4}, &store.DecisionAction{})
	if err == nil || !strings.Contains(err.Error(), "no protective stop on record") {
		t.Fatalf("err = %v", err)
	}
	if len(ft.closeLongQty) != 0 {
		t.Fatalf("closed despite missing stop: %v", ft.closeLongQty)
	}
}

func TestU26ResolveAmbiguousHedge(t *testing.T) {
	ft := &u26Trader{}
	ft.positionReads = [][]map[string]interface{}{{
		u26Position(),
		{"symbol": "AAAUSDT", "side": "short", "positionAmt": -5.0, "entryPrice": 100.0, "markPrice": 110.0, "leverage": 10.0},
	}}
	at := &AutoTrader{trader: ft, id: "u26-test-trader"}
	if _, err := at.resolveLLMPosition("AAAUSDT"); err == nil || !strings.Contains(err.Error(), "both long and short") {
		t.Fatalf("err = %v", err)
	}
}
