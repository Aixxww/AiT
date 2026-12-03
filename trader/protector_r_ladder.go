package trader

import (
	"errors"
	"time"

	"github.com/Aixxww/AiT/logger"
)

// U43 — R-ladder protector mode (flag: ProtectorConfig.RLadderEnabled,
// default off; the legacy protector is untouched when off).
//
// For positions with a planned stop, the ladder replaces the legacy
// level staircase:
//   - TP0 at +0.75R closes 35% of the ORIGINAL quantity
//   - TP1 at min(1.25R, structural planned TP1 in R) closes 45% of
//     the original quantity
//   - TP2 at +2.0R closes the rest
//   - the resting stop is ladder-owned: it starts at the planned
//     stop (-1R), ratchets to -0.35R after TP0, and follows the peak
//     giveback floors (50% of peak once peak >= 1R before TP1;
//     max(+0.50R, 65% of peak) after TP1, with the post-TP1 stop
//     never below +0.50R)
//   - the hard-loss backstop (incl. the wider-planned-stop slack and
//     the early-loss branch) is replicated verbatim from the legacy
//     choose() and always preempts
//
// The bar-walk twin of this spec (simulateRLadderWalk) is
// parity-tested against the frozen replay fixture; the live mode
// differs where polling forces it to: TP triggers read the mark at
// poll time instead of intrabar highs, and stop/floor exits are
// executed by the resting exchange stop the ladder maintains
// instead of by the walk's bar-low check. That gap is exactly what
// the Q5 live-shadow stage exists to measure, which is why the
// flag defaults off.
//
// Persistence needs no new fields: stage flags, peak and initial
// quantity already live on the lifecycle row. The U37 giveback
// shadow does not run in ladder mode — its candidates describe the
// legacy giveback rules this mode replaces.

const (
	rLadderTP0R       = 0.75
	rLadderTP1CapR    = 1.25
	rLadderTP2R       = 2.0
	rLadderTP0Frac    = 0.35 // of the original quantity
	rLadderTP1Frac    = 0.45 // of the original quantity
	rLadderTP0StopR   = -0.35
	rLadderTP1StopR   = 0.50
	rLadderFloorPreR  = 0.5  // fraction of peak, armed at peak >= 1R
	rLadderFloorPostR = 0.65 // fraction of peak after TP1
)

// rLadderStopR is the ladder's desired stop level in R for the
// position's current stage and peak.
func rLadderStopR(state *positionProtectionState, peakR float64) float64 {
	stopR := -1.0
	if state.TP0Done && stopR < rLadderTP0StopR {
		stopR = rLadderTP0StopR
	}
	if state.TP1Done {
		if stopR < rLadderTP1StopR {
			stopR = rLadderTP1StopR
		}
		if f := rLadderFloorPostR * peakR; f > stopR {
			stopR = f
		}
	} else if peakR >= 1.0 {
		if f := rLadderFloorPreR * peakR; f > stopR {
			stopR = f
		}
	}
	return stopR
}

// rLadderPrice converts an R level back to a price.
func rLadderPrice(side string, entry, stopFrac, r float64) float64 {
	if side == "long" {
		return entry * (1 + r*stopFrac)
	}
	return entry * (1 - r*stopFrac)
}

// rLadderTP1R is the ladder's TP1 level: the structural planned
// TP1 in R, capped at 1.25R.
func rLadderTP1R(state *positionProtectionState, p protectorPos, entry float64) float64 {
	tp1R := rLadderTP1CapR
	if state.PlannedTP1 > 0 && p.StopFrac > 0 && entry > 0 {
		var structR float64
		if p.Side == "long" {
			structR = (state.PlannedTP1/entry - 1) / p.StopFrac
		} else {
			structR = (1 - state.PlannedTP1/entry) / p.StopFrac
		}
		if structR > 0 && structR < tp1R {
			tp1R = structR
		}
	}
	return tp1R
}

type rLadderDecision struct {
	action   protectionAction
	closeQty float64
	closeAll bool
	curR     float64
	peakR    float64
	rOK      bool
}

