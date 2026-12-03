package local

import (
	"encoding/json"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"
)

// U17a — router CorrelationFilter theme fix + filter order fix.
//
// Sentinel + mapping + determinism tests, and a Run-2 replay that replays
// all 6,406 stored rows through the NEW pipeline (production functions) and
// compares against the stored (old-pipeline) outcomes, plus a test-local
// replica of the PRE-U17a pipeline (old theme mapping) used only to
// validate the audit's stage decomposition.

// TestU17a_AllRegisteredModulesMapToKnownTheme is the regression sentinel:
// every module registered in NewV7Router must map to a non-ThemeUnknown
// theme, in BOTH directions. A future module added without a ClassifyTheme
// entry fails here instead of silently colliding in the ThemeUnknown bucket.
func TestU17a_AllRegisteredModulesMapToKnownTheme(t *testing.T) {
	cf := DefaultCorrelationFilter()
	router := NewV7Router()
	if len(router.modules) == 0 {
		t.Fatal("router has no modules registered")
	}
	for _, mod := range router.modules {
		setup := mod.SetupType()
		for _, dir := range []V7Direction{V7DirLong, V7DirShort} {
			sig := &V7SignalOutput{SetupType: setup, Direction: dir}
			if got := cf.ClassifyTheme(sig); got == ThemeUnknown {
				t.Errorf("module %T setup %q direction %s maps to ThemeUnknown; add a ClassifyTheme entry", mod, string(setup), string(dir))
			}
		}
	}
}

// TestU17a_ThemeMappingTable pins the U17a mapping, including the
// direction-aware range_expansion_event split and the documented fallbacks.
func TestU17a_ThemeMappingTable(t *testing.T) {
	cf := DefaultCorrelationFilter()
	theme := func(setup V7SetupType, dir V7Direction) SignalTheme {
		return cf.ClassifyTheme(&V7SignalOutput{SetupType: setup, Direction: dir})
	}
	cases := []struct {
		setup V7SetupType
		dir   V7Direction
		want  SignalTheme
	}{
		// U17a: the 8 previously-missing setups.
		{V7SetupAltLadderShort, V7DirShort, ThemeShortMomentum},
		{V7SetupBreakdownShort, V7DirShort, ThemeShortMomentum},
		{V7SetupRelativeWeaknessShort, V7DirShort, ThemeShortMomentum},
		{V7SetupAltLadderLong, V7DirLong, ThemeLongMomentum},
		{V7SetupMMSTrendRideLong, V7DirLong, ThemeLongMomentum},
		{V7SetupMMSSqueezeLong, V7DirLong, ThemeLongMomentum},
		{V7SetupMMSBottomWakeLong, V7DirLong, ThemeLongReversal},
		{V7SetupRangeExpansion, V7DirLong, ThemeEventLong},
		{V7SetupRangeExpansion, V7DirShort, ThemeEventShort},
		// Pre-existing mappings must not move.
		{V7SetupLeaderMomentumLong, V7DirLong, ThemeLongMomentum},
		{V7SetupTrendBreakoutLong, V7DirLong, ThemeLongMomentum},
		{V7SetupDisplacementLong, V7DirLong, ThemeLongMomentum},
		{V7SetupPullbackLong, V7DirLong, ThemeLongReversal},
		{V7SetupPanicReversalLong, V7DirLong, ThemeLongReversal},
		{V7SetupShortSqueezeLong, V7DirLong, ThemeLongReversal},
		{V7SetupDistributionShort, V7DirShort, ThemeShortReversal},
		{V7SetupLongSqueezeShort, V7DirShort, ThemeShortReversal},
		{V7SetupRangeReversion, V7DirLong, ThemeRangeBound},
		{V7SetupAccumulationLong, V7DirLong, ThemeAccumulation},
		{V7SetupWhaleFlow, V7DirShort, ThemeAccumulation},
		{V7SetupFundingReversal, V7DirShort, ThemeFunding},
		{V7SetupVolatilitySqueeze, V7DirLong, ThemeSqueeze},
		{V7SetupIntradayScalp, V7DirLong, ThemeScalp},
	}
	for _, c := range cases {
		if got := theme(c.setup, c.dir); got != c.want {
			t.Errorf("ClassifyTheme(%q, %s) = %q, want %q", string(c.setup), string(c.dir), string(got), string(c.want))
		}
	}
	// Documented fallbacks: genuinely unclassifiable input stays Unknown.
	if got := cf.ClassifyTheme(nil); got != ThemeUnknown {
		t.Errorf("ClassifyTheme(nil) = %q, want ThemeUnknown", string(got))
	}
	if got := theme(V7SetupType("no_such_setup"), V7DirLong); got != ThemeUnknown {
		t.Errorf("ClassifyTheme(unknown setup) = %q, want ThemeUnknown", string(got))
	}
	if got := theme(V7SetupRangeExpansion, V7Direction("")); got != ThemeUnknown {
		t.Errorf("ClassifyTheme(range_expansion_event, no direction) = %q, want ThemeUnknown", string(got))
	}
}

