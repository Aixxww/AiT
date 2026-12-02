package trader

import (
	"context"
	"errors"
	"fmt"
	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
	"math"
	"strconv"
	"strings"
	"time"
)

// Protector defaults (U14: the values live in store.ProtectorConfig; these
// names stay as aliases of the defaults).
const (
	positionProtectorFastInterval       = store.DefaultProtectorFastIntervalSeconds * time.Second
	positionProtectorBaseInterval       = store.DefaultProtectorBaseIntervalSeconds * time.Second
	positionProtectorIdleInterval       = store.DefaultProtectorIdleIntervalSeconds * time.Second
	protectorTP1PnLPct                  = store.DefaultProtectorTP1ROEPct
	protectorTP2PnLPct                  = store.DefaultProtectorTP2ROEPct
	protectorTP1MinPriceMovePct         = store.DefaultProtectorTP1MinMovePct
	protectorTP2MinPriceMovePct         = store.DefaultProtectorTP2MinMovePct
	protectorTP0PnLPct                  = store.DefaultProtectorTP0ROEPct
	protectorTP0CloseRatio              = store.DefaultProtectorTP0CloseRatio
	protectorTP1CloseRatio              = store.DefaultProtectorTP1CloseRatio
	protectorTP2CloseRatio              = store.DefaultProtectorTP2CloseRatio
	protectorTrailDrawdownPct           = store.DefaultProtectorTrailDrawdownPct
	protectorDynamicStopEarlyPeakPnLPct = store.DefaultProtectorDynStopEarlyPeakROE
	protectorProfitFloorNetBufferPnLPct = store.DefaultProtectorProfitFloorNetROE
	protectorNearTP1PeakRatio           = store.DefaultProtectorNearTP1PeakROE / store.DefaultProtectorTP1ROEPct
	protectorNearTP1GivebackPct         = store.DefaultProtectorNearTP1GivebackPct
	protectorPreTPGivebackPct           = store.DefaultProtectorPreTPGivebackPct
	protectorBreakevenBufferPct         = store.DefaultProtectorBreakevenBufferFrac
	protectorGivebackCloseRatio         = store.DefaultProtectorGivebackCloseRatio
	protectorGivebackBreakevenBuffer    = store.DefaultProtectorGivebackBreakevenFrac
	protectorDefaultMinCloseNotional    = store.DefaultProtectorMinCloseNotional
	hunterV7MicroRefreshMaxSpreadPct    = 0.35
	hunterV7RESTRefreshTimeout          = 3500 * time.Millisecond
	hunterV7RESTRefreshMaxAgeMs         = int64(120_000)
	hunterV7RESTRefreshFlowFlipPct      = 0.50
)

type positionProtectionState struct {
	InitialQuantity float64
	TP0Done         bool
	TP1Done         bool
	TP2Done         bool
	PeakPnLPct      float64
	ActiveStopLoss  float64
	// PlannedStopLossROEPct is the LLM-planned stop distance expressed in
	// leveraged PnL % (negative). Used to keep the fixed hard-loss backstop
	// from preempting a wider planned stop (P0-2). Zero = unknown.
	PlannedStopLossROEPct float64
	DynamicStop           float64
	PlannedTakeProfit     float64
	PlannedTP1            float64
	PlannedTP2            float64
	OpenedAt              time.Time
	LastActionAt          time.Time
	LastStopUpdateAt      time.Time
	// F30: giveback and trail closes fire at most once per position.
	GivebackDone bool
	TrailDone    bool
	// ExchangeTakeProfit is the open's effective take-profit, re-placed for
	// the remainder after a partial (F31). 0 = unknown.
	ExchangeTakeProfit float64
	// U14 log-once flags.
	levelsLogged       bool
	rUnavailableLogged bool
	// U37: giveback shadow candidates that already fired for this
	// position (candidate ID -> true). Runtime-only: after a restart a
	// candidate may fire once more; the audit dedupes by
	// (symbol, side, opened_at, candidate).
	givebackShadowFired map[string]bool
}

// protectionNow is the clock used by the position protector. It is a variable
// (not a direct time.Now call) so simulation harnesses walking historical bars
// can inject a virtual clock.
var protectionNow = time.Now

type protectionAction string

const (
	protectionNone          protectionAction = ""
	protectionTP0           protectionAction = "tp0"
	protectionTP1           protectionAction = "tp1"
	protectionTP2           protectionAction = "tp2"
	protectionTrailClose    protectionAction = "trail_close"
	protectionGivebackClose protectionAction = "giveback_close"
	protectionHardLossClose protectionAction = "hard_loss_close"
)

// startDrawdownMonitor starts drawdown monitoring
func (at *AutoTrader) startDrawdownMonitor() {
	at.monitorWg.Add(1)
	go func() {
		defer at.monitorWg.Done()

		nextInterval := positionProtectorBaseInterval
		logger.Infof("📊 Started adaptive position protector (idle=%s base=%s fast=%s)",
			positionProtectorIdleInterval, positionProtectorBaseInterval, positionProtectorFastInterval)

		for {
			select {
			case <-time.After(nextInterval):
				nextInterval = at.checkPositionDrawdown()
			case <-at.stopMonitorCh:
				logger.Info("⏹ Stopped position drawdown monitoring")
				return
			}
		}
	}()
}

// checkPositionDrawdown is the live protector poll: one protectPosition
// step per open position at the current time (U14 thin adapter).
func (at *AutoTrader) checkPositionDrawdown() time.Duration {
	e := at.protectorEngine()
	observedAt := time.Now() // D6: observations older than an LLM close are skipped
	positions, err := at.trader.GetPositions()
	if err != nil {
		logger.Infof("❌ Drawdown monitoring: failed to get positions: %v", err)
		return e.cfg.BaseInterval()
	}
	at.clearNakedAlertsForClosedPositions(positions) // AUD-C5
	if len(positions) == 0 {
		return e.cfg.IdleInterval()
	}

	nextInterval := e.cfg.BaseInterval()
	plannedRiskByPosition := at.latestOpenDecisionRiskByPosition(e.cfg.PlanLookbackRecords)
	for _, pos := range positions {
		symbol := pos["symbol"].(string)
		side := pos["side"].(string)
		entryPrice := pos["entryPrice"].(float64)
		markPrice := pos["markPrice"].(float64)
		quantity := pos["positionAmt"].(float64)
		if quantity < 0 {
			quantity = -quantity // Short position quantity is negative, convert to positive
		}

		// Guard: skip if entry price is zero (prevents division by zero panic)
		if entryPrice <= 0 {
			logger.Warnf("⚠️ Drawdown monitoring: %s %s has zero entry price, skipping", symbol, side)
			continue
		}

		// #93 / AUD-D2: int or float leverage; <= 0 is unknown -> default.
		leverage := positionLeverage(pos, e.cfg.DefaultLeverage, symbol, side)

		currentPnLPct := calculateLeveragedPnLPct(side, entryPrice, markPrice, leverage)
		openedAt := at.resolveProtectionPositionOpenedAt(symbol, side)
		at.ensurePeakPnLCacheInitialized(symbol, side, currentPnLPct, openedAt)
		at.UpdatePeakPnL(symbol, side, currentPnLPct)
		obs := protectorObs{
			Symbol: symbol, Side: side, Entry: entryPrice, Mark: markPrice, Qty: quantity, Leverage: leverage,
			Now: protectionNow(), OpenedAt: openedAt, Plan: plannedRiskByPosition[positionRiskKey(symbol, side)],
		}
		if at.protectObservedPosition(e, obs, observedAt) {
			nextInterval = e.cfg.FastInterval()
		}
	}
	return nextInterval
}

// protectObservedPosition runs the stop audit and the protector step for
// one position under its lock (#92 / AUD-D6), so an LLM close and a
// protector partial, rebuild or close never interleave. A position the LLM
// closed after observedAt is skipped. It reports whether to fast-poll.
func (at *AutoTrader) protectObservedPosition(e *protectorEngine, obs protectorObs, observedAt time.Time) bool {
	l, unlock := at.lockPosition(obs.Symbol, obs.Side)
	defer unlock()
	if !l.closedAt.IsZero() && l.closedAt.After(observedAt) {
		logger.Infof("  [PROTECTOR] %s %s closed by the LLM after this poll's observation; skipped", obs.Symbol, obs.Side)
		return false
	}
	// AUD-C5: the position must have an exchange stop before the
	// protector rules run (the hard-loss close below is unchanged).
	if at.auditProtectiveStop(e, obs) {
		return false // emergency-closed: nothing left to protect
	}
	return at.protectPosition(e, obs).FastPoll
}

// updateDynamicProtectionStop runs the dynamic stop update with the trader's
// engine at the protector clock.
func (at *AutoTrader) updateDynamicProtectionStop(symbol, side string, quantity, entryPrice, markPrice float64, leverage int, state *positionProtectionState) error {
	return at.updateDynamicProtectionStopAt(at.protectorEngine(), symbol, side, quantity, entryPrice, markPrice, leverage, state, protectionNow())
}

// updateDynamicProtectionStopAt places the engine's dynamic stop candidate
// (profit floor or DynamicStopManager stop) when it is due and tighter.
func (at *AutoTrader) updateDynamicProtectionStopAt(e *protectorEngine, symbol, side string, quantity, entryPrice, markPrice float64, leverage int, state *positionProtectionState, now time.Time) error {
	if state == nil {
		return nil
	}
	candidateStop, activeStop := e.dynamicStopCandidate(state, state.protectorPos(side, leverage), quantity, entryPrice, markPrice, now)
	if candidateStop <= 0 {
		return nil
	}
	// F27/F28: side-scoped owned stop cancel (take-profit kept), then a
	// confirmed replacement; an unprotected position is emergency-closed.
	if placed, err := at.replaceDynamicStop(symbol, side, quantity, candidateStop); !placed {
		return err
	}
	state.DynamicStop = candidateStop
	state.ActiveStopLoss = candidateStop
	state.LastStopUpdateAt = now
	logger.Infof("🛡 Dynamic protection stop updated: %s %s | qty %.8f | stop %.8f | previous_stop %.8f | peak %.2f%%", symbol, side, quantity, candidateStop, activeStop, state.PeakPnLPct)
	return nil
}

func (state *positionProtectionState) rememberActiveStopLoss(side string, stop float64) {
	if state == nil || stop <= 0 {
		return
	}
	state.ActiveStopLoss = mostProtectiveStop(side, state.ActiveStopLoss, stop)
}

// microTP0Price caps the planned TP0 distance (P1-4) with the default
// protector config: a planned TP0 is pulled in to max(0.55% price, 0.45 x
// stop distance); it is never moved farther away.
func microTP0Price(side string, entryPrice, stopLoss, plannedTP0 float64) float64 {
	return defaultProtectorEngine().microTP0(side, entryPrice, stopLoss, plannedTP0)
}

func (state *positionProtectionState) rememberPlannedTakeProfit(side string, takeProfit float64) {
	if state == nil || takeProfit <= 0 {
		return
	}
	if state.PlannedTakeProfit <= 0 {
		state.PlannedTakeProfit = takeProfit
		return
	}
	if side == "long" && takeProfit < state.PlannedTakeProfit {
		state.PlannedTakeProfit = takeProfit
	}
	if side == "short" && takeProfit > state.PlannedTakeProfit {
		state.PlannedTakeProfit = takeProfit
	}
}

func (state *positionProtectionState) rememberPlannedTarget(side string, target *float64, price float64) {
	if state == nil || target == nil || price <= 0 {
		return
	}
	if *target <= 0 || (side == "long" && price < *target) || (side == "short" && price > *target) {
		*target = price
	}
}

func mostProtectiveStop(side string, a, b float64) float64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if side == "long" {
		if b > a {
			return b
		}
		return a
	}
	if b < a {
		return b
	}
	return a
}

func protectionBaseStopFromRisk(side string, entryPrice float64, leverage int) float64 {
	return defaultProtectorEngine().baseStop(protectorPos{Side: side, Leverage: leverage}, entryPrice)
}

func protectionProfitFloorStop(side string, entryPrice float64, leverage int, peakPnLPct float64) float64 {
	return defaultProtectorEngine().profitFloorStop(protectorPos{Side: side, Leverage: leverage}, entryPrice, peakPnLPct)
}

func isMoreProtectiveStop(side string, next, prev float64) bool {
	return defaultProtectorEngine().moreProtective(side, next, prev)
}

func isStopOnProtectiveSide(side string, stop, markPrice float64) bool {
	if stop <= 0 || markPrice <= 0 {
		return false
	}
	if side == "long" {
		return stop < markPrice
	}
	return stop > markPrice
}

func shouldUseFastProtectionInterval(state *positionProtectionState, currentPnLPct float64) bool {
	return defaultProtectorEngine().fastPoll(state, protectorPos{}, currentPnLPct, 0)
}

func shouldTriggerPlannedTP0Price(side string, markPrice, currentPnLPct float64, state *positionProtectionState) bool {
	if state == nil || state.TP0Done || state.PlannedTakeProfit <= 0 || markPrice <= 0 || currentPnLPct <= 0 {
		return false
	}
	if side == "long" {
		return markPrice >= state.PlannedTakeProfit
	}
	if side == "short" {
		return markPrice <= state.PlannedTakeProfit
	}
	return false
}

func shouldTriggerPlannedTarget(side string, markPrice, target float64, done bool) bool {
	if done || target <= 0 || markPrice <= 0 {
		return false
	}
	if side == "long" {
		return markPrice >= target
	}
	return side == "short" && markPrice <= target
}

func protectionDrawdownPct(state *positionProtectionState, currentPnLPct float64) float64 {
	if state == nil || state.PeakPnLPct <= 0 || currentPnLPct >= state.PeakPnLPct {
		return 0
	}
	return (state.PeakPnLPct - currentPnLPct) / state.PeakPnLPct * 100
}

func calculateLeveragedPnLPct(side string, entryPrice, markPrice float64, leverage int) float64 {
	if entryPrice <= 0 || leverage <= 0 {
		return 0
	}
	if side == "long" {
		return ((markPrice - entryPrice) / entryPrice) * float64(leverage) * 100
	}
	return ((entryPrice - markPrice) / entryPrice) * float64(leverage) * 100
}

func calculateUnleveragedPnLPct(side string, entryPrice, markPrice float64) float64 {
	if entryPrice <= 0 {
		return 0
	}
	if side == "long" {
		return ((markPrice - entryPrice) / entryPrice) * 100
	}
	return ((entryPrice - markPrice) / entryPrice) * 100
}

// choosePositionProtectionAction applies the default protector rules at the
// protector clock (ROE % and price % readings).
func choosePositionProtectionAction(state *positionProtectionState, currentPnLPct, currentPriceMovePct float64) (protectionAction, float64) {
	return defaultProtectorEngine().choose(state, protectorPos{}, currentPnLPct, currentPriceMovePct, protectionNow())
}

func (at *AutoTrader) getOrCreateProtectionState(posKey string, quantity, currentPnLPct float64, openedAt time.Time) *positionProtectionState {
	at.protectionStateMutex.Lock()
	defer at.protectionStateMutex.Unlock()
	if at.protectionState == nil {
		at.protectionState = make(map[string]*positionProtectionState)
	}
	if openedAt.IsZero() {
		openedAt = time.Now()
	}
	state, ok := at.protectionState[posKey]
	if !ok {
		peakPnLPct := currentPnLPct
		at.peakPnLCacheMutex.RLock()
		if cachedPeak := at.peakPnLCache[posKey]; cachedPeak > peakPnLPct {
			peakPnLPct = cachedPeak
		}
		at.peakPnLCacheMutex.RUnlock()
		state = &positionProtectionState{
			InitialQuantity: quantity,
			PeakPnLPct:      peakPnLPct,
			OpenedAt:        openedAt,
		}
		// #93 / AUD-D4: a restart resumes the persisted flags, peak and
		// first-seen time instead of starting the position over.
		if sym, side, ok := splitPosKey(posKey); ok {
			applyPersistedProtection(state, at.positionLifecycleRow(sym, side, true))
		}
		at.protectionState[posKey] = state
		return state
	}
	if quantity > state.InitialQuantity {
		state.InitialQuantity = quantity
	}
	if state.OpenedAt.IsZero() || openedAt.Before(state.OpenedAt) {
		state.OpenedAt = openedAt
	}
	return state
}

func (at *AutoTrader) resolveProtectionPositionOpenedAt(symbol, side string) time.Time {
	posKey := symbol + "_" + side
	if at.store != nil {
		if dbPos, err := at.store.Position().GetOpenPositionBySymbol(at.id, symbol, strings.ToUpper(side)); err == nil && dbPos != nil && dbPos.EntryTime > 0 {
			return time.UnixMilli(dbPos.EntryTime)
		}
	}
	if firstSeen, ok := at.positionFirstSeenTime[posKey]; ok && firstSeen > 0 {
		return time.UnixMilli(firstSeen)
	}
	// #93 / AUD-D4: the first-seen time survives a restart.
	now := time.Now()
	firstSeen := now.UnixMilli()
	if persisted := at.persistedFirstSeen(symbol, side, firstSeen); persisted > 0 {
		firstSeen = persisted
	}
	if at.positionFirstSeenTime == nil {
		at.positionFirstSeenTime = map[string]int64{}
	}
	at.positionFirstSeenTime[posKey] = firstSeen
	return time.UnixMilli(firstSeen)
}

