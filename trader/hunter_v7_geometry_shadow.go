package trader

import (
	"fmt"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// U46 — geometry + EV shadow provider: for each prompt-final
// EXECUTABLE/REVIEWABLE candidate, compute the M3b geometry
// disposition (over the candidate's closed 15m/1h/4h bars) and the
// M5 Ŝ prior (eta=5, strict scoreboard), and log one telemetry
// line. Nothing here feeds back into tiering, sizing, or the
// prompt — the evidence accumulates for U50/U52 to judge.

type v7GeometryShadowProvider struct {
	st      *store.Store
	enabled func() bool
}

func newV7GeometryShadowProvider(st *store.Store, enabled func() bool) kernel.HunterV7GeometryShadowProvider {
	p := &v7GeometryShadowProvider{st: st, enabled: enabled}
	return p.observe
}

// geometryShadowBars converts one timeframe series to shadow bars,
// dropping the final (still forming) bar so only closed bars feed
// the math, as in the replay.
func geometryShadowBars(data *market.Data, tf string) []local.GeometryShadowBar {
	if data == nil {
		return nil
	}
	series, ok := data.TimeframeData[tf]
	if !ok || series == nil || len(series.Klines) == 0 {
		return nil
	}
	klines := series.Klines[:len(series.Klines)-1]
	bars := make([]local.GeometryShadowBar, 0, len(klines))
	for _, k := range klines {
		bars = append(bars, local.GeometryShadowBar{High: k.High, Low: k.Low, Close: k.Close})
	}
	return bars
}

// evaluateGeometryShadow is the testable core: verdict + Ŝ for one
// candidate. ok=false when the candidate lacks the prices the
// math needs.
func (p *v7GeometryShadowProvider) evaluateGeometryShadow(coin kernel.CandidateCoin, data *market.Data, now time.Time) (local.GeometryShadowVerdict, float64, int, bool) {
	entry := data.CurrentPrice
	stop := coin.V7Invalidation.Price
	if entry <= 0 || stop <= 0 {
		return local.GeometryShadowVerdict{}, 0, 0, false
	}
	long := coin.Direction == "LONG"
	verdict := local.EvaluateGeometryShadow(entry, stop, coin.V7TP1Price, long,
		geometryShadowBars(data, "15m"), geometryShadowBars(data, "1h"), geometryShadowBars(data, "4h"))
	sHat, n := 0.0, 0
	if p.st != nil {
		if v, cnt, ok := p.st.HunterV7CellSHat(coin.V7SetupType, coin.Direction, now); ok {
			sHat, n = v, cnt
		}
	}
	return verdict, sHat, n, true
}

func (p *v7GeometryShadowProvider) observe(coin kernel.CandidateCoin, data *market.Data) {
	if p == nil || data == nil || (p.enabled != nil && !p.enabled()) {
		return
	}
	verdict, sHat, n, ok := p.evaluateGeometryShadow(coin, data, time.Now().UTC())
	if !ok {
		return
	}
	room := "n/a"
	if verdict.HasRoom {
		room = fmt.Sprintf("%.2f", verdict.TradableRoomR)
	}
	logger.Infof("🧪 [U46-SHADOW] %s %s %s tier=%s shat=%.3f n=%d geom=%s d=%.2f%% room_r=%s",
		coin.Symbol, coin.V7SetupType, coin.Direction, coin.V7ExecutionTier,
		sHat, n, verdict.Disposition, verdict.StopDistPct*100, room)
}