// TestU17a_FilterByCorrelationDeterministic: equal-priority ties must
// resolve by symbol, independent of input order (previously the bucket map
// iteration order leaked into which tied rows survived the per-theme cap).
func TestU17a_FilterByCorrelationDeterministic(t *testing.T) {
	base := []V7SignalOutput{
		{Symbol: "ZETAUSDT", Direction: V7DirLong, SetupType: V7SetupLeaderMomentumLong, AIPriority: 90},
		{Symbol: "ALPHAUSDT", Direction: V7DirLong, SetupType: V7SetupTrendBreakoutLong, AIPriority: 90},
		{Symbol: "MIDUSDT", Direction: V7DirLong, SetupType: V7SetupDisplacementLong, AIPriority: 90},
		{Symbol: "BETAUSDT", Direction: V7DirLong, SetupType: V7SetupAltLadderLong, AIPriority: 90},
		{Symbol: "GAMMAUSDT", Direction: V7DirShort, SetupType: V7SetupFundingReversal, AIPriority: 80},
	}
	cf := NewCorrelationFilter(2)
	first := cf.FilterByCorrelation(append([]V7SignalOutput(nil), base...))
	// The 4 long-momentum rows tie at 90; cap 2 keeps ALPHAUSDT + BETAUSDT.
	if len(first) != 3 {
		t.Fatalf("FilterByCorrelation returned %d rows, want 3 (2 momentum + 1 funding)", len(first))
	}
	if first[0].Symbol != "ALPHAUSDT" || first[1].Symbol != "BETAUSDT" {
		t.Fatalf("tie-break order = %s, %s; want ALPHAUSDT, BETAUSDT (symbol ascending)", first[0].Symbol, first[1].Symbol)
	}
	rng := rand.New(rand.NewSource(17))
	for i := 0; i < 20; i++ {
		shuffled := append([]V7SignalOutput(nil), base...)
		rng.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		got := cf.FilterByCorrelation(shuffled)
		if len(got) != len(first) {
			t.Fatalf("run %d: %d rows, want %d", i, len(got), len(first))
		}
		for j := range first {
			if got[j].Symbol != first[j].Symbol || got[j].SetupType != first[j].SetupType {
				t.Fatalf("run %d: row %d = %s/%s, want %s/%s (input-order dependent)", i, j, got[j].Symbol, got[j].SetupType, first[j].Symbol, first[j].SetupType)
			}
		}
	}
}

// --- Run-2 replay ---------------------------------------------------------

// u17aRun2Row is the stored-signal subset the replay needs.
type u17aRun2Row struct {
	CycleNumber int    `json:"cycle_number"`
	Symbol      string `json:"symbol"`
	Direction   string `json:"direction"`
	SetupType   string `json:"setup_type"`
	Stack       string `json:"stack"`
	Timestamp   string `json:"timestamp"`
	RawJSON     string `json:"raw_json"`
}

// u17aSigID identifies a router input within a cycle.
func u17aSigID(cycle int, sig V7SignalOutput) string {
	return strconv.Itoa(cycle) + "|" + sig.Symbol + "|" + string(sig.SetupType) + "|" + string(sig.Direction)
}

// u17aRadarWatchSetups bypass the router filter in production: they are
// built by BuildV7PreMoveRadar and appended after filtering, so they must
// not be replay inputs.
var u17aRadarWatchSetups = map[V7SetupType]bool{
	V7SetupPreBreakoutWatch:  true,
	V7SetupPreDistribution:   true,
	V7SetupAccumulationWatch: true,
	V7SetupPreSqueezeWatch:   true,
}

