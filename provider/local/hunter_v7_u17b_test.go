package local

import (
	"sort"
	"testing"
)

// --- U17b: router drop attribution -----------------------------------------

// TestU17b_RouterDropReasonSet is the regression sentinel: the reason set
// is exactly the five audit reasons. A future router drop stage with no
// reason mapping must extend V7RouterDropReasons() and this test.
func TestU17b_RouterDropReasonSet(t *testing.T) {
	want := []V7RouterDropReason{
		"router_min_priority",
		"router_correlation_cap",
		"router_max_output_cap",
		"router_final_conflict",
		"router_direction_filtered",
	}
	got := V7RouterDropReasons()
	if len(got) != len(want) {
		t.Fatalf("reason set = %v, want %v", got, want)
	}
	seen := map[V7RouterDropReason]bool{}
	for _, r := range got {
		seen[r] = true
	}
	for _, r := range want {
		if !seen[r] {
			t.Fatalf("reason set %v is missing %s", got, r)
		}
	}
}

// u17bSig builds a minimal router input row.
func u17bSig(symbol string, setup V7SetupType, dir V7Direction, priority float64) V7SignalOutput {
	return V7SignalOutput{
		Symbol: symbol, SetupType: setup, Direction: dir,
		Status: V7StatusCandidate, AIPriority: priority,
	}
}

// u17bDropReasons indexes dropped rows by identity -> reason.
func u17bDropReasons(t *testing.T, dropped []V7DroppedSignal) map[string]V7RouterDropReason {
	t.Helper()
	out := make(map[string]V7RouterDropReason, len(dropped))
	for _, d := range dropped {
		key := V7RouterDropKey(d.Signal)
		if _, dup := out[key]; dup {
			t.Fatalf("duplicate dropped identity %s", key)
		}
		out[key] = d.Reason
	}
	return out
}

func TestU17b_RouteV7SignalsForLLM_MinPriority(t *testing.T) {
	cfg := V7Config{MinAIPriority: 50, MaxOutput: 10, MinOutput: 3, CorrelationMaxPerTheme: 3}
	rows := []V7SignalOutput{
		u17bSig("LOW1USDT", V7SetupLeaderMomentumLong, V7DirLong, 10),
		u17bSig("LOW2USDT", V7SetupPullbackLong, V7DirLong, 49.9),
		u17bSig("KEEPUSDT", V7SetupLeaderMomentumLong, V7DirLong, 50),
		// Filtered rows are dropped by the priority filter but keep the
		// router_filtered label in persistence: they must NOT be
		// attributed router_min_priority here.
		{Symbol: "FILTUSDT", SetupType: V7SetupLeaderMomentumLong, Direction: V7DirLong, Status: V7StatusFiltered, AIPriority: 95},
	}
	confirmed, dropped := RouteV7SignalsForLLM(rows, cfg)
	if len(confirmed) != 1 || confirmed[0].Symbol != "KEEPUSDT" {
		t.Fatalf("confirmed = %v, want [KEEPUSDT]", confirmed)
	}
	reasons := u17bDropReasons(t, dropped)
	if len(reasons) != 2 {
		t.Fatalf("dropped = %v, want exactly the 2 low-priority rows", reasons)
	}
	for _, r := range rows[:2] {
		key := V7RouterDropKey(r)
		if reasons[key] != V7RouterDropMinPriority {
			t.Fatalf("%s reason = %s, want router_min_priority", r.Symbol, reasons[key])
		}
	}
	// The Filtered row is in neither set: not confirmed, not
	// min-priority-dropped.
	for key := range reasons {
		if len(key) >= 8 && key[:8] == "FILTUSDT" {
			t.Fatalf("Filtered row must not carry router_min_priority: %s", key)
		}
	}
}

