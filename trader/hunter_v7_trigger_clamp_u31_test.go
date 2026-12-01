package trader

import "testing"

// U31: near-miss trigger prices (<=0.1% outside the band) clamp to the band
// edge; real misses and in-band prices pass through unchanged. The long case
// mirrors the live LIGHTUSDT rejection (0.27020 vs band low 0.27021745).
func TestClampTriggerPriceToBandU31(t *testing.T) {
	cases := []struct {
		name       string
		tp, lo, hi float64
		want       float64
	}{
		{"in band", 0.271, 0.27021745, 0.27340016, 0.271},
		{"hair below low (LIGHT live case)", 0.27020, 0.27021745, 0.27340016, 0.27021745},
		{"hair above high", 0.27350, 0.27021745, 0.27340016, 0.27340016},
		{"far below low still rejected", 0.26900, 0.27021745, 0.27340016, 0.26900},
		{"far above high still rejected", 0.27450, 0.27021745, 0.27340016, 0.27450},
		{"at low edge", 0.27021745, 0.27021745, 0.27340016, 0.27021745},
		{"at high edge", 0.27340016, 0.27021745, 0.27340016, 0.27340016},
	}
	for _, c := range cases {
		if got := clampTriggerPriceToBand(c.tp, c.lo, c.hi); got != c.want {
			t.Errorf("%s: clamp(%v, %v, %v) = %v, want %v", c.name, c.tp, c.lo, c.hi, got, c.want)
		}
	}
}
