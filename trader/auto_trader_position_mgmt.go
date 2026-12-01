package trader

import (
	"errors"
	"fmt"
	"math"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/store"
)

// U26: LLM position-management actions, ported from upstream Nofx
// (update_stop_loss / update_take_profit / partial_close). Until now the
// model's only position verbs were hold and full close; staged exits were
// protector-only and stop/TP levels were fixed at entry.
//
// Safety posture (stricter than upstream, deliberately):
//   - update_stop_loss may tighten freely (including into profit), but may
//     never widen the planned risk beyond the position's original plan:
//     the new stop's ROE distance from entry is capped at the original
//     planned stop's ROE distance (or, when no plan is on record, at the
//     hard-loss backstop's ROE distance). The hard backstop's P0-2 slack
//     keys off the planned stop, so an uncapped widen would ratchet the
//     disaster line out with it.
//   - Every level change goes through the F27/F28-hardened replacement
//     path: if the new stop cannot be placed and no stop is confirmed, the
//     remainder is emergency-closed rather than left naked.
//   - partial_close re-protects the remainder (stop resized to the
//     remaining quantity, take-profit kept) under the position lock, the
//     same discipline as a protector partial.
//   - All three actions resolve the position from a fresh exchange read
//     and refuse ambiguous hedge state (both sides open on one symbol).

// llmOpenPosition is the resolved live position a management action acts on.
type llmOpenPosition struct {
	Side       string // "long" | "short"
	Quantity   float64
	EntryPrice float64
	MarkPrice  float64
	Leverage   int
}

// resolveLLMPosition finds the single open position for a symbol from a
// fresh exchange read. Both-sides-open (hedge) is ambiguous for a
// side-less action and is refused.
func (at *AutoTrader) resolveLLMPosition(symbol string) (*llmOpenPosition, error) {
	positions, err := at.freshPositions()
	if err != nil {
		return nil, fmt.Errorf("read positions for %s: %w", symbol, err)
	}
	var found *llmOpenPosition
	for _, side := range []string{"long", "short"} {
		pos, ok := findPosition(positions, symbol, side)
		if !ok {
			continue
		}
		qty := math.Abs(positionFloat(pos, "positionAmt"))
		if qty <= 0 {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%s has both long and short positions open; use close_long/close_short for a specific side", symbol)
		}
		found = &llmOpenPosition{
			Side:       side,
			Quantity:   qty,
			EntryPrice: positionFloat(pos, "entryPrice"),
			MarkPrice:  positionFloat(pos, "markPrice"),
			Leverage:   int(positionFloat(pos, "leverage")),
		}
	}
	if found == nil {
		return nil, fmt.Errorf("no open position for %s", symbol)
	}
	if found.MarkPrice <= 0 {
		return nil, fmt.Errorf("no live mark price for %s", symbol)
	}
	return found, nil
}

// llmStopRiskCapROE is the widest planned-stop distance (ROE percentage
// points, positive) an update_stop_loss may set: the original plan's stop
// distance when on record, else the hard-loss backstop's distance. Zero
// means no cap can be derived (hard level denominated in R without a
// recorded plan); the caller then relies on the backstop alone.
func llmStopRiskCapROE(state *positionProtectionState, eff store.ProtectorConfig, leverage int) float64 {
	if state != nil && state.PlannedStopLossROEPct < 0 {
		return -state.PlannedStopLossROEPct
	}
	switch eff.HardLoss.Unit {
	case store.ProtectorUnitPricePct:
		if leverage <= 0 {
			return 0
		}
		return math.Abs(eff.HardLoss.Value) * float64(leverage)
	case store.ProtectorUnitR:
		return 0
	default: // ROE pct
		return math.Abs(eff.HardLoss.Value)
	}
}

