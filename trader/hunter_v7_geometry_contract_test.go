package trader

import (
	"math"
	"testing"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// Flat 15m bars: TR = 2 around 100 -> ATR15 = 2, atrFrac = 0.02,
// dMin = max(0.012, 0.017, 0.008) = 0.017, dMax = 0.06.
func u50Bars(n int) []local.GeometryShadowBar {
	bars := make([]local.GeometryShadowBar, 0, n)
	for i := 0; i < n; i++ {
		bars = append(bars, local.GeometryShadowBar{High: 101, Low: 99, Close: 100})
	}
	return bars
}

func TestU50CompileKeepBind(t *testing.T) {
	r := compileGeometryContract(100, 98, 106, true, 0.0015, u50Bars(20), nil, nil)
	if !r.Compiled || r.Disposition != "keep" || r.Reject {
		t.Fatalf("verdict = %+v, want compiled keep without reject", r)
	}
	if r.BoundStop != 98 || r.TP0 != 101.5 || r.TP2 != 104 {
		t.Fatalf("bound geometry = stop %v tp0 %v tp2 %v, want 98/101.5/104", r.BoundStop, r.TP0, r.TP2)
	}
	if math.Abs(r.Phi-0.075) > 1e-9 {
		t.Fatalf("phi = %v, want 0.075", r.Phi)
	}
	if !r.HasRoom || math.Abs(r.Room-2.7209) > 0.01 {
		t.Fatalf("room = %v (has %v), want ~2.72", r.Room, r.HasRoom)
	}
}

func TestU50CompileRejects(t *testing.T) {
	// Configured cost above the M3b constant: phi = 0.003/0.02 = 0.15.
	r := compileGeometryContract(100, 98, 106, true, 0.003, u50Bars(20), nil, nil)
	if !r.Reject || r.RejectReason != "phi_above_cap" {
		t.Fatalf("phi case = %+v, want phi_above_cap reject", r)
	}
	// TP1 too close: room ~0.40 < 1.15.
	r = compileGeometryContract(100, 98, 101, true, 0.0015, u50Bars(20), nil, nil)
	if !r.Reject || r.RejectReason != "room_below_floor" {
		t.Fatalf("room case = %+v, want room_below_floor reject", r)
	}
	// Stop buried in noise with no swing to snap to.
	r = compileGeometryContract(100, 99.9, 106, true, 0.0015, u50Bars(20), nil, nil)
	if !r.Reject || r.RejectReason != "reject_noswing" {
		t.Fatalf("noswing case = %+v, want reject_noswing", r)
	}
	// No bars: never compiled, never rejects.
	r = compileGeometryContract(100, 98, 106, true, 0.0015, nil, nil, nil)
	if r.Compiled || r.Reject {
		t.Fatalf("no-bars case = %+v, want uncompiled without reject", r)
	}
}

func u50SeamTrader(t *testing.T, mode string) (*AutoTrader, *kernel.Context, *kernel.CandidateCoin) {
	t.Helper()
	at := testRiskAutoTrader()
	at.config.StrategyConfig.RiskControl.GeometryContractMode = mode
	klines := make([]market.KlineBar, 0, 21)
	for i := 0; i < 21; i++ {
		klines = append(klines, market.KlineBar{High: 101, Low: 99, Close: 100})
	}
	data := &market.Data{Symbol: "IGNUSDT", CurrentPrice: 100, TimeframeData: map[string]*market.TimeframeSeriesData{
		"15m": {Timeframe: "15m", Klines: klines},
	}}
	ctx := &kernel.Context{MarketDataMap: map[string]*market.Data{"IGNUSDT": data}}
	cand := &kernel.CandidateCoin{Symbol: "IGNUSDT", Direction: "LONG", V7SetupType: "ignition_early_long", V7TP1Price: 106}
	cand.V7Invalidation = local.V7InvalidationRule{Price: 98}
	return at, ctx, cand
}

func TestU50SeamModes(t *testing.T) {
	mkDecision := func() *kernel.Decision {
		return &kernel.Decision{Symbol: "IGNUSDT", Action: "open_long", Price: 100, StopLoss: 98, TakeProfit: 106}
	}
	// Enforce, bindable: TP fields bound from the contract.
	at, ctx, cand := u50SeamTrader(t, "enforce")
	d := mkDecision()
	if at.applyGeometryContract(ctx, d, cand, &store.DecisionAction{}) {
		t.Fatalf("enforce keep must not block")
	}
	if d.HunterV7TP0Price != 101.5 || d.HunterV7TP2Price != 104 || d.HunterV7TP1Price != 106 {
		t.Fatalf("bound TPs = %v/%v/%v, want 101.5/106/104", d.HunterV7TP0Price, d.HunterV7TP1Price, d.HunterV7TP2Price)
	}
	// Enforce, unbindable (TP1 too close): blocked + reason stamped.
	at, ctx, cand = u50SeamTrader(t, "enforce")
	cand.V7TP1Price = 101
	d = mkDecision()
	d.TakeProfit = 101
	rec := &store.DecisionAction{}
	if !at.applyGeometryContract(ctx, d, cand, rec) {
		t.Fatalf("enforce room reject must block")
	}
	if rec.BlockedReasonCode != store.V7BlockedReasonGeometryContract {
		t.Fatalf("blocked reason = %q, want %q", rec.BlockedReasonCode, store.V7BlockedReasonGeometryContract)
	}
	// Shadow: never blocks, never rewrites.
	at, ctx, cand = u50SeamTrader(t, "shadow")
	cand.V7TP1Price = 101
	d = mkDecision()
	d.TakeProfit = 101
	if at.applyGeometryContract(ctx, d, cand, &store.DecisionAction{}) {
		t.Fatalf("shadow must not block")
	}
	if d.HunterV7TP0Price != 0 {
		t.Fatalf("shadow must not bind TPs, got %v", d.HunterV7TP0Price)
	}
	// Off: no-op.
	at, ctx, cand = u50SeamTrader(t, "off")
	d = mkDecision()
	if at.applyGeometryContract(ctx, d, cand, &store.DecisionAction{}) || d.HunterV7TP0Price != 0 {
		t.Fatalf("off must be a no-op")
	}
}