func (at *AutoTrader) markProtectionAction(posKey string, action protectionAction, closedAll bool) {
	at.protectionStateMutex.Lock()
	defer at.protectionStateMutex.Unlock()
	state := at.protectionState[posKey]
	if state == nil {
		return
	}
	if closedAll {
		// U33: a closing action must still record its done-flag (and peak)
		// on the lifecycle row before the in-memory state is dropped.
		// Without this, a giveback_close whose remainder is emergency-closed
		// after a failed stop rebuild (BILL 2026-12-02: rebuild stop -2021
		// "would immediately trigger") loses the trigger from the audit
		// trail: giveback_done stays false although the rule fired.
		state.LastActionAt = time.Now()
		markProtectionDone(state, action)
		if sym, side, ok := splitPosKey(posKey); ok {
			at.persistProtectionState(sym, side, state) // #93 / AUD-D4
		}
		delete(at.protectionState, posKey)
		return
	}
	state.LastActionAt = time.Now()
	markProtectionDone(state, action)
	if sym, side, ok := splitPosKey(posKey); ok {
		at.persistProtectionState(sym, side, state) // #93 / AUD-D4
	}
}

func (at *AutoTrader) executeProtectionAction(symbol, side string, quantity, markPrice, entryPrice float64, action protectionAction) (bool, error) {
	return at.executeProtectionActionWith(at.protectorEngine(), symbol, side, quantity, markPrice, entryPrice, action)
}

// executeProtectionActionWith closes the action's share and re-protects the
// remainder (stop, then take-profit). A hard loss closes everything.
func (at *AutoTrader) executeProtectionActionWith(e *protectorEngine, symbol, side string, quantity, markPrice, entryPrice float64, action protectionAction) (bool, error) {
	if action == protectionHardLossClose {
		logger.Infof("🟢 Hard-loss protection triggered: %s %s | mark %.8f", symbol, side, markPrice)
		return true, at.closeProtectedPosition(symbol, side, 0, string(action))
	}
	ratio, buffer, ok := e.partial(action)
	if !ok {
		return false, nil
	}
	closeQty, closeAll := at.protectionCloseQuantityWith(e, quantity, markPrice, ratio)
	switch action {
	case protectionTrailClose, protectionGivebackClose:
		// P0-3: a staged partial close with the stop moved to breakeven
		// plus a buffer wide enough to survive a normal pullback.
		logger.Infof("🟢 Giveback/trail protection triggered: %s %s | action=%s | close %.8f / %.8f | mark %.8f", symbol, side, action, closeQty, quantity, markPrice)
	default:
		logger.Infof("🟢 %s protection triggered: %s %s | close %.8f / %.8f | mark %.8f", strings.ToUpper(string(action)), symbol, side, closeQty, quantity, markPrice)
	}
	if closeAll {
		return true, at.closeProtectedPosition(symbol, side, 0, string(action))
	}
	if err := at.closeProtectedPosition(symbol, side, closeQty, string(action)); err != nil {
		return false, err
	}
	// U29: a TP0 partial on a planned-TP position whose TP1 is still
	// ahead does not raise the remainder's stop to breakeven; the stop
	// is re-placed at the currently active level, resized.
	deferBreakeven := false
	if action == protectionTP0 {
		if st := at.protectionStateFor(symbol, side); st != nil && st.PlannedTP1 > 0 && !st.TP1Done {
			deferBreakeven = true
			logger.Infof("  🛡 [PROTECTOR] %s %s breakeven rebuild deferred until TP1 (U29)", symbol, side)
		}
	}
	return at.reprotectAfterPartialAt(symbol, side, quantity-closeQty, entryPrice, markPrice, buffer, action, deferBreakeven), nil
}

func (at *AutoTrader) protectionCloseQuantity(quantity, markPrice, ratio float64) (float64, bool) {
	return at.protectionCloseQuantityWith(at.protectorEngine(), quantity, markPrice, ratio)
}

func (at *AutoTrader) protectionCloseQuantityWith(e *protectorEngine, quantity, markPrice, ratio float64) (float64, bool) {
	if quantity <= 0 || ratio <= 0 {
		return 0, true
	}
	closeQty := quantity * ratio
	minNotional := at.minProtectionCloseNotionalWith(e)
	if closeQty*markPrice < minNotional || (quantity-closeQty)*markPrice < minNotional {
		return quantity, true
	}
	return closeQty, false
}

func (at *AutoTrader) minProtectionCloseNotional() float64 {
	return at.minProtectionCloseNotionalWith(at.protectorEngine())
}

func (at *AutoTrader) minProtectionCloseNotionalWith(e *protectorEngine) float64 {
	if at.config.StrategyConfig != nil && at.config.StrategyConfig.RiskControl.MinPositionSize > 0 {
		return at.config.StrategyConfig.RiskControl.MinPositionSize
	}
	return e.cfg.MinCloseNotional
}

// rebuildProtectionStopsWithBuffer re-protects the remainder after a partial
// with a stop at breakeven +/- buffer (fraction, e.g. 0.0015 = 0.15%), or at
// the position's active stop when that is more protective (F29: never
// loosen), and records the placed stop in the protection state.
func (at *AutoTrader) rebuildProtectionStopsWithBuffer(symbol, side string, remainingQty, entryPrice, buffer float64) (bool, error) {
	return at.rebuildProtectionStopsAt(symbol, side, remainingQty, entryPrice, 0, buffer, false)
}

// rebuildProtectionStopsAt places the remainder's stop after a partial.
//   - #93 / AUD-D1: with a known mark, the stop is clamped to the protective
//     side of mark (isStopOnProtectiveSide). The exchange would reject a stop
//     on the wrong side ("would immediately trigger") after the old stop was
//     cancelled. If no valid clamped stop exists, the remainder is closed
//     deliberately instead of through the error path.
//   - #93 / AUD-D5: only stops are cancelled and replaced; the side's
//     take-profit is never cancelled here (reprotectAfterPartialAt re-places
//     one only when none is open).
func (at *AutoTrader) rebuildProtectionStopsAt(symbol, side string, remainingQty, entryPrice, markPrice, buffer float64, deferBreakeven bool) (bool, error) {
	if remainingQty <= 0 {
		return false, nil
	}
	state := at.protectionStateFor(symbol, side)
	stopPrice := partialRebuildStopPrice(state, side, entryPrice, buffer, deferBreakeven)
	if deferBreakeven && markPrice > 0 && !isStopOnProtectiveSide(side, stopPrice, markPrice) {
		// U29: the kept stop has already been crossed by the mark; the
		// exchange-side stop is the one that should have fired. Leave
		// it in place rather than clamping to the mark (which would
		// tighten the runner out) or closing the remainder.
		logger.Infof("  🛡 [PROTECTOR] %s %s breakeven deferred (U29): kept stop %.8f is on the wrong side of mark %.8f; leaving the existing stop in place", symbol, side, stopPrice, markPrice)
		return false, nil
	}
	if markPrice > 0 && !isStopOnProtectiveSide(side, stopPrice, markPrice) {
		clamped, ok := clampStopToProtectiveSide(side, markPrice, buffer)
		if !ok {
			logger.Warnf("  🛡 [PROTECTOR] %s %s rebuild stop %.8f is on the wrong side of mark %.8f and cannot be clamped; closing the remainder deliberately", symbol, side, stopPrice, markPrice)
			if err := at.closeProtectedPosition(symbol, side, 0, "rebuild_stop_unclampable"); err != nil {
				return false, err
			}
			return true, nil
		}
		logger.Infof("  🛡 [PROTECTOR] %s %s rebuild stop %.8f is on the wrong side of mark %.8f; clamped to %.8f", symbol, side, stopPrice, markPrice, clamped)
		stopPrice = clamped
	}
	// F27/F28: side-scoped owned cancel (stops only, D5), then a confirmed replacement.
	closedAll, err := at.replaceProtectiveStop(symbol, side, remainingQty, stopPrice, true)
	if state != nil && !closedAll && (err == nil || errors.Is(err, errProtectionCancelUnconfirmed)) {
		at.protectionStateMutex.Lock()
		state.ActiveStopLoss = stopPrice
		at.protectionStateMutex.Unlock()
	}
	return closedAll, err
}

// clampStopToProtectiveSide is the closest valid stop on the protective side
// of mark: one buffer away from it (at least 0.05%). ok=false when no valid
// stop exists.
func clampStopToProtectiveSide(side string, markPrice, buffer float64) (float64, bool) {
	if markPrice <= 0 {
		return 0, false
	}
	gap := buffer
	if gap < 0.0005 {
		gap = 0.0005
	}
	stop := markPrice * (1 + gap)
	if side == "long" {
		stop = markPrice * (1 - gap)
	}
	if !isStopOnProtectiveSide(side, stop, markPrice) {
		return 0, false
	}
	return stop, true
}

// protectionStateFor returns the protection state of a position, or nil.
func (at *AutoTrader) protectionStateFor(symbol, side string) *positionProtectionState {
	at.protectionStateMutex.Lock()
	defer at.protectionStateMutex.Unlock()
	return at.protectionState[symbol+"_"+side]
}

func (at *AutoTrader) closeProtectedPosition(symbol, side string, quantity float64, closeReason string) error {
	switch side {
	case "long":
		order, err := at.trader.CloseLong(symbol, quantity)
		if err != nil {
			return err
		}
		logger.Infof("✅ Protected close long succeeded, order ID: %v, qty: %.8f", order["orderId"], quantity)
	case "short":
		order, err := at.trader.CloseShort(symbol, quantity)
		if err != nil {
			return err
		}
		logger.Infof("✅ Protected close short succeeded, order ID: %v, qty: %.8f", order["orderId"], quantity)
	default:
		return fmt.Errorf("unknown position direction: %s", side)
	}
	at.markPendingProtectedClose(symbol, side, closeReason)
	if quantity <= 0 {
		at.markLifecycleClosed(symbol, side, "closed by the protector: "+closeReason)
	}
	return nil
}

func (at *AutoTrader) markPendingProtectedClose(symbol, side, closeReason string) {
	if at.store == nil || symbol == "" || closeReason == "" {
		return
	}
	pos, err := at.store.Position().GetOpenPositionBySymbol(at.id, symbol, strings.ToUpper(side))
	if err != nil || pos == nil {
		if err != nil {
			logger.Infof("⚠️ Failed to load position for protected close reason (%s %s): %v", symbol, side, err)
		}
		if err := at.store.Position().RecordPendingCloseIntent(at.id, symbol, side, closeReason, "system_protector"); err != nil {
			logger.Infof("⚠️ Failed to record pending protected close reason (%s %s %s): %v", symbol, side, closeReason, err)
		}
		return
	}
	if err := at.store.Position().MarkPositionCloseIntent(pos.ID, closeReason, "system_protector"); err != nil {
		logger.Infof("⚠️ Failed to mark protected close reason (%s %s %s): %v", symbol, side, closeReason, err)
	}
}

// emergencyClosePosition emergency close position function
func (at *AutoTrader) emergencyClosePosition(symbol, side string) error {
	switch side {
	case "long":
		order, err := at.trader.CloseLong(symbol, 0) // 0 = close all
		if err != nil {
			return err
		}
		logger.Infof("✅ Emergency close long position succeeded, order ID: %v", order["orderId"])
	case "short":
		order, err := at.trader.CloseShort(symbol, 0) // 0 = close all
		if err != nil {
			return err
		}
		logger.Infof("✅ Emergency close short position succeeded, order ID: %v", order["orderId"])
	default:
		return fmt.Errorf("unknown position direction: %s", side)
	}

	return nil
}

// GetPeakPnLCache gets peak profit cache
func (at *AutoTrader) GetPeakPnLCache() map[string]float64 {
	at.peakPnLCacheMutex.RLock()
	defer at.peakPnLCacheMutex.RUnlock()

	// Return a copy of the cache
	cache := make(map[string]float64)
	for k, v := range at.peakPnLCache {
		cache[k] = v
	}
	return cache
}

// UpdatePeakPnL updates peak profit cache
func (at *AutoTrader) UpdatePeakPnL(symbol, side string, currentPnLPct float64) {
	at.peakPnLCacheMutex.Lock()

	posKey := symbol + "_" + side
	raised := false
	if peak, exists := at.peakPnLCache[posKey]; exists {
		// Update peak (if long, take larger value; if short, currentPnLPct is negative, also compare)
		if currentPnLPct > peak {
			at.peakPnLCache[posKey] = currentPnLPct
			raised = true
		}
	} else {
		// First time recording
		at.peakPnLCache[posKey] = currentPnLPct
		raised = true
	}
	at.peakPnLCacheMutex.Unlock()
	if raised {
		at.persistPeakPnL(symbol, side, currentPnLPct) // #93 / AUD-D4
	}
}

func (at *AutoTrader) ensurePeakPnLCacheInitialized(symbol, side string, currentPnLPct float64, openedAt time.Time) float64 {
	posKey := symbol + "_" + side
	at.peakPnLCacheMutex.RLock()
	if peak, exists := at.peakPnLCache[posKey]; exists {
		at.peakPnLCacheMutex.RUnlock()
		return peak
	}
	at.peakPnLCacheMutex.RUnlock()

	peak := currentPnLPct
	// #93 / AUD-D4: the peak comes from the lifecycle record, never from
	// the last 20 prompts.
	if persisted := at.persistedPeakPnL(symbol, side); persisted > peak {
		peak = persisted
		logger.Infof("📈 Restored position peak PnL from the lifecycle record: %s %s peak=%.2f%%", symbol, side, peak)
	}

	at.peakPnLCacheMutex.Lock()
	if at.peakPnLCache == nil {
		at.peakPnLCache = make(map[string]float64)
	}
	if existing, exists := at.peakPnLCache[posKey]; exists && existing > peak {
		peak = existing
	} else {
		at.peakPnLCache[posKey] = peak
	}
	at.peakPnLCacheMutex.Unlock()
	return peak
}

// ClearPeakPnLCache clears peak cache for specified position
func (at *AutoTrader) ClearPeakPnLCache(symbol, side string) {
	at.peakPnLCacheMutex.Lock()
	defer at.peakPnLCacheMutex.Unlock()

	posKey := symbol + "_" + side
	delete(at.peakPnLCache, posKey)
	at.lifecycleRows.drop(posKey) // a new open gets its own row
	at.protectionStateMutex.Lock()
	defer at.protectionStateMutex.Unlock()
	delete(at.protectionState, posKey)
}

// ============================================================================
// Risk Control Helpers
// ============================================================================

// isBTCETH checks if a symbol is BTC or ETH
func isBTCETH(symbol string) bool {
	symbol = strings.ToUpper(symbol)
	return strings.HasPrefix(symbol, "BTC") || strings.HasPrefix(symbol, "ETH")
}

// enforcePositionValueRatio checks and enforces position value ratio limits (CODE ENFORCED)
// Returns the adjusted position size (capped if necessary) and whether the position was capped
// positionSizeUSD: the original position size in USD
// equity: the account equity
// symbol: the trading symbol
func (at *AutoTrader) enforcePositionValueRatio(positionSizeUSD float64, equity float64, symbol string) (float64, bool) {
	if at.config.StrategyConfig == nil {
		return positionSizeUSD, false
	}

	// #95: effective ratio from the resolver (defaults 5x BTC/ETH, 1x alts).
	resolved := at.resolved()
	maxPositionValueRatio := resolved.AltcoinPositionValueRatio
	if isBTCETH(symbol) {
		maxPositionValueRatio = resolved.BTCETHPositionValueRatio
	}

	// Calculate max allowed position value = equity × ratio
	maxPositionValue := equity * maxPositionValueRatio

	// Check if position size exceeds limit
	if positionSizeUSD > maxPositionValue {
		logger.Infof("  ⚠️ [RISK CONTROL] Position %.2f USDT exceeds limit (equity %.2f × %.1fx = %.2f USDT max for %s), capping",
			positionSizeUSD, equity, maxPositionValueRatio, maxPositionValue, symbol)
		return maxPositionValue, true
	}

	return positionSizeUSD, false
}

// enforceMinPositionSize checks minimum position size (CODE ENFORCED)
func (at *AutoTrader) enforceMinPositionSize(positionSizeUSD float64) error {
	if at.config.StrategyConfig == nil {
		return nil
	}

	minSize := at.resolved().MinPositionSizeUSD // #95 (default 12 USDT)

	if positionSizeUSD < minSize {
		return fmt.Errorf("❌ [RISK CONTROL] Position %.2f USDT below minimum (%.2f USDT)", positionSizeUSD, minSize)
	}
	return nil
}

// enforceMaxPositions checks maximum positions count (CODE ENFORCED). The
// strategy's max_positions is authoritative (#77): a missing or invalid value
// blocks the open with a validation error instead of defaulting to 3.
func (at *AutoTrader) enforceMaxPositions(currentPositionCount int) error {
	if at.config.StrategyConfig == nil {
		return nil
	}

	resolved := at.resolved() // #95
	maxPositions, err := resolved.MaxPositions, resolved.MaxPositionsErr
	if err != nil {
		return fmt.Errorf("❌ [RISK CONTROL] open blocked: %w", err)
	}

	if currentPositionCount >= maxPositions {
		return fmt.Errorf("❌ [RISK CONTROL] Already at max positions (%d/%d)", currentPositionCount, maxPositions)
	}
	return nil
}

// Reason codes for the max margin usage gate (#159). They are embedded in
// the rejection error so they land in the decision record and the log like
// the other risk rejections.
const (
	marginUsageExceededCode        = "margin_usage_exceeded"
	marginUsageDataUnavailableCode = "margin_usage_data_unavailable"
)

