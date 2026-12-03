package trader

import (
	"fmt"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/store"
	"time"
)

type maxLeverageProvider interface {
	GetMaxLeverage(symbol string) (int, error)
}

func (at *AutoTrader) resolveEffectiveLeverage(symbol string, requested int) int {
	if requested <= 0 {
		return requested
	}
	provider, ok := at.trader.(maxLeverageProvider)
	if !ok {
		return requested
	}
	maxLeverage, err := provider.GetMaxLeverage(symbol)
	if err != nil {
		logger.Infof("  ⚠️ Failed to resolve %s exchange max leverage, using requested %dx: %v", symbol, requested, err)
		return requested
	}
	if maxLeverage > 0 && requested > maxLeverage {
		logger.Infof("  ⚠️ %s leverage %dx exceeds exchange max %dx, using %dx for margin and order execution",
			symbol, requested, maxLeverage, maxLeverage)
		return maxLeverage
	}
	return requested
}

func (at *AutoTrader) resolveOpenExecutionPrice(symbol, side string, fallbackPrice float64) float64 {
	if price, ok := at.freshOpenExecutionPrice(symbol, side); ok {
		return price
	}
	return fallbackPrice
}

// freshOpenExecutionPrice reads an executable quote for an open: the best
// ask (long) / bid (short) from the order book, else the ticker price. ok is
// false when neither fetch produced a positive price; there is no fallback,
// so a caller that needs a fresh quote can fail closed (#138 M1).
func (at *AutoTrader) freshOpenExecutionPrice(symbol, side string) (float64, bool) {
	if gridTrader, ok := at.trader.(GridTrader); ok {
		bids, asks, err := gridTrader.GetOrderBook(symbol, 5)
		if err == nil {
			switch side {
			case "long":
				if len(asks) > 0 && len(asks[0]) > 0 && asks[0][0] > 0 {
					return asks[0][0], true
				}
			case "short":
				if len(bids) > 0 && len(bids[0]) > 0 && bids[0][0] > 0 {
					return bids[0][0], true
				}
			}
		} else {
			logger.Infof("  ⚠️ Failed to get %s order book for execution price validation: %v", symbol, err)
		}
	}

	if at.trader != nil {
		if price, err := at.trader.GetMarketPrice(symbol); err == nil && price > 0 {
			return price, true
		}
	}
	return 0, false
}

