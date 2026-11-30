package datafetch

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- U19: MoverTracker governance -------------------------------------------

var u19T0 = time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)

// feedFlatThenJump observes sym at 1m cadence: flat at base for flatFor,
// then at jumped price until end. Volume is constant.
func feedFlatThenJump(mt *MoverTracker, sym string, base, jumped, vol float64, start time.Time, flatFor, total time.Duration) {
	for d := time.Duration(0); d <= total; d += time.Minute {
		p := base
		if d >= flatFor {
			p = jumped
		}
		mt.Observe(sym, p, vol, start.Add(d))
	}
}

func TestU19_RingBufferRollingStats(t *testing.T) {
	mt := NewMoverTracker()
	sym := "ROLLUSDT"
	// Feed at 1m cadence and query at the head, as production does:
	// 100 flat, spike to 120 during minutes 10..19, back to 100 after.
	feed := func(from, to int) {
		for m := from; m <= to; m++ {
			p := 100.0
			if m >= 10 && m < 20 {
				p = 120
			}
			mt.Observe(sym, p, 10_000_000, u19T0.Add(time.Duration(m)*time.Minute))
		}
	}
	// Before 50m of history the symbol is not evaluable.
	feed(0, 30)
	if _, _, ok := mt.TrailingStats(sym, u19T0.Add(30*time.Minute)); ok {
		t.Fatal("stats must be unavailable before the coverage minimum")
	}
	// At minute 65 the trailing 60m window covers the spike:
	// amp = (120-100)/100 = 20%, ret = 0 (starts and ends at 100).
	feed(31, 65)
	amp, ret, ok := mt.TrailingStats(sym, u19T0.Add(65*time.Minute))
	if !ok {
		t.Fatal("stats unavailable at minute 65")
	}
	if amp < 19.9 || amp > 20.1 {
		t.Fatalf("amp = %.3f, want 20", amp)
	}
	if ret < -0.1 || ret > 0.1 {
		t.Fatalf("ret = %.3f, want 0", ret)
	}
	// At minute 100 the spike (minutes 10..19) has left the trailing
	// window: amp must collapse to 0 — the ring really is rolling.
	feed(66, 100)
	amp, _, ok = mt.TrailingStats(sym, u19T0.Add(100*time.Minute))
	if !ok {
		t.Fatal("stats unavailable at minute 100")
	}
	if amp != 0 {
		t.Fatalf("amp after spike left window = %.3f, want 0", amp)
	}
	// The ring is pruned: it must not retain all 131 samples.
	feed(101, 130)
	mt.mu.Lock()
	n := len(mt.series[sym].samples)
	mt.mu.Unlock()
	if n > 70 {
		t.Fatalf("ring holds %d samples, want <= 70 (60m window + boundary)", n)
	}
}

func TestU19_MoverIdentificationThresholdsAndRanking(t *testing.T) {
	mt := NewMoverTracker()
	now := u19T0.Add(70 * time.Minute)
	// LOWAMP: 2% move — below the 3% amp threshold.
	feedFlatThenJump(mt, "LOWAMPUSDT", 100, 102, 10_000_000, u19T0, 60*time.Minute, 70*time.Minute)
	// LOWVOL: 6% move but $2.9M volume — below the $3M threshold.
	feedFlatThenJump(mt, "LOWVOLUSDT", 100, 106, 2_900_000, u19T0, 60*time.Minute, 70*time.Minute)
	// EDGE: amp just above 3% and volume exactly $3M (an exactly
	// representable float) — qualifies (>= on both legs).
	feedFlatThenJump(mt, "EDGEUSDT", 100, 103.1, 3_000_000, u19T0, 60*time.Minute, 70*time.Minute)
	pins := mt.Update(now, nil, 15)
	want := map[string]bool{"EDGEUSDT": true}
	if len(pins) != len(want) {
		t.Fatalf("pins = %v, want only EDGEUSDT", pins)
	}
	for _, p := range pins {
		if !want[p] {
			t.Fatalf("unexpected pin %s", p)
		}
	}

	// Ranking by |ret_60m| with the top-15 cap, reached through the
	// 5-per-tick cold-start ramp: 18 qualifying symbols, |ret| from 4%
	// (R00) to 21% (R17). After 3 ticks exactly the top 15 by |ret| are
	// pinned; R00..R02 (smallest) never enter.
	mt2 := NewMoverTracker()
	for i := 0; i < 18; i++ {
		sym := fmt.Sprintf("R%02dUSDT", i)
		feedFlatThenJump(mt2, sym, 100, 100+float64(4+i), 10_000_000, u19T0, 60*time.Minute, 70*time.Minute)
	}
	var last []string
	for tick := 0; tick < 4; tick++ {
		last = mt2.Update(now.Add(time.Duration(tick)*30*time.Second), nil, 15)
		wantN := 5 * (tick + 1)
		if wantN > 15 {
			wantN = 15
		}
		if len(last) != wantN {
			t.Fatalf("after tick %d pins = %d, want %d (%v)", tick, len(last), wantN, last)
		}
	}
	for _, p := range last {
		if p == "R00USDT" || p == "R01USDT" || p == "R02USDT" {
			t.Fatalf("%s pinned but it is outside the top 15 by |ret|", p)
		}
	}
}