// decideRLadder evaluates one ladder step. It updates the peak in
// state exactly as the legacy choose() does.
func (at *AutoTrader) decideRLadder(e *protectorEngine, state *positionProtectionState, p protectorPos, o protectorObs, cur, move float64, now time.Time) rLadderDecision {
	c := e.cfg
	if cur > state.PeakPnLPct {
		state.PeakPnLPct = cur
	}
	peak := state.PeakPnLPct

	// Hard loss first — replicated from protectorEngine.choose
	// (P0-2 slack + early-loss branch); the backstop always stays.
	age := time.Duration(0)
	if !state.OpenedAt.IsZero() {
		age = now.Sub(state.OpenedAt)
	}
	earlyLoss := !c.EarlyLossDisabled && age <= c.EarlyLossWindow() && p.le(c.EarlyLoss, cur, move)
	hard := false
	if thr, ok := p.roeOf(c.HardLoss); ok {
		if state.PlannedStopLossROEPct < thr {
			thr = state.PlannedStopLossROEPct * c.HardLossSlackMultiplier
		}
		hard = cur <= thr || earlyLoss
	} else {
		hard = earlyLoss
	}

	curR, rOK := p.roeInR(cur)
	peakR, _ := p.roeInR(peak)
	dec := rLadderDecision{curR: curR, peakR: peakR, rOK: rOK}
	if hard {
		dec.action = protectionHardLossClose
		dec.closeAll = true
		return dec
	}
	if !rOK {
		return dec
	}

	partial := func(action protectionAction, fracOfOriginal float64) rLadderDecision {
		dec.action = action
		target := fracOfOriginal * state.InitialQuantity
		if target <= 0 || o.Qty <= 0 {
			dec.closeAll = true
			return dec
		}
		q, all := at.protectionCloseQuantityWith(e, o.Qty, o.Mark, target/o.Qty)
		dec.closeQty, dec.closeAll = q, all
		return dec
	}

	switch {
	case !state.TP0Done && curR >= rLadderTP0R:
		return partial(protectionTP0, rLadderTP0Frac)
	case state.TP0Done && !state.TP1Done && curR >= rLadderTP1R(state, p, o.Entry):
		return partial(protectionTP1, rLadderTP1Frac)
	case state.TP1Done && curR >= rLadderTP2R:
		dec.action = protectionTP2
		dec.closeAll = true
		return dec
	}
	return dec
}

// protectPositionRLadder runs one ladder-mode step: decision,
// close execution, then ladder stop management.
func (at *AutoTrader) protectPositionRLadder(e *protectorEngine, o protectorObs, state *positionProtectionState, pos protectorPos, cur, move float64) protectorOutcome {
	posKey := o.Symbol + "_" + o.Side
	dec := at.decideRLadder(e, state, pos, o, cur, move, o.Now)
	out := protectorOutcome{Action: dec.action, FastPoll: dec.rOK && dec.curR >= 0.4}
	remaining := o.Qty

	if dec.action == protectionHardLossClose {
		closedAll, err := at.executeProtectionActionWith(e, o.Symbol, o.Side, o.Qty, o.Mark, o.Entry, dec.action)
		if err != nil {
			out.Err = err
			return out
		}
		at.markProtectionAction(posKey, dec.action, closedAll)
		out.ClosedAll = closedAll
		return out
	}

	if dec.action != protectionNone {
		if dec.rOK {
			logger.Infof("🪜 [U43-LADDER] %s on %s %s at %+.3fR (peak %+.3fR)", dec.action, o.Symbol, o.Side, dec.curR, dec.peakR)
		}
		closeQty := dec.closeQty
		if dec.closeAll {
			closeQty = 0
		}
		if err := at.closeProtectedPosition(o.Symbol, o.Side, closeQty, string(dec.action)); err != nil {
			logger.Infof("❌ R-ladder %s failed (%s %s): %v", dec.action, o.Symbol, o.Side, err)
			out.Err = err
			return out
		}
		at.markProtectionAction(posKey, dec.action, dec.closeAll)
		out.ClosedAll = dec.closeAll
		if dec.closeAll {
			return out
		}
		remaining = o.Qty - dec.closeQty
	}

	// Ladder stop management: place the initial planned stop when
	// none is recorded, then only ever tighten to the ratchet level.
	if dec.rOK && remaining > 0 {
		want := rLadderPrice(o.Side, o.Entry, pos.StopFrac, rLadderStopR(state, dec.peakR))
		active := state.ActiveStopLoss
		tighten := active <= 0 || (o.Side == "long" && want > active) || (o.Side != "long" && want < active)
		if want > 0 && tighten {
			placed, err := at.replaceDynamicStop(o.Symbol, o.Side, remaining, want)
			switch {
			case errors.Is(err, errProtectionEmergencyClosed):
				logger.Errorf("🚨 R-ladder stop placement emergency-closed %s %s: %v", o.Symbol, o.Side, err)
				at.markProtectionAction(posKey, protectionHardLossClose, true)
				out.Action = protectionHardLossClose
				out.ClosedAll = true
				return out
			case err != nil:
				logger.Infof("⚠️ R-ladder stop placement failed (%s %s): %v", o.Symbol, o.Side, err)
			case placed:
				state.DynamicStop = want
				state.ActiveStopLoss = want
				state.LastStopUpdateAt = o.Now
			}
		}
	}
	return out
}