// executeDecisionWithRecord executes AI decision and records detailed information
func (at *AutoTrader) executeDecisionWithRecord(ctx *kernel.Context, decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	// U47 order-adapter checkpoint: the runtime scope is the last
	// line of defense before any exchange dispatch.
	if err := at.checkRuntimeScopeForAction(decision.Action); err != nil {
		return err
	}
	// U42: LLM reduce actions are guarded against fallback-sourced
	// snapshots and stale decision prices before they dispatch.
	if err := at.guardHunterV7LLMReduceAction(ctx, decision, actionRecord); err != nil {
		return err
	}
	switch decision.Action {
	case "open_long", "open_short":
		side := "long"
		if decision.Action == "open_short" {
			side = "short"
		}
		// F08: no pending entry is registered while the breaker blocks.
		if err := at.enforceDailyLossBreaker(decision.Symbol, decision.Action); err != nil {
			return err
		}
		// U48: risk caps v2 open gates (cooldowns, margin soft
		// gate, near-limit A-grade-only, portfolio open-risk cap).
		if err := at.enforceRiskV2OpenGates(ctx, decision); err != nil {
			return err
		}
		// U9: an open on a conditional candidate becomes a pending entry.
		if decision.HunterV7ConditionalEntry {
			return at.registerHunterV7ConditionalEntry(ctx, decision, side, actionRecord, time.Now())
		}
		// U12 / P1-3 defense-in-depth: an unrouted non-stamped Hunter v7 open
		// carrying a trigger object must never silently execute at market.
		if at.isHunterV7Strategy() && decision.Trigger != nil {
			return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: open decision with trigger must register via conditional path, never market-open (%s)",
				decision.Symbol, decision.Action, store.V7BlockedReasonLLMTriggerConditionalFailed)
		}
		// U13 defense-in-depth: a counter-trend candidate (regime_against_direction)
		// must never execute a direct MARKET open even if executeDecisionWithRecord
		// is invoked directly without runGuardedDecision.
		if at.isHunterV7Strategy() && ctx != nil {
			if cand := hunterV7CandidateForDecision(ctx, decision); cand != nil {
				isCT, markerKnown := kernel.HunterV7CandidateCounterTrend(*cand)
				if !markerKnown {
					logger.Debugf("[HUNTER V7 U13] execute_order %s %s (%s): regime_against_direction marker absent/unknown (market_regime=%q, stack=%q); treating as non-counter-trend",
						cand.V7SetupType, decision.Symbol, decision.Action, cand.V7MarketRegime, cand.V7Stack)
				} else if isCT {
					if actionRecord != nil {
						actionRecord.BlockedReasonCode = store.V7BlockedReasonCounterTrendMarketOpenForbidden
					}
					at.recordV7RegimeVeto(ctx, cand, decision, store.V7RegimeVetoStageExecutionOrder, time.Now().UTC())
					return fmt.Errorf("❌ [HUNTER V7 GUARD] %s %s blocked: counter-trend candidate (%s, market_regime=%s) is not eligible for direct market open (%s)",
						cand.V7SetupType, decision.Symbol, store.V7RiskTagRegimeAgainstDirection, cand.V7MarketRegime, store.V7BlockedReasonCounterTrendMarketOpenForbidden)
				}
				// U15 defense-in-depth: direct market open must pass live-price
				// timing re-verification even if executeDecisionWithRecord is
				// invoked directly without runGuardedDecision.
				if code, liveErr := at.validateHunterV7DecisionLivePriceTiming(ctx, cand, decision, side, false); liveErr != nil {
					if actionRecord != nil && code != "" {
						actionRecord.BlockedReasonCode = code
					}
					return liveErr
				}
			}
		}
		if side == "long" {
			return at.executeOpenLongWithRecord(ctx, decision, actionRecord)
		}
		return at.executeOpenShortWithRecord(ctx, decision, actionRecord)
	case "close_long":
		return at.executeCloseLongWithRecord(decision, actionRecord)
	case "close_short":
		return at.executeCloseShortWithRecord(decision, actionRecord)
	case "update_stop_loss":
		return at.executeUpdateStopLossWithRecord(decision, actionRecord)
	case "update_take_profit":
		return at.executeUpdateTakeProfitWithRecord(decision, actionRecord)
	case "partial_close":
		return at.executePartialCloseWithRecord(decision, actionRecord)
	case "hold", "wait":
		// No execution needed, just record
		return nil
	default:
		return fmt.Errorf("unknown action: %s", decision.Action)
	}
}

func (at *AutoTrader) recordEffectiveOpenContract(actionRecord *store.DecisionAction, decision *kernel.Decision, executionPrice, quantity, requestedPositionSize float64, tpWasCapped, positionWasReduced bool, side string) {
	if actionRecord == nil || decision == nil {
		return
	}
	actionRecord.Price = executionPrice
	actionRecord.StopLoss = decision.StopLoss
	actionRecord.TakeProfit = decision.TakeProfit
	actionRecord.EffectiveStopLoss = decision.StopLoss
	actionRecord.EffectiveTakeProfit = decision.TakeProfit
	actionRecord.TPWasCapped = tpWasCapped
	actionRecord.PositionWasReduced = positionWasReduced || (requestedPositionSize > 0 && decision.PositionSizeUSD > 0 && decision.PositionSizeUSD < requestedPositionSize)
	if quantity > 0 {
		actionRecord.Quantity = quantity
	}
	actionRecord.EffectivePositionSizeUSD = decision.PositionSizeUSD
	if actionRecord.EffectivePositionSizeUSD <= 0 && executionPrice > 0 && quantity > 0 {
		actionRecord.EffectivePositionSizeUSD = executionPrice * quantity
	}
	actionRecord.RiskAtStopUSD, actionRecord.RRAfterBackendRepair = effectiveOpenRiskMetrics(
		side,
		executionPrice,
		decision.StopLoss,
		decision.TakeProfit,
		actionRecord.EffectivePositionSizeUSD,
	)
	actionRecord.FinalRR = actionRecord.RRAfterBackendRepair
	actionRecord.FinalEffectiveTakeProfit = decision.TakeProfit
	actionRecord.FinalStopLoss = decision.StopLoss
}

