package kernel

import (
	"math"

	"github.com/Aixxww/AiT/store"
)

// U25: per-candidate first-exit disclosure (from the 2026-11-30
// hard-loss-close audit) and the early-loss disable.
//
// The doctrine has always named the protector's nominal levels (-8% /
// -12% ROE), but the LLM prices risk in R against its own structural
// stop, and the protector's early-loss branch could fire far inside
// that stop during the first minutes of a position (CVC: -0.38R). The
// payload now carries, per candidate, which exit actually binds first
// and at what R. Values derive ONLY from store.EffectiveProtector of
// the strategy's own config — the same resolved config the protector
// engine runs — so the disclosure cannot drift from the enforced
// levels. No price level is disclosed (polling line, can overshoot;
// price disclosure would invite magnet-style precision games).
//
// R conversion uses the protector's reference leverage
// (protector.default_leverage, 10 unless configured): the ROE levels
// and the stop's ROE both scale with the leverage the position is
// actually opened at, so at a different leverage the early window
// line moves proportionally. The doctrine states this basis.

const (
	firstExitRuleEarlyLoss        = "early_loss"
	firstExitRuleHardLossBackstop = "hard_loss_backstop"
	firstExitRuleStructuralStop   = "structural_stop"
)

type hunterV7FirstExit struct {
	R         float64 // in units of the candidate's planned stop distance; 0 = not expressible (no planned stop)
	Rule      string  // one of the firstExitRule* constants
	WindowMin float64 // early-loss window in minutes; only when Rule == early_loss
}

// hunterV7FirstExitFor computes the binding first exit for a candidate
// whose planned stop is invalidationPrice away from entryRef, under
// the effective protector config eff. ok=false when no exit can be
// characterised (no reference price at all).
func hunterV7FirstExitFor(entryRef, invalidationPrice float64, eff store.ProtectorConfig) (hunterV7FirstExit, bool) {
	if entryRef <= 0 {
		return hunterV7FirstExit{}, false
	}
	lev := float64(eff.DefaultLeverage)
	if lev <= 0 {
		lev = store.DefaultProtectorLeverage
	}
	stopDistPct := 0.0
	if invalidationPrice > 0 {
		stopDistPct = math.Abs(entryRef-invalidationPrice) / entryRef * 100
	}
	stopMag := stopDistPct * lev // planned stop distance in ROE points

	// levelMag converts a protector level to its ROE-point magnitude at
	// the reference leverage, mirroring protectorPosition.roeOf. An
	// R-denominated level cannot trigger without a planned stop.
	levelMag := func(l store.ProtectorLevel) (float64, bool) {
		switch l.Unit {
		case store.ProtectorUnitPricePct:
			return math.Abs(l.Value) * lev, true
		case store.ProtectorUnitR:
			if stopMag <= 0 {
				return 0, false
			}
			return math.Abs(l.Value) * stopMag, true
		default: // roe_pct
			return math.Abs(l.Value), true
		}
	}

	hardMag, hardOK := levelMag(eff.HardLoss)
	if !hardOK {
		hardMag = math.Inf(1)
	}
	// P0-2 slack: a planned stop wider than the backstop pushes the
	// backstop out by HardLossSlackMultiplier, so the backstop can
	// never bind before the planned stop when one exists.
	thrMag := hardMag
	if stopMag > hardMag {
		thrMag = stopMag * eff.HardLossSlackMultiplier
	}
	earlyMag := math.Inf(1)
	if !eff.EarlyLossDisabled {
		if m, ok := levelMag(eff.EarlyLoss); ok {
			earlyMag = m
		}
	}

	if stopMag <= 0 {
		// No planned stop: R is not expressible; report the binding
		// rule only.
		if earlyMag < thrMag {
			return hunterV7FirstExit{Rule: firstExitRuleEarlyLoss, WindowMin: eff.EarlyLossWindowMinutes}, true
		}
		return hunterV7FirstExit{Rule: firstExitRuleHardLossBackstop}, true
	}
	if earlyMag < stopMag && earlyMag <= thrMag {
		return hunterV7FirstExit{
			R:         math.Round(earlyMag/stopMag*100) / 100,
			Rule:      firstExitRuleEarlyLoss,
			WindowMin: eff.EarlyLossWindowMinutes,
		}, true
	}
	if thrMag < stopMag {
		return hunterV7FirstExit{
			R:    math.Round(thrMag/stopMag*100) / 100,
			Rule: firstExitRuleHardLossBackstop,
		}, true
	}
	return hunterV7FirstExit{R: 1, Rule: firstExitRuleStructuralStop}, true
}

// hunterV7EffectiveProtector resolves the strategy's protector config
// the same way the doctrine inputs do.
func (e *StrategyEngine) hunterV7EffectiveProtector() store.ProtectorConfig {
	if e == nil || e.config == nil {
		return store.EffectiveProtector(nil)
	}
	return store.EffectiveProtector(e.config.RiskControl.Protector)
}

// stampHunterV7FirstExit fills the payload's first-exit fields from the
// engine's effective protector config.
func (e *StrategyEngine) stampHunterV7FirstExit(p *V7PromptPayload, coin CandidateCoin) {
	if p == nil {
		return
	}
	fe, ok := hunterV7FirstExitFor(hunterV7ReferencePrice(coin), coin.V7Invalidation.Price, e.hunterV7EffectiveProtector())
	if !ok {
		return
	}
	p.FirstExitR = fe.R
	p.FirstExitRule = fe.Rule
	p.FirstExitWindowMin = fe.WindowMin
}

// hunterV7Payload builds the prompt payload and stamps the first-exit
// disclosure; engine prompt paths use this instead of
// buildHunterV7PromptPayload so the disclosure always reflects the
// running strategy's protector config.
func (e *StrategyEngine) hunterV7Payload(coin CandidateCoin) V7PromptPayload {
	p := buildHunterV7PromptPayload(coin)
	e.stampHunterV7FirstExit(&p, coin)
	return p
}