// accountMarginFigures extracts the account-level figures the margin usage
// gate needs from a trader balance map (the map GetBalance already returns
// to the open path; no extra exchange call is made). Equity is the
// account-level margin balance: totalEquity when the adapter provides it,
// else totalWalletBalance + totalUnrealizedProfit (the derivation
// auto_trader_decision.go uses). Used margin is the adapter's
// totalInitialMargin when provided (Binance and Aster expose it from the
// same account response), else equity - availableBalance, which on
// cross-margin accounts equals the initial margin locked by positions and
// open orders. ok is false when the figures cannot be obtained or are
// inconsistent, so the caller can fail closed.
func accountMarginFigures(balance map[string]interface{}) (usedMargin, equity float64, ok bool) {
	if balance == nil {
		return 0, 0, false
	}
	if eq, isFloat := balance["totalEquity"].(float64); isFloat && eq > 0 {
		equity = eq
	} else if wallet, isFloat := balance["totalWalletBalance"].(float64); isFloat {
		upl, _ := balance["totalUnrealizedProfit"].(float64)
		equity = wallet + upl
	}
	if equity <= 0 {
		return 0, 0, false
	}
	if im, isFloat := balance["totalInitialMargin"].(float64); isFloat {
		if im < 0 {
			return 0, 0, false
		}
		return im, equity, true
	}
	avail, isFloat := balance["availableBalance"].(float64)
	if !isFloat {
		return 0, 0, false
	}
	used := equity - avail
	if used < 0 {
		return 0, 0, false
	}
	return used, equity, true
}

// enforceMaxMarginUsage checks the strategy's max_margin_usage limit
// (CODE ENFORCED, #159): before opening a position, the projected account
// margin usage after the order — (current used margin + the new position's
// initial margin) / account equity — must not exceed the limit. The new
// position's initial margin is positionSizeUSD / leverage, the same
// derivation the open path's affordability check uses. A configured value
// of 0 or negative disables the gate. The gate fails closed: when the
// account figures cannot be obtained it rejects with
// margin_usage_data_unavailable instead of silently skipping the check.
// It is only called from the open executors; closes, stop-loss and
// take-profit paths never consult it.
// pendingConditionalInitialMarginLocked sums initial margin (PositionSizeUSD /
// Leverage) reserved by currently pending conditional entries (U11 F10).
// Caller must hold at.conditional.mu.
func (at *AutoTrader) pendingConditionalInitialMarginLocked() float64 {
	total := 0.0
	for _, p := range at.conditional.pending {
		if p == nil {
			continue
		}
		if p.Decision.PositionSizeUSD > 0 && p.Decision.Leverage > 0 {
			total += p.Decision.PositionSizeUSD / float64(p.Decision.Leverage)
		}
	}
	return total
}

func (at *AutoTrader) pendingConditionalInitialMargin() float64 {
	at.conditional.mu.Lock()
	defer at.conditional.mu.Unlock()
	return at.pendingConditionalInitialMarginLocked()
}

// applyConditionalRegistrationEffectiveSizing applies the exact same Stage-C
// sizing reductions and exchange leverage cap that the market open path applies
// before enforceMaxMarginUsage (U11c N1), so registration-time max_margin_usage
// checks and stored pending margin (p.Decision.PositionSizeUSD / Leverage)
// reflect the effective figures the market path will actually execute at fire.
func (at *AutoTrader) applyConditionalRegistrationEffectiveSizing(candidate *kernel.CandidateCoin, decision *kernel.Decision, balance map[string]interface{}, trigger float64, side string) error {
	if decision == nil {
		return nil
	}
	// 1. Stage-C guard reductions (same helpers as evaluateHunterV7ExecutionGuardAtPrice).
	applyHunterV7RiskSizingPolicy(candidate, decision)
	at.capHunterV7LowLiquidityPosition(decision, candidate)

	// 2. Account-equity position value ratio cap (same derivation as executeOpen*WithRecord).
	var availableBalance float64
	var hasAvail bool
	var equity float64
	if balance != nil {
		availableBalance, hasAvail = balance["availableBalance"].(float64)
		if eq, ok := balance["totalEquity"].(float64); ok && eq > 0 {
			equity = eq
		} else if eq, ok := balance["totalWalletBalance"].(float64); ok && eq > 0 {
			equity = eq
		} else if hasAvail && availableBalance > 0 {
			equity = availableBalance
		}
	}
	if equity > 0 {
		if adjustedSize, wasCapped := at.enforcePositionValueRatio(decision.PositionSizeUSD, equity, decision.Symbol); wasCapped {
			decision.PositionSizeUSD = adjustedSize
		}
	}

	// 3. Exchange leverage cap (same helper as executeOpen*WithRecord).
	decision.Leverage = at.resolveEffectiveLeverage(decision.Symbol, decision.Leverage)

	// 4. Affordability auto-reduction (same formula as executeOpen*WithRecord).
	if hasAvail && decision.Leverage > 0 {
		marginFactor := 1.01/float64(decision.Leverage) + 0.001
		maxAffordablePositionSize := availableBalance / marginFactor
		if maxAffordablePositionSize < 0 {
			maxAffordablePositionSize = 0
		}
		if decision.PositionSizeUSD > maxAffordablePositionSize {
			adjustedSize := maxAffordablePositionSize * 0.98
			logger.Infof("  ⚠️ [HUNTER V7 CONDITIONAL] Position size %.2f exceeds max affordable %.2f, auto-reducing to %.2f",
				decision.PositionSizeUSD, maxAffordablePositionSize, adjustedSize)
			decision.PositionSizeUSD = adjustedSize
		}
	}

	// 5. Single-trade loss limit at trigger price (same helper as executeOpen*WithRecord).
	if equity > 0 && trigger > 0 {
		if adjustedSize, wasCapped, err := at.enforceSingleTradeLossLimit(decision, trigger, equity, side); err != nil {
			return err
		} else if wasCapped {
			decision.PositionSizeUSD = adjustedSize
		}
	}
	return nil
}

// enforceConditionalRegistrationMarginUsage applies the max_margin_usage gate
// during pending conditional entry registration, accounting for all existing
// pending entries' initial margin (U11 F10). Fails closed when figures are
// unavailable — never silently skips.
func (at *AutoTrader) enforceConditionalRegistrationMarginUsage(balance map[string]interface{}, pendingMargin, positionSizeUSD float64, leverage int) error {
	return at.enforceMaxMarginUsageWithPendingMargin(balance, pendingMargin, positionSizeUSD, leverage)
}

// enforceMaxMarginUsage checks the strategy's max_margin_usage limit
// against account-level margin plus any pending conditional entries' reserved
// initial margin: (usedMargin + pendingMargin + positionSizeUSD/leverage) /
// equity <= maxMarginUsage. It shares the exact balance-field and
// used-margin derivation the open path's affordability check uses. A
// configured value of 0 or negative disables the gate. The gate fails closed:
// when the account figures cannot be obtained it rejects with
// margin_usage_data_unavailable instead of silently skipping the check.
// It is only called from the open executors; closes, stop-loss and
// take-profit paths never consult it.
func (at *AutoTrader) enforceMaxMarginUsage(balance map[string]interface{}, positionSizeUSD float64, leverage int) error {
	return at.enforceMaxMarginUsageWithPendingMargin(balance, at.pendingConditionalInitialMargin(), positionSizeUSD, leverage)
}

func (at *AutoTrader) enforceMaxMarginUsageWithPendingMargin(balance map[string]interface{}, pendingMargin, positionSizeUSD float64, leverage int) error {
	if at.config.StrategyConfig == nil {
		return nil
	}

	maxMarginUsage := at.resolved().MaxMarginUsage
	if maxMarginUsage <= 0 {
		return nil // 0 or negative disables the gate
	}

	if leverage <= 0 || positionSizeUSD < 0 {
		return fmt.Errorf("❌ [RISK CONTROL] %s: cannot compute the new position's initial margin (size %.2f USD, leverage %d)",
			marginUsageDataUnavailableCode, positionSizeUSD, leverage)
	}

	usedMargin, equity, ok := accountMarginFigures(balance)
	if !ok {
		return fmt.Errorf("❌ [RISK CONTROL] %s: account margin/equity figures unavailable, blocking open (fail closed)",
			marginUsageDataUnavailableCode)
	}
	if pendingMargin < 0 {
		pendingMargin = 0
	}

	newInitialMargin := positionSizeUSD / float64(leverage)
	projectedUsage := (usedMargin + pendingMargin + newInitialMargin) / equity
	if projectedUsage > maxMarginUsage {
		if pendingMargin > 0 {
			return fmt.Errorf("❌ [RISK CONTROL] %s: projected margin usage %.1f%% (used %.2f + pending %.2f + new initial margin %.2f) / equity %.2f exceeds max_margin_usage %.1f%%",
				marginUsageExceededCode, projectedUsage*100, usedMargin, pendingMargin, newInitialMargin, equity, maxMarginUsage*100)
		}
		return fmt.Errorf("❌ [RISK CONTROL] %s: projected margin usage %.1f%% (used %.2f + new initial margin %.2f) / equity %.2f exceeds max_margin_usage %.1f%%",
			marginUsageExceededCode, projectedUsage*100, usedMargin, newInitialMargin, equity, maxMarginUsage*100)
	}
	return nil
}

func (at *AutoTrader) isHunterV7Strategy() bool {
	if at == nil || at.config.StrategyConfig == nil {
		return false
	}
	return strings.EqualFold(at.config.StrategyConfig.CoinSource.SourceType, "hunter_v7")
}

func (at *AutoTrader) maxEntryPriceDeviationPct() float64 {
	if at == nil || at.config.StrategyConfig == nil {
		return 0
	}
	return at.resolved().MaxEntryDriftPct // #95 (hunter_v7 default 0.5)
}

// decisionMaxEntryPriceDeviationPct is the U9 per-class drift limit for one
// decision: the selected candidate's class-profile value when the kernel
// hydrated one (Decision.HunterV7MaxDriftPct), else the strategy limit.
func (at *AutoTrader) decisionMaxEntryPriceDeviationPct(decision *kernel.Decision) float64 {
	if decision != nil && decision.HunterV7MaxDriftPct > 0 {
		return decision.HunterV7MaxDriftPct
	}
	return at.maxEntryPriceDeviationPct()
}

// decisionDriftReferencePrice is the price the entry drift of one decision
// is measured from (U9): the signal's trigger price when its class profile
// selects "trigger" and the candidate carries one, else fallback (the
// decision price, the owner default).
func decisionDriftReferencePrice(decision *kernel.Decision, fallback float64) float64 {
	if decision != nil && decision.HunterV7DriftReference == store.V7DriftReferenceTrigger && decision.HunterV7TriggerPrice > 0 {
		return decision.HunterV7TriggerPrice
	}
	return fallback
}

// microPriceConsistencyMaxPct is the micro-refresh price consistency bound
// (U9, was the 0.45 literal).
func (at *AutoTrader) microPriceConsistencyMaxPct() float64 {
	if at == nil || at.config.StrategyConfig == nil {
		return store.DefaultMicroPriceConsistencyMaxPct
	}
	return at.config.StrategyConfig.RiskControl.EffectiveMicroPriceConsistencyMaxPct()
}

func (at *AutoTrader) maxSingleTradeLossPct() float64 {
	if at == nil || at.config.StrategyConfig == nil {
		return 0
	}
	return at.resolved().MaxSingleTradeLossPct // #95 (hunter_v7 default 8.0)
}

func (at *AutoTrader) maxTakeProfitPriceMovePct() float64 {
	if at == nil || at.config.StrategyConfig == nil {
		return 0
	}
	riskControl := at.config.StrategyConfig.RiskControl
	if pct := at.config.StrategyConfig.RiskControl.MaxTakeProfitPriceMovePct; pct > 0 {
		if at.isHunterV7Strategy() {
			return at.ensureHunterV7FeasibleTakeProfitCap(pct)
		}
		return pct
	}
	if at.isHunterV7Strategy() {
		pct := at.resolved().MaxTakeProfitMovePct // #95 (default 3.0)
		if riskControl.MinRiskRewardRatio > 0 || riskControl.MinStopLossPriceMovePct > 0 || riskControl.MaxEntryPriceDeviationPct > 0 {
			pct = at.ensureHunterV7FeasibleTakeProfitCap(pct)
		}
		return pct
	}
	return 0
}

func (at *AutoTrader) ensureHunterV7FeasibleTakeProfitCap(pct float64) float64 {
	if at == nil || at.config.StrategyConfig == nil || !at.isHunterV7Strategy() {
		return pct
	}
	riskControl := at.config.StrategyConfig.RiskControl
	return kernel.HunterV7EffectiveExecutionGeometry(
		pct,
		riskControl.MinStopLossPriceMovePct,
		riskControl.MaxEntryPriceDeviationPct,
		riskControl.MinRiskRewardRatio,
		true,
	).MaxTPMovePct
}

func (at *AutoTrader) minStopLossPriceMovePct() float64 {
	if at == nil || at.config.StrategyConfig == nil {
		return 0
	}
	if pct := at.config.StrategyConfig.RiskControl.MinStopLossPriceMovePct; pct > 0 {
		return pct
	}
	if at.isHunterV7Strategy() {
		return 2.0
	}
	return 0
}

// decisionMinStopLossPriceMovePct is the executor's minimum stop distance
// for one decision: the selected candidate's own floor when the kernel
// hydrated one (Task-2 candidates, U4/P2b: Decision.HunterV7MinStopPct, from
// the same RiskControlConfig.EffectiveT2MinStopLossPriceMovePct the assembly
// check used), else the strategy floor as before.
func (at *AutoTrader) decisionMinStopLossPriceMovePct(decision *kernel.Decision) float64 {
	if decision != nil && decision.HunterV7MinStopPct > 0 {
		return decision.HunterV7MinStopPct
	}
	return at.minStopLossPriceMovePct()
}

// decisionMaxTakeProfitPriceMovePct is the executor's TP1 distance cap for
// one decision: the selected candidate's class-profile cap when the kernel
// hydrated one (U6: Decision.HunterV7MaxTPPct, already feasibility-raised),
// else the strategy cap as before.
func (at *AutoTrader) decisionMaxTakeProfitPriceMovePct(decision *kernel.Decision) float64 {
	if decision != nil && decision.HunterV7MaxTPPct > 0 {
		return decision.HunterV7MaxTPPct
	}
	return at.maxTakeProfitPriceMovePct()
}

// capTakeProfitToTP1 bounds the take-profit to the configured max price move
// from the entry. In geometry_repair=reject it never rewrites the TP: a TP
// beyond the cap rejects the open instead (#92 / AUD-C2).
//
// U27: a hydrated failed-swing level cap (Decision.HunterV7TPLevelCap)
// bounds the TP independently of the distance cap: for extension-tagged
// candidates the TP may not be priced through a swing level the market
// already tested and rejected. Same repair/reject contract.
func (at *AutoTrader) capTakeProfitToTP1(decision *kernel.Decision, currentPrice float64, side string) (bool, error) {
	if decision == nil || currentPrice <= 0 || decision.TakeProfit <= 0 {
		return false, nil
	}
	wasCapped := false
	if decision.HunterV7TPLevelCap > 0 {
		levelCap := decision.HunterV7TPLevelCap
		beyond := (side == "long" && decision.TakeProfit > levelCap) ||
			(side == "short" && decision.TakeProfit < levelCap)
		if beyond {
			if at.hunterV7GeometryRejectMode() {
				return false, fmt.Errorf("❌ [HUNTER V7 CONTRACT] %s %s rejected: take_profit %.8f is beyond the failed-swing level cap %.8f (take_profit_beyond_level_cap)", decision.Symbol, decision.Action, decision.TakeProfit, levelCap)
			}
			logger.Infof("  ⚠ [RISK CONTROL] %s take_profit %.8f is beyond the failed-swing level cap %.8f; capping TP1 to the level",
				decision.Symbol, decision.TakeProfit, levelCap)
			decision.TakeProfit = levelCap
			wasCapped = true
		}
	}
	maxMovePct := at.decisionMaxTakeProfitPriceMovePct(decision)
	if maxMovePct <= 0 {
		return wasCapped, nil
	}
	maxMove := currentPrice * maxMovePct / 100
	capped := 0.0
	switch side {
	case "long":
		if maxTP := currentPrice + maxMove; decision.TakeProfit > maxTP {
			capped = maxTP
		}
	case "short":
		if minTP := currentPrice - maxMove; decision.TakeProfit < minTP {
			capped = minTP
		}
	}
	if capped <= 0 {
		return wasCapped, nil
	}
	if at.hunterV7GeometryRejectMode() {
		return false, fmt.Errorf("❌ [HUNTER V7 CONTRACT] %s %s rejected: take_profit %.8f is more than %.2f%% from entry %.8f (cap %.8f); geometry_repair=reject does not rewrite it (take_profit_beyond_cap)",
			decision.Symbol, decision.Action, decision.TakeProfit, maxMovePct, currentPrice, capped)
	}
	logger.Infof("  ⚠ [RISK CONTROL] %s take_profit %.8f is too far from entry %.8f (max %.2f%%); capping TP1 to %.8f",
		decision.Symbol, decision.TakeProfit, currentPrice, maxMovePct, capped)
	decision.TakeProfit = capped
	return true, nil
}

func (at *AutoTrader) enforceSingleTradeLossLimit(decision *kernel.Decision, currentPrice, equity float64, side string) (float64, bool, error) {
	maxLossPct := at.maxSingleTradeLossPct()
	if decision == nil || maxLossPct <= 0 || currentPrice <= 0 || equity <= 0 || decision.PositionSizeUSD <= 0 || decision.StopLoss <= 0 {
		return decision.PositionSizeUSD, false, nil
	}

	var riskDistance float64
	switch side {
	case "long":
		riskDistance = currentPrice - decision.StopLoss
	case "short":
		riskDistance = decision.StopLoss - currentPrice
	default:
		return decision.PositionSizeUSD, false, nil
	}
	if riskDistance <= 0 {
		return decision.PositionSizeUSD, false, nil
	}

	stopLossMovePct := riskDistance / currentPrice
	estimatedLoss := decision.PositionSizeUSD * stopLossMovePct
	maxLossUSD := equity * maxLossPct / 100
	if estimatedLoss <= maxLossUSD {
		return decision.PositionSizeUSD, false, nil
	}

	maxPositionSize := maxLossUSD / stopLossMovePct
	if maxPositionSize <= 0 {
		return decision.PositionSizeUSD, false, fmt.Errorf("❌ [RISK CONTROL] Invalid stop-loss risk for %s", decision.Symbol)
	}
	logger.Infof("  ⚠️ [RISK CONTROL] %s estimated SL loss %.2f USDT exceeds %.2f%% equity cap %.2f USDT; reducing position %.2f → %.2f USDT",
		decision.Symbol, estimatedLoss, maxLossPct, maxLossUSD, decision.PositionSizeUSD, maxPositionSize)
	return maxPositionSize, true, nil
}

