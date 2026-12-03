package trader

import (
	"fmt"
	"math"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/store"
)

// U42 — fallback-data isolation for LLM reduce actions.
//
// Before U42, when the Binance kline feed failed or went stale, the
// market-data builder silently substituted CoinAnk data and the LLM
// managed positions against that snapshot without any marker (the
// ICNT and RIVER closes in the 2026-12-02 architecture audit). U42:
//
//   - stamps every timeframe series with its source at build time
//     (market.Data.HasFallbackTimeframe reads the stamp);
//   - intercepts LLM reduce actions (close_long / close_short /
//     partial_close / update_stop_loss / update_take_profit) taken
//     on a fallback-sourced cycle: logged in "shadow" mode (the
//     default), blocked in "enforce" mode
//     (RiskControl.V7FallbackCloseGuardMode);
//   - re-verifies the live price before any LLM close executes: a
//     fresh quote is resolved at execution time and the close is
//     blocked when it deviates from the price the LLM saw by more
//     than the micro consistency bound. This recheck is NOT staged
//     by the guard mode — deciding a close on a moved market is the
//     defect itself. It fails open only when no fresh price can be
//     resolved at all.
//
// Protector actions never pass through this guard: they execute on
// the protector's own path, not via LLM decisions.

func hunterV7IsReduceAction(action string) bool {
	switch action {
	case "close_long", "close_short", "partial_close", "update_stop_loss", "update_take_profit":
		return true
	}
	return false
}

func (at *AutoTrader) hunterV7FallbackCloseGuardMode() string {
	if at == nil || at.config.StrategyConfig == nil {
		return store.DefaultV7FallbackCloseGuardMode
	}
	return at.config.StrategyConfig.RiskControl.EffectiveV7FallbackCloseGuardMode()
}

// guardHunterV7LLMReduceAction returns a non-nil error when the
// action must not execute. Called from executeDecisionWithRecord
// before the reduce-action cases dispatch.
func (at *AutoTrader) guardHunterV7LLMReduceAction(ctx *kernel.Context, decision *kernel.Decision, actionRecord *store.DecisionAction) error {
	if decision == nil || !hunterV7IsReduceAction(decision.Action) || !at.isHunterV7Strategy() {
		return nil
	}
	mode := at.hunterV7FallbackCloseGuardMode()

	// (a) Fallback-source block (staged shadow -> enforce).
	if mode != "off" && ctx != nil {
		if data := ctx.MarketDataMap[decision.Symbol]; data != nil && data.HasFallbackTimeframe() {
			if mode == "enforce" {
				if actionRecord != nil {
					actionRecord.BlockedReasonCode = store.V7BlockedReasonFallbackDataLLMClose
				}
				return fmt.Errorf("❌ [HUNTER V7 U42] %s %s blocked: this cycle's market data came from the CoinAnk fallback; LLM reduce actions are not executed on fallback snapshots (%s)",
					decision.Symbol, decision.Action, store.V7BlockedReasonFallbackDataLLMClose)
			}
			logger.Infof("  🧪 [U42-SHADOW] %s %s would be blocked: cycle market data came from the CoinAnk fallback (%s)",
				decision.Symbol, decision.Action, store.V7BlockedReasonFallbackDataLLMClose)
		}
	}

	// (b) Live-price recheck for true closes (not staged).
	switch decision.Action {
	case "close_long", "close_short", "partial_close":
	default:
		return nil
	}
	if !hunterV7FinitePositiveFloat(decision.Price) {
		return nil
	}
	side := ""
	switch decision.Action {
	case "close_long":
		side = "long"
	case "close_short":
		side = "short"
	default: // partial_close carries no side; resolve it from the position
		if pos, err := at.resolveLLMPosition(decision.Symbol); err == nil && pos != nil {
			side = pos.Side
		}
	}
	if side == "" {
		return nil
	}
	live, src, ok := at.resolveHunterV7LiveTimingPrice(ctx, nil, decision.Symbol, side)
	if !ok || !hunterV7FinitePositiveFloat(live) {
		return nil // fail-open: no fresh price resolvable at all
	}
	devPct := math.Abs(live-decision.Price) / decision.Price * 100
	if bound := at.microPriceConsistencyMaxPct(); devPct > bound {
		if actionRecord != nil {
			actionRecord.BlockedReasonCode = store.V7BlockedReasonLLMClosePriceDeviation
		}
		return fmt.Errorf("❌ [HUNTER V7 U42] %s %s blocked: live price %.8f (%s) deviates %.3f%% from the decision snapshot price %.8f, beyond the %.3f%% consistency bound (%s)",
			decision.Symbol, decision.Action, live, src, devPct, decision.Price, bound, store.V7BlockedReasonLLMClosePriceDeviation)
	}
	return nil
}
