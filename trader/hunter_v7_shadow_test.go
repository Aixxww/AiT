package trader

import (
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

func u52TestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "u52.db"))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// U52: the detailed ladder walk must agree with the U43 walk on
// gross R and events for arbitrary bar series.
func TestU52DetailedWalkParity(t *testing.T) {
	rng := rand.New(rand.NewSource(52))
	for trial := 0; trial < 200; trial++ {
		n := 1 + rng.Intn(120)
		bars := make([]rLadderBar, n)
		price := 100.0
		for i := range bars {
			o := price
			c := o * (1 + (rng.Float64()-0.48)*0.02)
			hi := math.Max(o, c) * (1 + rng.Float64()*0.008)
			lo := math.Min(o, c) * (1 - rng.Float64()*0.008)
			bars[i] = rLadderBar{Open: o, High: hi, Low: lo, Close: c}
			price = c
		}
		long := trial%2 == 0
		gross, ev := simulateRLadderWalk(bars, 100, 0.03, long, 1.1)
		res := simulateRLadderWalkDetailed(bars, 100, 0.03, long, 1.1)
		if math.Abs(gross-res.GrossR) > 1e-12 || ev != res.Events {
			t.Fatalf("trial %d: walk=(%.6f,%+v) detailed=(%.6f,%+v)", trial, gross, ev, res.GrossR, res.Events)
		}
		if res.Terminated && (res.ExitBar < 0 || res.ExitBar >= len(bars)) {
			t.Fatalf("trial %d: terminated with bad exit bar %d", trial, res.ExitBar)
		}
	}
}

// U52: under LIVE_SHADOW the open flows through the scope check
// and the dispatch seam records a shadow fill instead of
// touching the (nil) exchange.
func TestU52LiveShadowFillSeam(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime_scope.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"mode":"LIVE_SHADOW","allow_live_exchange_orders":false}`), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := AutoTraderConfig{StrategyConfig: &store.StrategyConfig{}}
	cfg.StrategyConfig.RiskControl.RuntimeScopeGateEnabled = true
	cfg.StrategyConfig.RiskControl.RuntimeScopeFile = path
	st := u52TestStore(t)
	at := &AutoTrader{config: cfg, store: st}

	if err := at.checkRuntimeScopeForAction("open_long"); err != nil {
		t.Fatalf("LIVE_SHADOW opens must flow to the shadow seam: %v", err)
	}
	dec := &kernel.Decision{
		Action: "open_long", Symbol: "AAAUSDT", Price: 100,
		StopLoss: 96, TakeProfit: 105,
		SelectedHunterV7Setup: "alt_ladder_momentum_long",
	}
	if err := at.placeOpenOrderWithLifecycle(dec, "long", 1, 100, 100, false, false, nil); err != nil {
		t.Fatalf("shadow dispatch: %v", err)
	}
	sh := st.HunterV7Shadow()
	run, err := sh.CurrentRun(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	trades, err := sh.TradesForRun(run.ID)
	if err != nil || len(trades) != 1 {
		t.Fatalf("shadow trades = %d, %v", len(trades), err)
	}
	tr := trades[0]
	if tr.Status != "open" || tr.Direction != "LONG" || tr.StopDistPct != 0.04 || tr.TP1Price != 105 {
		t.Fatalf("shadow fill wrong: %+v", tr)
	}
}

// U52: the walker closes a stopped-out trade with the ladder's
// fee-net R and leaves a still-running trade open.
func TestU52ShadowWalkerClosesStoppedTrade(t *testing.T) {
	st := u52TestStore(t)
	sh := st.HunterV7Shadow()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	run, err := sh.CurrentRun(now)
	if err != nil {
		t.Fatal(err)
	}
	trade := &store.HunterV7ShadowTrade{
		RunID: run.ID, Symbol: "AAAUSDT", Direction: "LONG",
		SetupType: "alt_ladder_momentum_long", EntryMode: "immediate",
		EntryPrice: 100, EntryAt: now.Add(-10 * time.Minute), StopPrice: 96,
		TP1Price: 110, StopDistPct: 0.04, Status: "open",
	}
	if err := sh.CreateTrade(trade); err != nil {
		t.Fatal(err)
	}
	bars := []TrackedCandle{
		{T: now.Add(-10 * time.Minute), Open: 100, High: 100.5, Low: 99.5, Close: 100.2}, // anchor (skipped)
		{T: now.Add(-9 * time.Minute), Open: 100.2, High: 100.6, Low: 99.0, Close: 99.4},
		{T: now.Add(-8 * time.Minute), Open: 99.4, High: 99.6, Low: 95.5, Close: 96.1}, // stop hit
	}
	w := &hunterV7ShadowWalker{
		store:  st,
		bars:   func(string, time.Time, time.Time) []TrackedCandle { return bars },
		feePct: func() float64 { return 0.0015 },
	}
	w.step(now)
	all, _ := sh.TradesForRun(run.ID)
	if len(all) != 1 || all[0].Status != "closed" {
		t.Fatalf("trade not closed: %+v", all)
	}
	want := rLadderToNet(-1.0, 0.04, 0.0015)
	if math.Abs(all[0].RealizedR-want) > 1e-9 || !all[0].FullStop {
		t.Fatalf("closed trade R = %.6f, want %.6f (fullStop=%v)", all[0].RealizedR, want, all[0].FullStop)
	}
	if math.Abs(all[0].ExitPrice-96) > 1e-9 {
		t.Fatalf("exit price = %v, want 96", all[0].ExitPrice)
	}
}