func TestU19_ColdStartRampCap(t *testing.T) {
	mt := NewMoverTracker()
	now := u19T0.Add(70 * time.Minute)
	for i := 0; i < 10; i++ {
		feedFlatThenJump(mt, fmt.Sprintf("C%02dUSDT", i), 100, 108, 10_000_000, u19T0, 60*time.Minute, 70*time.Minute)
	}
	pins := mt.Update(now, nil, 15)
	if len(pins) != u19MaxNewPinsPerTick {
		t.Fatalf("first tick pins = %d, want the cold-start cap %d", len(pins), u19MaxNewPinsPerTick)
	}
}

func TestU19_AllowanceCap(t *testing.T) {
	mt := NewMoverTracker()
	now := u19T0.Add(70 * time.Minute)
	for i := 0; i < 10; i++ {
		feedFlatThenJump(mt, fmt.Sprintf("A%02dUSDT", i), 100, 108, 10_000_000, u19T0, 60*time.Minute, 70*time.Minute)
	}
	for tick := 0; tick < 4; tick++ {
		pins := mt.Update(now.Add(time.Duration(tick)*30*time.Second), nil, 3)
		if len(pins) > 3 {
			t.Fatalf("tick %d pins = %d, exceeds allowance 3", tick, len(pins))
		}
	}
	if got := len(mt.Pins()); got != 3 {
		t.Fatalf("final pins = %d, want 3 (allowance-bound)", got)
	}
}

func TestU19_StickyTTLThenEvictionAndCooldown(t *testing.T) {
	mt := NewMoverTracker()
	sym := "STICKUSDT"
	// Qualifies at t0+70m (jump at 60m, volume $10M).
	feedFlatThenJump(mt, sym, 100, 106, 10_000_000, u19T0, 60*time.Minute, 70*time.Minute)
	tick := u19T0.Add(70 * time.Minute)
	pins := mt.Update(tick, nil, 15)
	if len(pins) != 1 || pins[0] != sym {
		t.Fatalf("pins = %v, want [%s]", pins, sym)
	}

	// Volume collapses below $3M at +80m: the symbol no longer qualifies,
	// but the sticky TTL (30m from the +70m pin) must keep it pinned.
	for d := 71; d <= 95; d++ {
		mt.Observe(sym, 106, 1_000_000, u19T0.Add(time.Duration(d)*time.Minute))
	}
	pins = mt.Update(u19T0.Add(95*time.Minute), nil, 15)
	if len(pins) != 1 {
		t.Fatalf("pins inside sticky TTL = %v, want [%s] retained", pins, sym)
	}

	// Past the TTL (+101m) and still not qualifying: evicted.
	for d := 96; d <= 101; d++ {
		mt.Observe(sym, 106, 1_000_000, u19T0.Add(time.Duration(d)*time.Minute))
	}
	pins = mt.Update(u19T0.Add(101*time.Minute), nil, 15)
	if len(pins) != 0 {
		t.Fatalf("pins after TTL + disqualified = %v, want eviction", pins)
	}

	// Cooldown: the symbol re-qualifies 10m after eviction (fresh jump,
	// volume back) but must not re-enter during the 30m cooldown.
	for d := 102; d <= 111; d++ {
		p := 106.0
		if d >= 105 {
			p = 113 // +6.6% vs the window base -> amp qualifies again
		}
		mt.Observe(sym, p, 10_000_000, u19T0.Add(time.Duration(d)*time.Minute))
	}
	pins = mt.Update(u19T0.Add(111*time.Minute), nil, 15)
	if len(pins) != 0 {
		t.Fatalf("pins during eviction cooldown = %v, want none", pins)
	}

	// After the cooldown (+132m) the still-qualifying symbol re-enters.
	for d := 112; d <= 132; d++ {
		mt.Observe(sym, 113, 10_000_000, u19T0.Add(time.Duration(d)*time.Minute))
	}
	pins = mt.Update(u19T0.Add(132*time.Minute), nil, 15)
	if len(pins) != 1 || pins[0] != sym {
		t.Fatalf("pins after cooldown = %v, want [%s] re-admitted", pins, sym)
	}
}

