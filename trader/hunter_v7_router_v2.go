package trader

import (
	"github.com/Aixxww/AiT/provider/local"
)

// U49 trader-side router v2 hooks: conditional-entry class
// windows (IMPULSE 75m / TRIGGER 30m), the TRIGGER post-close
// market window (90s, +0.25R cap — applied in
// resolveHunterV7ConfirmFire), and the expired-unfilled negative
// feature recorded on conditional expiry. The routing policy
// itself lives in provider/local/hunter_v7_router_v2.go; the
// kernel's T2 unification reads the same mode.

const routerV2TriggerMarketWindowMs = 90_000
const routerV2TriggerMaxOverR = 0.25

// routerV2Mode reads the strategy's router v2 mode (shadow
// default), mirroring the U42/U45 mode accessors.
func (at *AutoTrader) routerV2Mode() string {
	if at == nil || at.config.StrategyConfig == nil {
		return local.RouterV2ModeShadow
	}
	return at.config.StrategyConfig.RiskControl.EffectiveRouterV2Mode()
}