// recheckRiskAfterPreflight re-runs the price- and stop-dependent open
// checks on the post-preflight state (#129 / Audit R2 H4):
// refreshHunterV7OpenPreflight re-reads the executable price (up to the
// drift limit) and repairHunterV7OpenDecision may widen the stop, so the
// single-trade loss limit sized before the refresh no longer holds. The
// loss limit is applied again at finalPrice with the repaired stop (it may
// only shrink the position), then the minimum size and validateOpenDecision.
// It returns the position size to open; any failure blocks the open with
// the blocked reason post_preflight_risk_recheck.
func (at *AutoTrader) recheckRiskAfterPreflight(decision *kernel.Decision, finalPrice, equity float64, side string) (size float64, reduced bool, err error) {
	block := func(e error) error {
		return fmt.Errorf("❌ [RISK CONTROL] %s %s blocked after the preflight refresh (post_preflight_risk_recheck): %w", decision.Symbol, side, e)
	}
	size, reduced, err = at.enforceSingleTradeLossLimit(decision, finalPrice, equity, side)
	if err != nil {
		return decision.PositionSizeUSD, false, block(err)
	}
	if reduced {
		decision.PositionSizeUSD = size
	}
	if err := at.enforceMinPositionSize(decision.PositionSizeUSD); err != nil {
		return decision.PositionSizeUSD, reduced, block(err)
	}
	if err := at.validateOpenDecision(decision, finalPrice, side); err != nil {
		return decision.PositionSizeUSD, reduced, block(err)
	}
	return decision.PositionSizeUSD, reduced, nil
}

// hunterV7GeometryRejectMode reports whether the strategy runs the
// reject-not-repair open contract (RiskControl.GeometryRepair == "reject";
// F02/F05/F25).
func (at *AutoTrader) hunterV7GeometryRejectMode() bool {
	if !at.isHunterV7Strategy() {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(at.config.StrategyConfig.RiskControl.GeometryRepair), "reject")
}

// enforceHunterV7EntryContract applies the reject-mode drift contract
// before any sizing or repair: the LLM's `price` is the entry reference
// and must be present. It is never refreshed afterwards, so the drift
// checks in validateOpenDecision and the micro refresh measure the
// executable price against the price the LLM actually chose.
func (at *AutoTrader) enforceHunterV7EntryContract(decision *kernel.Decision) error {
	if decision == nil || !at.hunterV7GeometryRejectMode() {
		return nil
	}
	if decision.Price <= 0 {
		return fmt.Errorf("❌ [HUNTER V7 CONTRACT] %s %s rejected: `price` (entry reference) is required under geometry_repair=reject (entry_price_missing)",
			decision.Symbol, decision.Action)
	}
	return nil
}

func (at *AutoTrader) repairHunterV7OpenDecision(decision *kernel.Decision, currentPrice float64, side string) bool {
	if decision == nil || !at.isHunterV7Strategy() || currentPrice <= 0 {
		return false
	}
	if at.hunterV7GeometryRejectMode() {
		// F05/F25: never rewrite the LLM's price, stop or take-profit.
		return false
	}
	if decision.Action != "open_long" && decision.Action != "open_short" {
		return false
	}

	changed := false
	if at.repairHunterV7DecisionPrice(decision, currentPrice, side) {
		changed = true
	}
	if at.repairHunterV7StopLossDistance(decision, currentPrice, side) {
		changed = true
	}
	if at.repairHunterV7RiskReward(decision, currentPrice, side) {
		changed = true
	}
	if changed {
		logger.Infof("  🛠️ [HUNTER V7 PREFLIGHT] %s repaired for execution: price=%.8f stop_loss=%.8f take_profit=%.8f",
			decision.Symbol, decision.Price, decision.StopLoss, decision.TakeProfit)
	}
	return changed
}

func (at *AutoTrader) repairHunterV7DecisionPrice(decision *kernel.Decision, currentPrice float64, side string) bool {
	if decision == nil || currentPrice <= 0 {
		return false
	}
	if decision.Price <= 0 {
		decision.Price = currentPrice
		// A missing price has no LLM reference; the first execution price
		// becomes the anchor so later passes cannot drift from it.
		decision.HunterV7OriginalPrice = currentPrice
		logger.Infof("  🛠 [HUNTER V7 PREFLIGHT] %s missing decision price; using execution price %.8f",
			decision.Symbol, currentPrice)
		return true
	}
	// #92 / AUD-C1: drift is always measured from the LLM's original price,
	// never from a price an earlier pass already re-anchored.
	if decision.HunterV7OriginalPrice <= 0 {
		decision.HunterV7OriginalPrice = decision.Price
	}
	origin := decision.HunterV7OriginalPrice

	maxDriftPct := at.decisionMaxEntryPriceDeviationPct(decision)
	if maxDriftPct <= 0 {
		return false
	}
	deviationPct := math.Abs(currentPrice-origin) / origin * 100
	if deviationPct <= maxDriftPct {
		return false
	}
	favorableDrift := (side == "long" && currentPrice < origin) || (side == "short" && currentPrice > origin)
	if favorableDrift && deviationPct <= 4.0 {
		logger.Infof("  🛠 [HUNTER V7 PREFLIGHT] %s favorable entry drift %.3f%% from LLM price %.8f > %.3f%%; refreshing decision price %.8f → %.8f and revalidating live geometry",
			decision.Symbol, deviationPct, origin, maxDriftPct, decision.Price, currentPrice)
		decision.Price = currentPrice
		return true
	}

	repairMaxPct := maxDriftPct + 0.10
	if repairMaxPct > 0.80 {
		repairMaxPct = 0.80
	}
	if deviationPct > repairMaxPct {
		return false
	}

	logger.Infof("  🛠 [HUNTER V7 PREFLIGHT] %s small entry drift %.3f%% from LLM price %.8f > %.3f%% but <= %.3f%% repair band; refreshing decision price %.8f → %.8f",
		decision.Symbol, deviationPct, origin, maxDriftPct, repairMaxPct, decision.Price, currentPrice)
	decision.Price = currentPrice
	return true
}

func (at *AutoTrader) repairHunterV7StopLossDistance(decision *kernel.Decision, currentPrice float64, side string) bool {
	if decision == nil || currentPrice <= 0 || decision.StopLoss <= 0 {
		return false
	}
	if at.isHunterV7Strategy() && decision.Price > 0 {
		maxDriftPct := at.decisionMaxEntryPriceDeviationPct(decision)
		if maxDriftPct > 0 {
			deviationPct := math.Abs(currentPrice-decision.Price) / decision.Price * 100
			favorableDrift := (side == "long" && currentPrice < decision.Price) || (side == "short" && currentPrice > decision.Price)
			repairMaxPct := maxDriftPct + 0.10
			if repairMaxPct > 0.80 {
				repairMaxPct = 0.80
			}
			if deviationPct > repairMaxPct && !(favorableDrift && deviationPct <= 4.0) {
				return false
			}
		}
	}
	// The edge-miss widening below enforces the decision's own minimum
	// (T2: U4/P2b). The wide-stop narrowing keeps the strategy floor: it is a
	// small-account sizing heuristic, not a minimum, and U4 changes only the
	// minimum (OD-10, O-3).
	minStopPct := at.decisionMinStopLossPriceMovePct(decision)
	if minStopPct <= 0 {
		return false
	}
	narrowBasePct := at.minStopLossPriceMovePct()

	var stopMovePct float64
	switch side {
	case "long":
		stopMovePct = (currentPrice - decision.StopLoss) / currentPrice * 100
	case "short":
		stopMovePct = (decision.StopLoss - currentPrice) / currentPrice * 100
	default:
		return false
	}
	if stopMovePct >= minStopPct {
		if at.isHunterV7Strategy() && narrowBasePct > 0 && stopMovePct > narrowBasePct+0.35 && stopMovePct <= 3.20 {
			targetStopPct := narrowBasePct + 0.10
			oldStop := decision.StopLoss
			switch side {
			case "long":
				decision.StopLoss = currentPrice * (1 - targetStopPct/100)
			case "short":
				decision.StopLoss = currentPrice * (1 + targetStopPct/100)
			}
			logger.Infof("  🛠️ [HUNTER V7 PREFLIGHT] %s stop distance %.3f%% is too wide for small-account execution; adjusting stop_loss %.8f → %.8f",
				decision.Symbol, stopMovePct, oldStop, decision.StopLoss)
			return true
		}
		return false
	}
	// If live price has already crossed the proposed stop/invalidation, the
	// setup is broken. Do not invent a new stop and chase the failed signal.
	if stopMovePct <= 0 {
		return false
	}
	// Only repair edge misses. For Hunter v7, the LLM can produce a valid stop
	// at decision price that becomes slightly too tight after allowed entry
	// drift; repair that execution-drift miss while still rejecting broken stops.
	repairFloorPct := minStopPct - 0.15
	if at.isHunterV7Strategy() {
		if maxDriftPct := at.decisionMaxEntryPriceDeviationPct(decision); maxDriftPct > 0 {
			repairFloorPct = math.Min(repairFloorPct, minStopPct-maxDriftPct-0.10)
		}
		if stopMovePct >= 0.75 {
			repairFloorPct = math.Min(repairFloorPct, 0.75)
		}
	}
	if stopMovePct < repairFloorPct {
		return false
	}

	targetStopPct := minStopPct + 0.03
	if at.isHunterV7Strategy() {
		targetStopPct = minStopPct + 0.10
	}
	oldStop := decision.StopLoss
	switch side {
	case "long":
		decision.StopLoss = currentPrice * (1 - targetStopPct/100)
	case "short":
		decision.StopLoss = currentPrice * (1 + targetStopPct/100)
	}
	logger.Infof("  🛠️ [HUNTER V7 PREFLIGHT] %s stop distance edge miss %.3f%% < %.3f%%; adjusting stop_loss %.8f → %.8f",
		decision.Symbol, stopMovePct, minStopPct, oldStop, decision.StopLoss)
	return true
}

// decisionMinRiskRewardRatio is the executor's RR floor for one decision:
// the selected candidate's own floor when the kernel hydrated one (Task-2
// candidates, U2/P2a: Decision.HunterV7MinRR, from the same
// RiskControlConfig.EffectiveT2MinRiskRewardRatio the validator used), else
// the strategy's MinRiskRewardRatio as before.
func (at *AutoTrader) decisionMinRiskRewardRatio(decision *kernel.Decision) float64 {
	if decision != nil && decision.HunterV7MinRR > 0 {
		return decision.HunterV7MinRR
	}
	if at == nil || at.config.StrategyConfig == nil {
		return 0
	}
	// #95: unset resolves to store.DefaultMinRiskRewardRatio (1.2).
	return at.resolved().MinRR
}

// hunterV7FeeNetCostPct is the strategy's effective OD-2 round-trip
// cost (fraction of the entry price) for fee-net RR at the executor
// (U22). It resolves exactly like the outcome tracker's setup
// (auto_trader.go): store.EffectiveV7OutcomeTags over
// CoinSource.Hunter.V7OutcomeTags, so an unset fee_net_cost_pct falls
// back to store.DefaultV7FeeNetCostPct.
func (at *AutoTrader) hunterV7FeeNetCostPct() float64 {
	if at == nil || at.config.StrategyConfig == nil {
		return store.DefaultV7FeeNetCostPct
	}
	var tags *store.V7OutcomeTagConfig
	if hunter := at.config.StrategyConfig.CoinSource.Hunter; hunter != nil {
		tags = hunter.V7OutcomeTags
	}
	return store.EffectiveV7OutcomeTags(tags).FeeNetCostPct
}

func (at *AutoTrader) repairHunterV7RiskReward(decision *kernel.Decision, currentPrice float64, side string) bool {
	if decision == nil || currentPrice <= 0 || decision.StopLoss <= 0 || decision.TakeProfit <= 0 {
		return false
	}
	minRR := at.decisionMinRiskRewardRatio(decision)
	if minRR <= 0 {
		return false
	}

	riskDistance := 0.0
	rewardDistance := 0.0
	switch side {
	case "long":
		riskDistance = currentPrice - decision.StopLoss
		rewardDistance = decision.TakeProfit - currentPrice
	case "short":
		riskDistance = decision.StopLoss - currentPrice
		rewardDistance = currentPrice - decision.TakeProfit
	default:
		return false
	}
	if riskDistance <= 0 || rewardDistance <= 0 {
		return false
	}
	// U22: the executor's RR check is fee-net, under the same OD-2
	// convention as the kernel gate and the outcome tracker
	// (store.V7FeeNetRRAtTP1): the round-trip cost is deducted from the
	// reward distance and added to the risk distance.
	fee := currentPrice * at.hunterV7FeeNetCostPct()
	ratio := (rewardDistance - fee) / (riskDistance + fee)
	if ratio >= minRR {
		return false
	}

	// The reward distance whose fee-net RR reaches the floor (+ buffer):
	// (R - fee) / (risk + fee) = minRR + 0.03.
	requiredReward := (minRR+0.03)*(riskDistance+fee) + fee
	maxMovePct := at.decisionMaxTakeProfitPriceMovePct(decision)
	maxReward := math.Inf(1)
	if maxMovePct > 0 {
		maxReward = currentPrice * maxMovePct / 100
	}
	if requiredReward > maxReward {
		return false
	}

	oldTP := decision.TakeProfit
	switch side {
	case "long":
		decision.TakeProfit = currentPrice + requiredReward
	case "short":
		decision.TakeProfit = currentPrice - requiredReward
	}
	logger.Infof("  🛠️ [HUNTER V7 PREFLIGHT] %s fee-net RR %.2f < %.2f; adjusting take_profit %.8f → %.8f",
		decision.Symbol, ratio, minRR, oldTP, decision.TakeProfit)
	return true
}

func (at *AutoTrader) refreshHunterV7OpenPreflight(ctx *kernel.Context, decision *kernel.Decision, currentPrice, decisionPriceBeforeRepair float64, side string) (float64, bool, error) {
	if decision == nil || !at.isHunterV7Strategy() || (decision.Action != "open_long" && decision.Action != "open_short") {
		return currentPrice, false, nil
	}
	var finalPrice float64
	if at.trader != nil {
		live, ok := at.freshOpenExecutionPrice(decision.Symbol, side)
		if !ok || !hunterV7FinitePositiveFloat(live) {
			return currentPrice, false, fmt.Errorf("❌ [HUNTER V7 LIVE TIMING] %s %s blocked (%s): fresh live orderbook/ticker quote unavailable during open preflight",
				decision.Symbol, decision.Action, store.V7BlockedReasonLivePriceTimingStale)
		}
		finalPrice = live
	} else {
		finalPrice = currentPrice
	}
	evidence, err := at.collectHunterV7RefreshEvidence(ctx, decision, side, finalPrice, decisionPriceBeforeRepair)
	if err != nil {
		return finalPrice, false, err
	}
	evidence.applyTo(hunterV7CandidateForDecision(ctx, decision))

	tpWasCapped, err := at.capTakeProfitToTP1(decision, finalPrice, side)
	if err != nil {
		return finalPrice, false, err
	}
	at.repairHunterV7OpenDecision(decision, finalPrice, side)
	if err := at.validateOpenDecision(decision, finalPrice, side); err != nil {
		return finalPrice, tpWasCapped, err
	}
	if err := at.validateHunterV7LiveOpenGuard(ctx, decision, side, finalPrice, decisionPriceBeforeRepair); err != nil {
		return finalPrice, tpWasCapped, err
	}
	return finalPrice, tpWasCapped, nil
}

// hunterV7RefreshEvidence is the Stage B output of the guard chain: what the
// live REST/orderbook refresh proved about the candidate. Collecting evidence
// never mutates anything; applyTo is the single Stage C entry that mints the
// fresh_* confirmation codes the later pure checks consume (U5.2).
type hunterV7RefreshEvidence struct {
	RestConfirmed  bool
	MicroConfirmed bool
}

func (ev hunterV7RefreshEvidence) applyTo(candidate *kernel.CandidateCoin) {
	if candidate == nil {
		return
	}
	if ev.RestConfirmed {
		candidate.V7ReasonCodes = appendIfMissingString(candidate.V7ReasonCodes, "fresh_rest_confirmed")
		candidate.V7DataFreshness.PriceAgeMs = 0
	}
	if ev.MicroConfirmed {
		candidate.V7ReasonCodes = appendIfMissingString(candidate.V7ReasonCodes, "fresh_micro_confirmed")
	}
}

// collectHunterV7RefreshEvidence runs the REST and orderbook micro-refresh
// verifications in their historical order and reports what they confirmed.
func (at *AutoTrader) collectHunterV7RefreshEvidence(ctx *kernel.Context, decision *kernel.Decision, side string, livePrice, decisionPriceBeforeRepair float64) (hunterV7RefreshEvidence, error) {
	var evidence hunterV7RefreshEvidence
	restConfirmed, err := at.verifyHunterV7RESTMicroRefresh(ctx, decision, side, livePrice)
	if err != nil {
		return evidence, err
	}
	evidence.RestConfirmed = restConfirmed
	microConfirmed, err := at.verifyHunterV7MicroRefresh(ctx, decision, side, livePrice, decisionPriceBeforeRepair)
	if err != nil {
		return evidence, err
	}
	evidence.MicroConfirmed = microConfirmed
	return evidence, nil
}