// TestU19_PinnedOwnersCoexist verifies the fetcher's owner-scoped pin map
// keeps U11 and U19 pins side by side: setting or clearing one owner
// never disturbs the other (no silent overwrite).
func TestU19_PinnedOwnersCoexist(t *testing.T) {
	f := NewDataFetcher(FetcherConfig{BinanceURL: "http://unused", TopNForDetail: 100})
	f.SetPinnedDetailSymbols("conditional:trader1", []string{"PENDUSDT"})
	f.SetPinnedDetailSymbols(U19MoverPinOwner, []string{"MOVE1USDT", "MOVE2USDT"})
	got := f.pinnedDetailSymbols()
	want := map[string]bool{"PENDUSDT": true, "MOVE1USDT": true, "MOVE2USDT": true}
	if len(got) != len(want) {
		t.Fatalf("union pins = %v, want %v", got, want)
	}
	for _, s := range got {
		if !want[s] {
			t.Fatalf("unexpected pin %s", s)
		}
	}
	// Clearing U19 leaves the U11 owner's pins intact, and vice versa.
	f.SetPinnedDetailSymbols(U19MoverPinOwner, nil)
	got = f.pinnedDetailSymbols()
	if len(got) != 1 || got[0] != "PENDUSDT" {
		t.Fatalf("after clearing U19, pins = %v, want [PENDUSDT]", got)
	}
	f.SetPinnedDetailSymbols(U19MoverPinOwner, []string{"MOVE1USDT"})
	f.SetPinnedDetailSymbols("conditional:trader1", nil)
	got = f.pinnedDetailSymbols()
	if len(got) != 1 || got[0] != "MOVE1USDT" {
		t.Fatalf("after clearing U11 owner, pins = %v, want [MOVE1USDT]", got)
	}
}

// TestU19_CollectorAllowanceAndDetailExclusion drives DataCollector's
// updateMovers with hand-built snapshots (CreatedAt carries the simulated
// clock): the allowance must be 120 - TopN(100) - otherOwners(8) = 12,
// symbols already in the detail set must never be pinned, and the U11
// owner's pins must survive untouched.
func TestU19_CollectorAllowanceAndDetailExclusion(t *testing.T) {
	dc := NewDataCollector(CollectorConfig{BinanceURL: "http://unused"}, NewStore())

	u11Pins := []string{"U11AUSDT", "U11BUSDT", "U11CUSDT", "U11DUSDT", "U11EUSDT", "U11FUSDT", "U11GUSDT", "U11HUSDT"}
	dc.SetPinnedDetailSymbols("conditional:test", u11Pins)
	// One mover is already in the detail set: exclusion must keep it out.
	dc.fetcher.recordDetailSymbols([]string{"DETAILEDUSDT"})

	movers := []string{"DETAILEDUSDT"}
	for i := 0; i < 13; i++ {
		movers = append(movers, fmt.Sprintf("M%02dUSDT", i))
	}
	snapAt := func(at time.Time, jumped bool) *Snapshot {
		snap := &Snapshot{Symbols: make(map[string]*SymbolSnapshot), CreatedAt: at}
		for _, sym := range movers {
			p := 100.0
			if jumped {
				p = 106
			}
			snap.Symbols[sym] = &SymbolSnapshot{Symbol: sym, Price: p, QuoteVolume24h: 10_000_000}
		}
		snap.Symbols["FLATUSDT"] = &SymbolSnapshot{Symbol: "FLATUSDT", Price: 50, QuoteVolume24h: 10_000_000}
		return snap
	}
	// 5m cadence: flat for 55m, jumped from 60m on. Qualification needs
	// >= 50m coverage and the jump inside the window: first pins at 60m,
	// then the 5/tick ramp: 5, 10, 12 (allowance), 12.
	base := u19T0
	for step := 0; step <= 16; step++ {
		at := base.Add(time.Duration(step*5) * time.Minute)
		dc.updateMovers(snapAt(at, step >= 12))
	}
	pins := dc.MoverPins()
	if len(pins) != 12 {
		t.Fatalf("U19 pins = %d (%v), want 12 (allowance 120-100-8)", len(pins), pins)
	}
	for _, p := range pins {
		if p == "DETAILEDUSDT" {
			t.Fatal("DETAILEDUSDT pinned although it is already in the detail set")
		}
		if p == "FLATUSDT" {
			t.Fatal("FLATUSDT pinned although it never moved")
		}
	}
	// The fetcher's union must hold all 8 U11 pins plus the 12 U19 pins.
	union := dc.fetcher.pinnedDetailSymbols()
	if len(union) != 20 {
		t.Fatalf("fetcher pin union = %d (%v), want 20 (8 U11 + 12 U19)", len(union), union)
	}
	set := make(map[string]bool, len(union))
	for _, s := range union {
		set[s] = true
	}
	for _, s := range u11Pins {
		if !set[s] {
			t.Fatalf("U11 pin %s lost from the union", s)
		}
	}
}

