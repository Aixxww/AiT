package trader

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/store"
)

// U37 shadow tests. Fixture geometry: leverage 10, planned stop ROE
// -40% (a 4% stop), so R = ROE / 40 (ROE 40% = +1R, ROE 4% = +0.1R).

func u37ShadowFixture() (*protectorEngine, *positionProtectionState, protectorPos, protectorObs) {
	e := newProtectorEngine(store.EffectiveProtector(nil))
	state := &positionProtectionState{PlannedStopLossROEPct: -40}
	pos := state.protectorPos("LONG", 10)
	o := protectorObs{
		Symbol: "TESTUSDT", Side: "LONG", Entry: 100, Mark: 100,
		OpenedAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Now:      time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC),
	}
	return e, state, pos, o
}

func u37CandidateIDs(events []givebackShadowEvent) map[string]givebackShadowEvent {
	m := make(map[string]givebackShadowEvent)
	for _, ev := range events {
		m[ev.Candidate] = ev
	}
	return m
}

func TestU37Shadow_S1FiresAtQuarterGiveback(t *testing.T) {
	e, state, pos, o := u37ShadowFixture()
	state.PeakPnLPct = 16                             // +0.4R peak
	events := e.evalGivebackShadow(state, pos, 12, o) // cur +0.3R, giveback 25%
	got := u37CandidateIDs(events)
	ev, ok := got["S1"]
	if !ok {
		t.Fatalf("S1 did not fire, got %v", got)
	}
	if ev.ExitR < 0.299 || ev.ExitR > 0.301 {
		t.Fatalf("S1 exit_r = %v, want ~0.3", ev.ExitR)
	}
	if _, ok := got["S2"]; ok {
		t.Fatalf("S2 (arm 0.5R) must not fire at peak 0.4R")
	}
	// Fire-once: same step again yields nothing.
	if again := e.evalGivebackShadow(state, pos, 12, o); len(again) != 0 {
		t.Fatalf("second eval fired again: %v", again)
	}
}

func TestU37Shadow_NoFireAboveGivebackLine(t *testing.T) {
	e, state, pos, o := u37ShadowFixture()
	state.PeakPnLPct = 16 // +0.4R
	// cur +0.35R: giveback 12.5% < 25% -> nothing fires.
	if events := e.evalGivebackShadow(state, pos, 14, o); len(events) != 0 {
		t.Fatalf("fired above the giveback line: %v", events)
	}
}

func TestU37Shadow_S4EarlyLockControl(t *testing.T) {
	e, state, pos, o := u37ShadowFixture()
	state.PeakPnLPct = 40                             // +1.0R
	events := e.evalGivebackShadow(state, pos, 40, o) // cur == peak
	got := u37CandidateIDs(events)
	ev, ok := got["S4"]
	if !ok {
		t.Fatalf("S4 (arm 1R, G=0) did not fire at peak 1R, got %v", got)
	}
	if ev.ExitR < 0.999 || ev.ExitR > 1.001 {
		t.Fatalf("S4 exit_r = %v, want ~1.0", ev.ExitR)
	}
	// S3 (arm 1R, G=25%) must not fire with zero giveback.
	if _, ok := got["S3"]; ok {
		t.Fatalf("S3 must not fire at zero giveback")
	}
}

func TestU37Shadow_DeepGivebackFiresLadder(t *testing.T) {
	e, state, pos, o := u37ShadowFixture()
	state.PeakPnLPct = 80                             // +2.0R
	events := e.evalGivebackShadow(state, pos, 40, o) // cur +1.0R, giveback 50%
	got := u37CandidateIDs(events)
	for _, id := range []string{"S1", "S2", "S3", "S4", "S5"} {
		if _, ok := got[id]; !ok {
			t.Fatalf("%s did not fire at peak 2R / giveback 50%%, got %v", id, got)
		}
	}
}

func TestU37Shadow_NoPlannedStopNoFire(t *testing.T) {
	e := newProtectorEngine(store.EffectiveProtector(nil))
	state := &positionProtectionState{} // PlannedStopLossROEPct = 0
	pos := state.protectorPos("LONG", 10)
	o := protectorObs{Symbol: "TESTUSDT", Side: "LONG", Entry: 100, Mark: 90, Now: time.Now(), OpenedAt: time.Now()}
	state.PeakPnLPct = 80
	if events := e.evalGivebackShadow(state, pos, 0, o); len(events) != 0 {
		t.Fatalf("fired without a planned stop: %v", events)
	}
}

func TestU37Shadow_DisabledConfig(t *testing.T) {
	cfg := store.EffectiveProtector(nil)
	cfg.GivebackShadowDisabled = true
	e := newProtectorEngine(cfg)
	state := &positionProtectionState{PlannedStopLossROEPct: -40}
	pos := state.protectorPos("LONG", 10)
	o := protectorObs{Symbol: "TESTUSDT", Side: "LONG", Entry: 100, Mark: 100, Now: time.Now(), OpenedAt: time.Now()}
	state.PeakPnLPct = 80
	if events := e.evalGivebackShadow(state, pos, 40, o); len(events) != 0 {
		t.Fatalf("fired while disabled: %v", events)
	}
	if len(state.givebackShadowFired) != 0 {
		t.Fatalf("disabled eval marked candidates fired")
	}
}

func TestU37Shadow_PeakBuildsAcrossSteps(t *testing.T) {
	e, state, pos, o := u37ShadowFixture()
	// Step 1: peak +0.2R, nothing armed.
	state.PeakPnLPct = 8
	if events := e.evalGivebackShadow(state, pos, 8, o); len(events) != 0 {
		t.Fatalf("fired below every arm: %v", events)
	}
	// Step 2: peak rises to +0.6R, cur +0.45R (giveback 25%): S1+S2 fire.
	state.PeakPnLPct = 24
	events := e.evalGivebackShadow(state, pos, 18, o)
	got := u37CandidateIDs(events)
	if _, ok := got["S1"]; !ok {
		t.Fatalf("S1 did not fire on the rising-peak path, got %v", got)
	}
	if _, ok := got["S2"]; !ok {
		t.Fatalf("S2 did not fire on the rising-peak path, got %v", got)
	}
	if _, ok := got["S3"]; ok {
		t.Fatalf("S3 (arm 1R) must not fire at peak 0.6R")
	}
}
