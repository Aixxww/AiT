package kernel

import "github.com/Aixxww/AiT/market"

// ============================================================================
// U46 — geometry + EV shadow telemetry hook
// ============================================================================
// At prompt-final time, each EXECUTABLE/REVIEWABLE candidate is
// handed to the optional shadow provider, which computes the M3b
// geometry disposition and the M5 Ŝ prior and logs them. The hook
// returns nothing and can change nothing: it exists so the U50
// GeometryContract and any future EV gate accumulate live evidence
// before they are allowed to bind.

// HunterV7GeometryShadowProvider observes one prompt-final
// candidate with its market data. Implementations must be
// fail-open and fast; the engine ignores all outcomes.
type HunterV7GeometryShadowProvider func(coin CandidateCoin, data *market.Data)

// SetV7GeometryShadowProvider installs the optional U46 provider.
func (e *StrategyEngine) SetV7GeometryShadowProvider(provider HunterV7GeometryShadowProvider) {
	if e != nil {
		e.v7GeometryShadowProvider = provider
	}
}

// hunterV7ApplyGeometryShadow invokes the shadow provider for one
// prompt-final candidate. No-op without a provider.
func (e *StrategyEngine) hunterV7ApplyGeometryShadow(coin *CandidateCoin, data *market.Data) {
	if e == nil || coin == nil || data == nil || e.v7GeometryShadowProvider == nil {
		return
	}
	if coin.V7ExecutionTier != "EXECUTABLE" && coin.V7ExecutionTier != "REVIEWABLE" {
		return
	}
	e.v7GeometryShadowProvider(*coin, data)
}