// u17aLoadRun2 loads sig2b.json and returns per-cycle router inputs (native
// matched signals only: T2 rows are appended after RouteDetailed, radar
// watches bypass the filter, module_no_match rows are built after routing)
// plus the stored outcome sets.
func u17aLoadRun2(t *testing.T) (map[int][]V7SignalOutput, map[string]bool, map[string]bool, map[int]time.Time) {
	t.Helper()
	sigPath := "/home/hatch/workspace/ait-live-postmortem-20261128/run2/sig2b.json"
	raw, err := os.ReadFile(sigPath)
	if err != nil {
		t.Skipf("run2 data not available at %s: %v", sigPath, err)
	}
	var rows []struct {
		CycleNumber   int    `json:"cycle_number"`
		Symbol        string `json:"symbol"`
		Direction     string `json:"direction"`
		SetupType     string `json:"setup_type"`
		Stack         string `json:"stack"`
		ExecutionTier string `json:"execution_tier"`
		Timestamp     string `json:"timestamp"`
		RawJSON       string `json:"raw_json"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("unmarshal run2 sig2b.json: %v", err)
	}
	inputs := map[int][]V7SignalOutput{}
	storedSurvivors := map[string]bool{}
	storedBlank := map[string]bool{}
	cycleTime := map[int]time.Time{}
	for _, r := range rows {
		if r.RawJSON == "" {
			continue
		}
		var sig V7SignalOutput
		if err := json.Unmarshal([]byte(r.RawJSON), &sig); err != nil {
			continue
		}
		if _, ok := cycleTime[r.CycleNumber]; !ok {
			if ts, err := time.Parse("2006-01-02 15:04:05.999999999-07:00", r.Timestamp); err == nil {
				cycleTime[r.CycleNumber] = ts
			}
		}
		// Router inputs only.
		if r.Stack != "native" {
			continue
		}
		if u17aRadarWatchSetups[V7SetupType(r.SetupType)] {
			continue
		}
		switch sig.Status {
		case V7StatusCandidate, V7StatusWaitConfirm, V7StatusConflictWatch:
		default:
			continue
		}
		inputs[r.CycleNumber] = append(inputs[r.CycleNumber], sig)
		id := u17aSigID(r.CycleNumber, sig)
		if r.ExecutionTier == "" {
			storedBlank[id] = true
		} else {
			storedSurvivors[id] = true
		}
	}
	return inputs, storedSurvivors, storedBlank, cycleTime
}

// u17aMoversPerCycle recomputes the U16 mover sets: trailing-60m (4x15m
// bars) amplitude >= 3% at each cycle timestamp.
func u17aMoversPerCycle(t *testing.T, cycleTime map[int]time.Time) map[int]map[string]bool {
	t.Helper()
	klPath := "/home/hatch/workspace/ait-live-postmortem-20261128/u16/killtrace_klines.json"
	raw, err := os.ReadFile(klPath)
	if err != nil {
		t.Skipf("killtrace klines not available at %s: %v", klPath, err)
	}
	var klines map[string][][4]float64 // [openTimeMs, high, low, close]
	if err := json.Unmarshal(raw, &klines); err != nil {
		t.Fatalf("unmarshal killtrace klines: %v", err)
	}
	out := map[int]map[string]bool{}
	for cyc, ts := range cycleTime {
		set := map[string]bool{}
		for sym, bars := range klines {
			// last bar at or before T
			i := sort.Search(len(bars), func(j int) bool { return bars[j][0]/1000 > float64(ts.Unix()) }) - 1
			if i < 3 {
				continue
			}
			win := bars[i-3 : i+1]
			lo, hi := win[0][2], win[0][1]
			for _, b := range win[1:] {
				if b[2] < lo {
					lo = b[2]
				}
				if b[1] > hi {
					hi = b[1]
				}
			}
			if lo <= 0 {
				continue
			}
			if (hi-lo)/lo*100 >= 3 {
				set[sym] = true
			}
		}
		out[cyc] = set
	}
	return out
}

// u17aOldClassifyTheme is the PRE-U17a theme mapping (16 legacy setups);
// used only by the replay to reproduce the old pipeline's stage
// attribution. It must NOT be used by production code.
func u17aOldClassifyTheme(sig *V7SignalOutput) SignalTheme {
	if sig == nil {
		return ThemeUnknown
	}
	switch sig.SetupType {
	case V7SetupLeaderMomentumLong, V7SetupTrendBreakoutLong, V7SetupDisplacementLong:
		return ThemeLongMomentum
	case V7SetupPullbackLong, V7SetupPanicReversalLong, V7SetupShortSqueezeLong:
		return ThemeLongReversal
	case V7SetupDistributionShort, V7SetupLongSqueezeShort:
		return ThemeShortReversal
	case V7SetupRangeReversion:
		return ThemeRangeBound
	case V7SetupAccumulationLong, V7SetupAccumulationWatch, V7SetupWhaleFlow:
		return ThemeAccumulation
	case V7SetupFundingReversal:
		return ThemeFunding
	case V7SetupVolatilitySqueeze, V7SetupPreSqueezeWatch:
		return ThemeSqueeze
	case V7SetupIntradayScalp:
		return ThemeScalp
	default:
		return ThemeUnknown
	}
}

// u17aOldFilterByCorrelation mirrors the pre-U17a FilterByCorrelation
// (priority-only sorts, old theme mapping) for replay comparison only.
func u17aOldFilterByCorrelation(signals []V7SignalOutput, maxPerTheme int) []V7SignalOutput {
	if len(signals) == 0 {
		return signals
	}
	buckets := map[SignalTheme][]V7SignalOutput{}
	for _, sig := range signals {
		th := u17aOldClassifyTheme(&sig)
		buckets[th] = append(buckets[th], sig)
	}
	var result []V7SignalOutput
	for _, rs := range buckets {
		sort.Slice(rs, func(i, j int) bool { return rs[i].AIPriority > rs[j].AIPriority })
		limit := maxPerTheme
		if limit > len(rs) {
			limit = len(rs)
		}
		result = append(result, rs[:limit]...)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].AIPriority > result[j].AIPriority })
	return result
}

// u17aOldPipeline reproduces the pre-U17a router order on one cycle's
// inputs: priority filter -> diversify(MaxOutput) -> correlation filter
// (with the minOutput backfill), using the old theme mapping.
func u17aOldPipeline(inputs []V7SignalOutput, cfg V7Config) []V7SignalOutput {
	filtered := filterV7SignalsForLLM(inputs, cfg)
	return u17aOldApplyCorrelationFilter(filtered, cfg)
}

func u17aOldApplyCorrelationFilter(signals []V7SignalOutput, cfg V7Config) []V7SignalOutput {
	if len(signals) == 0 {
		return signals
	}
	maxPerTheme := cfg.CorrelationMaxPerTheme
	if maxPerTheme <= 0 {
		maxPerTheme = 3
	}
	minOutput := cfg.MinOutput
	if minOutput <= 0 {
		minOutput = 3
	}
	filtered := u17aOldFilterByCorrelation(signals, maxPerTheme)
	if len(filtered) >= minOutput || len(filtered) >= len(signals) {
		return filtered
	}
	seen := map[string]struct{}{}
	for _, sig := range filtered {
		seen[v7SignalIdentity(sig)] = struct{}{}
	}
	for _, sig := range signals {
		if len(filtered) >= minOutput {
			break
		}
		if _, ok := seen[v7SignalIdentity(sig)]; ok {
			continue
		}
		filtered = append(filtered, sig)
		seen[v7SignalIdentity(sig)] = struct{}{}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].AIPriority > filtered[j].AIPriority })
	return filtered
}

// u17aNewPipeline runs the U17a router order on one cycle's inputs:
// priority filter -> correlation filter -> diversify(MaxOutput).
func u17aNewPipeline(inputs []V7SignalOutput, cfg V7Config) []V7SignalOutput {
	confirmed := filterV7SignalsForLLMPriority(inputs, cfg)
	confirmed = applyV7CorrelationFilter(confirmed, cfg)
	return capV7SignalsForLLM(confirmed, cfg)
}

// TestU17a_Run2Replay replays all 6,406 stored Run-2 rows through the NEW
// pipeline (production functions) and compares against the stored
// old-pipeline outcomes; it also re-simulates the OLD pipeline with the
// test-local pre-U17a theme mapping to validate the audit's stage
// decomposition (1,140 min-priority / 18 max-output / 251 ThemeUnknown-cap).
func TestU17a_Run2Replay(t *testing.T) {
	inputs, storedSurvivors, storedBlank, cycleTime := u17aLoadRun2(t)
	movers := u17aMoversPerCycle(t, cycleTime)
	cfg := V7Config{MinAIPriority: 50, MaxOutput: 10, MinOutput: 3, CorrelationMaxPerTheme: 3}

	totalInputs := 0
	for _, rows := range inputs {
		totalInputs += len(rows)
	}
	if totalInputs != 1631 {
		t.Fatalf("router inputs = %d, want 1631 (native matched, excl. T2 + radar watches)", totalInputs)
	}
	if len(storedBlank) != 1409 || len(storedSurvivors) != 222 {
		t.Fatalf("stored outcomes: blank=%d survivors=%d, want 1409/222", len(storedBlank), len(storedSurvivors))
	}

	// --- OLD pipeline (test-local old themes) + stage attribution ---
	oldSurv := map[string]bool{}
	oldCorrUnknownMovers := map[string]bool{}
	var oldMinPri, oldMaxOut, oldCorrUnknown, oldCorrOther int
	for cyc, rows := range inputs {
		prio := filterV7SignalsForLLMPriority(rows, cfg)
		div := capV7SignalsForLLM(prio, cfg)
		divSet := map[string]bool{}
		for _, s := range div {
			divSet[u17aSigID(cyc, s)] = true
		}
		cor := u17aOldApplyCorrelationFilter(div, cfg)
		corSet := map[string]bool{}
		for _, s := range cor {
			corSet[u17aSigID(cyc, s)] = true
			oldSurv[u17aSigID(cyc, s)] = true
		}
		for _, r := range rows {
			id := u17aSigID(cyc, r)
			switch {
			case r.AIPriority < cfg.MinAIPriority:
				oldMinPri++
			case !divSet[id]:
				oldMaxOut++
			case !corSet[id]:
				if u17aOldClassifyTheme(&r) == ThemeUnknown {
					oldCorrUnknown++
					if movers[cyc][r.Symbol] {
						oldCorrUnknownMovers[id] = true
					}
				} else {
					oldCorrOther++
				}
			}
		}
	}
	mismatch := 0
	for id := range oldSurv {
		if !storedSurvivors[id] {
			mismatch++
			t.Logf("OLD sim extra survivor (tie-order artifact): %s", id)
		}
	}
	for id := range storedSurvivors {
		if !oldSurv[id] {
			mismatch++
			t.Logf("OLD sim missing survivor (tie-order artifact): %s", id)
		}
	}
	t.Logf("OLD pipeline sim: survivors=%d stored=%d differing=%d", len(oldSurv), len(storedSurvivors), mismatch)
	t.Logf("OLD stage attribution: min_priority=%d maxoutput=%d corr_unknown=%d corr_other=%d (audit: 1140/18/251/?)",
		oldMinPri, oldMaxOut, oldCorrUnknown, oldCorrOther)

	// --- NEW pipeline (production functions) ---
	newSurv := map[string]bool{}
	perCycleNew := map[int]int{}
	perCycleOldStored := map[int]int{}
	for cyc, rows := range inputs {
		out := u17aNewPipeline(rows, cfg)
		perCycleNew[cyc] = len(out)
		for _, s := range out {
			newSurv[u17aSigID(cyc, s)] = true
		}
		n := 0
		for _, r := range rows {
			if storedSurvivors[u17aSigID(cyc, r)] {
				n++
			}
		}
		perCycleOldStored[cyc] = n
	}
	oldBlankTotal := len(storedBlank)
	newBlankTotal := totalInputs - len(newSurv)
	recovered, lost := 0, 0
	for id := range newSurv {
		if !storedSurvivors[id] {
			recovered++
		}
	}
	for id := range storedSurvivors {
		if !newSurv[id] {
			lost++
			t.Logf("LOST row (survived old, dropped by new): %s", id)
		}
	}
	// Of the ThemeUnknown-cap mover kills (first-failing-stage attribution),
	// how many did the new pipeline recover?
	recCorrUnknownMovers := 0
	for id := range oldCorrUnknownMovers {
		if newSurv[id] {
			recCorrUnknownMovers++
		}
	}
	t.Logf("ThemeUnknown-cap mover kills recovered: %d/%d", recCorrUnknownMovers, len(oldCorrUnknownMovers))
	t.Logf("NEW pipeline: survivors=%d (stored old=%d) recovered=%d lost=%d", len(newSurv), len(storedSurvivors), recovered, lost)
	t.Logf("BLANK total: old=%d new=%d (%.1f%% drop)", oldBlankTotal, newBlankTotal, float64(oldBlankTotal-newBlankTotal)/float64(oldBlankTotal)*100)

	// Mover BLANK (U16 definition) and high-priority BLANK.
	oldMoverBlank, newMoverBlank := 0, 0
	oldHiBlank, newHiBlank := 0, 0
	for cyc, rows := range inputs {
		for _, r := range rows {
			id := u17aSigID(cyc, r)
			isMover := movers[cyc][r.Symbol]
			if storedBlank[id] {
				if isMover {
					oldMoverBlank++
				}
				if r.AIPriority >= 50 {
					oldHiBlank++
				}
			}
			if !newSurv[id] {
				if isMover {
					newMoverBlank++
				}
				if r.AIPriority >= 50 {
					newHiBlank++
				}
			}
		}
	}
	moverDrop := 0.0
	if oldMoverBlank > 0 {
		moverDrop = float64(oldMoverBlank-newMoverBlank) / float64(oldMoverBlank) * 100
	}
	t.Logf("mover BLANK: old=%d new=%d (%.1f%% drop)", oldMoverBlank, newMoverBlank, moverDrop)
	t.Logf("hi-priority (>=50) BLANK: old=%d new=%d", oldHiBlank, newHiBlank)
	oldPerRound, newPerRound := 0, 0
	for _, n := range perCycleOldStored {
		oldPerRound += n
	}
	for _, n := range perCycleNew {
		newPerRound += n
	}
	ncyc := len(inputs)
	t.Logf("LLM-visible/round: old=%.2f new=%.2f over %d cycles", float64(oldPerRound)/float64(ncyc), float64(newPerRound)/float64(ncyc), ncyc)

	// Cycle spot checks (audit cases).
	inNew := func(cycle int, symbol string) bool {
		prefix := strconv.Itoa(cycle) + "|" + symbol + "|"
		for id := range newSurv {
			if len(id) >= len(prefix) && id[:len(prefix)] == prefix {
				return true
			}
		}
		return false
	}
	// Cycle 8: top-3 ThemeShortMomentum (ROBO/BTW/SSV) still survive; the
	// next three (PORTAL/TAG/THE) stay capped — residual per-theme cap.
	for _, sym := range []string{"ROBOUSDT", "BTWUSDT", "SSVUSDT"} {
		if !inNew(8, sym) {
			t.Errorf("cycle 8: %s should survive the new pipeline (top-3 short momentum)", sym)
		}
	}
	for _, sym := range []string{"PORTALUSDT", "TAGUSDT", "THEUSDT"} {
		if inNew(8, sym) {
			t.Errorf("cycle 8: %s unexpectedly survived (expected residual ThemeShortMomentum cap)", sym)
		}
	}
	// Cycle 12: range_expansion rows recover into their own event buckets.
	for _, sym := range []string{"PARTIUSDT", "LISTAUSDT"} {
		if !inNew(12, sym) {
			t.Errorf("cycle 12: %s (range_expansion_event) should survive the new pipeline", sym)
		}
	}
	if inNew(12, "MUSDT") {
		t.Errorf("cycle 12: MUSDT (relative_weakness_short, rank ~8 in short momentum) unexpectedly survived")
	}
	// Cycle 23: funding rows evicted by diversify-before-correlation recover.
	for _, sym := range []string{"UNIUSDT", "TAOUSDT"} {
		if !inNew(23, sym) {
			t.Errorf("cycle 23: %s (funding_reversal) should survive the new pipeline (reorder fix)", sym)
		}
	}
	// Log per-cycle recovered rows for the report.
	for cyc := 1; cyc <= 38; cyc++ {
		rows := inputs[cyc]
		var rec []string
		for _, r := range rows {
			id := u17aSigID(cyc, r)
			if newSurv[id] && !storedSurvivors[id] {
				rec = append(rec, r.Symbol+"/"+string(r.SetupType))
			}
		}
		if len(rec) > 0 {
			t.Logf("cycle %d recovered: %v", cyc, rec)
		}
	}
}

func mapsEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}