func effectiveOpenRiskMetrics(side string, entryPrice, stopLoss, takeProfit, positionSizeUSD float64) (float64, float64) {
	if entryPrice <= 0 || stopLoss <= 0 || takeProfit <= 0 || positionSizeUSD <= 0 {
		return 0, 0
	}
	riskDistance := 0.0
	rewardDistance := 0.0
	switch side {
	case "long":
		riskDistance = entryPrice - stopLoss
		rewardDistance = takeProfit - entryPrice
	case "short":
		riskDistance = stopLoss - entryPrice
		rewardDistance = entryPrice - takeProfit
	default:
		return 0, 0
	}
	if riskDistance <= 0 || rewardDistance <= 0 {
		return 0, 0
	}
	return positionSizeUSD * riskDistance / entryPrice, rewardDistance / riskDistance
}

// executeOpenLongWithRecord executes open long position and records detailed information
func (at *AutoTrader) executeOpenLongWithRecord(ctx *kernel.Context, decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	// F08: also covers conditional fills, which call this directly.
	if err := at.enforceDailyLossBreaker(decision.Symbol, decision.Action); err != nil {
		return err
	}
	// U50: geometry contract — compile and (under enforce) bind
	// before any sizing/repair below consumes the geometry. This
	// funnel covers conditional fills too, like F08 above.
	if at.isHunterV7Strategy() && ctx != nil {
		if cand := hunterV7CandidateForDecision(ctx, decision); cand != nil {
			if at.applyGeometryContract(ctx, decision, cand, actionRecord) {
				return fmt.Errorf("❌ [U50] %s %s blocked: geometry contract could not bind a tradable geometry (%s)", decision.Symbol, decision.Action, store.V7BlockedReasonGeometryContract)
			}
		}
	}
	logger.Infof("  📈 Open long: %s", decision.Symbol)
	requestedPositionSize := decision.PositionSizeUSD
	decisionPriceBeforeRepair := decision.Price
	if decision.HunterV7OriginalPrice <= 0 {
		decision.HunterV7OriginalPrice = decision.Price // #92 / AUD-C1
	}
	if err := at.enforceHunterV7EntryContract(decision); err != nil {
		return err
	}

	// ⚠️ Get current positions for multiple checks
	positions, err := at.trader.GetPositions()
	if err != nil {
		return fmt.Errorf("failed to get positions: %w", err)
	}

	// [CODE ENFORCED] Check max positions limit
	// AUD-C3: never below what this response has already opened.
	if err := at.enforceMaxPositions(at.effectivePositionCount(len(positions))); err != nil {
		return err
	}

	// Check if there's already a position in the same symbol and direction
	for _, pos := range positions {
		if pos["symbol"] == decision.Symbol && pos["side"] == "long" {
			return fmt.Errorf("❌ %s already has long position, close it first", decision.Symbol)
		}
	}

	// Get current price
	marketData, err := market.GetWithExchange(decision.Symbol, at.exchange)
	if err != nil {
		return err
	}
	executionPrice := at.resolveOpenExecutionPrice(decision.Symbol, "long", marketData.CurrentPrice)

	// Get balance (needed for multiple checks)
	balance, err := at.trader.GetBalance()
	if err != nil {
		return fmt.Errorf("failed to get account balance: %w", err)
	}
	availableBalance := 0.0
	if avail, ok := balance["availableBalance"].(float64); ok {
		availableBalance = avail
	}

	// Get equity for position value ratio check
	equity := 0.0
	if eq, ok := balance["totalEquity"].(float64); ok && eq > 0 {
		equity = eq
	} else if eq, ok := balance["totalWalletBalance"].(float64); ok && eq > 0 {
		equity = eq
	} else {
		equity = availableBalance // Fallback to available balance
	}

	// [CODE ENFORCED] Position Value Ratio Check: position_value <= equity × ratio
	adjustedPositionSize, wasCapped := at.enforcePositionValueRatio(decision.PositionSizeUSD, equity, decision.Symbol)
	if wasCapped {
		decision.PositionSizeUSD = adjustedPositionSize
	}
	positionWasReduced := wasCapped

	effectiveLeverage := at.resolveEffectiveLeverage(decision.Symbol, decision.Leverage)
	decision.Leverage = effectiveLeverage
	actionRecord.Leverage = effectiveLeverage

	// ⚠️ Auto-adjust position size if insufficient margin
	// Formula: totalRequired = positionSize/leverage + positionSize*0.001 + positionSize/leverage*0.01
	//        = positionSize * (1.01/leverage + 0.001)
	marginFactor := 1.01/float64(decision.Leverage) + 0.001
	maxAffordablePositionSize := availableBalance / marginFactor

	actualPositionSize := decision.PositionSizeUSD
	if actualPositionSize > maxAffordablePositionSize {
		// Use 98% of max to leave buffer for price fluctuation
		adjustedSize := maxAffordablePositionSize * 0.98
		logger.Infof("  ⚠️ Position size %.2f exceeds max affordable %.2f, auto-reducing to %.2f",
			actualPositionSize, maxAffordablePositionSize, adjustedSize)
		actualPositionSize = adjustedSize
		decision.PositionSizeUSD = actualPositionSize
		positionWasReduced = true
	}

	tpWasCapped, err := at.capTakeProfitToTP1(decision, executionPrice, "long")
	if err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, false, positionWasReduced, "long")
		return err
	}
	at.repairHunterV7OpenDecision(decision, executionPrice, "long")
	if err := at.validateOpenDecision(decision, executionPrice, "long"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "long")
		return err
	}
	actualPositionSize = decision.PositionSizeUSD

	if adjustedSize, wasCapped, err := at.enforceSingleTradeLossLimit(decision, executionPrice, equity, "long"); err != nil {
		return err
	} else if wasCapped {
		actualPositionSize = adjustedSize
		decision.PositionSizeUSD = adjustedSize
		positionWasReduced = true
	}

	// [CODE ENFORCED] Minimum position size check
	if err := at.enforceMinPositionSize(decision.PositionSizeUSD); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "long")
		return err
	}

	if err := at.validateOpenDecision(decision, executionPrice, "long"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "long")
		return err
	}

	if finalExecutionPrice, finalTPCapped, err := at.refreshHunterV7OpenPreflight(ctx, decision, executionPrice, decisionPriceBeforeRepair, "long"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, finalExecutionPrice, 0, requestedPositionSize, tpWasCapped || finalTPCapped, positionWasReduced, "long")
		return err
	} else {
		executionPrice = finalExecutionPrice
		tpWasCapped = tpWasCapped || finalTPCapped
	}

	// #129 / Audit R2 H4: the refresh may move the price and widen the stop;
	// the loss limit, minimum size and validation run again on that state.
	if size, reduced, err := at.recheckRiskAfterPreflight(decision, executionPrice, equity, "long"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced || reduced, "long")
		return err
	} else {
		actualPositionSize = size
		positionWasReduced = positionWasReduced || reduced
	}

	// [CODE ENFORCED] #159: max margin usage gate on the final position
	// size, using the balance figures already fetched above.
	if err := at.enforceMaxMarginUsage(balance, actualPositionSize, decision.Leverage); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "long")
		return err
	}

	// Calculate quantity with adjusted position size
	quantity := actualPositionSize / executionPrice
	actionRecord.Quantity = quantity
	actionRecord.Price = executionPrice
	at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, quantity, requestedPositionSize, tpWasCapped, positionWasReduced, "long")

	// #92: margin mode, C7 book re-read, intent row, order, fill read-back,
	// fill-anchored stop/TP and the lifecycle update.
	return at.placeOpenOrderWithLifecycle(decision, "long", quantity, executionPrice, requestedPositionSize, tpWasCapped, positionWasReduced, actionRecord)
}

