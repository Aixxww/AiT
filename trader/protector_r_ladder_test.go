package trader

import (
	"math"
	"testing"
	"time"

	"github.com/Aixxww/AiT/store"
)

// U43 ladder decision fixtures: long, entry 100, planned stop 98
// (StopFrac 0.02 at leverage 10, so 1R = 2.0 price = 20% ROE).
// Initial quantity 100.

func u43Decision(mark float64, mutate func(*positionProtectionState)) (*AutoTrader, *protectorEngine, *positionProtectionState, protectorPos, protectorObs, float64, float64) {
	at := testRiskAutoTrader()
	e := at.protectorEngine()
	state := &positionProtectionState{
		InitialQuantity:       100,
		PlannedStopLossROEPct: -20,
		OpenedAt:              time.Now(),
	}
	if mutate != nil {
		mutate(state)
	}
	pos := state.protectorPos("long", 10)
	o := protectorObs{Symbol: "LADUSDT", Side: "long", Entry: 100, Mark: mark, Qty: 100, Leverage: 10, Now: time.Now(), OpenedAt: state.OpenedAt}
	cur := calculateLeveragedPnLPct("long", 100, mark, 10)
	move := calculateUnleveragedPnLPct("long", 100, mark)
	return at, e, state, pos, o, cur, move
}

func TestU43LadderTP0Closes35OfOriginal(t *testing.T) {
	at, e, state, pos, o, cur, move := u43Decision(101.6, nil) // +0.8R
	dec := at.decideRLadder(e, state, pos, o, cur, move, o.Now)
	if dec.action != protectionTP0 {
		t.Fatalf("expected tp0 at +0.8R, got %q", dec.action)
	}
	if dec.closeAll || math.Abs(dec.closeQty-35) > 1e-9 {
		t.Fatalf("expected partial close of 35 (35%% of original), got qty=%v all=%v", dec.closeQty, dec.closeAll)
	}
}

func TestU43LadderTP1UsesStructuralCap(t *testing.T) {
	// Planned TP1 at 102 => structR 1.0 < 1.25 cap: TP1 fires at +1.0R.
	at, e, state, pos, o, cur, move := u43Decision(102.1, func(s *positionProtectionState) {
		s.TP0Done = true
		s.PlannedTP1 = 102
	})
	dec := at.decideRLadder(e, state, pos, o, cur, move, o.Now)
	if dec.action != protectionTP1 {
		t.Fatalf("expected tp1 at +1.05R with 1.0R structural cap, got %q", dec.action)
	}
	if dec.closeAll || math.Abs(dec.closeQty-45) > 1e-9 {
		t.Fatalf("expected partial close of 45 (45%% of original), got qty=%v all=%v", dec.closeQty, dec.closeAll)
	}
}

func TestU43LadderTP1WaitsBelowCap(t *testing.T) {
	// Planned TP1 at 103 => structR 1.5, capped to 1.25R: +1.1R is not enough.
	at, e, state, pos, o, cur, move := u43Decision(102.2, func(s *positionProtectionState) {
		s.TP0Done = true
		s.PlannedTP1 = 103
	})
	if dec := at.decideRLadder(e, state, pos, o, cur, move, o.Now); dec.action != protectionNone {
		t.Fatalf("expected no action at +1.1R under a 1.25R cap, got %q", dec.action)
	}
}

func TestU43LadderTP2ClosesAll(t *testing.T) {
	at, e, state, pos, o, cur, move := u43Decision(104.2, func(s *positionProtectionState) {
		s.TP0Done = true
		s.TP1Done = true
	})
	dec := at.decideRLadder(e, state, pos, o, cur, move, o.Now)
	if dec.action != protectionTP2 || !dec.closeAll {
		t.Fatalf("expected tp2 close-all at +2.1R, got %q all=%v", dec.action, dec.closeAll)
	}
}

