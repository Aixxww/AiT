package local

import (
	"math"
	"testing"
)

// U46: geometry shadow dispositions, ported from the M3b replay.
// Flat series: H=101 L=99 C=100 on entry 100 -> ATR15 = 2,
// atr_frac 2%, dMin = 1.7%, dMax = 6%.
func u46FlatBars(n int) []GeometryShadowBar {
	bars := make([]GeometryShadowBar, n)
	for i := range bars {
		bars[i] = GeometryShadowBar{High: 101, Low: 99, Close: 100}
	}
	return bars
}

func TestU46GeometryKeepAndRoom(t *testing.T) {
	v := EvaluateGeometryShadow(100, 97, 106, true, u46FlatBars(20), nil, nil)
	if v.Disposition != "keep" {
		t.Fatalf("disposition = %s, want keep", v.Disposition)
	}
	want := (0.06 - 0.0015) / (0.03 + 0.0015)
	if !v.HasRoom || math.Abs(v.TradableRoomR-want) > 1e-9 {
		t.Fatalf("room = %v (has %v), want %v", v.TradableRoomR, v.HasRoom, want)
	}
}

func TestU46GeometryRejectWide(t *testing.T) {
	v := EvaluateGeometryShadow(100, 93, 106, true, u46FlatBars(20), nil, nil)
	if v.Disposition != "reject_wide" || v.HasRoom {
		t.Fatalf("verdict = %+v, want reject_wide with no room", v)
	}
}

func TestU46GeometrySnapped(t *testing.T) {
	bars := u46FlatBars(20)
	bars[10].Low = 98 // fractal low, unreclaimed (all closes 100)
	v := EvaluateGeometryShadow(100, 99.5, 106, true, bars, nil, nil)
	if v.Disposition != "snapped" {
		t.Fatalf("disposition = %s, want snapped", v.Disposition)
	}
	// The dipped bar's own TR is 3 (101-98), so ATR = (13*2+3)/14.
	wantStop := 98 - 0.25*(29.0/14.0)
	if math.Abs(v.SnappedStop-wantStop) > 1e-9 {
		t.Fatalf("snapped stop = %v, want %v (pivot 98 - 0.25*ATR)", v.SnappedStop, wantStop)
	}
}

func TestU46GeometryRejectNoswingAndNoATR(t *testing.T) {
	v := EvaluateGeometryShadow(100, 99.5, 106, true, u46FlatBars(20), nil, nil)
	if v.Disposition != "reject_noswing" {
		t.Fatalf("disposition = %s, want reject_noswing (flat lows form no pivot)", v.Disposition)
	}
	v = EvaluateGeometryShadow(100, 97, 106, true, u46FlatBars(5), nil, nil)
	if v.Disposition != "no_atr" {
		t.Fatalf("disposition = %s, want no_atr", v.Disposition)
	}
}