// executeOpenShortWithRecord executes open short position and records detailed information
func (at *AutoTrader) executeOpenShortWithRecord(ctx *kernel.Context, decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	// F08: also covers conditional fills, which call this directly.
	if err := at.enforceDailyLossBreaker(decision.Symbol, decision.Action); err != nil {
		return err
	}
	// U50: geometry contract — see executeOpenLongWithRecord.
	if at.isHunterV7Strategy() && ctx != nil {
		if cand := hunterV7CandidateForDecision(ctx, decision); cand != nil {
			if at.applyGeometryContract(ctx, decision, cand, actionRecord) {
				return fmt.Errorf("❌ [U50] %s %s blocked: geometry contract could not bind a tradable geometry (%s)", decision.Symbol, decision.Action, store.V7BlockedReasonGeometryContract)
			}
		}
	}
	logger.Infof("  📉 Open short: %s", decision.Symbol)
	requestedPositionSize := decision.PositionSizeUSD
	decisionPriceBeforeRepair := decision.Price
	if decision.HunterV7OriginalPrice <= 0 {
		decision.HunterV7OriginalPrice = decision.Price // #92 / AUD-C1
	}
	if err := at.enforceHunterV7EntryContract(decision); err != nil {
		return err
	}

	// ⚠️ Get current positions for multiple checks
	positions, err := at.trader.GetPositions()
	if err != nil {
		return fmt.Errorf("failed to get positions: %w", err)
	}

	// [CODE ENFORCED] Check max positions limit
	// AUD-C3: never below what this response has already opened.
	if err := at.enforceMaxPositions(at.effectivePositionCount(len(positions))); err != nil {
		return err
	}

	// Check if there's already a position in the same symbol and direction
	for _, pos := range positions {
		if pos["symbol"] == decision.Symbol && pos["side"] == "short" {
			return fmt.Errorf("❌ %s already has short position, close it first", decision.Symbol)
		}
	}

	// Get current price
	marketData, err := market.GetWithExchange(decision.Symbol, at.exchange)
	if err != nil {
		return err
	}
	executionPrice := at.resolveOpenExecutionPrice(decision.Symbol, "short", marketData.CurrentPrice)

	// Get balance (needed for multiple checks)
	balance, err := at.trader.GetBalance()
	if err != nil {
		return fmt.Errorf("failed to get account balance: %w", err)
	}
	availableBalance := 0.0
	if avail, ok := balance["availableBalance"].(float64); ok {
		availableBalance = avail
	}

	// Get equity for position value ratio check
	equity := 0.0
	if eq, ok := balance["totalEquity"].(float64); ok && eq > 0 {
		equity = eq
	} else if eq, ok := balance["totalWalletBalance"].(float64); ok && eq > 0 {
		equity = eq
	} else {
		equity = availableBalance // Fallback to available balance
	}

	// [CODE ENFORCED] Position Value Ratio Check: position_value <= equity × ratio
	adjustedPositionSize, wasCapped := at.enforcePositionValueRatio(decision.PositionSizeUSD, equity, decision.Symbol)
	if wasCapped {
		decision.PositionSizeUSD = adjustedPositionSize
	}
	positionWasReduced := wasCapped

	effectiveLeverage := at.resolveEffectiveLeverage(decision.Symbol, decision.Leverage)
	decision.Leverage = effectiveLeverage
	actionRecord.Leverage = effectiveLeverage

	// ⚠️ Auto-adjust position size if insufficient margin
	// Formula: totalRequired = positionSize/leverage + positionSize*0.001 + positionSize/leverage*0.01
	//        = positionSize * (1.01/leverage + 0.001)
	marginFactor := 1.01/float64(decision.Leverage) + 0.001
	maxAffordablePositionSize := availableBalance / marginFactor

	actualPositionSize := decision.PositionSizeUSD
	if actualPositionSize > maxAffordablePositionSize {
		// Use 98% of max to leave buffer for price fluctuation
		adjustedSize := maxAffordablePositionSize * 0.98
		logger.Infof("  ⚠️ Position size %.2f exceeds max affordable %.2f, auto-reducing to %.2f",
			actualPositionSize, maxAffordablePositionSize, adjustedSize)
		actualPositionSize = adjustedSize
		decision.PositionSizeUSD = actualPositionSize
		positionWasReduced = true
	}

	tpWasCapped, err := at.capTakeProfitToTP1(decision, executionPrice, "short")
	if err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, false, positionWasReduced, "short")
		return err
	}
	at.repairHunterV7OpenDecision(decision, executionPrice, "short")
	if err := at.validateOpenDecision(decision, executionPrice, "short"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "short")
		return err
	}
	actualPositionSize = decision.PositionSizeUSD

	if adjustedSize, wasCapped, err := at.enforceSingleTradeLossLimit(decision, executionPrice, equity, "short"); err != nil {
		return err
	} else if wasCapped {
		actualPositionSize = adjustedSize
		decision.PositionSizeUSD = adjustedSize
		positionWasReduced = true
	}

	// [CODE ENFORCED] Minimum position size check
	if err := at.enforceMinPositionSize(decision.PositionSizeUSD); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "short")
		return err
	}

	if err := at.validateOpenDecision(decision, executionPrice, "short"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "short")
		return err
	}

	if finalExecutionPrice, finalTPCapped, err := at.refreshHunterV7OpenPreflight(ctx, decision, executionPrice, decisionPriceBeforeRepair, "short"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, finalExecutionPrice, 0, requestedPositionSize, tpWasCapped || finalTPCapped, positionWasReduced, "short")
		return err
	} else {
		executionPrice = finalExecutionPrice
		tpWasCapped = tpWasCapped || finalTPCapped
	}

	// #129 / Audit R2 H4: the refresh may move the price and widen the stop;
	// the loss limit, minimum size and validation run again on that state.
	if size, reduced, err := at.recheckRiskAfterPreflight(decision, executionPrice, equity, "short"); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced || reduced, "short")
		return err
	} else {
		actualPositionSize = size
		positionWasReduced = positionWasReduced || reduced
	}

	// [CODE ENFORCED] #159: max margin usage gate on the final position
	// size, using the balance figures already fetched above.
	if err := at.enforceMaxMarginUsage(balance, actualPositionSize, decision.Leverage); err != nil {
		at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, 0, requestedPositionSize, tpWasCapped, positionWasReduced, "short")
		return err
	}

	// Calculate quantity with adjusted position size
	quantity := actualPositionSize / executionPrice
	actionRecord.Quantity = quantity
	actionRecord.Price = executionPrice
	at.recordEffectiveOpenContract(actionRecord, decision, executionPrice, quantity, requestedPositionSize, tpWasCapped, positionWasReduced, "short")

	// #92: margin mode, C7 book re-read, intent row, order, fill read-back,
	// fill-anchored stop/TP and the lifecycle update.
	return at.placeOpenOrderWithLifecycle(decision, "short", quantity, executionPrice, requestedPositionSize, tpWasCapped, positionWasReduced, actionRecord)
}