// llmStopUpdateViolation explains why a proposed stop is not acceptable,
// or returns "" when it is. Pure: unit-tested without an exchange.
func llmStopUpdateViolation(side string, entryPrice, markPrice, newStop float64, leverage int, state *positionProtectionState, eff store.ProtectorConfig) string {
	if newStop <= 0 || entryPrice <= 0 || markPrice <= 0 {
		return "entry, mark and stop must all be positive"
	}
	// The stop must sit on the protective side of the live mark, or the
	// exchange rejects it (or it triggers immediately).
	if side == "long" && newStop >= markPrice {
		return fmt.Sprintf("long stop %.8f must be below the live mark %.8f", newStop, markPrice)
	}
	if side == "short" && newStop <= markPrice {
		return fmt.Sprintf("short stop %.8f must be above the live mark %.8f", newStop, markPrice)
	}
	lev := leverage
	if lev <= 0 {
		lev = eff.DefaultLeverage
	}
	newROE := calculateLeveragedPnLPct(side, entryPrice, newStop, lev)
	if newROE >= 0 {
		return "" // at or beyond breakeven: pure profit protection
	}
	if cap := llmStopRiskCapROE(state, eff, lev); cap > 0 && -newROE > cap+0.01 {
		return fmt.Sprintf("stop %.8f widens planned risk to %.2f%% ROE, beyond the %.2f%% cap (original plan / hard backstop); tighten instead", newStop, -newROE, cap)
	}
	return ""
}

// updateLifecyclePlan mirrors a level change into the open lifecycle
// record so a restart rebuilds protection from the new plan, not the
// entry-time one.
func (at *AutoTrader) updateLifecyclePlan(symbol, side string, fields map[string]interface{}) {
	ds := at.lifecycleStore()
	if ds == nil {
		return
	}
	rec, err := ds.LatestLifecycle(at.id, symbol, side, store.LifecycleStatusOpen, store.LifecycleStatusIntent)
	if err != nil || rec == nil {
		return
	}
	at.updateLifecycle(rec, fields)
}

// executeUpdateStopLossWithRecord executes an LLM update_stop_loss.
func (at *AutoTrader) executeUpdateStopLossWithRecord(decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	pos, err := at.resolveLLMPosition(decision.Symbol)
	if err != nil {
		return err
	}
	eff := store.EffectiveProtector(at.protectorConfigOrNil())
	state := at.protectionStateFor(decision.Symbol, pos.Side)
	if v := llmStopUpdateViolation(pos.Side, pos.EntryPrice, pos.MarkPrice, decision.StopLoss, pos.Leverage, state, eff); v != "" {
		return fmt.Errorf("update_stop_loss %s rejected: %s", decision.Symbol, v)
	}
	actionRecord.Price = pos.MarkPrice

	_, unlock := at.lockPosition(decision.Symbol, pos.Side)
	defer unlock()
	closedAll, err := at.replaceProtectiveStop(decision.Symbol, pos.Side, pos.Quantity, decision.StopLoss, true)
	if closedAll {
		at.markLifecycleClosed(decision.Symbol, pos.Side, "closed by stop replacement fallback (U26 update_stop_loss)")
		return fmt.Errorf("update_stop_loss %s: new stop could not be placed and no stop was confirmed; position emergency-closed to avoid a naked remainder", decision.Symbol)
	}
	if err != nil && !errors.Is(err, errProtectionCancelUnconfirmed) {
		return err
	}
	if state != nil {
		lev := pos.Leverage
		if lev <= 0 {
			lev = eff.DefaultLeverage
		}
		at.protectionStateMutex.Lock()
		state.ActiveStopLoss = decision.StopLoss
		state.PlannedStopLossROEPct = calculateLeveragedPnLPct(pos.Side, pos.EntryPrice, decision.StopLoss, lev)
		at.protectionStateMutex.Unlock()
	}
	at.updateLifecyclePlan(decision.Symbol, pos.Side, map[string]interface{}{"plan_stop_loss": decision.StopLoss})
	logger.Infof("  🛡 [U26] %s %s stop updated to %.8f (mark %.8f)", decision.Symbol, pos.Side, decision.StopLoss, pos.MarkPrice)
	return nil
}