func (at *AutoTrader) verifyHunterV7MicroRefresh(ctx *kernel.Context, decision *kernel.Decision, side string, livePrice, decisionPriceBeforeRepair float64) (bool, error) {
	if ctx == nil || decision == nil || !at.isHunterV7Strategy() {
		return false, nil
	}
	candidate := hunterV7CandidateForDecision(ctx, decision)
	if candidate == nil || candidate.V7SetupType == "" {
		return false, nil
	}
	needsFreshBook := hunterV7NeedsFreshMicroRefresh(candidate)
	book, ok := at.hunterV7OrderBookMicroSnapshot(decision.Symbol, side)
	if !ok {
		if needsFreshBook {
			return false, fmt.Errorf("❌ [HUNTER V7 MICRO] %s %s blocked: fresh orderbook micro-refresh unavailable for high-risk signal (fresh_micro_confirmed_missing)",
				candidate.V7SetupType, decision.Symbol)
		}
		return false, nil
	}
	if book.SpreadPct > hunterV7MicroRefreshMaxSpreadPct {
		return false, fmt.Errorf("❌ [HUNTER V7 MICRO] %s %s blocked: orderbook spread %.3f%% exceeds %.3f%% (slippage_risk)",
			candidate.V7SetupType, decision.Symbol, book.SpreadPct, hunterV7MicroRefreshMaxSpreadPct)
	}
	referencePrice := decisionPriceBeforeRepair
	if referencePrice <= 0 {
		referencePrice = decision.Price
	}
	referencePrice = decisionDriftReferencePrice(decision, referencePrice)
	consistencyMax := at.microPriceConsistencyMaxPct()
	if referencePrice > 0 {
		driftPct := math.Abs(book.ExecutablePrice-referencePrice) / referencePrice * 100
		// U9: the per-class drift limit, capped by the consistency bound (the
		// pre-U9 rule min(strategy drift, 0.45) at defaults).
		maxDrift := consistencyMax
		if cfgDrift := at.decisionMaxEntryPriceDeviationPct(decision); cfgDrift > 0 && cfgDrift < maxDrift {
			maxDrift = cfgDrift
		}
		if needsFreshBook && driftPct > maxDrift {
			return false, fmt.Errorf("❌ [HUNTER V7 MICRO] %s %s blocked: executable price drift %.3f%% exceeds %.3f%% after micro-refresh (entry_drift)",
				candidate.V7SetupType, decision.Symbol, driftPct, maxDrift)
		}
	}
	if livePrice > 0 {
		bookDriftPct := math.Abs(book.ExecutablePrice-livePrice) / livePrice * 100
		if bookDriftPct > consistencyMax {
			return false, fmt.Errorf("❌ [HUNTER V7 MICRO] %s %s blocked: orderbook executable %.8f diverges from live price %.8f by %.3f%% (micro_price_mismatch)",
				candidate.V7SetupType, decision.Symbol, book.ExecutablePrice, livePrice, bookDriftPct)
		}
	}
	return true, nil
}

func (at *AutoTrader) verifyHunterV7RESTMicroRefresh(ctx *kernel.Context, decision *kernel.Decision, side string, livePrice float64) (bool, error) {
	if ctx == nil || decision == nil || !at.isHunterV7Strategy() {
		return false, nil
	}
	candidate := hunterV7CandidateForDecision(ctx, decision)
	if candidate == nil || candidate.V7SetupType == "" || !hunterV7NeedsFreshRESTRefresh(candidate) {
		return false, nil
	}
	se := at.snapshotEngine
	if se == nil && at.strategyEngine != nil {
		se = at.strategyEngine.GetSnapshotEngine()
	}
	if se == nil {
		return false, nil
	}

	refreshCtx, cancel := context.WithTimeout(context.Background(), hunterV7RESTRefreshTimeout)
	defer cancel()
	// U31: one retry after a short pause — a single transient refresh
	// failure must not void an otherwise valid open (observed live:
	// WLFIUSDT, cycle 156). The retry shares the same timeout budget.
	refreshed, err := refreshSymbolSnapshotWithRetry(refreshCtx, func(ctx context.Context) (*datafetch.SymbolSnapshot, error) {
		return se.RefreshSymbolSnapshot(ctx, decision.Symbol, datafetch.FastKlineIntervals, false)
	})
	if err != nil {
		return false, fmt.Errorf("❌ [HUNTER V7 REST] %s %s blocked: symbol REST micro-refresh failed before open: %v",
			candidate.V7SetupType, decision.Symbol, err)
	}
	if err := hunterV7ValidateRESTSnapshot(candidate, decision, side, livePrice, refreshed, at.microPriceConsistencyMaxPct()); err != nil {
		return false, err
	}
	return true, nil
}

func hunterV7NeedsFreshRESTRefresh(candidate *kernel.CandidateCoin) bool {
	if candidate == nil {
		return false
	}
	return hunterV7NeedsFreshMicroRefresh(candidate) ||
		containsStringValue(candidate.V7RiskTags, "event_flow_confirmation_needed") ||
		containsStringValue(candidate.V7RiskTags, "range_expansion_low_volume_followthrough") ||
		containsStringValue(candidate.V7RiskTags, "short_covering_not_new_long_build")
}

func hunterV7ValidateRESTSnapshot(candidate *kernel.CandidateCoin, decision *kernel.Decision, side string, livePrice float64, ss *datafetch.SymbolSnapshot, consistencyMax float64) error {
	if candidate == nil || decision == nil || ss == nil {
		return fmt.Errorf("❌ [HUNTER V7 REST] %s blocked: missing refreshed symbol snapshot (fresh_rest_missing)", decision.Symbol)
	}
	if ageMs, ok := latestKlineAgeMs(ss, "1m"); !ok || ageMs > hunterV7RESTRefreshMaxAgeMs {
		return fmt.Errorf("❌ [HUNTER V7 REST] %s %s blocked: refreshed 1m kline age %dms exceeds %dms (fresh_rest_stale)",
			candidate.V7SetupType, decision.Symbol, ageMs, hunterV7RESTRefreshMaxAgeMs)
	}
	restPrice := ss.Price
	if restPrice <= 0 {
		restPrice = ss.MarkPrice
	}
	if restPrice > 0 && livePrice > 0 {
		driftPct := math.Abs(restPrice-livePrice) / livePrice * 100
		if driftPct > consistencyMax {
			return fmt.Errorf("❌ [HUNTER V7 REST] %s %s blocked: REST price %.8f diverges from executable/live price %.8f by %.3f%% (rest_price_mismatch)",
				candidate.V7SetupType, decision.Symbol, restPrice, livePrice, driftPct)
		}
	}
	if ratio, ok := takerBuyRatioFromRecentKlines(ss, "1m", 5); ok {
		if side == "long" && ratio <= 0.38 {
			return fmt.Errorf("❌ [HUNTER V7 REST] %s %s LONG blocked: latest 1m taker_buy_ratio %.3f shows aggressive sell-flow flip (flow_flip)",
				candidate.V7SetupType, decision.Symbol, ratio)
		}
		if side == "short" && ratio >= 0.62 {
			return fmt.Errorf("❌ [HUNTER V7 REST] %s %s SHORT blocked: latest 1m taker_buy_ratio %.3f shows aggressive buy-flow flip (flow_flip)",
				candidate.V7SetupType, decision.Symbol, ratio)
		}
	}
	if movePct, ok := latestKlineMovePct(ss, "1m"); ok {
		if side == "long" && movePct <= -hunterV7RESTRefreshFlowFlipPct {
			return fmt.Errorf("❌ [HUNTER V7 REST] %s %s LONG blocked: latest 1m move %.3f%% reversed against signal (micro_reversal)",
				candidate.V7SetupType, decision.Symbol, movePct)
		}
		if side == "short" && movePct >= hunterV7RESTRefreshFlowFlipPct {
			return fmt.Errorf("❌ [HUNTER V7 REST] %s %s SHORT blocked: latest 1m move %.3f%% reversed against signal (micro_reversal)",
				candidate.V7SetupType, decision.Symbol, movePct)
		}
	}
	return nil
}

func latestKlineAgeMs(ss *datafetch.SymbolSnapshot, interval string) (int64, bool) {
	if ss == nil || ss.Klines == nil {
		return 0, false
	}
	klines := ss.Klines[interval]
	if len(klines) == 0 {
		return 0, false
	}
	latest := klines[len(klines)-1]
	refMs := latest.OpenTime
	if latest.CloseTime > 0 && latest.CloseTime < time.Now().UnixMilli() {
		refMs = latest.CloseTime
	}
	if refMs <= 0 {
		return 0, false
	}
	ageMs := time.Now().UnixMilli() - refMs
	if ageMs < 0 {
		ageMs = 0
	}
	return ageMs, true
}

func takerBuyRatioFromRecentKlines(ss *datafetch.SymbolSnapshot, interval string, limit int) (float64, bool) {
	if ss == nil || ss.Klines == nil || limit <= 0 {
		return 0, false
	}
	klines := ss.Klines[interval]
	if len(klines) == 0 {
		return 0, false
	}
	start := len(klines) - limit
	if start < 0 {
		start = 0
	}
	var totalVol, takerBuy float64
	for _, k := range klines[start:] {
		totalVol += k.Volume
		takerBuy += k.TakerBuy
	}
	if totalVol <= 0 {
		return 0, false
	}
	return takerBuy / totalVol, true
}

func latestKlineMovePct(ss *datafetch.SymbolSnapshot, interval string) (float64, bool) {
	if ss == nil || ss.Klines == nil {
		return 0, false
	}
	klines := ss.Klines[interval]
	if len(klines) == 0 {
		return 0, false
	}
	latest := klines[len(klines)-1]
	if latest.Open <= 0 || latest.Close <= 0 {
		return 0, false
	}
	return (latest.Close - latest.Open) / latest.Open * 100, true
}

type hunterV7OrderBookMicro struct {
	Bid             float64
	Ask             float64
	ExecutablePrice float64
	SpreadPct       float64
}

func (at *AutoTrader) hunterV7OrderBookMicroSnapshot(symbol, side string) (hunterV7OrderBookMicro, bool) {
	gridTrader, ok := at.trader.(GridTrader)
	if !ok || gridTrader == nil {
		return hunterV7OrderBookMicro{}, false
	}
	bids, asks, err := gridTrader.GetOrderBook(symbol, 5)
	if err != nil || len(bids) == 0 || len(asks) == 0 || len(bids[0]) == 0 || len(asks[0]) == 0 {
		if err != nil {
			logger.Infof("  ⚠️ [HUNTER V7 MICRO] Failed to get %s orderbook: %v", symbol, err)
		}
		return hunterV7OrderBookMicro{}, false
	}
	bid := bids[0][0]
	ask := asks[0][0]
	if bid <= 0 || ask <= 0 || ask < bid {
		return hunterV7OrderBookMicro{}, false
	}
	mid := (bid + ask) / 2
	if mid <= 0 {
		return hunterV7OrderBookMicro{}, false
	}
	executable := ask
	if side == "short" {
		executable = bid
	}
	return hunterV7OrderBookMicro{
		Bid:             bid,
		Ask:             ask,
		ExecutablePrice: executable,
		SpreadPct:       (ask - bid) / mid * 100,
	}, true
}

func hunterV7NeedsFreshMicroRefresh(candidate *kernel.CandidateCoin) bool {
	if candidate == nil {
		return false
	}
	return strings.EqualFold(candidate.V7SetupType, "range_expansion_event") ||
		strings.EqualFold(candidate.V7ExecutionTier, "REVIEWABLE") ||
		containsStringValue(candidate.V7RiskTags, "high_volatility") ||
		containsStringValue(candidate.V7RiskTags, "stale_data_risk") ||
		containsStringValue(candidate.V7RiskTags, "range_expansion_exhaustion") ||
		containsStringValue(candidate.V7RiskTags, "velocity_decelerating") ||
		containsStringValue(candidate.V7RiskTags, "micro_reversal_against_signal")
}

func appendIfMissingString(values []string, value string) []string {
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func (at *AutoTrader) validateHunterV7LiveOpenGuard(ctx *kernel.Context, decision *kernel.Decision, side string, livePrice, decisionPriceBeforeRepair float64) error {
	if ctx == nil || decision == nil || !at.isHunterV7Strategy() {
		return nil
	}
	candidate := hunterV7CandidateForDecision(ctx, decision)
	if candidate == nil || candidate.V7SetupType == "" {
		return nil
	}
	if err := validateHunterV7DecisionReasoningDirection(decision); err != nil {
		return err
	}
	// U10b Fix 3 / U10c Fix A: re-check the effective entry zone against the
	// live execution price (orderbook finalPrice) so execution drift cannot
	// stack beyond the tolerance band. Runs after validateOpenDecision so
	// existing drift-cap error precedence is preserved.
	if err := validateHunterV7EntryZone(candidate, decision, livePrice); err != nil {
		return err
	}
	// For non-conditional opens whose RequiredConfirms omit live_price_in_entry_zone
	// (e.g. V7EntryFastConfirm setups: breakdown_momentum_short, long_squeeze_short,
	// mms_squeeze_engine_long), validateHunterV7EntryZone is a no-op; enforce the
	// setup guard's MinZonePosShort / MaxZonePosLong when livePrice exits the raw
	// entry zone and is outside the breakout band.
	if !candidate.V7ConditionalEntry && livePrice > 0 && !kernel.HunterV7CandidateInBreakoutBand(*candidate, livePrice) {
		if rawPos, ok := local.V7ZonePositionPct(candidate.V7EntryZone, livePrice); ok && (rawPos < 0 || rawPos > 100) {
			if guard := at.setupGuardForSetup(candidate.V7SetupType); guard != nil {
				if err := at.validateHunterV7SetupZonePosGuard(candidate, decision, guard, livePrice); err != nil {
					return err
				}
			}
		}
	}
	// U15 Spec #4: fire-time consistency close-out across market and conditional
	// fire paths on the live orderbook quote (tighter invalidation + U10 band
	// for non-pullback opens without a setup zone_pos guard).
	if err := validateHunterV7FireTimeLivePriceTiming(candidate, decision, side, livePrice); err != nil {
		return err
	}
	if err := validateHunterV7WhaleFlowGuard(candidate, decision, livePrice); err != nil {
		return err
	}
	if !strings.EqualFold(candidate.V7SetupType, "range_expansion_event") || side != "short" || decision.Action != "open_short" {
		return nil
	}
	if decisionPriceBeforeRepair > 0 && livePrice > decisionPriceBeforeRepair {
		reboundPct := (livePrice/decisionPriceBeforeRepair - 1) * 100
		if reboundPct >= 0.30 {
			return fmt.Errorf("❌ [HUNTER V7 GUARD] range_expansion_event %s SHORT blocked: live price rebounded %.3f%% above AI decision price after preflight repair (rebound_risk_wait)",
				decision.Symbol, reboundPct)
		}
	}
	if candidate.V7Readiness != nil && candidate.V7Readiness.EntryZonePos > 80 {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] range_expansion_event %s SHORT blocked: entry_zone_position %.1f%% exceeds 80%% rebound-risk limit: price has rebounded into the zone top (rebound_risk_wait)",
			decision.Symbol, candidate.V7Readiness.EntryZonePos)
	}
	if candidate.V7ConfirmSummary != nil && candidate.V7ConfirmSummary.EntryZonePosition > 80 {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] range_expansion_event %s SHORT blocked: confirmation entry_zone_position %.1f%% exceeds 80%% rebound-risk limit: price has rebounded into the zone top (rebound_risk_wait)",
			decision.Symbol, candidate.V7ConfirmSummary.EntryZonePosition)
	}
	if tf, ok := hunterV7CandidateExecutionTimeframe(candidate, "15m"); ok && tf.HasEMA20 && tf.CloseVsEMA20Pct <= -10 {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] range_expansion_event %s SHORT blocked: 15m close %.2f%% below EMA20, late-short exhaustion risk (rebound_risk_wait)",
			decision.Symbol, tf.CloseVsEMA20Pct)
	}
	if taker := hunterV7CandidateTakerBuy15m(candidate); taker >= 0.48 {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] range_expansion_event %s SHORT blocked: taker_buy_15m %.3f no longer confirms short continuation (confirmation_missing)",
			decision.Symbol, taker)
	}
	return nil
}

func hunterV7CandidateExecutionTimeframe(candidate *kernel.CandidateCoin, tf string) (local.V7ExecutionTimeframeSummary, bool) {
	if candidate == nil || candidate.V7ExecutionContext == nil {
		return local.V7ExecutionTimeframeSummary{}, false
	}
	summary, ok := candidate.V7ExecutionContext.Timeframes[tf]
	return summary, ok && summary.CandleCount > 0
}

func validateHunterV7DecisionReasoningDirection(decision *kernel.Decision) error {
	if decision == nil || decision.Action != "open_short" {
		return nil
	}
	reasoning := strings.ToLower(decision.Reasoning)
	if reasoning == "" {
		return nil
	}
	conflictingAbove := strings.Contains(reasoning, "15m close above vwap/ema20") ||
		strings.Contains(reasoning, "15m close above vwap") ||
		strings.Contains(reasoning, "15m close above ema20")
	if conflictingAbove && !strings.Contains(reasoning, "not above") && !strings.Contains(reasoning, "below") {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s SHORT blocked: reasoning treats 15m close above VWAP/EMA20 as short confirmation (direction_confirmation_conflict)",
			decision.Symbol)
	}
	if strings.Contains(reasoning, "15m close above vwap/ema20 true") || strings.Contains(reasoning, "15m close above vwap/ema20 ✓") {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s SHORT blocked: reasoning conflicts with short required confirmation (direction_confirmation_conflict)",
			decision.Symbol)
	}
	return nil
}

type hunterV7GuardOutcome struct {
	Err                      error
	Candidate                *kernel.CandidateCoin
	SoleClosedBarConfirmCode string
	BlockedReasonCode        string
}