func TestU17b_RouteV7SignalsForLLM_CorrelationCap(t *testing.T) {
	cfg := V7Config{MinAIPriority: 50, MaxOutput: 10, MinOutput: 3, CorrelationMaxPerTheme: 3}
	rows := []V7SignalOutput{
		u17bSig("AUSDT", V7SetupLeaderMomentumLong, V7DirLong, 90),
		u17bSig("BUSDT", V7SetupTrendBreakoutLong, V7DirLong, 80),
		u17bSig("CUSDT", V7SetupDisplacementLong, V7DirLong, 70),
		u17bSig("DUSDT", V7SetupAltLadderLong, V7DirLong, 60),
	}
	confirmed, dropped := RouteV7SignalsForLLM(rows, cfg)
	if len(confirmed) != 3 {
		t.Fatalf("confirmed = %d, want 3 (per-theme cap)", len(confirmed))
	}
	reasons := u17bDropReasons(t, dropped)
	if len(reasons) != 1 {
		t.Fatalf("dropped = %v, want exactly DUSDT", reasons)
	}
	key := V7RouterDropKey(u17bSig("DUSDT", V7SetupAltLadderLong, V7DirLong, 0))
	if reasons[key] != V7RouterDropCorrelationCap {
		t.Fatalf("DUSDT reason = %s, want router_correlation_cap", reasons[key])
	}
}

func TestU17b_RouteV7SignalsForLLM_MaxOutputCap(t *testing.T) {
	cfg := V7Config{MinAIPriority: 50, MaxOutput: 10, MinOutput: 3, CorrelationMaxPerTheme: 3}
	// 12 rows, 4 themes x 3 (all survive correlation), 6 long / 6 short
	// so neither the per-setup (4) nor per-direction (7) diversify cap
	// binds: diversify keeps the top 10 by priority and drops the
	// lowest 2.
	rows := []V7SignalOutput{
		u17bSig("L1USDT", V7SetupLeaderMomentumLong, V7DirLong, 90),
		u17bSig("L2USDT", V7SetupTrendBreakoutLong, V7DirLong, 89),
		u17bSig("L3USDT", V7SetupDisplacementLong, V7DirLong, 88),
		u17bSig("R1USDT", V7SetupPullbackLong, V7DirLong, 87),
		u17bSig("R2USDT", V7SetupPanicReversalLong, V7DirLong, 86),
		u17bSig("R3USDT", V7SetupShortSqueezeLong, V7DirLong, 85),
		u17bSig("S1USDT", V7SetupAltLadderShort, V7DirShort, 84),
		u17bSig("S2USDT", V7SetupBreakdownShort, V7DirShort, 83),
		u17bSig("S3USDT", V7SetupRelativeWeaknessShort, V7DirShort, 82),
		u17bSig("F1USDT", V7SetupFundingReversal, V7DirShort, 81),
		u17bSig("F2USDT", V7SetupFundingReversal, V7DirShort, 80),
		u17bSig("F3USDT", V7SetupFundingReversal, V7DirShort, 79),
	}
	confirmed, dropped := RouteV7SignalsForLLM(rows, cfg)
	if len(confirmed) != 10 {
		t.Fatalf("confirmed = %d, want 10 (MaxOutput)", len(confirmed))
	}
	reasons := u17bDropReasons(t, dropped)
	if len(reasons) != 2 {
		t.Fatalf("dropped = %v, want exactly F2USDT + F3USDT", reasons)
	}
	for _, sym := range []string{"F2USDT", "F3USDT"} {
		key := V7RouterDropKey(u17bSig(sym, V7SetupFundingReversal, V7DirShort, 0))
		if reasons[key] != V7RouterDropMaxOutputCap {
			t.Fatalf("%s reason = %s, want router_max_output_cap", sym, reasons[key])
		}
	}
}

