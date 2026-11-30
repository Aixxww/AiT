package local

import (
	"encoding/json"
	"math"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
)

// ============================================================================
// U18a — rolling 60m feature fix: tests
// ============================================================================
// buildSymbolContext used to compute Change1h / RangeExpansion1h /
// Change4h from the still-forming clock-hour (or 4h) bar, so early in the
// hour the "1h change" was a few minutes of return — understated ~10x and
// sometimes wrong-signed (U17-U19 audit, U18 root cause 1: 69.1% of clean
// module_no_match with klines traced to this). U18a switches the three
// features to rolling windows: Change1h = trailing 60m close-to-close over
// 15m bars, RangeExpansion1h = rolling 60m range (last 4 15m bars) over
// the unchanged median-1h-TR denominator, Change4h = trailing 4h
// close-to-close over 1h bars.
//
// Part 1 (TestU18a_MinuteOfHourInvariance) proves the corrected features
// are invariant to the minute-of-hour at which the snapshot is taken —
// the property the clock-bar definitions violated — by running the
// PRODUCTION buildSymbolContext at :06 / :20 / :46 over the same
// underlying price path, and by showing the pre-U18a formulas (replicated
// in-test) are NOT invariant on the same inputs.
//
// Part 2 (TestU18a_Run2Replay) is a gate-level replay over the run-2
// export: for every persisted module_no_match outcome whose failing gate
// is a pure function of the corrected features, it recomputes the
// features from CLOSED 15m bars only and re-evaluates the gate. It cannot
// re-run full routing (Score / tiering / router need the full context,
// which is not persisted), so recovered counts are an UPPER BOUND on the
// recall improvement, and are reported as such.

// u18aScenarioKlines builds a kline series for a synthetic step path:
// price is flat at 100 before jumpTime and flat at 106 at/after it, with a
// +/-0.5 wiggle on every bar. Each bar aggregates the path up to
// min(barEnd, snapTime); the bar containing snapTime is still forming,
// exactly as in production snapshots.
func u18aScenarioKlines(snapTime, jumpTime time.Time, barDur, span time.Duration) []datafetch.Kline {
	priceAt := func(tm time.Time) float64 {
		if tm.Before(jumpTime) {
			return 100
		}
		return 106
	}
	lastStart := snapTime.Truncate(barDur)
	start := lastStart.Add(-span)
	var bars []datafetch.Kline
	for s := start; !s.After(lastStart); s = s.Add(barDur) {
		e := s.Add(barDur)
		contentEnd := e
		if snapTime.Before(e) {
			contentEnd = snapTime
		}
		open := priceAt(s)
		cls := priceAt(contentEnd.Add(-time.Nanosecond))
		hi := math.Max(open, cls) + 0.5
		lo := math.Min(open, cls) - 0.5
		bars = append(bars, datafetch.Kline{
			OpenTime:  s.UnixMilli(),
			CloseTime: e.UnixMilli() - 1,
			Open:      open,
			High:      hi,
			Low:       lo,
			Close:     cls,
			Volume:    1000,
			TakerBuy:  500,
		})
	}
	return bars
}