func (at *AutoTrader) recordV7RegimeVeto(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision, stage string, ts time.Time) {
	if at == nil || at.store == nil || at.store.HunterV7Signal() == nil || candidate == nil {
		return
	}
	cycleNum := at.cycleNumber
	if cycleNum <= 0 && ctx != nil && ctx.CallCount > 0 {
		cycleNum = ctx.CallCount
	}
	action := ""
	if decision != nil {
		action = decision.Action
	}
	rec := kernel.BuildHunterV7RegimeVetoRecord(*candidate, at.conditionalEntryEnabled(), stage, action, cycleNum, ts)
	if err := at.store.HunterV7Signal().CreateRegimeVetoVerdict(&rec); err != nil {
		logger.Warnf("⚠️ [%s] Failed to persist V7 regime veto verdict (%s %s %s): %v", at.name, rec.Symbol, rec.Stage, rec.Reason, err)
	}
}

func (at *AutoTrader) validateHunterV7ExecutionGuard(ctx *kernel.Context, decision *kernel.Decision) error {
	return at.evaluateHunterV7ExecutionGuard(ctx, decision).Err
}

// validateHunterV7ExecutionGuardAtFirePrice runs the execution guard on the U9
// conditional-fire path using the fire-time symbol price (when > 0) for live
// entry-zone and confirmation checks rather than the stale t0 decision.Price
// (U10b Fix 3). Marks fromConditionalFire=true so U13's direct-market-open
// counter-trend veto does not block conditional entries that legitimately fire
// on their trigger.
func (at *AutoTrader) validateHunterV7ExecutionGuardAtFirePrice(ctx *kernel.Context, decision *kernel.Decision, firePrice float64) error {
	return at.evaluateHunterV7ExecutionGuardInternal(ctx, decision, firePrice, true).Err
}

func (at *AutoTrader) evaluateHunterV7ExecutionGuard(ctx *kernel.Context, decision *kernel.Decision) hunterV7GuardOutcome {
	return at.evaluateHunterV7ExecutionGuardInternal(ctx, decision, 0, false)
}

func (at *AutoTrader) evaluateHunterV7ExecutionGuardAtPrice(ctx *kernel.Context, decision *kernel.Decision, firePrice float64) hunterV7GuardOutcome {
	return at.evaluateHunterV7ExecutionGuardInternal(ctx, decision, firePrice, firePrice > 0)
}

func (at *AutoTrader) evaluateHunterV7ExecutionGuardInternal(ctx *kernel.Context, decision *kernel.Decision, firePrice float64, fromConditionalFire bool) hunterV7GuardOutcome {
	if ctx == nil || decision == nil || !at.isHunterV7Strategy() {
		return hunterV7GuardOutcome{}
	}
	if decision.Action != "open_short" && decision.Action != "open_long" {
		return hunterV7GuardOutcome{}
	}

	if decision.Action == "open_short" && hunterV7MMSSqueezeShortBanActive(ctx, decision.Symbol) {
		return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s SHORT blocked: MMS squeeze-engine short ban active", decision.Symbol)}
	}

	// F01 (candidate-set enforcement, design after Nofx
	// trader/auto_trader_loop.go::filterDecisionsToStrategyUniverse, exact-match
	// only): a Hunter v7 open must target a symbol/direction the funnel produced
	// this cycle. Previously a missing candidate with an empty signal id passed.
	candidate := hunterV7CandidateForDecision(ctx, decision)
	if candidate == nil {
		if strings.TrimSpace(decision.SelectedHunterV7SignalID) != "" {
			return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected_hunter_v7_signal_id %q does not match any current candidate (signal_contract_mismatch)",
				decision.Symbol, decision.SelectedHunterV7SignalID)}
		}
		return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: symbol/direction is not in this cycle's candidate set (outside_candidate_set)",
			decision.Symbol, decision.Action)}
	}
	if !strings.EqualFold(market.Normalize(candidate.Symbol), market.Normalize(decision.Symbol)) {
		return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected_hunter_v7_signal_id %q belongs to %s (signal_contract_mismatch)",
			decision.Symbol, decision.SelectedHunterV7SignalID, candidate.Symbol), Candidate: candidate}
	}
	if candidate.V7SetupType == "" {
		return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: candidate carries no Hunter v7 setup (outside_candidate_set)",
			decision.Symbol, decision.Action), Candidate: candidate}
	}

	// Stage A (pure eligibility): tier gate, tag action gate, signal contract.
	if strings.EqualFold(candidate.V7ExecutionTier, "WATCH") || strings.EqualFold(candidate.V7ExecutionTier, "REJECTED") {
		return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: execution_tier=%s (%s)",
			candidate.V7SetupType, decision.Symbol, candidate.V7ExecutionTier, candidate.V7TierReason), Candidate: candidate}
	}
	for _, tag := range candidate.V7RiskTags {
		action, ok := local.HunterV7TagLLMAction(tag)
		if !ok {
			continue
		}
		if action == local.V7TagActionWaitOnly || action == local.V7TagActionRejectOnly {
			return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: risk tag %s is %s",
				candidate.V7SetupType, decision.Symbol, tag, action), Candidate: candidate}
		}
	}

	// #122 (#111 Q2): the HTF direction gate, checked on the candidate
	// itself (the kernel validator checks the hydrated copy; this is the
	// execution-side backstop with the same family table and floor).
	switch kernel.HunterV7HTFGate(*candidate) {
	case store.V7HTFFamilyTrend:
		return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: trend-family setup against the candidate's 1h/4h direction (htf_against_trend_family)",
			candidate.V7SetupType, decision.Symbol), Candidate: candidate}
	case store.V7HTFFamilyCounterTrend:
		if decision.Confidence < store.V7CounterTrendMinConfidence {
			return hunterV7GuardOutcome{Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: confidence %d below the counter-trend floor %d against the candidate's 1h/4h direction (htf_against_counter_trend)",
				candidate.V7SetupType, decision.Symbol, decision.Confidence, store.V7CounterTrendMinConfidence), Candidate: candidate}
		}
	}

	if err := validateHunterV7DecisionSignalContract(candidate, decision); err != nil {
		return hunterV7GuardOutcome{Err: err, Candidate: candidate}
	}
	// U11 F1: a ladder_rebound_pullback conditional candidate must NEVER bypass
	// conditional registration into a market order if the decision was not
	// hydrated with matching conditional fields.
	if firePrice == 0 && candidate.V7ConditionalEntry &&
		candidate.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback &&
		!hunterV7IsLadderReboundConditional(candidate, decision) {
		return hunterV7GuardOutcome{
			Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: conditional ladder_rebound_pullback candidate requires hydrated conditional decision (signal_contract_mismatch)",
				candidate.V7SetupType, decision.Symbol),
			Candidate: candidate,
		}
	}
	// Stage B (live evidence, no mutation) + Stage C (explicit apply): the
	// fresh_* codes minted here are what the pure freshness/confirmation
	// checks below consume.
	if hunterV7OpenNeedsGuardRefreshForDecision(candidate, decision) {
		side := "long"
		if decision.Action == "open_short" {
			side = "short"
		}
		price := hunterV7DecisionReferencePrice(ctx, candidate, decision)
		if firePrice > 0 {
			price = firePrice
		}
		evidence, err := at.collectHunterV7RefreshEvidence(ctx, decision, side, price, decision.Price)
		if err != nil {
			return hunterV7GuardOutcome{Err: err, Candidate: candidate}
		}
		evidence.applyTo(candidate)
	}
	// Stage A again (pure, evidence-aware): freshness, required confirmations
	// and tag combos re-evaluated against the applied evidence.
	if err := validateHunterV7SignalFreshness(candidate, decision); err != nil {
		return hunterV7GuardOutcome{Err: err, Candidate: candidate}
	}
	if err := at.validateHunterV7SnapshotBudget(candidate, decision); err != nil {
		return hunterV7GuardOutcome{Err: err, Candidate: candidate}
	}
	refPrice := hunterV7DecisionReferencePrice(ctx, candidate, decision)
	if firePrice > 0 {
		refPrice = firePrice
	}
	if confirmErr := validateHunterV7RequiredConfirmationsAtPrice(candidate, decision, refPrice); confirmErr != nil {
		// U9 P0-2: determine whether this rejection is a SOLE closed-bar
		// trigger confirmation failure with zero coexisting guard blockers.
		// Post-confirmation checks are evaluated purely (no sizing mutation).
		side := "long"
		if decision.Action == "open_short" {
			side = "short"
		}
		if code, ok := hunterV7SoleClosedBarTriggerBlocker(candidate, side); ok &&
			at.validateHunterV7PostConfirmGuardChecksAtPrice(ctx, candidate, decision, firePrice) == nil {
			return hunterV7GuardOutcome{
				Err:                      confirmErr,
				Candidate:                candidate,
				SoleClosedBarConfirmCode: code,
			}
		}
		return hunterV7GuardOutcome{Err: confirmErr, Candidate: candidate}
	}
	if err := validateHunterV7RiskTagCombosOnly(candidate, decision); err != nil {
		return hunterV7GuardOutcome{Err: err, Candidate: candidate}
	}

	if err := at.validateHunterV7PostSizingGuardChecksAtPrice(ctx, candidate, decision, firePrice); err != nil {
		return hunterV7GuardOutcome{Err: err, Candidate: candidate}
	}

	// U13: Regime-direction asymmetry — a candidate marked counter-trend by
	// regime_against_direction is NOT eligible for a direct MARKET open,
	// regardless of tier (EXECUTABLE included). Conditional paths (#162/U11
	// stamped registration, U9 sole-closed-bar reroute above, U12 LLM-trigger
	// registration, and conditional fire-time execution) remain eligible.
	// Absent/unknown markers are treated as non-counter-trend and logged at debug.
	if !fromConditionalFire && !(decision.HunterV7ConditionalEntry && candidate.V7ConditionalEntry) {
		isCounterTrend, markerKnown := kernel.HunterV7CandidateCounterTrend(*candidate)
		if !markerKnown {
			logger.Debugf("[HUNTER V7 U13] %s %s (%s): regime_against_direction marker absent/unknown (market_regime=%q, stack=%q); treating as non-counter-trend",
				candidate.V7SetupType, decision.Symbol, decision.Action, candidate.V7MarketRegime, candidate.V7Stack)
		} else if isCounterTrend {
			return hunterV7GuardOutcome{
				Err: fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: counter-trend candidate (%s, market_regime=%s) is not eligible for direct market open (%s)",
					candidate.V7SetupType, decision.Symbol, store.V7RiskTagRegimeAgainstDirection, candidate.V7MarketRegime, store.V7BlockedReasonCounterTrendMarketOpenForbidden),
				Candidate:         candidate,
				BlockedReasonCode: store.V7BlockedReasonCounterTrendMarketOpenForbidden,
			}
		}
	}

	// Stage C (explicit position mutation) — applied only after all pure guards pass.
	applyHunterV7RiskSizingPolicy(candidate, decision)
	at.capHunterV7LowLiquidityPosition(decision, candidate)

	return hunterV7GuardOutcome{Candidate: candidate}
}

func (at *AutoTrader) validateHunterV7PostConfirmGuardChecks(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision) error {
	return at.validateHunterV7PostConfirmGuardChecksAtPrice(ctx, candidate, decision, 0)
}

func (at *AutoTrader) validateHunterV7PostConfirmGuardChecksAtPrice(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision, firePrice float64) error {
	if err := validateHunterV7RiskTagCombosOnly(candidate, decision); err != nil {
		return err
	}
	return at.validateHunterV7PostSizingGuardChecksAtPrice(ctx, candidate, decision, firePrice)
}

func (at *AutoTrader) validateHunterV7PostSizingGuardChecks(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision) error {
	return at.validateHunterV7PostSizingGuardChecksAtPrice(ctx, candidate, decision, 0)
}

func (at *AutoTrader) validateHunterV7PostSizingGuardChecksAtPrice(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision, firePrice float64) error {
	// Look up per-setup guard thresholds from strategy config
	guard := at.setupGuardForSetup(candidate.V7SetupType)
	price := hunterV7DecisionReferencePrice(ctx, candidate, decision)
	zonePrice := price
	if firePrice > 0 {
		zonePrice = firePrice
	}
	if zonePrice > 0 {
		if err := validateHunterV7EntryZone(candidate, decision, zonePrice); err != nil {
			return err
		}
		if err := validateHunterV7WhaleFlowGuard(candidate, decision, zonePrice); err != nil {
			return err
		}
	}

	if guard == nil {
		return nil // no guard configured for this setup
	}

	// OI flush check (for setups that require it, e.g. funding_reversal)
	if guard.RequireOIFlush {
		oiState := hunterV7FundingReversalOIState(candidate)
		if oiState == "building" {
			if decision.Action == "open_short" {
				return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s SHORT blocked: OI is still building; wait for OI flush or failed rebuild", candidate.V7SetupType, decision.Symbol)
			}
			if decision.Action == "open_long" {
				return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s LONG blocked: OI is still building; wait for OI reset or failed rebuild", candidate.V7SetupType, decision.Symbol)
			}
		}
	}

	// Zone position checks (U10b Fix 1 / U10c Fix A: MinZonePosShort / MaxZonePosLong
	// are pullback-retest rules and do not veto confirmed within-band breakout
	// continuation entries; otherwise always evaluate at zonePrice — firePrice when
	// firing, decision reference price otherwise — with no fallback to stale t0 price).
	// U11 / P1-1 (F3): ladder rebound pullback conditional entries defer
	// MinZonePosShort ONLY at registration (firePrice == 0); at fire time
	// (firePrice > 0), the setup zone-position guard is evaluated at firePrice
	// with full market-path semantics.
	deferPullbackZonePos := firePrice == 0 && hunterV7IsLadderReboundConditional(candidate, decision)
	if !deferPullbackZonePos && !kernel.HunterV7CandidateInBreakoutBand(*candidate, zonePrice) {
		if err := at.validateHunterV7SetupZonePosGuard(candidate, decision, guard, zonePrice); err != nil {
			return err
		}
	}

	return nil
}

func (at *AutoTrader) validateHunterV7SetupZonePosGuard(candidate *kernel.CandidateCoin, decision *kernel.Decision, guard *setupGuardDefaults, price float64) error {
	if candidate == nil || decision == nil || guard == nil {
		return nil
	}
	if pos, ok := hunterV7EntryZonePositionPct(candidate, price); ok {
		if decision.Action == "open_short" && guard.MinZonePosShort > 0 && int(pos) < guard.MinZonePosShort {
			return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s SHORT blocked: price not near entry-zone upper/retest area (zone_pos %.1f%%, min %d%%)",
				candidate.V7SetupType, decision.Symbol, pos, guard.MinZonePosShort)
		}
		if decision.Action == "open_long" && guard.MaxZonePosLong < 100 && int(pos) > guard.MaxZonePosLong {
			return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s LONG blocked: price not near entry-zone lower/reclaim area (zone_pos %.1f%%, max %d%%)",
				candidate.V7SetupType, decision.Symbol, pos, guard.MaxZonePosLong)
		}
	}
	return nil
}

// hunterV7SoleClosedBarTriggerBlocker (U9 P0-2) returns (code, true) iff
// candidate's confirmation failure consists of EXACTLY ONE unresolved failing
// confirmation, no hard blocks exist (PassedHard && len(MissingHard)==0), that
// sole code is machine-verifiable & required by candidate, it belongs to the
// U5 closed-bar trigger family (local.V7ConfirmIsClosedBarTrigger), and its
// direction matches side.
func hunterV7SoleClosedBarTriggerBlocker(candidate *kernel.CandidateCoin, side string) (string, bool) {
	if candidate == nil || candidate.V7ConfirmSummary == nil {
		return "", false
	}
	summary := candidate.V7ConfirmSummary
	if !summary.PassedHard || len(summary.MissingHard) > 0 {
		return "", false
	}
	required := map[string]struct{}{}
	for _, code := range local.V7MachineConfirms(candidate.V7RequiredConfirms) {
		required[code] = struct{}{}
	}
	if len(required) == 0 {
		return "", false
	}
	unresolved := map[string]struct{}{}
	for _, check := range summary.MissingReview {
		if _, isReq := required[check.Code]; isReq && hunterV7ReviewableConfirmationSatisfiedByRefresh(candidate, check.Code) {
			continue
		}
		code := strings.TrimSpace(check.Code)
		if code == "" {
			return "", false
		}
		unresolved[code] = struct{}{}
	}
	for _, check := range summary.ContextChecks {
		if check.Passed {
			continue
		}
		if _, isReq := required[check.Code]; isReq {
			if hunterV7ReviewableConfirmationSatisfiedByRefresh(candidate, check.Code) {
				continue
			}
			unresolved[check.Code] = struct{}{}
		}
	}
	if len(unresolved) != 1 {
		return "", false
	}
	var sole string
	for code := range unresolved {
		sole = code
	}
	if _, isReq := required[sole]; !isReq {
		return "", false
	}
	if !local.V7ConfirmIsClosedBarTrigger(sole) || !hunterV7ClosedBarTriggerMatchesSide(sole, side) {
		return "", false
	}
	return sole, true
}

func hunterV7ClosedBarTriggerMatchesSide(code, side string) bool {
	switch code {
	case "5m_or_15m_close_below_trigger":
		return side == "short"
	case "5m_or_15m_close_above_trigger", "5m_or_15m_close_above_entry_zone":
		return side == "long"
	case "5m_or_15m_close_through_breakout_level":
		return side == "long" || side == "short"
	default:
		return false
	}
}

func hunterV7OpenNeedsGuardRefreshForDecision(candidate *kernel.CandidateCoin, decision *kernel.Decision) bool {
	if candidate == nil {
		return false
	}
	if containsStringValue(candidate.V7RiskTags, "stale_data_risk") && !containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") {
		return true
	}
	// U11 / P1-1 (F1): at registration time, a hydrated ladder rebound pullback
	// conditional candidate defers its rebound_pending confirmation gap until
	// closed-bar pullback+rejection fires; candidate flags alone never waive.
	if hunterV7IsLadderReboundConditional(candidate, decision) {
		return false
	}
	return hunterV7OpenNeedsGuardRefresh(candidate)
}