func TestU17b_ConflictDropAttribution(t *testing.T) {
	// Opposite directions, both > 60: the synthetic conflict_watch row
	// keeps the LONG identity; the SHORT row is the final_conflict drop.
	// Same-direction duplicate: only the best survives.
	rows := []V7SignalOutput{
		u17bSig("XUSDT", V7SetupLeaderMomentumLong, V7DirLong, 80),
		u17bSig("XUSDT", V7SetupAltLadderShort, V7DirShort, 70),
		u17bSig("YUSDT", V7SetupLeaderMomentumLong, V7DirLong, 80),
		u17bSig("YUSDT", V7SetupTrendBreakoutLong, V7DirLong, 70),
	}
	resolved := ResolveV7Conflicts(rows)
	dropped := v7RouterDroppedSignals(rows, resolved, V7RouterDropFinalConflict)
	reasons := u17bDropReasons(t, dropped)
	if len(reasons) != 2 {
		t.Fatalf("dropped = %v, want X/SHORT + Y/trend_breakout_long", reasons)
	}
	key := V7RouterDropKey(u17bSig("XUSDT", V7SetupAltLadderShort, V7DirShort, 0))
	if reasons[key] != V7RouterDropFinalConflict {
		t.Fatalf("XUSDT SHORT reason = %s, want router_final_conflict", reasons[key])
	}
	key = V7RouterDropKey(u17bSig("YUSDT", V7SetupTrendBreakoutLong, V7DirLong, 0))
	if reasons[key] != V7RouterDropFinalConflict {
		t.Fatalf("YUSDT trend_breakout_long reason = %s, want router_final_conflict", reasons[key])
	}
	// The conflict_watch synthetic keeps the X/LONG identity: it must not
	// be reported dropped.
	for k := range reasons {
		if k == V7RouterDropKey(u17bSig("XUSDT", V7SetupLeaderMomentumLong, V7DirLong, 0)) {
			t.Fatalf("conflict_watch synthetic identity must not be dropped: %s", k)
		}
	}
}

func TestU17b_IsRouterDropped(t *testing.T) {
	for _, reason := range V7RouterDropReasons() {
		rec := V7SignalRecord{Tier: "REJECTED", TierReason: string(reason), BlockedGate: string(reason)}
		if !rec.IsRouterDropped() {
			t.Fatalf("reason %s should be router-dropped", reason)
		}
	}
	// Legacy BLANK rows (pre-U17b) are router drops by construction.
	if !(&V7SignalRecord{Tier: "", BlockedGate: "router_priority_filtered"}).IsRouterDropped() {
		t.Fatalf("legacy BLANK row should be router-dropped")
	}
	for _, rec := range []V7SignalRecord{
		{Tier: "REJECTED", TierReason: "module_no_match", BlockedGate: "module_no_match"},
		{Tier: "REJECTED", TierReason: "router_filtered", BlockedGate: "router_filtered"},
		{Tier: "REJECTED", TierReason: "kernel_tier_rejected:rr_below_floor"},
		{Tier: "REVIEWABLE"},
		{Tier: "WATCH"},
	} {
		if rec.IsRouterDropped() {
			t.Fatalf("record %+v should NOT be router-dropped", rec)
		}
	}
}

// TestU17b_RouteDetailedDropPartition runs the frozen golden cycle through
// RouteDetailed and asserts the completeness invariant: every native
// matched row is either LLM-facing output or a dropped row with a valid
// reason, never both, never neither.
func TestU17b_RouteDetailedDropPartition(t *testing.T) {
	fixturePath := "testdata/golden/universe-20260726.json"
	fixture, err := LoadV7GoldenFixture(fixturePath)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	result := NewV7Router().RouteDetailed(fixture.Universe, fixture.Regime, fixture.Config)
	outKeys := map[string]bool{}
	for _, s := range result.OutputSignals {
		outKeys[V7RouterDropKey(s)] = true
	}
	dropReasons := u17bDropReasons(t, result.DroppedSignals)
	native := 0
	for _, s := range result.RawSignals {
		if s.SetupType == V7SetupModuleNoMatch || u17aRadarWatchSetups[s.SetupType] {
			continue
		}
		native++
		key := V7RouterDropKey(s)
		_, inOut := outKeys[key]
		_, inDrop := dropReasons[key]
		if inOut == inDrop {
			t.Fatalf("row %s: inOutput=%v inDropped=%v (want exactly one)", key, inOut, inDrop)
		}
	}
	t.Logf("partition: native raw=%d output=%d dropped=%d", native, len(result.OutputSignals), len(result.DroppedSignals))
	if native == 0 {
		t.Fatalf("no native rows in fixture")
	}
}

// --- Run-2 replay ---------------------------------------------------------

