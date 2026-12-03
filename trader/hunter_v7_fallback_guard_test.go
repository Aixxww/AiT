package trader

import (
	"strings"
	"testing"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/store"
)

// U42 guard fixtures: a hunter_v7 trader whose cycle data for
// IDUSDT is stamped with the given source. testRiskAutoTrader has
// no exchange attached, so the live-price resolver reads
// MarketDataMap CurrentPrice — the recheck cases steer it via
// CurrentPrice vs decision.Price.

func u42GuardTrader(mode string) *AutoTrader {
	at := testRiskAutoTrader()
	at.config.StrategyConfig.CoinSource.SourceType = "hunter_v7"
	at.config.StrategyConfig.RiskControl.V7FallbackCloseGuardMode = mode
	return at
}

func u42GuardCtx(source string, currentPrice float64) *kernel.Context {
	return &kernel.Context{
		MarketDataMap: map[string]*market.Data{
			"IDUSDT": {
				Symbol:       "IDUSDT",
				CurrentPrice: currentPrice,
				TimeframeData: map[string]*market.TimeframeSeriesData{
					"5m": {Source: source},
				},
			},
		},
	}
}

func TestU42FallbackShadowLogsButAllows(t *testing.T) {
	at := u42GuardTrader("") // unset -> shadow default
	decision := &kernel.Decision{Symbol: "IDUSDT", Action: "update_stop_loss", Price: 100}
	rec := &store.DecisionAction{}
	if err := at.guardHunterV7LLMReduceAction(u42GuardCtx("coinank", 100), decision, rec); err != nil {
		t.Fatalf("shadow mode must not block, got: %v", err)
	}
	if rec.BlockedReasonCode != "" {
		t.Fatalf("shadow mode must not stamp a block code, got %q", rec.BlockedReasonCode)
	}
}

func TestU42FallbackEnforceBlocks(t *testing.T) {
	at := u42GuardTrader("enforce")
	decision := &kernel.Decision{Symbol: "IDUSDT", Action: "partial_close", Price: 100}
	rec := &store.DecisionAction{}
	err := at.guardHunterV7LLMReduceAction(u42GuardCtx("coinank", 100), decision, rec)
	if err == nil || !strings.Contains(err.Error(), store.V7BlockedReasonFallbackDataLLMClose) {
		t.Fatalf("enforce mode must block fallback-sourced reduce actions, got: %v", err)
	}
	if rec.BlockedReasonCode != store.V7BlockedReasonFallbackDataLLMClose {
		t.Fatalf("expected fallback block code, got %q", rec.BlockedReasonCode)
	}
}

func TestU42FallbackOffDisablesBlock(t *testing.T) {
	at := u42GuardTrader("off")
	decision := &kernel.Decision{Symbol: "IDUSDT", Action: "update_take_profit", Price: 100}
	if err := at.guardHunterV7LLMReduceAction(u42GuardCtx("coinank", 100), decision, &store.DecisionAction{}); err != nil {
		t.Fatalf("off mode must not block, got: %v", err)
	}
}

func TestU42PrimaryDataEnforceAllows(t *testing.T) {
	at := u42GuardTrader("enforce")
	decision := &kernel.Decision{Symbol: "IDUSDT", Action: "update_stop_loss", Price: 100}
	if err := at.guardHunterV7LLMReduceAction(u42GuardCtx("binance", 100), decision, &store.DecisionAction{}); err != nil {
		t.Fatalf("primary data must pass in enforce mode, got: %v", err)
	}
}

func TestU42ClosePriceRecheckBlocksOnDeviation(t *testing.T) {
	at := u42GuardTrader("shadow") // the recheck is not staged by the mode
	decision := &kernel.Decision{Symbol: "IDUSDT", Action: "close_long", Price: 100}
	rec := &store.DecisionAction{}
	// Live (MarketDataMap) price 101 vs the LLM's snapshot 100: 1.0%
	// deviation, beyond the 0.45% consistency bound.
	err := at.guardHunterV7LLMReduceAction(u42GuardCtx("binance", 101), decision, rec)
	if err == nil || !strings.Contains(err.Error(), store.V7BlockedReasonLLMClosePriceDeviation) {
		t.Fatalf("expected deviation block, got: %v", err)
	}
	if rec.BlockedReasonCode != store.V7BlockedReasonLLMClosePriceDeviation {
		t.Fatalf("expected deviation block code, got %q", rec.BlockedReasonCode)
	}
}

func TestU42ClosePriceRecheckPassesWhenAligned(t *testing.T) {
	at := u42GuardTrader("enforce")
	decision := &kernel.Decision{Symbol: "IDUSDT", Action: "close_short", Price: 100}
	if err := at.guardHunterV7LLMReduceAction(u42GuardCtx("binance", 100.2), decision, &store.DecisionAction{}); err != nil {
		t.Fatalf("0.2%% deviation is inside the bound and must pass, got: %v", err)
	}
}

func TestU42OpenActionsAreNotGuarded(t *testing.T) {
	at := u42GuardTrader("enforce")
	decision := &kernel.Decision{Symbol: "IDUSDT", Action: "open_long", Price: 100}
	if err := at.guardHunterV7LLMReduceAction(u42GuardCtx("coinank", 105), decision, &store.DecisionAction{}); err != nil {
		t.Fatalf("opens are outside the U42 guard, got: %v", err)
	}
}