// --- U19: rate-limit budget (TestExperiment87-style harness) ----------------

type u19WeightCounter struct {
	mu       sync.Mutex
	klines   float64
	total    float64
	requests int
}

func (c *u19WeightCounter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		wt := binanceRequestWeight(path)
		c.mu.Lock()
		if strings.HasPrefix(r.URL.Path, "/fapi/v1/klines") {
			c.klines += wt
		}
		c.total += wt
		c.requests++
		c.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (c *u19WeightCounter) reset() (klines, total float64, requests int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	klines, total, requests = c.klines, c.total, c.requests
	c.klines, c.total, c.requests = 0, 0, 0
	return
}

// TestU19_RateBudgetWithFullPins measures the collector plan's per-round
// request weight with the detail set at TopN(100) + 15 U19 pins, against
// the audit's red lines: klines weight/min < 1,250 and total IP
// weight/min < 1,750 at the 30s cadence (weight/min = 2 rounds), with
// zero client-observed 429/418. The fake exchange counts the plan's own
// weights (request_weight.go); pacing is not measured here.
func TestU19_RateBudgetWithFullPins(t *testing.T) {
	syms := experimentSymbols(540)
	counter := &u19WeightCounter{}
	mux := http.NewServeMux()
	mux.Handle("/", counter.wrap(experimentMux(syms)))
	server := startT2TestServer(t, mux)

	store := NewStore()
	dc := NewDataCollector(CollectorConfig{BinanceURL: server.URL}, store)
	// Cost runs count the plan; disable pacing like EXP87's cost runs.
	dc.fetcher.client.limiter = NewRateLimiter(1e9)
	dc.fetcher.client.weightLimiter = nil
	dc.fetcher.client.subBudgets = nil
	dc.fetcher.client.futuresDataLimiter = nil

	// 15 U19 pins on tail symbols that TopN selection would never pick.
	pins := make([]string, 0, 15)
	for i := 525; i < 540; i++ {
		pins = append(pins, syms[i])
	}
	dc.SetPinnedDetailSymbols(U19MoverPinOwner, pins)

	first, err := dc.fetcher.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	store.Swap(first)
	if first.Meta.DetailRequested != 115 {
		t.Fatalf("initial fetch detail = %d, want 115 (100 TopN + 15 pins)", first.Meta.DetailRequested)
	}

	var maxKlinesPerMin, maxTotalPerMin float64
	for cycle := 1; cycle <= 12; cycle++ {
		counter.reset()
		cur := store.Current()
		snap, err := dc.fetcher.FetchWithOptions(context.Background(), dc.roundOptions(cur, cycle))
		if err != nil {
			t.Fatal(err)
		}
		mergeCarriedKlines(cur, snap, dc.cfg.FastKlines)
		mergeCarriedSlowDerivatives(cur, snap, dc.cfg.SlowFieldMaxAge)
		store.Swap(snap)
		klines, total, _ := counter.reset()
		if snap.Meta.DetailRequested != 115 {
			t.Fatalf("cycle %d detail = %d, want 115", cycle, snap.Meta.DetailRequested)
		}
		if snap.Meta.RateLimited != 0 {
			t.Fatalf("cycle %d: client observed %d 429/418 responses, want 0", cycle, snap.Meta.RateLimited)
		}
		if k := 2 * klines; k > maxKlinesPerMin {
			maxKlinesPerMin = k
		}
		if tt := 2 * total; tt > maxTotalPerMin {
			maxTotalPerMin = tt
		}
	}
	t.Logf("U19 budget: max klines weight/min = %.0f (red line 1250), max total weight/min = %.0f (red line 1750), detail = 115",
		maxKlinesPerMin, maxTotalPerMin)
	if maxKlinesPerMin >= 1250 {
		t.Fatalf("klines weight/min %.0f >= 1250 red line", maxKlinesPerMin)
	}
	if maxTotalPerMin >= 1750 {
		t.Fatalf("total weight/min %.0f >= 1750 red line", maxTotalPerMin)
	}
}