// TestU17b_Run2Replay replays the stored Run-2 router inputs through the
// U17b attributed chain and verifies BLANK elimination: every one of the
// 1,631 rows is either a survivor or a dropped row with an exact reason.
// Bucket counts reconcile against the U17a replay (first-failing-stage
// attribution): min_priority 1,140 + correlation/max-output 165 = 1,305
// dropped; survivors 326. Conflict drops are 0 here by construction: the
// stored rows are post-conflict, so final_conflict cannot occur in this
// universe; direction drops are 0 because Run-2 assembled BOTH directions.
func TestU17b_Run2Replay(t *testing.T) {
	inputs, storedSurvivors, storedBlank, cycleTime := u17aLoadRun2(t)
	movers := u17aMoversPerCycle(t, cycleTime)
	cfg := V7Config{MinAIPriority: 50, MaxOutput: 10, MinOutput: 3, CorrelationMaxPerTheme: 3}

	buckets := map[V7RouterDropReason]int{}
	totalInputs, totalSurv := 0, 0
	moverDropped := map[V7RouterDropReason]int{}
	allSurv := map[string]bool{}
	allDropped := map[string]bool{}
	for cyc, rows := range inputs {
		out, dropped := RouteV7SignalsForLLM(rows, cfg)
		totalInputs += len(rows)
		totalSurv += len(out)
		survKeys := map[string]bool{}
		for _, s := range out {
			survKeys[u17aSigID(cyc, s)] = true
			allSurv[u17aSigID(cyc, s)] = true
		}
		for _, d := range dropped {
			buckets[d.Reason]++
			id := u17aSigID(cyc, d.Signal)
			allDropped[id] = true
			if survKeys[id] {
				t.Fatalf("cycle %d: row %s is both survivor and dropped", cyc, id)
			}
			if movers[cyc][d.Signal.Symbol] {
				moverDropped[d.Reason]++
			}
		}
		for _, r := range rows {
			id := u17aSigID(cyc, r)
			if !survKeys[id] && !allDropped[id] {
				t.Fatalf("cycle %d: row %s is neither survivor nor dropped (BLANK would remain)", cyc, id)
			}
		}
	}
	if totalInputs != 1631 {
		t.Fatalf("inputs = %d, want 1631", totalInputs)
	}
	if totalSurv != 326 {
		t.Fatalf("survivors = %d, want 326 (U17a replay)", totalSurv)
	}
	totalDropped := totalInputs - totalSurv
	if totalDropped != 1305 {
		t.Fatalf("dropped = %d, want 1305", totalDropped)
	}
	if buckets[V7RouterDropMinPriority] != 1140 {
		t.Fatalf("min_priority bucket = %d, want 1140", buckets[V7RouterDropMinPriority])
	}
	if buckets[V7RouterDropCorrelationCap]+buckets[V7RouterDropMaxOutputCap] != 165 {
		t.Fatalf("correlation+maxoutput buckets = %d, want 165", buckets[V7RouterDropCorrelationCap]+buckets[V7RouterDropMaxOutputCap])
	}
	if buckets[V7RouterDropFinalConflict] != 0 || buckets[V7RouterDropDirectionFiltered] != 0 {
		t.Fatalf("unexpected conflict/direction drops in replay: %v", buckets)
	}
	// Reconcile against the stored outcomes: every stored BLANK row is
	// either recovered (a survivor now) or dropped with a reason, and
	// every stored survivor is still a survivor except the 1 documented
	// tie-swap loss (cycle 37 XAIUSDT -> ICNTUSDT, U17a §4.4).
	recovered, lost := 0, 0
	for id := range storedBlank {
		if allSurv[id] {
			recovered++
		} else if !allDropped[id] {
			t.Fatalf("stored BLANK row %s is neither survivor nor dropped", id)
		}
	}
	for id := range storedSurvivors {
		if !allSurv[id] {
			lost++
			if !allDropped[id] {
				t.Fatalf("stored survivor %s is neither survivor nor dropped", id)
			}
		}
	}
	if recovered != 105 {
		t.Fatalf("recovered = %d, want 105 (U17a replay)", recovered)
	}
	if lost != 1 {
		t.Fatalf("lost survivors = %d, want 1 (cycle 37 tie swap)", lost)
	}
	keys := make([]V7RouterDropReason, 0, len(buckets))
	for r := range buckets {
		keys = append(keys, r)
	}
	sort.Slice(keys, func(i, j int) bool { return string(keys[i]) < string(keys[j]) })
	for _, r := range keys {
		t.Logf("bucket %s: %d (movers %d)", r, buckets[r], moverDropped[r])
	}
	t.Logf("replay: inputs=%d survivors=%d dropped=%d (blank would be 0)", totalInputs, totalSurv, totalDropped)
}
