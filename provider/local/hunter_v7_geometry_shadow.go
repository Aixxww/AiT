package local

import "math"

// U46 — geometry shadow math: a faithful port of the M3b replay's
// room x ATR-band composite (ait-replay/m3b.py). SHADOW ONLY: the
// verdict is telemetry for the U50 GeometryContract work; nothing
// in the live path may reject or resize on it.
//
// Dispositions (frozen replay vocabulary):
//   keep            recorded stop already inside the ATR band
//   snapped         stop snapped to the nearest unreclaimed
//                   structural pivot beyond d_min, minus buffer
//   reject_wide     recorded stop beyond d_max
//   reject_snapwide snapped stop would land beyond d_max
//   reject_noswing  stop below d_min and no unreclaimed pivot to
//                   snap to
//   no_atr          not enough 15m history to form an ATR
//
// TradableRoomR' is the structural room (entry -> TP1) re-expressed
// in the FINAL stop's fee-adjusted R unit; the replay also took a
// range-budget room into the min, which has no production analog —
// structural only here, by design.

const (
	geometryShadowFeeCost    = 0.0015 // C in the replay
	geometryShadowSnapBuffer = 0.25   // x ATR15 beyond the pivot
	geometryShadowATRPeriod  = 14
)

// GeometryShadowBar is the minimal OHLC the geometry math needs.
type GeometryShadowBar struct {
	High  float64
	Low   float64
	Close float64
}

// GeometryShadowVerdict is one candidate's shadow geometry state.
type GeometryShadowVerdict struct {
	Disposition   string
	ATR15         float64
	StopDistPct   float64 // d1: final stop distance, fraction of entry
	SnappedStop   float64 // final stop after any snap (== input stop on keep)
	TradableRoomR float64 // valid only when HasRoom
	HasRoom       bool
}

// GeometryShadowATR is the replay's ATR: mean of the last n true
// ranges. Needs at least n+1 bars.
func GeometryShadowATR(bars []GeometryShadowBar, n int) (float64, bool) {
	if len(bars) < n+1 || n <= 0 {
		return 0, false
	}
	sum := 0.0
	for i := len(bars) - n; i < len(bars); i++ {
		h, l, pc := bars[i].High, bars[i].Low, bars[i-1].Close
		tr := math.Max(h-l, math.Max(math.Abs(h-pc), math.Abs(l-pc)))
		sum += tr
	}
	return sum / float64(n), true
}

// geometryShadowPivots returns fractal pivots (2 bars each side)
// as (bar index, price); kind is "low" or "high".
func geometryShadowPivots(bars []GeometryShadowBar, kind string) [][2]float64 {
	var out [][2]float64
	for i := 2; i+2 < len(bars); i++ {
		if kind == "high" {
			v := bars[i].High
			if v > bars[i-1].High && v > bars[i-2].High && v >= bars[i+1].High && v >= bars[i+2].High {
				out = append(out, [2]float64{float64(i), v})
			}
		} else {
			v := bars[i].Low
			if v < bars[i-1].Low && v < bars[i-2].Low && v <= bars[i+1].Low && v <= bars[i+2].Low {
				out = append(out, [2]float64{float64(i), v})
			}
		}
	}
	return out
}

// geometryShadowSnapCandidates lists unreclaimed pivots on the
// invalidation side at distance >= dMin, ascending by distance.
// A pivot is reclaimed when a later close in the same series
// crosses it.
func geometryShadowSnapCandidates(tfBars [][]GeometryShadowBar, entry float64, long bool, dMin float64) []float64 {
	kind := "low"
	if !long {
		kind = "high"
	}
	var dists []float64
	for _, bars := range tfBars {
		for _, piv := range geometryShadowPivots(bars, kind) {
			idx, price := int(piv[0]), piv[1]
			if long {
				if price >= entry {
					continue
				}
				reclaimed := false
				for _, b := range bars[idx+1:] {
					if b.Close < price {
						reclaimed = true
						break
					}
				}
				if reclaimed {
					continue
				}
				if d := (entry - price) / entry; d >= dMin {
					dists = append(dists, price)
				}
			} else {
				if price <= entry {
					continue
				}
				reclaimed := false
				for _, b := range bars[idx+1:] {
					if b.Close > price {
						reclaimed = true
						break
					}
				}
				if reclaimed {
					continue
				}
				if d := (price - entry) / entry; d >= dMin {
					dists = append(dists, price)
				}
			}
		}
	}
	// Ascending by distance from entry.
	for i := 0; i < len(dists); i++ {
		for j := i + 1; j < len(dists); j++ {
			if math.Abs(dists[j]-entry) < math.Abs(dists[i]-entry) {
				dists[i], dists[j] = dists[j], dists[i]
			}
		}
	}
	return dists
}

// EvaluateGeometryShadow runs the frozen M3b disposition for one
// candidate. bars15/bars1h/bars4h must be CLOSED bars only.
func EvaluateGeometryShadow(entry, stop, tp1 float64, long bool, bars15, bars1h, bars4h []GeometryShadowBar) GeometryShadowVerdict {
	v := GeometryShadowVerdict{SnappedStop: stop}
	if entry <= 0 || stop <= 0 {
		v.Disposition = "no_atr"
		return v
	}
	atr, ok := GeometryShadowATR(bars15, geometryShadowATRPeriod)
	if !ok {
		v.Disposition = "no_atr"
		return v
	}
	v.ATR15 = atr
	atrFrac := atr / entry
	d0 := math.Abs(entry-stop) / entry
	dMin := math.Max(8*geometryShadowFeeCost, math.Max(0.85*atrFrac, 0.008))
	dMax := math.Min(3.5*atrFrac, 0.06)
	finalStop := stop
	switch {
	case d0 > dMax:
		v.Disposition = "reject_wide"
	case d0 < dMin:
		cands := geometryShadowSnapCandidates([][]GeometryShadowBar{bars15, bars1h, bars4h}, entry, long, dMin)
		if len(cands) == 0 {
			v.Disposition = "reject_noswing"
			break
		}
		p := cands[0]
		if long {
			finalStop = p - geometryShadowSnapBuffer*atr
		} else {
			finalStop = p + geometryShadowSnapBuffer*atr
		}
		if math.Abs(entry-finalStop)/entry > dMax {
			v.Disposition = "reject_snapwide"
		} else {
			v.Disposition = "snapped"
		}
	default:
		v.Disposition = "keep"
	}
	v.SnappedStop = finalStop
	d1 := math.Abs(entry-finalStop) / entry
	v.StopDistPct = d1
	if tp1 > 0 && v.Disposition != "reject_wide" && v.Disposition != "reject_snapwide" && v.Disposition != "reject_noswing" {
		roomFrac := math.Abs(tp1-entry) / entry
		v.TradableRoomR = (roomFrac - geometryShadowFeeCost) / (d1 + geometryShadowFeeCost)
		v.HasRoom = true
	}
	return v
}