func hunterV7OpenNeedsGuardRefresh(candidate *kernel.CandidateCoin) bool {
	if candidate == nil {
		return false
	}
	if containsStringValue(candidate.V7RiskTags, "stale_data_risk") && !containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") {
		return true
	}
	if strings.EqualFold(candidate.V7ExecutionTier, "REVIEWABLE") &&
		hunterV7HasOnlyLiveReviewableConfirmationGaps(candidate) &&
		(!containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") ||
			!containsStringValue(candidate.V7ReasonCodes, "fresh_rest_confirmed")) {
		return true
	}
	if strings.EqualFold(candidate.V7ExecutionTier, "REVIEWABLE") &&
		candidate.V7ConfirmSummary == nil &&
		hunterV7RequiredConfirmationsCanBeSatisfiedByRefresh(candidate) &&
		(!containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") ||
			!containsStringValue(candidate.V7ReasonCodes, "fresh_rest_confirmed")) {
		return true
	}
	return false
}

func validateHunterV7RequiredConfirmations(candidate *kernel.CandidateCoin, decision *kernel.Decision) error {
	price := 0.0
	if decision != nil {
		price = decision.Price
	}
	return validateHunterV7RequiredConfirmationsAtPrice(candidate, decision, price)
}

// hunterV7IsLadderReboundConditional reports whether BOTH the candidate and the
// hydrated decision represent a registration-time U11/P1-1 ladder rebound
// pullback conditional entry (F1: candidate flags alone must never waive guards).
func hunterV7IsLadderReboundConditional(candidate *kernel.CandidateCoin, decision *kernel.Decision) bool {
	if candidate == nil || decision == nil {
		return false
	}
	return candidate.V7ConditionalEntry &&
		candidate.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback &&
		decision.HunterV7ConditionalEntry &&
		decision.HunterV7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback
}

// hunterV7PullbackRegistrationDeferredConfirm reports whether a missing review
// confirmation code is deferred until fire time during registration of a U11
// ladder rebound pullback conditional entry. All non-rebound confirmations
// (taker flow, hard RR, etc.) remain strictly enforced at registration time.
func hunterV7PullbackRegistrationDeferredConfirm(candidate *kernel.CandidateCoin, decision *kernel.Decision, code string, price float64) bool {
	if !hunterV7IsLadderReboundConditional(candidate, decision) {
		return false
	}
	switch code {
	case "5m_or_15m_close_below_trigger", "no_new_high_after_rejection":
		return strings.EqualFold(candidate.Direction, "SHORT")
	case "5m_or_15m_close_above_trigger", "no_new_low_after_reclaim":
		return strings.EqualFold(candidate.Direction, "LONG")
	case "live_price_in_entry_zone":
		lower, upper := candidate.V7EntryZone.Lower, candidate.V7EntryZone.Upper
		if lower > upper {
			lower, upper = upper, lower
		}
		// Use the candidate's live price (not decision.Price which is anchored
		// at the trigger edge for conditional entries) to verify breakout-side
		// overshoot vs stop-side breach.
		livePrice := 0.0
		if candidate.V7PriceContext != nil {
			livePrice = candidate.V7PriceContext.Last
		}
		if livePrice <= 0 {
			livePrice = price
		}
		if strings.EqualFold(candidate.Direction, "SHORT") {
			return livePrice > 0 && lower > 0 && livePrice < lower
		}
		return livePrice > 0 && upper > 0 && livePrice > upper
	default:
		return false
	}
}

func validateHunterV7RequiredConfirmationsAtPrice(candidate *kernel.CandidateCoin, decision *kernel.Decision, price float64) error {
	// #133: only machine-verified codes are enforced; an LLM checklist code
	// (or one never registered) can never block an open on its own.
	if candidate == nil || decision == nil || len(local.V7MachineConfirms(candidate.V7RequiredConfirms)) == 0 {
		return nil
	}
	summary := candidate.V7ConfirmSummary
	if summary == nil {
		if hunterV7RequiredConfirmationsSatisfiedByRefresh(candidate) {
			return nil
		}
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmations cannot be machine-verified (confirmation_missing)",
			candidate.V7SetupType, decision.Symbol)
	}
	required := map[string]struct{}{}
	for _, code := range local.V7MachineConfirms(candidate.V7RequiredConfirms) {
		required[code] = struct{}{}
	}
	for _, check := range summary.MissingHard {
		if _, ok := required[check.Code]; ok {
			return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmation %s failed (confirmation_missing)",
				candidate.V7SetupType, decision.Symbol, check.Code)
		}
	}
	for _, check := range summary.MissingReview {
		if _, ok := required[check.Code]; ok {
			if hunterV7PullbackRegistrationDeferredConfirm(candidate, decision, check.Code, price) {
				continue
			}
			if hunterV7ReviewableConfirmationSatisfiedByRefreshAtPrice(candidate, check.Code, price) {
				continue
			}
			return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmation %s failed (confirmation_missing)",
				candidate.V7SetupType, decision.Symbol, check.Code)
		}
	}
	for _, check := range summary.ContextChecks {
		if check.Passed {
			continue
		}
		if _, ok := required[check.Code]; ok {
			if hunterV7PullbackRegistrationDeferredConfirm(candidate, decision, check.Code, price) {
				continue
			}
			if hunterV7ReviewableConfirmationSatisfiedByRefreshAtPrice(candidate, check.Code, price) {
				continue
			}
			return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: required confirmation %s is context-only/unverified (confirmation_missing)",
				candidate.V7SetupType, decision.Symbol, check.Code)
		}
	}
	return nil
}

func hunterV7RequiredConfirmationsSatisfiedByRefresh(candidate *kernel.CandidateCoin) bool {
	if candidate == nil || !strings.EqualFold(candidate.V7ExecutionTier, "REVIEWABLE") || len(candidate.V7RequiredConfirms) == 0 {
		return false
	}
	if !containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") ||
		!containsStringValue(candidate.V7ReasonCodes, "fresh_rest_confirmed") {
		return false
	}
	return hunterV7RequiredConfirmationsCanBeSatisfiedByRefresh(candidate)
}

func hunterV7RequiredConfirmationsCanBeSatisfiedByRefresh(candidate *kernel.CandidateCoin) bool {
	if candidate == nil || len(candidate.V7RequiredConfirms) == 0 {
		return false
	}
	for _, code := range local.V7MachineConfirms(candidate.V7RequiredConfirms) {
		if !hunterV7ConfirmationCanBeSatisfiedByRefresh(code) {
			return false
		}
	}
	return true
}

func hunterV7HasOnlyLiveReviewableConfirmationGaps(candidate *kernel.CandidateCoin) bool {
	if candidate == nil || candidate.V7ConfirmSummary == nil {
		return false
	}
	if len(candidate.V7ConfirmSummary.MissingHard) > 0 {
		return false
	}
	found := false
	for _, check := range candidate.V7ConfirmSummary.MissingReview {
		if !hunterV7ConfirmationCanBeSatisfiedByRefresh(check.Code) {
			return false
		}
		found = true
	}
	for _, check := range candidate.V7ConfirmSummary.ContextChecks {
		if !check.Passed {
			if !hunterV7ConfirmationCanBeSatisfiedByRefresh(check.Code) {
				return false
			}
			found = true
		}
	}
	return found
}

func hunterV7ReviewableConfirmationSatisfiedByRefresh(candidate *kernel.CandidateCoin, code string) bool {
	return hunterV7ReviewableConfirmationSatisfiedByRefreshAtPrice(candidate, code, 0)
}

func hunterV7ReviewableConfirmationSatisfiedByRefreshAtPrice(candidate *kernel.CandidateCoin, code string, price float64) bool {
	if candidate == nil || !strings.EqualFold(candidate.V7ExecutionTier, "REVIEWABLE") {
		return false
	}
	if !hunterV7ConfirmationCanBeSatisfiedByRefresh(code) {
		return false
	}
	if !containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") ||
		!containsStringValue(candidate.V7ReasonCodes, "fresh_rest_confirmed") {
		return false
	}
	// #136 / U5b: for any live-verifiable code, re-evaluate its shared
	// predicate on the candidate's current facts and require known && passed.
	// An unknown verdict (missing inputs / missing closed bars) must never
	// waive a confirmation.
	if local.V7ConfirmLiveVerifiable(code) {
		passed, known := kernel.HunterV7VerifyConfirmation(*candidate, nil, price, code)
		return known && passed
	}
	return true
}

func hunterV7PriceInsideOriginalEntryZone(zone local.V7PriceZone, price float64) bool {
	if !(price > 0 && zone.Lower > 0 && zone.Upper > 0) {
		return false
	}
	lo, hi := zone.Lower, zone.Upper
	if lo > hi {
		lo, hi = hi, lo
	}
	return price >= lo && price <= hi
}

// validateHunterV7EntryZone enforces entry-zone membership at decision time
// for live-price (non-conditional) opens that require live_price_in_entry_zone,
// calling the single shared tolerance-band helper
// kernel.HunterV7CandidateInsideEntryZone -> local.V7PriceInsideEntryZone
// (U10 / P1-2). For U11 and U12 pullback conditional entries at fire time
// (U11 F2 / U12b F7), membership is validated strictly against the ORIGINAL
// entry zone [Lower, Upper] on both snapshot firePrice and live orderbook
// finalPrice (and fails closed when price <= 0).
func validateHunterV7EntryZone(candidate *kernel.CandidateCoin, decision *kernel.Decision, price float64) error {
	if candidate == nil || decision == nil {
		return nil
	}
	if candidate.V7ConditionalEntry {
		if candidate.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback {
			if hunterV7IsLadderReboundConditional(candidate, decision) {
				return nil
			}
		} else {
			return nil
		}
	}
	isPullbackFire := candidate.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback ||
		decision.HunterV7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback ||
		candidate.V7ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional ||
		decision.HunterV7ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional
	if isPullbackFire {
		if candidate.V7EntryZone.Lower <= 0 || candidate.V7EntryZone.Upper <= 0 {
			return nil
		}
		if price <= 0 {
			return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: missing live price for pullback original entry zone check [%.8f, %.8f] (live_price_in_entry_zone)",
				candidate.V7SetupType, decision.Symbol, candidate.V7EntryZone.Lower, candidate.V7EntryZone.Upper)
		}
		if !hunterV7PriceInsideOriginalEntryZone(candidate.V7EntryZone, price) {
			return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: live price %.8f is outside original entry zone [%.8f, %.8f] (live_price_in_entry_zone)",
				candidate.V7SetupType, decision.Symbol, price, candidate.V7EntryZone.Lower, candidate.V7EntryZone.Upper)
		}
		return nil
	}
	if !containsStringValue(candidate.V7RequiredConfirms, "live_price_in_entry_zone") {
		return nil
	}
	if price <= 0 || candidate.V7EntryZone.Lower <= 0 || candidate.V7EntryZone.Upper <= 0 {
		return nil
	}
	if !kernel.HunterV7CandidateInsideEntryZone(*candidate, price) {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: live price %.8f is outside entry zone [%.8f, %.8f] (live_price_in_entry_zone)",
			candidate.V7SetupType, decision.Symbol, price, candidate.V7EntryZone.Lower, candidate.V7EntryZone.Upper)
	}
	return nil
}

func hunterV7ConfirmationCanBeSatisfiedByRefresh(code string) bool {
	return local.V7ConfirmRefreshSatisfiable(code)
}

func validateHunterV7DecisionSignalContract(candidate *kernel.CandidateCoin, decision *kernel.Decision) error {
	if candidate == nil || decision == nil {
		return nil
	}
	selectedID := strings.TrimSpace(decision.SelectedHunterV7SignalID)
	if candidate.V7SignalID != "" && selectedID == "" {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected_hunter_v7_signal_id is required for Hunter v7 candidate %q (signal_contract_missing)",
			decision.Symbol, candidate.V7SignalID)
	}
	if selectedID != "" && candidate.V7SignalID != "" && selectedID != candidate.V7SignalID {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected_hunter_v7_signal_id %q does not match backend candidate %q (signal_contract_mismatch)",
			decision.Symbol, selectedID, candidate.V7SignalID)
	}
	wantDirection := ""
	if decision.Action == "open_long" {
		wantDirection = "LONG"
	} else if decision.Action == "open_short" {
		wantDirection = "SHORT"
	}
	if wantDirection != "" && candidate.Direction != "" && !strings.EqualFold(candidate.Direction, wantDirection) {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: decision direction %s conflicts with Hunter v7 signal direction %s (signal_contract_mismatch)",
			decision.Symbol, wantDirection, candidate.Direction)
	}
	// U11: setups compare in canonical form (t2_ prefix optional, D2 (a))
	// and the tier with or without the hybrid_v2 enum prefix "tier_".
	if selectedSetup := strings.TrimSpace(decision.SelectedHunterV7Setup); selectedSetup != "" && candidate.V7SetupType != "" && !strings.EqualFold(store.V7CanonicalSetupType(selectedSetup), store.V7CanonicalSetupType(candidate.V7SetupType)) {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected setup %q conflicts with Hunter v7 setup %q (signal_contract_mismatch)",
			decision.Symbol, selectedSetup, candidate.V7SetupType)
	}
	if selectedTier := strings.TrimSpace(decision.SelectedHunterV7Tier); selectedTier != "" && candidate.V7ExecutionTier != "" && !strings.EqualFold(strings.TrimPrefix(strings.ToLower(selectedTier), "tier_"), candidate.V7ExecutionTier) {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s blocked: selected tier %q conflicts with Hunter v7 tier %q (signal_contract_mismatch)",
			decision.Symbol, selectedTier, candidate.V7ExecutionTier)
	}
	return nil
}

func validateHunterV7SignalFreshness(candidate *kernel.CandidateCoin, decision *kernel.Decision) error {
	if candidate == nil || decision == nil {
		return nil
	}
	// #87 / AUD-E1: backend ages only. The model's signal_age_ms is an
	// echo of prompt text and can be anything (1 used to pass a 120s-old
	// high-volatility signal), so it is ignored here (#119: the same helper
	// as the U10 snapshot budget).
	ageMs := hunterV7BackendDataAgeMs(candidate)
	if ageMs <= 0 {
		return nil
	}
	highVelocity := containsStringValue(candidate.V7RiskTags, "high_volatility") ||
		containsStringValue(candidate.V7RiskTags, "stale_data_risk") ||
		strings.EqualFold(candidate.V7SetupType, "range_expansion_event")
	if highVelocity && ageMs > 45_000 && !containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: high-volatility signal age %dms exceeds 45000ms without fresh_micro_confirmed (stale_data_risk)",
			candidate.V7SetupType, decision.Symbol, ageMs)
	}
	return nil
}

func validateHunterV7RiskTagCombosOnly(candidate *kernel.CandidateCoin, decision *kernel.Decision) error {
	if candidate == nil || decision == nil {
		return nil
	}
	tags := candidate.V7RiskTags
	if containsStringValue(tags, "high_volatility") && containsStringValue(tags, "execution_stop_tightened") {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: high_volatility + execution_stop_tightened requires wait-only confirmation (wait_only_risk_combo)",
			candidate.V7SetupType, decision.Symbol)
	}
	if containsStringValue(tags, "high_volatility") && strings.EqualFold(candidate.V7Confidence, "C") {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: high_volatility + confidence=C requires wait-only confirmation (wait_only_risk_combo)",
			candidate.V7SetupType, decision.Symbol)
	}
	if containsStringValue(tags, "stale_data_risk") && !containsStringValue(candidate.V7ReasonCodes, "fresh_micro_confirmed") {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: stale_data_risk requires fresh_micro_confirmed before open (stale_data_risk)",
			candidate.V7SetupType, decision.Symbol)
	}
	return nil
}

func validateHunterV7RiskTagCombos(candidate *kernel.CandidateCoin, decision *kernel.Decision) error {
	if err := validateHunterV7RiskTagCombosOnly(candidate, decision); err != nil {
		return err
	}
	applyHunterV7RiskSizingPolicy(candidate, decision)
	return nil
}

func applyHunterV7RiskSizingPolicy(candidate *kernel.CandidateCoin, decision *kernel.Decision) {
	if candidate == nil || decision == nil {
		return
	}
	tags := candidate.V7RiskTags
	sizeMultiplier := 1.0
	leverageCap := 0
	reasons := make([]string, 0, 3)

	apply := func(multiplier float64, cap int, reason string) {
		if multiplier > 0 && multiplier < sizeMultiplier {
			sizeMultiplier = multiplier
		}
		if cap > 0 && (leverageCap == 0 || cap < leverageCap) {
			leverageCap = cap
		}
		if reason != "" {
			reasons = append(reasons, reason)
		}
	}

	if containsStringValue(tags, "high_volatility") {
		apply(0.60, 15, "high_volatility")
	}
	if containsStringValue(tags, "moderate_liquidity") && containsStringValue(tags, "high_volatility") {
		apply(1.0/3.0, 10, "high_volatility+moderate_liquidity")
	}
	if containsStringValue(tags, "execution_stop_tightened") {
		apply(0.50, 10, "execution_stop_tightened")
	}
	if containsStringValue(tags, "c5b_vertical_extension") {
		apply(0.50, 0, "c5b_vertical_extension") // U35 C5b': vertical-extension fire cap
	}
	if containsStringValue(tags, "taker_buy_borderline") {
		apply(0.60, 0, "taker_buy_borderline")
	}
	if containsStringValue(tags, "range_expansion_exhaustion") || containsStringValue(tags, "velocity_decelerating") {
		apply(0.50, 10, "event_exhaustion_or_deceleration")
	}
	if strings.EqualFold(candidate.V7ExecutionTier, "REVIEWABLE") {
		apply(0.50, 10, "reviewable_tier")
	}

	applied := decision.HunterV7RiskSizingMultiplier
	if applied <= 0 || applied > 1 {
		applied = 1.0
	}
	if sizeMultiplier < applied && decision.PositionSizeUSD > 0 {
		oldSize := decision.PositionSizeUSD
		decision.PositionSizeUSD = oldSize * (sizeMultiplier / applied)
		decision.HunterV7RiskSizingMultiplier = sizeMultiplier
		logger.Infof("  ⚠️ [HUNTER V7 GUARD] %s %s risk sizing %.2fx (%s): %.2f → %.2f",
			candidate.V7SetupType, decision.Symbol, sizeMultiplier, strings.Join(reasons, ","), oldSize, decision.PositionSizeUSD)
	}
	if leverageCap > 0 && decision.Leverage > leverageCap {
		oldLev := decision.Leverage
		decision.Leverage = leverageCap
		logger.Infof("  ⚠️ [HUNTER V7 GUARD] %s %s leverage capped %dx → %dx (%s)",
			candidate.V7SetupType, decision.Symbol, oldLev, decision.Leverage, strings.Join(reasons, ","))
	}
}