// executeUpdateTakeProfitWithRecord executes an LLM update_take_profit.
// The side's take-profit is replaced without ever leaving the position
// unprotected: on exchanges with side-scoped owned cancels the stop is
// re-placed in the same F27/F28 flow; elsewhere the TP-only cancel is
// used and a failed re-place restores the previous take-profit.
func (at *AutoTrader) executeUpdateTakeProfitWithRecord(decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	pos, err := at.resolveLLMPosition(decision.Symbol)
	if err != nil {
		return err
	}
	tp := decision.TakeProfit
	if pos.Side == "long" && tp <= pos.MarkPrice {
		return fmt.Errorf("update_take_profit %s rejected: long take-profit %.8f must be above the live mark %.8f", decision.Symbol, tp, pos.MarkPrice)
	}
	if pos.Side == "short" && tp >= pos.MarkPrice {
		return fmt.Errorf("update_take_profit %s rejected: short take-profit %.8f must be below the live mark %.8f", decision.Symbol, tp, pos.MarkPrice)
	}
	actionRecord.Price = pos.MarkPrice

	state := at.protectionStateFor(decision.Symbol, pos.Side)
	activeStop := 0.0
	oldTP := 0.0
	if state != nil {
		activeStop = state.ActiveStopLoss
		oldTP = state.ExchangeTakeProfit
		if oldTP <= 0 {
			oldTP = state.PlannedTakeProfit
		}
	}

	_, unlock := at.lockPosition(decision.Symbol, pos.Side)
	defer unlock()
	if _, supportsScoped := at.trader.(sideScopedProtectionCanceller); supportsScoped {
		if activeStop <= 0 {
			return fmt.Errorf("update_take_profit %s rejected: no active stop on record to re-place during the TP swap", decision.Symbol)
		}
		closedAll, rerr := at.replaceProtectiveStop(decision.Symbol, pos.Side, pos.Quantity, activeStop, false)
		if closedAll {
			at.markLifecycleClosed(decision.Symbol, pos.Side, "closed by TP replacement fallback (U26 update_take_profit)")
			return fmt.Errorf("update_take_profit %s: stop re-place failed during the TP swap and no stop was confirmed; position emergency-closed", decision.Symbol)
		}
		if rerr != nil && !errors.Is(rerr, errProtectionCancelUnconfirmed) {
			return rerr
		}
	} else {
		if cerr := at.trader.CancelTakeProfitOrders(decision.Symbol); cerr != nil {
			return fmt.Errorf("update_take_profit %s: cancel existing take-profit: %w", decision.Symbol, cerr)
		}
	}
	if serr := at.trader.SetTakeProfit(decision.Symbol, protectionPositionSide(pos.Side), pos.Quantity, tp); serr != nil {
		if oldTP > 0 {
			_ = at.trader.SetTakeProfit(decision.Symbol, protectionPositionSide(pos.Side), pos.Quantity, oldTP)
		}
		return fmt.Errorf("update_take_profit %s: set take-profit %.8f failed (stop remains in place): %w", decision.Symbol, tp, serr)
	}
	if state != nil {
		at.protectionStateMutex.Lock()
		state.PlannedTakeProfit = tp
		state.ExchangeTakeProfit = tp
		at.protectionStateMutex.Unlock()
	}
	at.updateLifecyclePlan(decision.Symbol, pos.Side, map[string]interface{}{"plan_take_profit": tp})
	logger.Infof("  🎯 [U26] %s %s take-profit updated to %.8f (mark %.8f)", decision.Symbol, pos.Side, tp, pos.MarkPrice)
	return nil
}