// executeCloseLongWithRecord executes close long position and records detailed information
func (at *AutoTrader) executeCloseLongWithRecord(decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	logger.Infof("  🔄 Close long: %s", decision.Symbol)

	// Get current price
	marketData, err := market.GetWithExchange(decision.Symbol, at.exchange)
	if err != nil {
		return err
	}
	actionRecord.Price = marketData.CurrentPrice

	// Normalize symbol for database lookup
	normalizedSymbol := market.Normalize(decision.Symbol)

	// Get entry price and quantity - prioritize local database for accurate quantity
	var entryPrice float64
	var quantity float64

	// First try to get from local database (more accurate for quantity)
	if at.store != nil {
		if openPos, err := at.store.Position().GetOpenPositionBySymbol(at.id, normalizedSymbol, "LONG"); err == nil && openPos != nil {
			quantity = openPos.Quantity
			entryPrice = openPos.EntryPrice
			logger.Infof("  📊 Using local position data: qty=%.8f, entry=%.2f", quantity, entryPrice)
		}
	}

	// Fallback to exchange API if local data not found
	if quantity == 0 {
		positions, err := at.trader.GetPositions()
		if err == nil {
			for _, pos := range positions {
				if pos["symbol"] == decision.Symbol && pos["side"] == "long" {
					if ep, ok := pos["entryPrice"].(float64); ok {
						entryPrice = ep
					}
					if amt, ok := pos["positionAmt"].(float64); ok && amt > 0 {
						quantity = amt
					}
					break
				}
			}
		}
		logger.Infof("  📊 Using exchange position data: qty=%.8f, entry=%.2f", quantity, entryPrice)
	}

	// Close position (D6: under the position lock; owned protection is
	// cancelled after the close)
	order, err := at.llmClosePosition(decision.Symbol, "long")
	if err != nil {
		return err
	}

	// Record order ID
	if orderID, ok := order["orderId"].(int64); ok {
		actionRecord.OrderID = orderID
	}

	// Record order to database and poll for confirmation
	at.recordAndConfirmOrder(order, decision.Symbol, "close_long", quantity, marketData.CurrentPrice, 0, entryPrice)

	at.ClearPeakPnLCache(decision.Symbol, "long")

	logger.Infof("  ✓ Position closed successfully")
	return nil
}