func TestU18a_RollingHelpers(t *testing.T) {
	bars := []klineBar{
		{Close: 100}, {Close: 101}, {Close: 102}, {Close: 103}, {Close: 106},
	}
	if v, ok := v7RollingChangePct(bars, 4); !ok || math.Abs(v-6.0) > 1e-9 {
		t.Errorf("v7RollingChangePct(4) = %v, %v; want +6, true", v, ok)
	}
	if _, ok := v7RollingChangePct(bars[:4], 4); ok {
		t.Error("v7RollingChangePct with exactly `intervals` bars: want ok=false")
	}
	if _, ok := v7RollingChangePct([]klineBar{{Close: 0}, {Close: 1}, {Close: 1}, {Close: 1}, {Close: 1}}, 4); ok {
		t.Error("v7RollingChangePct with zero anchor close: want ok=false")
	}
	// Denominator: 21 flat 1h bars (TR = 1 each) -> median TR = 1.
	kb1h := make([]klineBar, 21)
	for i := range kb1h {
		kb1h[i] = klineBar{High: 100.5, Low: 99.5, Close: 100}
	}
	if med, ok := v7MedianTrueRange1h(kb1h); !ok || math.Abs(med-1) > 1e-9 {
		t.Errorf("v7MedianTrueRange1h = %v, %v; want 1, true", med, ok)
	}
	if _, ok := v7MedianTrueRange1h(kb1h[:3]); ok {
		t.Error("v7MedianTrueRange1h with 3 bars: want ok=false (lookback < 3)")
	}
	// Rolling range: last 4 15m bars span [99.5, 106.5] -> 7 / 1 = 7.
	kb15m := []klineBar{
		{High: 100.5, Low: 99.5, Close: 100},
		{High: 106.5, Low: 99.5, Close: 106},
		{High: 106.5, Low: 105.5, Close: 106},
		{High: 106.5, Low: 105.5, Close: 106},
	}
	if re, ok := v7RollingRangeExpansion1h(kb15m, kb1h); !ok || math.Abs(re-7) > 1e-9 {
		t.Errorf("v7RollingRangeExpansion1h = %v, %v; want 7, true", re, ok)
	}
	if _, ok := v7RollingRangeExpansion1h(kb15m[:3], kb1h); ok {
		t.Error("v7RollingRangeExpansion1h with 3 15m bars: want ok=false")
	}
}

func TestU18a_MinuteOfHourInvariance(t *testing.T) {
	day := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	// One underlying path per scenario: flat 100, a single +6% step, flat
	// 106. The step sits at a different minute-of-hour in each scenario;
	// the TRUE trailing-60m change at snapshot time is +6% and the true
	// rolling 60m range is 7 (99.5..106.5) in all three.
	scenarios := []struct {
		name string
		snap time.Time
		jump time.Time
	}{
		{"minute06", day.Add(11*time.Hour + 6*time.Minute), day.Add(10*time.Hour + 36*time.Minute)},
		{"minute20", day.Add(11*time.Hour + 20*time.Minute), day.Add(10*time.Hour + 50*time.Minute)},
		{"minute46", day.Add(11*time.Hour + 46*time.Minute), day.Add(11*time.Hour + 17*time.Minute)},
	}
	var newChg, newRE, oldChg, oldRE []float64
	for _, sc := range scenarios {
		bars15m := u18aScenarioKlines(sc.snap, sc.jump, 15*time.Minute, 8*time.Hour)
		bars1h := u18aScenarioKlines(sc.snap, sc.jump, time.Hour, 30*time.Hour)
		ss := &datafetch.SymbolSnapshot{
			Symbol:         "TESTUSDT",
			Price:          106,
			PriceChange24h: 6,
			QuoteVolume24h: 1e8,
			Klines:         map[string][]datafetch.Kline{"15m": bars15m, "1h": bars1h},
		}
		ctx := buildSymbolContext("TESTUSDT", ss, &datafetch.Snapshot{})
		newChg = append(newChg, ctx.Change1h)
		newRE = append(newRE, ctx.RangeExpansion1h)

		// Pre-U18a formulas, replicated on the same inputs.
		kb1h := datafetchKlinesToKlineBar(bars1h)
		last := kb1h[len(kb1h)-1]
		prev := kb1h[len(kb1h)-2]
		oldChg = append(oldChg, (last.Close-prev.Close)/prev.Close*100)
		med, ok := v7MedianTrueRange1h(kb1h)
		if !ok {
			t.Fatalf("%s: median TR denominator unavailable", sc.name)
		}
		oldRE = append(oldRE, trueRange(last, prev)/med)
		t.Logf("%s: new Change1h=%.4f RangeExpansion1h=%.4f | old Change1h=%.4f RangeExpansion1h=%.4f",
			sc.name, ctx.Change1h, ctx.RangeExpansion1h, oldChg[len(oldChg)-1], oldRE[len(oldRE)-1])
	}
	for i := 1; i < len(scenarios); i++ {
		if math.Abs(newChg[i]-newChg[0]) > 1e-9 {
			t.Errorf("new Change1h not invariant: %v", newChg)
		}
		if math.Abs(newRE[i]-newRE[0]) > 1e-9 {
			t.Errorf("new RangeExpansion1h not invariant: %v", newRE)
		}
	}
	if math.Abs(newChg[0]-6.0) > 1e-9 {
		t.Errorf("new Change1h = %v, want the true trailing-60m change +6", newChg[0])
	}
	if math.Abs(newRE[0]-7.0) > 1e-9 {
		t.Errorf("new RangeExpansion1h = %v, want the true rolling range ratio 7", newRE[0])
	}
	// The replicated pre-U18a formulas must DISAGREE across the three
	// snapshot minutes — otherwise this test could not have caught the
	// original defect.
	if oldChg[0] == oldChg[1] && oldChg[1] == oldChg[2] {
		t.Errorf("old Change1h unexpectedly invariant across minutes: %v", oldChg)
	}
	if oldRE[0] == oldRE[1] && oldRE[1] == oldRE[2] {
		t.Errorf("old RangeExpansion1h unexpectedly invariant across minutes: %v", oldRE)
	}
}