// executePartialCloseWithRecord executes an LLM partial_close: closes
// close_ratio of the position at market and re-protects the remainder.
// A remainder below the minimum notional is closed in full instead.
func (at *AutoTrader) executePartialCloseWithRecord(decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	pos, err := at.resolveLLMPosition(decision.Symbol)
	if err != nil {
		return err
	}
	actionRecord.Price = pos.MarkPrice
	closeAction := "close_long"
	if pos.Side == "short" {
		closeAction = "close_short"
	}

	const minNotional = 5.0
	closeQty := pos.Quantity * decision.CloseRatio
	if closeQty*pos.MarkPrice < minNotional {
		return fmt.Errorf("partial_close %s rejected: closing %.8f (%.2f USDT) is below the minimum notional; raise close_ratio or close fully", decision.Symbol, closeQty, closeQty*pos.MarkPrice)
	}
	remainingQty := pos.Quantity - closeQty
	if remainingQty*pos.MarkPrice < minNotional {
		logger.Infof("  📉 [U26] %s %s partial_close remainder %.2f USDT below minimum; closing in full", decision.Symbol, pos.Side, remainingQty*pos.MarkPrice)
		order, cerr := at.llmClosePosition(decision.Symbol, pos.Side)
		if cerr != nil {
			return cerr
		}
		at.recordAndConfirmOrder(order, decision.Symbol, closeAction, pos.Quantity, pos.MarkPrice, pos.Leverage, pos.EntryPrice)
		at.ClearPeakPnLCache(decision.Symbol, pos.Side)
		return nil
	}

	// The remainder's stop must be resized from the old quantity, so the
	// stop price has to be known before anything closes.
	state := at.protectionStateFor(decision.Symbol, pos.Side)
	stopPrice := 0.0
	if state != nil {
		stopPrice = state.ActiveStopLoss
	}
	if stopPrice <= 0 {
		if ds := at.lifecycleStore(); ds != nil {
			if rec, lerr := ds.LatestLifecycle(at.id, decision.Symbol, pos.Side, store.LifecycleStatusOpen, store.LifecycleStatusIntent); lerr == nil && rec != nil {
				stopPrice = rec.PlanStopLoss
			}
		}
	}
	if stopPrice <= 0 {
		return fmt.Errorf("partial_close %s rejected: no protective stop on record to resize for the remainder", decision.Symbol)
	}

	_, unlock := at.lockPosition(decision.Symbol, pos.Side)
	defer unlock()
	var order map[string]interface{}
	if pos.Side == "long" {
		order, err = at.trader.CloseLong(decision.Symbol, closeQty)
	} else {
		order, err = at.trader.CloseShort(decision.Symbol, closeQty)
	}
	if err != nil {
		return fmt.Errorf("partial_close %s: %w", decision.Symbol, err)
	}
	at.recordAndConfirmOrder(order, decision.Symbol, closeAction, closeQty, pos.MarkPrice, pos.Leverage, pos.EntryPrice)

	// Re-protect the remainder: stop resized to the remaining quantity at
	// the same price; the take-profit is kept / re-placed by the #93 path.
	closedAll, rerr := at.replaceProtectiveStop(decision.Symbol, pos.Side, remainingQty, stopPrice, true)
	if closedAll {
		at.markLifecycleClosed(decision.Symbol, pos.Side, "closed by partial-close reprotect fallback (U26 partial_close)")
		return fmt.Errorf("partial_close %s: remainder's stop could not be re-placed and no stop was confirmed; remainder emergency-closed", decision.Symbol)
	}
	if rerr != nil && !errors.Is(rerr, errProtectionCancelUnconfirmed) {
		logger.Errorf("  ⚠ [U26] partial_close %s %s reprotect: %v", decision.Symbol, pos.Side, rerr)
	}
	if tp, _, open := at.reprotectTakeProfit(decision.Symbol, pos.Side); !open && tp > 0 {
		if tpErr := at.trader.SetTakeProfit(decision.Symbol, protectionPositionSide(pos.Side), remainingQty, tp); tpErr != nil {
			logger.Errorf("  ⚠ [U26] partial_close %s %s take-profit re-place: %v", decision.Symbol, pos.Side, tpErr)
		}
	}
	logger.Infof("  📉 [U26] %s %s partial close %.4f of %.4f @ %.8f; remainder re-protected at stop %.8f", decision.Symbol, pos.Side, closeQty, pos.Quantity, pos.MarkPrice, stopPrice)
	return nil
}

// protectorConfigOrNil returns the strategy's raw protector config (nil
// for defaults), mirroring protectorEngine's source.
func (at *AutoTrader) protectorConfigOrNil() *store.ProtectorConfig {
	if at == nil || at.config.StrategyConfig == nil {
		return nil
	}
	return at.config.StrategyConfig.RiskControl.Protector
}
