package trader

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/provider/local"
)

// U46: the shadow provider evaluates a candidate from its market
// data (forming bar dropped) and stays silent when disabled.
func TestU46GeometryShadowProviderEvaluate(t *testing.T) {
	klines := make([]market.KlineBar, 0, 21)
	for i := 0; i < 21; i++ {
		klines = append(klines, market.KlineBar{High: 101, Low: 99, Close: 100})
	}
	data := &market.Data{
		Symbol:       "TESTUSDT",
		CurrentPrice: 100,
		TimeframeData: map[string]*market.TimeframeSeriesData{
			"15m": {Timeframe: "15m", Klines: klines},
		},
	}
	coin := kernel.CandidateCoin{
		Symbol: "TESTUSDT", Direction: "LONG", V7SetupType: "ignition_early_long",
		V7ExecutionTier: "EXECUTABLE", V7TP1Price: 106,
	}
	coin.V7Invalidation = local.V7InvalidationRule{Price: 97}

	p := &v7GeometryShadowProvider{enabled: func() bool { return true }}
	verdict, _, _, ok := p.evaluateGeometryShadow(coin, data, time.Now().UTC())
	if !ok || verdict.Disposition != "keep" {
		t.Fatalf("verdict = %+v ok=%v, want keep", verdict, ok)
	}

	// Disabled: observe is a no-op (and must not panic on nil data).
	p.enabled = func() bool { return false }
	p.observe(coin, data)
	p.observe(coin, nil)
}