// ---------- Part 2: run-2 gate-level replay ----------

const (
	u18aSig2bPath     = "/home/hatch/workspace/ait-live-postmortem-20261128/run2/sig2b.json"
	u18aKlinesExtPath = "/home/hatch/workspace/ait-live-postmortem-20261128/u18a/klines_15m_ext.json"
	u18aKlinesPath    = "/home/hatch/workspace/ait-live-postmortem-20261128/u16/killtrace_klines.json"
)

type u18aSigRow struct {
	CycleNumber   int    `json:"cycle_number"`
	Symbol        string `json:"symbol"`
	Timestamp     string `json:"timestamp"`
	ExecutionTier string `json:"execution_tier"`
	SetupType     string `json:"setup_type"`
	RawJSON       string `json:"raw_json"`
}

func u18aTierRank(tier string) int {
	switch tier {
	case "EXECUTABLE":
		return 4
	case "REVIEWABLE":
		return 3
	case "WATCH":
		return 2
	case "REJECTED":
		return 1
	}
	return 0
}

type u18aFeatures struct {
	chg1hOK bool
	chg4hOK bool
	reOK    bool
	chg1h   float64
	chg4h   float64
	re      float64
	vel15m  float64
}

// u18aClosedBarsBefore returns the 15m bars fully closed at or before t.
// Input rows are [openTimeMs, high, low, close] in ascending order.
func u18aClosedBarsBefore(all [][4]float64, t time.Time) []klineBar {
	tms := t.UnixMilli()
	n := sort.Search(len(all), func(i int) bool { return int64(all[i][0])+900000 > tms })
	out := make([]klineBar, 0, n)
	for _, b := range all[:n] {
		out = append(out, klineBar{OpenTime: int64(b[0]), High: b[1], Low: b[2], Close: b[3]})
	}
	return out
}

// u18aSynthesize1h aggregates closed 15m bars into complete 1h bars
// (only hours with exactly 4 constituent bars are kept).
func u18aSynthesize1h(closed15m []klineBar) []klineBar {
	var out []klineBar
	var cur *klineBar
	var hourStart int64
	count := 0
	flush := func() {
		if cur != nil && count == 4 {
			out = append(out, *cur)
		}
		cur = nil
		count = 0
	}
	for _, b := range closed15m {
		hs := b.OpenTime - (b.OpenTime % 3600000)
		if cur == nil || hs != hourStart {
			flush()
			hourStart = hs
			nb := klineBar{OpenTime: hs, High: b.High, Low: b.Low, Close: b.Close}
			cur = &nb
			count = 1
		} else {
			if b.High > cur.High {
				cur.High = b.High
			}
			if b.Low < cur.Low {
				cur.Low = b.Low
			}
			cur.Close = b.Close
			count++
		}
	}
	flush()
	return out
}

