package trader

import (
	"time"
)

// U37: giveback shadow mode. Candidate R-based giveback rules are
// evaluated on every live protector step against the same (peak, cur)
// snapshot the real rules just used, but a shadow trigger NEVER executes
// anything: it only produces a structured log event (see protectPosition)
// so the 24-cycle audit can score the candidate against the position's
// actual outcome (realized R, TP1 reached or not) before any parameter
// change is considered. This exists because the offline replay evidence
// (param scan v1/v2) was too thin and too biased to set production
// parameters; the live tick-level record built here is the evidence base
// for that decision.
//
// Isolation contract: evalGivebackShadow reads state/pos/cur only, marks
// its own runtime-only fired set, and returns events. It must never
// mutate a field the real rules read, and protectPosition's action is
// computed before (and independently of) this evaluation.

type givebackShadowCandidate struct {
	ID       string
	ArmR     float64 // arm when peak R reaches this
	Giveback float64 // fire when (peakR-curR)/peakR >= this (0 = at arming)
}

// The candidate set is fixed in code on purpose: changing it is a
// release, so the audit's sample bookkeeping never mixes rule versions
// inside one accumulation window.
var givebackShadowCandidates = []givebackShadowCandidate{
	{ID: "S1", ArmR: 0.3, Giveback: 0.25},
	{ID: "S2", ArmR: 0.5, Giveback: 0.25},
	{ID: "S3", ArmR: 1.0, Giveback: 0.25},
	{ID: "S4", ArmR: 1.0, Giveback: 0.0}, // pure early-lock control
	{ID: "S5", ArmR: 0.5, Giveback: 0.50},
}

type givebackShadowEvent struct {
	TS             string  `json:"ts"`
	Symbol         string  `json:"symbol"`
	Side           string  `json:"side"`
	OpenedAt       string  `json:"opened_at"`
	Candidate      string  `json:"candidate"`
	ArmR           float64 `json:"arm_r"`
	Giveback       float64 `json:"giveback"`
	PeakR          float64 `json:"peak_r"`
	ExitR          float64 `json:"exit_r"` // curR at trigger, gross (pre-fee)
	PeakROE        float64 `json:"peak_roe_pct"`
	CurROE         float64 `json:"cur_roe_pct"`
	PlannedStopROE float64 `json:"planned_stop_roe_pct"`
	Entry          float64 `json:"entry"`
	Mark           float64 `json:"mark"`
}

// evalGivebackShadow returns the candidates that fire on this step for
// the first time on this position. R conversion uses the engine's own
// roeInR (planned-stop based); without a planned stop no candidate can
// fire, exactly like the R-unit live levels.
func (e *protectorEngine) evalGivebackShadow(state *positionProtectionState, pos protectorPos, cur float64, o protectorObs) []givebackShadowEvent {
	if e == nil || e.cfg.GivebackShadowDisabled || state == nil {
		return nil
	}
	peakR, ok := pos.roeInR(state.PeakPnLPct)
	if !ok || peakR <= 0 {
		return nil
	}
	curR, ok := pos.roeInR(cur)
	if !ok {
		return nil
	}
	if state.givebackShadowFired == nil {
		state.givebackShadowFired = make(map[string]bool)
	}
	var events []givebackShadowEvent
	for _, c := range givebackShadowCandidates {
		if state.givebackShadowFired[c.ID] {
			continue
		}
		if peakR < c.ArmR {
			continue
		}
		if (peakR-curR)/peakR < c.Giveback {
			continue
		}
		state.givebackShadowFired[c.ID] = true
		events = append(events, givebackShadowEvent{
			TS:             o.Now.Format(time.RFC3339),
			Symbol:         o.Symbol,
			Side:           o.Side,
			OpenedAt:       o.OpenedAt.Format(time.RFC3339),
			Candidate:      c.ID,
			ArmR:           c.ArmR,
			Giveback:       c.Giveback,
			PeakR:          peakR,
			ExitR:          curR,
			PeakROE:        state.PeakPnLPct,
			CurROE:         cur,
			PlannedStopROE: state.PlannedStopLossROEPct,
			Entry:          o.Entry,
			Mark:           o.Mark,
		})
	}
	return events
}