// validateHunterV7WhaleFlowGuard enforces the whale-flow LONG entry doctrine:
// buy the accumulation zone low (position <= 45%) with strong buy flow
// (taker_buy_15m >= 0.56) as the confirmation leg.
//
// A third gate ("price must be above the zone mid") shipped alongside these
// two in 4f8c797 and jointly excluded the entire price range — with valid
// zone data a whale LONG could never open (<=45% implies below mid; >=50%
// trips the 45% cap). The 2026-07-27 six-round live trial confirmed the
// contradiction in production, and the mid gate was removed in favor of the
// accumulation-entry doctrine the module, the tier rules and prompt policy #8
// all encode.
func validateHunterV7WhaleFlowGuard(candidate *kernel.CandidateCoin, decision *kernel.Decision, price float64) error {
	if candidate == nil || decision == nil || candidate.V7SetupType != "whale_flow_reversal" || decision.Action != "open_long" {
		return nil
	}
	if pos, ok := hunterV7EntryZonePositionPct(candidate, price); ok && pos > 45 {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] whale_flow_reversal %s LONG blocked: entry zone position %.1f%% exceeds 45%% confirmation limit",
			decision.Symbol, pos)
	}
	// #136: the same named floor taker_flow_confirms_long uses for this setup.
	floor := local.V7ConfirmTakerLongThreshold(local.V7SetupWhaleFlow)
	if taker := hunterV7CandidateTakerBuy15m(candidate); taker > 0 && taker < floor {
		return fmt.Errorf("❌ [HUNTER V7 GUARD] whale_flow_reversal %s LONG blocked: taker_buy_15m %.3f below %.3f",
			decision.Symbol, taker, floor)
	}
	return nil
}

func hunterV7CandidateTakerBuy15m(candidate *kernel.CandidateCoin) float64 {
	if candidate == nil {
		return 0
	}
	if candidate.V7DerivativesCtx != nil && candidate.V7DerivativesCtx.TakerBuy15m > 0 {
		return candidate.V7DerivativesCtx.TakerBuy15m
	}
	return 0
}

func containsStringValue(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}

func hunterV7MMSSqueezeShortBanActive(ctx *kernel.Context, symbol string) bool {
	if ctx == nil || symbol == "" {
		return false
	}
	for i := range ctx.CandidateCoins {
		candidate := &ctx.CandidateCoins[i]
		if !strings.EqualFold(candidate.Symbol, symbol) {
			continue
		}
		if hunterV7StringSliceContains(candidate.V7RiskTags, "mms_do_not_short_squeeze") ||
			hunterV7StringSliceContains(candidate.V7ReasonCodes, "mms_short_ban_active") {
			return true
		}
	}
	return false
}

func hunterV7StringSliceContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func hunterV7ConfirmationCheckCodes(checks []local.V7ConfirmationCheck) string {
	if len(checks) == 0 {
		return "missing_confirmation_detail"
	}
	codes := make([]string, 0, len(checks))
	for _, check := range checks {
		code := strings.TrimSpace(check.Code)
		if code == "" {
			continue
		}
		codes = append(codes, code)
	}
	if len(codes) == 0 {
		return "missing_confirmation_detail"
	}
	return strings.Join(codes, ",")
}

func (at *AutoTrader) capHunterV7LowLiquidityPosition(decision *kernel.Decision, candidate *kernel.CandidateCoin) {
	if decision == nil || candidate == nil || decision.PositionSizeUSD <= 0 || candidate.V7QuoteVolume24h <= 0 {
		return
	}
	capUSD := hunterV7LiquidityPositionCapUSD(candidate.V7QuoteVolume24h)
	if capUSD <= 0 || decision.PositionSizeUSD <= capUSD {
		return
	}
	// P1-3 bug fix: the liquidity cap must never force the size below the
	// minimum tradable notional. Without this floor, every coin with 24h
	// quote volume < ~2.4M gets capped under 12 USDT and then silently
	// vetoed by enforceMinPositionSize — an invisible, strategy-independent
	// filter on exactly the small-cap coins the strategy targets.
	minSize := 12.0
	if at.config.StrategyConfig != nil && at.config.StrategyConfig.RiskControl.MinPositionSize > 0 {
		minSize = at.config.StrategyConfig.RiskControl.MinPositionSize
	}
	if capUSD < minSize {
		capUSD = minSize
	}
	oldSize := decision.PositionSizeUSD
	decision.PositionSizeUSD = capUSD
	logger.Infof("  🧯 [HUNTER V7 LIQUIDITY CAP] %s quote_volume_24h=%.0f caps position %.2f → %.2f USDT",
		decision.Symbol, candidate.V7QuoteVolume24h, oldSize, decision.PositionSizeUSD)
}

func hunterV7LiquidityPositionCapUSD(quoteVolume24h float64) float64 {
	switch {
	case quoteVolume24h <= 0:
		return 0
	case quoteVolume24h < 5_000_000:
		return quoteVolume24h * 0.000005
	case quoteVolume24h < 10_000_000:
		return quoteVolume24h * 0.000010
	case quoteVolume24h < 25_000_000:
		return quoteVolume24h * 0.000020
	case quoteVolume24h < 50_000_000:
		return quoteVolume24h * 0.000040
	default:
		return 0
	}
}

// setupGuardForSetup returns the guard config for a given setup type.
// Returns nil if no guard is configured (setup is unconstrained).
func (at *AutoTrader) setupGuardForSetup(setupType string) *setupGuardDefaults {
	// #95: strategy entries over the built-in defaults, from the resolver.
	sg, ok := at.resolved().SetupGuardFor(setupType)
	if !ok {
		return nil
	}
	return &setupGuardDefaults{
		MinZonePosShort: sg.MinZonePosShort,
		MaxZonePosLong:  sg.MaxZonePosLong,
		RequireOIFlush:  sg.RequireOIFlush,
	}
}

type setupGuardDefaults struct {
	MinZonePosShort int
	MaxZonePosLong  int
	RequireOIFlush  bool
}

func hunterV7CandidateForDecision(ctx *kernel.Context, decision *kernel.Decision) *kernel.CandidateCoin {
	if ctx == nil || decision == nil {
		return nil
	}
	wantDirection := ""
	if decision.Action == "open_short" {
		wantDirection = "SHORT"
	} else if decision.Action == "open_long" {
		wantDirection = "LONG"
	}
	if selectedID := strings.TrimSpace(decision.SelectedHunterV7SignalID); selectedID != "" {
		for i := range ctx.CandidateCoins {
			candidate := &ctx.CandidateCoins[i]
			if candidate.V7SignalID == selectedID {
				return candidate
			}
		}
		return nil
	}
	for i := range ctx.CandidateCoins {
		candidate := &ctx.CandidateCoins[i]
		if !strings.EqualFold(candidate.Symbol, decision.Symbol) {
			continue
		}
		if wantDirection != "" && candidate.Direction != "" && !strings.EqualFold(candidate.Direction, wantDirection) {
			continue
		}
		return candidate
	}
	return nil
}

func hunterV7DecisionReferencePrice(ctx *kernel.Context, candidate *kernel.CandidateCoin, decision *kernel.Decision) float64 {
	if decision != nil && decision.Price > 0 {
		return decision.Price
	}
	if ctx != nil && decision != nil {
		if data := ctx.MarketDataMap[decision.Symbol]; data != nil && data.CurrentPrice > 0 {
			return data.CurrentPrice
		}
	}
	if candidate != nil && candidate.V7PriceContext != nil && candidate.V7PriceContext.Last > 0 {
		return candidate.V7PriceContext.Last
	}
	return 0
}

func hunterV7FundingReversalOIState(candidate *kernel.CandidateCoin) string {
	if candidate == nil || candidate.V7DerivativesCtx == nil {
		return ""
	}
	oi1h := candidate.V7DerivativesCtx.OIChange1h
	oi4h := candidate.V7DerivativesCtx.OIChange4h
	if oi1h < -0.2 && oi4h <= 0 {
		return "flush"
	}
	if oi1h <= 0 && oi4h < -0.5 {
		return "failed_rebuild_or_declining"
	}
	if oi1h > 0 && oi4h < 0 {
		return "mixed"
	}
	if oi1h > 0 && oi4h >= 0 {
		return "building"
	}
	return "neutral"
}

// hunterV7EntryZonePositionPct is the trader's reader of the canonical
// zone_position (#134): local.V7ZonePositionPctClamped at the live price —
// from the lower edge for both directions, clamped to [0,100].
func hunterV7EntryZonePositionPct(candidate *kernel.CandidateCoin, price float64) (float64, bool) {
	if candidate == nil {
		return 0, false
	}
	return local.V7ZonePositionPctClamped(candidate.V7EntryZone, price)
}

// validateOpenDecision enforces non-negotiable safety checks before any open order.
// checkEntryPriceDrift is the entry drift check of validateOpenDecision,
// also re-applied on the book re-read right before the order (#92 / C7).
func (at *AutoTrader) checkEntryPriceDrift(decision *kernel.Decision, currentPrice float64) error {
	maxPriceDeviationPct := at.decisionMaxEntryPriceDeviationPct(decision)
	if maxPriceDeviationPct <= 0 {
		return nil
	}
	if decision.Price <= 0 {
		if at.isHunterV7Strategy() {
			return fmt.Errorf("❌ [RISK CONTROL] Decision price is required for Hunter v7 open order on %s", decision.Symbol)
		}
		return nil
	}
	// U9: drift is measured from the class's reference price
	// (decision by default, trigger when the profile selects it).
	refPrice := decisionDriftReferencePrice(decision, decision.Price)
	deviationPct := math.Abs(currentPrice-refPrice) / refPrice * 100
	if deviationPct > maxPriceDeviationPct {
		refName := "decision"
		if refPrice != decision.Price {
			refName = "trigger"
		}
		return fmt.Errorf("❌ [RISK CONTROL] Entry price drift %.3f%% exceeds max %.3f%% for %s (%s %.8f, execution %.8f)",
			deviationPct, maxPriceDeviationPct, decision.Symbol, refName, refPrice, currentPrice)
	}
	return nil
}

func (at *AutoTrader) validateOpenDecision(decision *kernel.Decision, currentPrice float64, side string) error {
	if decision == nil {
		return fmt.Errorf("❌ [RISK CONTROL] Decision is nil")
	}
	if currentPrice <= 0 {
		return fmt.Errorf("❌ [RISK CONTROL] Invalid current price %.8f for %s", currentPrice, decision.Symbol)
	}
	if decision.PositionSizeUSD <= 0 {
		return fmt.Errorf("❌ [RISK CONTROL] Position size must be positive for %s", decision.Symbol)
	}
	if decision.Leverage <= 0 {
		return fmt.Errorf("❌ [RISK CONTROL] Leverage must be positive for %s", decision.Symbol)
	}

	if err := at.checkEntryPriceDrift(decision, currentPrice); err != nil {
		return err
	}

	var minRiskRewardRatio float64
	if at.config.StrategyConfig != nil {
		riskControl := at.config.StrategyConfig.RiskControl

		minConfidence := at.effectiveMinOpenConfidence(riskControl.MinConfidence)
		if minConfidence > 0 && decision.Confidence < minConfidence {
			return fmt.Errorf("❌ [RISK CONTROL] Confidence %d below minimum %d for %s",
				decision.Confidence, minConfidence, decision.Symbol)
		}

		maxLeverage := riskControl.AltcoinMaxLeverage
		if isBTCETH(decision.Symbol) {
			maxLeverage = riskControl.BTCETHMaxLeverage
		}
		if maxLeverage > 0 && decision.Leverage > maxLeverage {
			return fmt.Errorf("❌ [RISK CONTROL] Leverage %dx exceeds max %dx for %s",
				decision.Leverage, maxLeverage, decision.Symbol)
		}

		minRiskRewardRatio = at.decisionMinRiskRewardRatio(decision)
	}

	if decision.StopLoss <= 0 || decision.TakeProfit <= 0 {
		return fmt.Errorf("❌ [RISK CONTROL] Stop loss and take profit are required for %s", decision.Symbol)
	}

	var riskDistance, rewardDistance float64
	switch side {
	case "long":
		if !(decision.StopLoss < currentPrice && currentPrice < decision.TakeProfit) {
			return fmt.Errorf("❌ [RISK CONTROL] Invalid LONG SL/TP for %s: stop_loss %.8f < current %.8f < take_profit %.8f required",
				decision.Symbol, decision.StopLoss, currentPrice, decision.TakeProfit)
		}
		riskDistance = currentPrice - decision.StopLoss
		rewardDistance = decision.TakeProfit - currentPrice
	case "short":
		if !(decision.TakeProfit < currentPrice && currentPrice < decision.StopLoss) {
			return fmt.Errorf("❌ [RISK CONTROL] Invalid SHORT SL/TP for %s: take_profit %.8f < current %.8f < stop_loss %.8f required",
				decision.Symbol, decision.TakeProfit, currentPrice, decision.StopLoss)
		}
		riskDistance = decision.StopLoss - currentPrice
		rewardDistance = currentPrice - decision.TakeProfit
	default:
		return fmt.Errorf("❌ [RISK CONTROL] Unknown open side %s for %s", side, decision.Symbol)
	}

	if riskDistance <= 0 || rewardDistance <= 0 {
		return fmt.Errorf("❌ [RISK CONTROL] Invalid risk/reward distance for %s", decision.Symbol)
	}

	if minStopLossMovePct := at.decisionMinStopLossPriceMovePct(decision); minStopLossMovePct > 0 {
		stopLossMovePct := riskDistance / currentPrice * 100
		if stopLossMovePct < minStopLossMovePct {
			return fmt.Errorf("❌ [RISK CONTROL] Stop-loss distance %.2f%% below minimum %.2f%% for %s",
				stopLossMovePct, minStopLossMovePct, decision.Symbol)
		}
	}

	if minRiskRewardRatio > 0 {
		ratio := rewardDistance / riskDistance
		if ratio < minRiskRewardRatio {
			return fmt.Errorf("❌ [RISK CONTROL] Risk-reward ratio %.2f below minimum %.2f for %s",
				ratio, minRiskRewardRatio, decision.Symbol)
		}
	}

	return nil
}

// effectiveMinOpenConfidence is the strategy's min_confidence as configured
// (#77: the former hunter_v7 cap at 70 overrode the owner's value).
func (at *AutoTrader) effectiveMinOpenConfidence(configured int) int {
	// #105 / AUD-B4: the same resolver function as the kernel validator and
	// prompt (configured value, else the documented 60).
	floor, _ := store.ResolveMinConfidence(configured)
	return floor
}

// getSideFromAction converts order action to side (BUY/SELL)
func getSideFromAction(action string) string {
	switch action {
	case "open_long", "close_short":
		return "BUY"
	case "open_short", "close_long":
		return "SELL"
	default:
		return "BUY"
	}
}

// splitPosKey splits a protection key "SYMBOL_side".
func splitPosKey(posKey string) (string, string, bool) {
	i := strings.LastIndex(posKey, "_")
	if i <= 0 || i == len(posKey)-1 {
		return "", "", false
	}
	return posKey[:i], posKey[i+1:], true
}

// positionLeverage reads a position's leverage (#93 / AUD-D2). Exchanges
// report it as float64 (Binance, parsed), int (Gate) or a string. A value
// <= 0 or missing is unknown: the protector's default leverage is used and a
// warning is logged, so ROE rules (hard loss, TP0, givebacks, profit floor)
// are never switched off by a zero ROE.
func positionLeverage(pos map[string]interface{}, def int, symbol, side string) int {
	lev := 0.0
	switch v := pos["leverage"].(type) {
	case float64:
		lev = v
	case float32:
		lev = float64(v)
	case int:
		lev = float64(v)
	case int64:
		lev = float64(v)
	case int32:
		lev = float64(v)
	case string:
		lev, _ = strconv.ParseFloat(strings.TrimSpace(v), 64)
	}
	if lev <= 0 {
		logger.Warnf("⚠ Protector: %s %s reports leverage %v; treating it as unknown and using the default %dx", symbol, side, pos["leverage"], def)
		return def
	}
	return int(math.Round(lev))
}

// refreshSymbolSnapshotWithRetry calls fn once and, on error, retries
// exactly once after a 500ms pause (or earlier context expiry). The second
// attempt's result is returned as-is.
func refreshSymbolSnapshotWithRetry(ctx context.Context, fn func(context.Context) (*datafetch.SymbolSnapshot, error)) (*datafetch.SymbolSnapshot, error) {
	snap, err := fn(ctx)
	if err == nil {
		return snap, nil
	}
	select {
	case <-ctx.Done():
		return nil, err
	case <-time.After(500 * time.Millisecond):
	}
	return fn(ctx)
}
