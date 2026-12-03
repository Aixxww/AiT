package trader

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/store"
)

// U44: the strict scoreboard walk must (a) mirror the legacy OD-2
// walk verdict-for-verdict on identical native bars, (b) ignore
// snapshot bars entirely, and (c) key backfill bars by open time
// (the adapter stamps close time). Plus the taint path end to end.

func u44Signal() *TrackedSignal {
	return &TrackedSignal{
		RecordID:   1,
		Symbol:     "TESTUSDT",
		Direction:  "LONG",
		SetupType:  "ignition",
		SignalTime: time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC),
		StopPrice:  98,
		TP1Price:   103,
		Status:     TrackedActive,
	}
}

// bars as (open, high, low, close) at consecutive minutes from 00:01.
var u44Bars = [][4]float64{
	{100, 100.5, 99.5, 100},  // 00:01 anchor bar, E=100
	{100, 101, 99, 100.5},    // 00:02 nothing
	{100.5, 104, 97.5, 98.2}, // 00:03 touches BOTH stop and TP1 -> stop first
}

func TestU44StrictWalkMirrorsLegacy(t *testing.T) {
	tr := NewSignalOutcomeTracker(nil, nil)
	legacy := u44Signal()
	strict := u44Signal()
	base := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	for i, b := range u44Bars {
		open := base.Add(time.Duration(i) * time.Minute)
		tr.stepFeeNet(legacy, TrackedCandle{T: open, Open: b[0], High: b[1], Low: b[2], Close: b[3]})
		// Backfill adapter stamps the CLOSE time: open+1m.
		tr.stepStrictFeeNet(strict, TrackedCandle{T: open.Add(time.Minute), Open: b[0], High: b[1], Low: b[2], Close: b[3], Source: TrackedCandleSourceBackfill})
	}
	if legacy.FeeNetOutcome != store.V7FeeNetStop {
		t.Fatalf("legacy outcome = %q, want stop (test premise)", legacy.FeeNetOutcome)
	}
	if strict.StrictOutcome != legacy.FeeNetOutcome {
		t.Fatalf("strict outcome = %q, legacy = %q", strict.StrictOutcome, legacy.FeeNetOutcome)
	}
	if strict.StrictR == nil || legacy.FeeNetR == nil || *strict.StrictR != *legacy.FeeNetR {
		t.Fatalf("strict R = %v, legacy R = %v", strict.StrictR, legacy.FeeNetR)
	}
	if strict.StrictEntry != legacy.FeeNetEntry {
		t.Fatalf("strict entry = %v, legacy entry = %v", strict.StrictEntry, legacy.FeeNetEntry)
	}
}

func TestU44StrictIgnoresSnapshotBars(t *testing.T) {
	tr := NewSignalOutcomeTracker(nil, nil)
	sig := u44Signal()
	base := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	// Snapshot bars claim a clean TP1 path (the BLUAI pattern: the
	// sparse feed never printed the stop touch).
	for i, b := range [][4]float64{{100, 100.5, 99.5, 100}, {100, 103.5, 99.8, 103.2}} {
		open := base.Add(time.Duration(i) * time.Minute)
		if tr.stepStrictFeeNet(sig, TrackedCandle{T: open.Add(time.Minute), Open: b[0], High: b[1], Low: b[2], Close: b[3], Source: TrackedCandleSourceSnapshot}) {
			t.Fatalf("snapshot bar %d advanced the strict walk", i)
		}
	}
	if sig.StrictOutcome != "" || sig.StrictAnchored {
		t.Fatalf("strict walk moved on snapshot bars: outcome=%q anchored=%v", sig.StrictOutcome, sig.StrictAnchored)
	}
	// The native bars tell the truth: anchor, then a stop touch.
	for i, b := range u44Bars {
		open := base.Add(time.Duration(i) * time.Minute)
		tr.stepStrictFeeNet(sig, TrackedCandle{T: open.Add(time.Minute), Open: b[0], High: b[1], Low: b[2], Close: b[3], Source: TrackedCandleSourceBackfill})
	}
	if sig.StrictOutcome != store.V7FeeNetStop {
		t.Fatalf("strict outcome = %q, want stop", sig.StrictOutcome)
	}
}

func TestU44StrictAnchorUsesOpenTime(t *testing.T) {
	tr := NewSignalOutcomeTracker(nil, nil)
	sig := u44Signal()
	// Bar closing at 00:01 opened at 00:00 — before placeMin (00:01);
	// it must not anchor the walk.
	tr.stepStrictFeeNet(sig, TrackedCandle{
		T:    time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC),
		Open: 50, High: 50, Low: 50, Close: 50, Source: TrackedCandleSourceBackfill,
	})
	if sig.StrictAnchored {
		t.Fatal("bar from the signal minute anchored the strict walk")
	}
	// Bar closing at 00:02 opened at 00:01 = placeMin: anchors.
	tr.stepStrictFeeNet(sig, TrackedCandle{
		T:    time.Date(2026, 1, 1, 0, 2, 0, 0, time.UTC),
		Open: 100, High: 100.5, Low: 99.5, Close: 100, Source: TrackedCandleSourceBackfill,
	})
	if !sig.StrictAnchored || sig.StrictEntry != 100 {
		t.Fatalf("anchored=%v entry=%v, want anchored at 100", sig.StrictAnchored, sig.StrictEntry)
	}
}

func TestU44MarkTaintedScopesToCycleAndEmits(t *testing.T) {
	tr := NewSignalOutcomeTracker(nil, func(string) float64 { return 100 })
	tr.SetCandleBackfillSource(func(string, time.Time, time.Time) []TrackedCandle { return nil })
	var outcomes []TrackedOutcome
	tr.SetOutcomeCallback(func(o TrackedOutcome) { outcomes = append(outcomes, o) })

	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cycleStart := old.Add(2 * time.Hour)
	if ok, _ := tr.RegisterWithMeta(TrackedSignalMeta{}, 11, "TESTUSDT", "LONG", "ignition", "WATCH", 100, 98, 101, 103, 105, old); !ok {
		t.Fatal("register old signal")
	}
	if ok, _ := tr.RegisterWithMeta(TrackedSignalMeta{}, 12, "TESTUSDT", "LONG", "ignition", "WATCH", 100, 98, 101, 103, 105, cycleStart.Add(time.Minute)); !ok {
		t.Fatal("register cycle signal")
	}
	tr.MarkTainted(map[string]bool{"TESTUSDT": true}, cycleStart)
	tr.TickNow()

	var oldOut, newOut *TrackedOutcome
	for i := range outcomes {
		switch outcomes[i].RecordID {
		case 11:
			oldOut = &outcomes[i]
		case 12:
			newOut = &outcomes[i]
		}
	}
	if newOut == nil || !newOut.TaintedForLearning {
		t.Fatalf("cycle signal outcome missing or untainted: %+v", newOut)
	}
	if oldOut != nil && oldOut.TaintedForLearning {
		t.Fatal("pre-cycle signal was tainted")
	}
}
