package trader

// U43 — R-ladder walk simulation (offline/shadow twin of the
// flag-gated R-ladder protector mode).
//
// This is a line-for-line Go port of the reference implementation
// in ait-replay/evaluate.py `walk_ladder`, whose outputs on the 244
// scored signals are frozen in trader/testdata/u43_walk_fixture.json.gz
// (plan amendment A2: the Go port must match the fixture to
// |dR| < 1e-6 before any protector code may change).
//
// Ladder spec (agy M4, adopted in the finalized plan):
//   - TP0 at +0.75R: exit 35%
//   - TP1 at min(1.25R, structural TP1): exit 45%
//   - TP2 at +2.0R: exit the rest
//   - stop ratchet: after TP0 the stop rises to -0.35R; after TP1
//     to +0.50R; a peak giveback floor arms at peak >= 1.0R
//     (50% of peak before TP1, max(0.50R, 65% of peak) after TP1)
//   - a bar whose low pierces the effective stop exits the
//     remainder at the stop, or at the bar open when it gapped
//     through; any remainder at the horizon exits at the last close
//
// Bars are raw 1m OHLC in signal direction space; all arithmetic is
// done in R units exactly as the reference does.

type rLadderBar struct {
	Open, High, Low, Close float64
}

type rLadderEvents struct {
	TP0          bool `json:"tp0"`
	TP1          bool `json:"tp1"`
	TP2          bool `json:"tp2"`
	FullStop     bool `json:"full_stop"`
	GivebackExit bool `json:"giveback_exit"`
}

func rLadderROf(price, entry, d float64, long bool) float64 {
	if long {
		return (price - entry) / (entry * d)
	}
	return (entry - price) / (entry * d)
}

// rLadderWalkResult is the detailed outcome of a ladder walk:
// the gross R and events, plus where the walk terminated
// (U52's live shadow walker needs the exit bar and price).
type rLadderWalkResult struct {
	GrossR     float64
	Events     rLadderEvents
	Terminated bool // stop or TP2 consumed the position before the last bar
	ExitBar    int  // index into bars of the terminating bar (-1 if none)
	ExitR      float64
}

// simulateRLadderWalk replays the ladder over walk bars (the bars
// AFTER the anchor bar, per the OD-2 convention) and returns the
// gross R over the original position plus the event flags. Fee-net
// conversion is rLadderToNet, identical to the reference.
func simulateRLadderWalk(bars []rLadderBar, entry, d float64, long bool, tp1StructR float64) (float64, rLadderEvents) {
	res := simulateRLadderWalkDetailed(bars, entry, d, long, tp1StructR)
	return res.GrossR, res.Events
}

func simulateRLadderWalkDetailed(bars []rLadderBar, entry, d float64, long bool, tp1StructR float64) rLadderWalkResult {
	const tp0R, tp2R = 0.75, 2.0
	tp1R := 1.25
	if tp1StructR > 0 && tp1StructR < tp1R {
		tp1R = tp1StructR
	}
	remaining, realized := 1.0, 0.0
	stopR, peakR := -1.0, 0.0
	tp0Done, tp1Done := false, false
	var ev rLadderEvents
	lastCloseR := 0.0
	res := rLadderWalkResult{ExitBar: -1}

	for barIdx, b := range bars {
		var hiR, loR float64
		if long {
			hiR = rLadderROf(b.High, entry, d, long)
			loR = rLadderROf(b.Low, entry, d, long)
		} else {
			hiR = rLadderROf(b.Low, entry, d, long)
			loR = rLadderROf(b.High, entry, d, long)
		}
		openR := rLadderROf(b.Open, entry, d, long)
		lastCloseR = rLadderROf(b.Close, entry, d, long)

		floorR := 0.0
		hasFloor := false
		if tp1Done {
			floorR = 0.65 * peakR
			if floorR < 0.50 {
				floorR = 0.50
			}
			hasFloor = true
		} else if peakR >= 1.0 {
			floorR = 0.5 * peakR
			hasFloor = true
		}
		effStop := stopR
		if hasFloor && floorR > effStop {
			effStop = floorR
		}
		if loR <= effStop {
			exitR := effStop
			if openR < effStop {
				exitR = openR
			}
			realized += remaining * exitR
			if hasFloor && effStop == floorR && !tp1Done {
				ev.GivebackExit = true
			}
			if exitR <= -0.99 {
				ev.FullStop = true
			}
			remaining = 0
			res.Terminated = true
			res.ExitBar = barIdx
			res.ExitR = exitR
			break
		}
		if hiR > peakR {
			peakR = hiR
		}
		if !tp0Done && hiR >= tp0R && remaining > 0 {
			realized += 0.35 * tp0R
			remaining -= 0.35
			tp0Done = true
			ev.TP0 = true
			if stopR < -0.35 {
				stopR = -0.35
			}
		}
		if tp0Done && !tp1Done && hiR >= tp1R && remaining > 0 {
			realized += 0.45 * tp1R
			remaining -= 0.45
			tp1Done = true
			ev.TP1 = true
			if stopR < 0.50 {
				stopR = 0.50
			}
		}
		if tp1Done && hiR >= tp2R && remaining > 0 {
			realized += remaining * tp2R
			remaining = 0
			ev.TP2 = true
			res.Terminated = true
			res.ExitBar = barIdx
			res.ExitR = tp2R
			break
		}
	}
	if remaining > 0 {
		realized += remaining * lastCloseR
	}
	res.GrossR = realized
	res.Events = ev
	return res
}

// rLadderToNet converts gross R to fee-net R exactly as the
// reference: net = (gross - phi) / (1 + phi), phi = cost / d.
func rLadderToNet(grossR, d, cost float64) float64 {
	phi := cost / d
	return (grossR - phi) / (1 + phi)
}
