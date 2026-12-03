package kernel

import (
	"fmt"

	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// routerV2Unified (U49) reports whether router v2 is in enforce
// mode for this engine's strategy: Task-2 candidates are then
// tiered by the native rules (unified routing).
func (e *StrategyEngine) routerV2Unified() bool {
	if e == nil || e.config == nil {
		return false
	}
	return e.config.RiskControl.EffectiveRouterV2Mode() == local.RouterV2ModeEnforce
}

// routerV2RoomText formats a signal's U49 room verdict for logs.
func routerV2RoomText(sig local.V7SignalOutput) string {
	if !sig.RouterV2RoomOK {
		return "n/a"
	}
	return fmt.Sprintf("%.2fR", sig.RouterV2Room)
}

// hunterV7RouterConfig is the single V7Config build (#95 §5.4.1). It was
// duplicated in scoreFromSnapshot and the cold/test-run path; both now call
// this. Every router value comes from store.ResolveHunterV7, so the router,
// the decision record and the Strategy Studio "effective config" view read
// the same resolution. It advances the cycle counter.
func (e *StrategyEngine) hunterV7RouterConfig() local.V7Config {
	resolved := store.ResolveHunterV7(e.config)
	v7cfg := local.DefaultV7Config()
	v7cfg.MinRiskRewardRatio = resolved.MinRR // #77 (unset resolves to 1.2)
	v7cfg.MaxOutput = resolved.MaxOutput      // min(v7_max_output, hunter_limit), <= MaxCandidateCoins (#87 / AUD-A6)
	v7cfg.WatchOutput = resolved.WatchOutput
	v7cfg.MinAIPriority = resolved.MinAIPriority
	v7cfg.Aggressive = resolved.Aggressive
	v7cfg.MinOutput = resolved.MinOutput
	v7cfg.FallbackMinAIPriority = resolved.FallbackMinAIPriority
	v7cfg.CorrelationMaxPerTheme = resolved.CorrelationMaxPerTheme

	coinSource := e.config.CoinSource
	// U22: the router's fee-net RR cost, resolved exactly like the
	// outcome tracker's (EffectiveV7OutcomeTags over V7OutcomeTags).
	var outcomeTags *store.V7OutcomeTagConfig
	if coinSource.Hunter != nil {
		outcomeTags = coinSource.Hunter.V7OutcomeTags
	}
	v7cfg.FeeNetCostPct = store.EffectiveV7OutcomeTags(outcomeTags).FeeNetCostPct
	// U49: router v2 mode from the strategy's risk controls.
	if e.config != nil {
		v7cfg.RouterV2Mode = e.config.RiskControl.EffectiveRouterV2Mode()
	}
	if coinSource.Hunter != nil && coinSource.Hunter.V7T2Enabled {
		v7cfg.T2 = hunterV7T2ModuleConfig(coinSource.Hunter)
		if e.v7T2Store == nil {
			e.v7T2Store = local.NewV7T2EventStore()
		}
		v7cfg.T2Store = e.v7T2Store
		v7cfg.FinalConflict = hunterV7FinalConflictConfig(coinSource.Hunter)
	}
	// U10: closed-bar features for both stacks (opt-in; default forming).
	if coinSource.Hunter != nil {
		v7cfg.ClosedBarFeatures = hunterV7ClosedBarFeatures(coinSource.Hunter)
	}
	e.v7CycleCounter++
	v7cfg.CycleNumber = e.v7CycleCounter
	if e.v7WatchState == nil {
		e.v7WatchState = local.NewV7SignalStateManager()
	}
	v7cfg.WatchStateManager = e.v7WatchState
	return v7cfg
}