func TestU43LadderHardLossPreemptsWithSlack(t *testing.T) {
	// Early-loss disabled to isolate the backstop: hard -12% ROE,
	// planned stop ROE -20% is wider, so the threshold pushes out to
	// -20% x 1.1 = -22%. Mark 97.7 => -23% ROE: hard loss fires.
	cfg := store.EffectiveProtector(&store.ProtectorConfig{EarlyLossDisabled: true})
	at := testRiskAutoTrader()
	e := newProtectorEngine(cfg)
	state := &positionProtectionState{InitialQuantity: 100, PlannedStopLossROEPct: -20, OpenedAt: time.Now()}
	pos := state.protectorPos("long", 10)
	o := protectorObs{Symbol: "LADUSDT", Side: "long", Entry: 100, Mark: 97.7, Qty: 100, Leverage: 10, Now: time.Now(), OpenedAt: state.OpenedAt}
	cur := calculateLeveragedPnLPct("long", 100, 97.7, 10)
	move := calculateUnleveragedPnLPct("long", 100, 97.7)
	if dec := at.decideRLadder(e, state, pos, o, cur, move, o.Now); dec.action != protectionHardLossClose {
		t.Fatalf("expected hard_loss_close at -23%% ROE, got %q", dec.action)
	}
	// Mark 98.1 => -19% ROE: inside the pushed-out backstop, no action
	// (the resting ladder stop at -1R owns this exit in live trading).
	o.Mark = 98.1
	cur = calculateLeveragedPnLPct("long", 100, 98.1, 10)
	move = calculateUnleveragedPnLPct("long", 100, 98.1)
	if dec := at.decideRLadder(e, state, pos, o, cur, move, o.Now); dec.action != protectionNone {
		t.Fatalf("expected no action at -19%% ROE (inside slack), got %q", dec.action)
	}
}

func TestU43LadderStopRatchetLevels(t *testing.T) {
	fresh := &positionProtectionState{}
	if got := rLadderStopR(fresh, 0); got != -1.0 {
		t.Fatalf("fresh stop = %v, want -1", got)
	}
	afterTP0 := &positionProtectionState{TP0Done: true}
	if got := rLadderStopR(afterTP0, 0.8); got != -0.35 {
		t.Fatalf("post-TP0 stop = %v, want -0.35", got)
	}
	// Pre-TP1 floor: peak 1.6R -> 50% of peak = +0.8R.
	if got := rLadderStopR(afterTP0, 1.6); math.Abs(got-0.8) > 1e-12 {
		t.Fatalf("pre-TP1 floor stop = %v, want 0.8", got)
	}
	afterTP1 := &positionProtectionState{TP0Done: true, TP1Done: true}
	if got := rLadderStopR(afterTP1, 0.7); got != 0.5 {
		t.Fatalf("post-TP1 stop = %v, want 0.5 floor", got)
	}
	// Post-TP1 floor mid-range: peak 0.9R -> 65% of peak = +0.585R.
	if got := rLadderStopR(afterTP1, 0.9); math.Abs(got-0.585) > 1e-12 {
		t.Fatalf("post-TP1 stop = %v, want 0.585", got)
	}
	// Post-TP1 floor: peak 1.6R -> 65% of peak = +1.04R.
	if got := rLadderStopR(afterTP1, 1.6); math.Abs(got-1.04) > 1e-12 {
		t.Fatalf("post-TP1 floor stop = %v, want 1.04", got)
	}
}

// End-to-end through the shared walk harness: a clean run up the
// ladder produces tp0/tp1/tp2 in order, closing 35/45/20.
func TestU43LadderWalkStages(t *testing.T) {
	cfg := store.ProtectorConfig{RLadderEnabled: true}
	in := protectorWalkInput{
		Symbol: "LADUSDT", Side: "long", Entry: 100, Stop: 98,
		TP1: 103, Leverage: 10, Qty: 100,
		Config: &cfg,
		Bars: u14Bars(1_790_000_000_000, [][3]float64{
			{100.0, 100.4, 100.2}, // +0.1R: nothing
			{101.2, 101.8, 101.6}, // +0.8R: TP0
			{102.2, 102.9, 102.6}, // +1.3R: TP1 (cap 1.25R)
			{103.8, 104.4, 104.2}, // +2.1R: TP2
		}),
	}
	res := protectorWalk(in)
	want := []string{"tp0", "tp1", "tp2"}
	if len(res.Actions) != len(want) {
		t.Fatalf("expected actions %v, got %v (exit %q)", want, res.Actions, res.Exit)
	}
	for i := range want {
		if res.Actions[i] != want[i] {
			t.Fatalf("expected actions %v, got %v", want, res.Actions)
		}
	}
	var closed float64
	for _, leg := range res.Legs {
		closed += leg.Qty
	}
	if math.Abs(closed-100) > 1e-6 {
		t.Fatalf("expected the ladder to close the full 100, legs total %v", closed)
	}
}