// u18aComputeFeatures recomputes the U18a features from closed bars only,
// using the production helpers.
func u18aComputeFeatures(all [][4]float64, t time.Time) u18aFeatures {
	var f u18aFeatures
	closed := u18aClosedBarsBefore(all, t)
	if len(closed) < 5 {
		return f
	}
	kb1h := u18aSynthesize1h(closed)
	if v, ok := v7RollingChangePct(closed, 4); ok {
		f.chg1h, f.chg1hOK = v, true
	}
	if v, ok := v7RollingChangePct(kb1h, 4); ok {
		f.chg4h, f.chg4hOK = v, true
	}
	if v, ok := v7RollingRangeExpansion1h(closed, kb1h); ok {
		f.re, f.reOK = v, true
	}
	df := make([]datafetch.Kline, len(closed))
	for i, b := range closed {
		df[i] = datafetch.Kline{OpenTime: b.OpenTime, High: b.High, Low: b.Low, Close: b.Close}
	}
	f.vel15m = symbolKlineVelocityPct(&datafetch.SymbolSnapshot{
		Klines: map[string][]datafetch.Kline{"15m": df},
	}, "15m")
	return f
}

// u18aGateClears re-evaluates one recorded Match failure whose gate is a
// pure function of the corrected features (thresholds copied verbatim
// from the module ExplainMatch code). evaluable=false when the gate is
// not in the evaluable set or a feature it needs is unavailable; a clause
// depending on an unavailable feature counts as not clearing
// (conservative: fewer recoveries).
func u18aGateClears(module, code string, f u18aFeatures, pc *V7PriceContext) (cleared, evaluable bool) {
	switch module + "|" + code {
	case "breakdown_momentum_short|no_down_impulse":
		// downImpulse = Change1h <= -2.5 || Velocity15m <= -1.0 ||
		//   (Change4h <= -4 && price < VWAP15m)   [mod_breakdown_short]
		if !f.chg1hOK {
			return false, false
		}
		c := f.chg1h <= -2.5 || f.vel15m <= -1.0
		if !c && f.chg4hOK && pc != nil {
			c = f.chg4h <= -4 && pc.Last < pc.VWAP15m
		}
		return c, true
	case "alt_ladder_breakdown_short|no_breakdown_momentum":
		// Change1h <= -1.8 || Change4h <= -4 || Velocity15m <= -0.8
		//   [mod_alt_ladder breakdownMomentum]
		if !f.chg1hOK {
			return false, false
		}
		c := f.chg1h <= -1.8 || f.vel15m <= -0.8
		if !c && f.chg4hOK {
			c = f.chg4h <= -4
		}
		return c, true
	case "displacement_momentum_long|no_range_expansion":
		// RangeExpansion1h < 2.0 fails   [mod_displacement]
		if !f.reOK {
			return false, false
		}
		return f.re >= 2.0, true
	case "short_squeeze_long|change1h_too_low":
		// Change1h <= 3 fails   [mod_squeeze_long]
		if !f.chg1hOK {
			return false, false
		}
		return f.chg1h > 3, true
	case "range_expansion_event|expansion_too_weak":
		// RangeExpansion1h < 1.6 && |Velocity15m| < 2.0 &&
		//   |Change1h| < 3.0 fails   [mod_range_expansion]
		if !f.reOK || !f.chg1hOK {
			return false, false
		}
		return !(f.re < 1.6 && math.Abs(f.vel15m) < 2.0 && math.Abs(f.chg1h) < 3.0), true
	}
	return false, false
}

func u18aMedian(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	return medianFloat64(vals)
}