// executeCloseShortWithRecord executes close short position and records detailed information
func (at *AutoTrader) executeCloseShortWithRecord(decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	logger.Infof("  🔄 Close short: %s", decision.Symbol)

	// Get current price
	marketData, err := market.GetWithExchange(decision.Symbol, at.exchange)
	if err != nil {
		return err
	}
	actionRecord.Price = marketData.CurrentPrice

	// Normalize symbol for database lookup
	normalizedSymbol := market.Normalize(decision.Symbol)

	// Get entry price and quantity - prioritize local database for accurate quantity
	var entryPrice float64
	var quantity float64

	// First try to get from local database (more accurate for quantity)
	if at.store != nil {
		if openPos, err := at.store.Position().GetOpenPositionBySymbol(at.id, normalizedSymbol, "SHORT"); err == nil && openPos != nil {
			quantity = openPos.Quantity
			entryPrice = openPos.EntryPrice
			logger.Infof("  📊 Using local position data: qty=%.8f, entry=%.2f", quantity, entryPrice)
		}
	}

	// Fallback to exchange API if local data not found
	if quantity == 0 {
		positions, err := at.trader.GetPositions()
		if err == nil {
			for _, pos := range positions {
				if pos["symbol"] == decision.Symbol && pos["side"] == "short" {
					if ep, ok := pos["entryPrice"].(float64); ok {
						entryPrice = ep
					}
					if amt, ok := pos["positionAmt"].(float64); ok {
						quantity = -amt // positionAmt is negative for short
					}
					break
				}
			}
		}
		logger.Infof("  📊 Using exchange position data: qty=%.8f, entry=%.2f", quantity, entryPrice)
	}

	// Close position (D6: under the position lock; owned protection is
	// cancelled after the close)
	order, err := at.llmClosePosition(decision.Symbol, "short")
	if err != nil {
		return err
	}

	// Record order ID
	if orderID, ok := order["orderId"].(int64); ok {
		actionRecord.OrderID = orderID
	}

	// Record order to database and poll for confirmation
	at.recordAndConfirmOrder(order, decision.Symbol, "close_short", quantity, marketData.CurrentPrice, 0, entryPrice)

	at.ClearPeakPnLCache(decision.Symbol, "short")

	logger.Infof("  ✓ Position closed successfully")
	return nil
}