func TestU18a_Run2Replay(t *testing.T) {
	klPath := u18aKlinesExtPath
	if _, err := os.Stat(klPath); err != nil {
		klPath = u18aKlinesPath
	}
	raw, err := os.ReadFile(klPath)
	if err != nil {
		t.Skipf("U18a replay: klines not available: %v", err)
	}
	var klines map[string][][4]float64
	if err := json.Unmarshal(raw, &klines); err != nil {
		t.Fatalf("U18a replay: parse klines: %v", err)
	}
	t.Logf("klines source: %s (%d symbols)", klPath, len(klines))

	sigRaw, err := os.ReadFile(u18aSig2bPath)
	if err != nil {
		t.Skipf("U18a replay: sig2b not available: %v", err)
	}
	var rows []u18aSigRow
	if err := json.Unmarshal(sigRaw, &rows); err != nil {
		t.Fatalf("U18a replay: parse sig2b: %v", err)
	}
	if len(rows) != 6406 {
		t.Fatalf("sig2b rows = %d, want 6406", len(rows))
	}

	cycleTime := map[int]time.Time{}
	type key struct {
		cycle int
		sym   string
	}
	present := map[key]bool{}
	bestTier := map[key]int{}
	hasNoMatch := map[key]bool{}
	noMatchRows := 0
	for _, r := range rows {
		if _, ok := cycleTime[r.CycleNumber]; !ok {
			tm, perr := time.Parse("2006-01-02 15:04:05.999999999-07:00", r.Timestamp)
			if perr != nil {
				t.Fatalf("parse timestamp %q: %v", r.Timestamp, perr)
			}
			cycleTime[r.CycleNumber] = tm
		}
		k := key{r.CycleNumber, r.Symbol}
		present[k] = true
		if rank := u18aTierRank(r.ExecutionTier); rank > bestTier[k] {
			bestTier[k] = rank
		}
		if r.SetupType == "module_no_match" {
			hasNoMatch[k] = true
			noMatchRows++
		}
	}
	if noMatchRows != 4686 {
		t.Fatalf("module_no_match rows = %d, want 4686", noMatchRows)
	}

	// Movers per (cycle, symbol) on closed bars (U16 definition, closed-bar
	// convention): trailing-60m amplitude >= 3%; clean = direction
	// efficiency |close[-1]-close[-4]| / (high-low) >= 0.6.
	type moverInfo struct{ clean bool }
	movers := map[key]moverInfo{}
	for cyc, tm := range cycleTime {
		for sym, all := range klines {
			closed := u18aClosedBarsBefore(all, tm)
			if len(closed) < 4 {
				continue
			}
			w := closed[len(closed)-4:]
			hi, lo := w[0].High, w[0].Low
			for _, b := range w[1:] {
				if b.High > hi {
					hi = b.High
				}
				if b.Low < lo {
					lo = b.Low
				}
			}
			if lo <= 0 || hi <= lo {
				continue
			}
			if (hi-lo)/lo*100 < 3 {
				continue
			}
			eff := math.Abs(w[3].Close-w[0].Close) / (hi - lo)
			movers[key{cyc, sym}] = moverInfo{clean: eff >= 0.6}
		}
	}

	// Gate-level re-evaluation over persisted module_no_match outcomes.
	type codeStat struct{ before, cleared, unevaluable int }
	stats := map[string]*codeStat{}
	recovered := map[key]bool{}
	featUnavailable := 0
	var storedAbsChg1h, newAbsChg1h []float64
	for _, r := range rows {
		if r.SetupType != "module_no_match" {
			continue
		}
		var out V7SignalOutput
		if jerr := json.Unmarshal([]byte(r.RawJSON), &out); jerr != nil {
			continue
		}
		k := key{r.CycleNumber, r.Symbol}
		all, hasK := klines[r.Symbol]
		var f u18aFeatures
		fDone := false
		for _, oc := range out.ModuleOutcomes {
			if oc.Stage != V7ModuleStageMatch {
				continue
			}
			mk := oc.Module + "|" + oc.Code
			switch mk {
			case "breakdown_momentum_short|no_down_impulse",
				"alt_ladder_breakdown_short|no_breakdown_momentum",
				"displacement_momentum_long|no_range_expansion",
				"short_squeeze_long|change1h_too_low",
				"range_expansion_event|expansion_too_weak":
			default:
				continue
			}
			st := stats[mk]
			if st == nil {
				st = &codeStat{}
				stats[mk] = st
			}
			st.before++
			if !hasK {
				st.unevaluable++
				continue
			}
			if !fDone {
				f = u18aComputeFeatures(all, cycleTime[r.CycleNumber])
				fDone = true
				if !f.chg1hOK {
					featUnavailable++
				}
			}
			cleared, evaluable := u18aGateClears(oc.Module, oc.Code, f, out.PriceCtx)
			if !evaluable {
				st.unevaluable++
				continue
			}
			if cleared {
				st.cleared++
				rec := true
				if oc.Module == "displacement_momentum_long" {
					// The next Match gate (change1h_not_positive) is also
					// a corrected feature; module-level recovery needs it.
					rec = f.chg1hOK && f.chg1h > 0
				}
				if rec {
					recovered[k] = true
				}
			}
			switch oc.Code {
			case "no_down_impulse", "no_breakdown_momentum", "no_range_expansion":
				if out.PriceCtx != nil && f.chg1hOK {
					storedAbsChg1h = append(storedAbsChg1h, math.Abs(out.PriceCtx.Change1h))
					newAbsChg1h = append(newAbsChg1h, math.Abs(f.chg1h))
				}
			}
		}
	}

	order := []string{
		"breakdown_momentum_short|no_down_impulse",
		"alt_ladder_breakdown_short|no_breakdown_momentum",
		"displacement_momentum_long|no_range_expansion",
		"short_squeeze_long|change1h_too_low",
		"range_expansion_event|expansion_too_weak",
	}
	for _, mk := range order {
		st := stats[mk]
		if st == nil {
			t.Errorf("replay: no outcomes recorded for %s", mk)
			continue
		}
		if st.cleared > st.before {
			t.Errorf("replay %s: cleared %d > before %d", mk, st.cleared, st.before)
		}
		t.Logf("gate %-55s before=%4d cleared=%4d after=%4d unevaluable=%d",
			mk, st.before, st.cleared, st.before-st.cleared, st.unevaluable)
	}
	t.Logf("feature distortion on the three acceptance codes: median |stored Change1h|=%.3f%% vs median |rolling Change1h|=%.3f%% (n=%d)",
		u18aMedian(storedAbsChg1h), u18aMedian(newAbsChg1h), len(storedAbsChg1h))
	t.Logf("no_match instances with features unavailable: %d", featUnavailable)

	// Clean-subset and mover accounting.
	var cleanTotal, cleanAbsent, cleanPresent, cleanNoMatch, cleanRecovered int
	var cleanERBefore, cleanERAfterUB int
	var movTotal, movERBefore, movERAfterUB, movNoMatch, movRecovered int
	for k, mi := range movers {
		isPresent := present[k]
		isNoMatch := hasNoMatch[k]
		er := bestTier[k] >= 3
		rec := recovered[k]
		movTotal++
		if isNoMatch {
			movNoMatch++
		}
		if er {
			movERBefore++
		}
		if rec {
			movRecovered++
		}
		if er || rec {
			movERAfterUB++
		}
		if !mi.clean {
			continue
		}
		cleanTotal++
		if !isPresent {
			cleanAbsent++
			continue
		}
		cleanPresent++
		if isNoMatch {
			cleanNoMatch++
			if rec {
				cleanRecovered++
			}
		}
		if er {
			cleanERBefore++
		}
		if er || rec {
			cleanERAfterUB++
		}
	}
	pct := func(a, b int) float64 {
		if b == 0 {
			return 0
		}
		return float64(a) / float64(b) * 100
	}
	t.Logf("movers (closed-bar): total=%d no_match=%d recovered(UB)=%d | E+R recall before=%.2f%% after(UB)=%.2f%%",
		movTotal, movNoMatch, movRecovered, pct(movERBefore, movTotal), pct(movERAfterUB, movTotal))
	t.Logf("clean movers: total=%d absent=%d present=%d no_match=%d recovered(UB)=%d",
		cleanTotal, cleanAbsent, cleanPresent, cleanNoMatch, cleanRecovered)
	t.Logf("clean module_no_match rate (of all clean, U16-style): before=%.2f%% after(UB)=%.2f%%",
		pct(cleanNoMatch, cleanTotal), pct(cleanNoMatch-cleanRecovered, cleanTotal))
	t.Logf("clean module_no_match rate (of present clean): before=%.2f%% after(UB)=%.2f%%",
		pct(cleanNoMatch, cleanPresent), pct(cleanNoMatch-cleanRecovered, cleanPresent))
	t.Logf("clean E+R recall: before=%.2f%% after(UB)=%.2f%%",
		pct(cleanERBefore, cleanTotal), pct(cleanERAfterUB, cleanTotal))
	if cleanRecovered == 0 {
		t.Error("replay: expected at least one clean no_match instance to recover at gate level")
	}
}
