package trader

// U29: exit-side overhaul (2026-12-01 SYRUP/TRUMP postmortem).
//   A. A position with planned TP prices takes TP1/TP2 from those
//      prices, not from the ROE staircase (+6%/+12% ROE fired long
//      before the planned prices and bled winners out in slices).
//      Profit-lock givebacks become post-TP1 protection and the
//      pre-TP1 givebacks stand down for such positions.
//   B. TP0 closes 20% (was 35%), and neither the post-TP0 breakeven
//      rebuild nor the profit floor may tighten the remainder before
//      TP1: the floor at a +5% ROE peak stopped out TRUMP's remainder
//      at +0.17R after a +5.17% ROE peak.
// Positions without planned prices keep the legacy behavior exactly.

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/store"
)

func u29Engine() *protectorEngine {
	return newProtectorEngine(store.EffectiveProtector(nil))
}

func TestU29PlannedTP1TP2ByPriceNotROE(t *testing.T) {
	now := time.Now()
	e := u29Engine()

	// Planned long, 5x, entry 100: TP1 price 103, TP2 106. At +6.5%
	// ROE with a 1.3% move the legacy staircase fires TP1 (level and
	// minimum move both met); the plan must not.
	planned := &positionProtectionState{
		InitialQuantity:       1,
		PlannedStopLossROEPct: -25,
		PlannedTP1:            103,
		PlannedTP2:            106,
		OpenedAt:              now.Add(-time.Hour),
	}
	pos := planned.protectorPos("long", 5)
	if a, _ := e.choose(planned, pos, 6.5, 1.3, now); a != protectionNone {
		t.Fatalf("planned: ROE-level TP1 must stand down, got %q", a)
	}
	// The planned price itself still takes TP1.
	if a, _ := e.chooseWithPrices(planned, pos, 6.5, 1.3, 103, now); a != protectionTP1 {
		t.Fatalf("planned: mark at TP1 price must fire TP1, got %q", a)
	}
	// TP2 likewise: +13% ROE is past the legacy +12% level but TP2 is
	// the 106 price.
	planned2 := &positionProtectionState{
		InitialQuantity:       1,
		PlannedStopLossROEPct: -25,
		PlannedTP1:            103,
		PlannedTP2:            106,
		TP0Done:               true,
		TP1Done:               true,
		OpenedAt:              now.Add(-time.Hour),
	}
	pos2 := planned2.protectorPos("long", 5)
	if a, _ := e.choose(planned2, pos2, 13, 2.6, now); a != protectionNone {
		t.Fatalf("planned: ROE-level TP2 must stand down, got %q", a)
	}
	if a, _ := e.chooseWithPrices(planned2, pos2, 13, 2.6, 106, now); a != protectionTP2 {
		t.Fatalf("planned: mark at TP2 price must fire TP2, got %q", a)
	}

	// Unplanned positions keep the staircase: +6.5% ROE fires TP1.
	legacy := &positionProtectionState{
		InitialQuantity:       1,
		PlannedStopLossROEPct: -25,
		OpenedAt:              now.Add(-time.Hour),
	}
	lpos := legacy.protectorPos("long", 5)
	if a, _ := e.choose(legacy, lpos, 6.5, 1.3, now); a != protectionTP1 {
		t.Fatalf("legacy: ROE-level TP1 must still fire, got %q", a)
	}
}

func TestU29ProfitLockPostTP1Only(t *testing.T) {
	now := time.Now()
	e := u29Engine()
	// Peak +20% ROE, current +10.5% (47.5% drawdown): the high profit
	// lock fires for legacy positions and for planned positions after
	// TP1, but must not cut a planned runner before TP1.
	mk := func(plannedTP1 float64, tp1Done bool) *positionProtectionState {
		return &positionProtectionState{
			InitialQuantity:       1,
			PlannedStopLossROEPct: -25,
			PlannedTP1:            plannedTP1,
			PeakPnLPct:            20,
			TP0Done:               true,
			TP1Done:               tp1Done,
			OpenedAt:              now.Add(-time.Hour),
		}
	}
	legacy := mk(0, false)
	if a, _ := e.choose(legacy, legacy.protectorPos("long", 10), 10.5, 1.05, now); a != protectionGivebackClose {
		t.Fatalf("legacy: profit lock must fire, got %q", a)
	}
	pre := mk(103, false)
	if a, _ := e.choose(pre, pre.protectorPos("long", 10), 10.5, 1.05, now); a != protectionNone {
		t.Fatalf("planned pre-TP1: profit lock must stand down, got %q", a)
	}
	post := mk(103, true)
	if a, _ := e.choose(post, post.protectorPos("long", 10), 10.5, 1.05, now); a != protectionGivebackClose {
		t.Fatalf("planned post-TP1: profit lock must fire, got %q", a)
	}
}

func TestU29PreTP1GivebackGated(t *testing.T) {
	now := time.Now()
	e := u29Engine()
	// 5x long, peak +5.8% ROE, current +5.5% (move 1.1%): below the
	// TP1 ROE level (6%) but past the second-chance level (5.4%) with
	// the minimum move met, so legacy rule 10 fires. A planned
	// position must hold for its TP1 price instead.
	mk := func(plannedTP1 float64) *positionProtectionState {
		return &positionProtectionState{
			InitialQuantity:       1,
			PlannedStopLossROEPct: -25,
			PlannedTP1:            plannedTP1,
			PeakPnLPct:            5.8,
			TP0Done:               true,
			OpenedAt:              now.Add(-30 * time.Minute),
		}
	}
	legacy := mk(0)
	if a, _ := e.choose(legacy, legacy.protectorPos("long", 5), 5.5, 1.1, now); a != protectionGivebackClose {
		t.Fatalf("legacy: pre-TP1 giveback must fire, got %q", a)
	}
	planned := mk(103)
	if a, _ := e.choose(planned, planned.protectorPos("long", 5), 5.5, 1.1, now); a != protectionNone {
		t.Fatalf("planned: pre-TP1 giveback must stand down, got %q", a)
	}
}

func TestU29EffectiveProfitFloor(t *testing.T) {
	e := u29Engine()
	mk := func(plannedTP1 float64, tp1Done bool) (*positionProtectionState, protectorPos) {
		st := &positionProtectionState{
			InitialQuantity:       1,
			PlannedStopLossROEPct: -25,
			PlannedTP1:            plannedTP1,
			TP1Done:               tp1Done,
		}
		return st, st.protectorPos("long", 10)
	}
	// TRUMP shape: peak +5.17% ROE. Legacy floor locks at the +3% ROE
	// net buffer -> 100.30. A planned pre-TP1 position gets no floor.
	near := func(got, want float64) bool {
		d := got - want
		return d < 0.0001 && d > -0.0001
	}
	st0, pos0 := mk(0, false)
	st0.PeakPnLPct = 5.17
	if got := e.effectiveProfitFloor(st0, pos0, 100); !near(got, 100.30) {
		t.Fatalf("legacy floor at peak 5.17: want 100.30, got %.6f", got)
	}
	st, pos := mk(103, false)
	st.PeakPnLPct = 5.17
	if got := e.effectiveProfitFloor(st, pos, 100); got != 0 {
		t.Fatalf("planned pre-TP1 floor at peak 5.17: want 0, got %.4f", got)
	}
	st.PeakPnLPct = 16 // past the high profit-lock peak: floor engages
	if got := e.effectiveProfitFloor(st, pos, 100); !near(got, 100.72) {
		t.Fatalf("planned pre-TP1 floor at peak 16: want 100.72, got %.6f", got)
	}
	st2, pos2 := mk(103, true)
	st2.PeakPnLPct = 5.17
	if got := e.effectiveProfitFloor(st2, pos2, 100); !near(got, 100.30) {
		t.Fatalf("planned post-TP1 floor at peak 5.17: want 100.30, got %.6f", got)
	}
}

func TestU29PartialRebuildStopPrice(t *testing.T) {
	long := &positionProtectionState{ActiveStopLoss: 98, DynamicStop: 97.5}
	if got := partialRebuildStopPrice(long, "long", 100, 0.001, true); got != 98 {
		t.Fatalf("deferred long: want kept active stop 98, got %.4f", got)
	}
	if got := partialRebuildStopPrice(long, "long", 100, 0.001, false); got != 100.1 {
		t.Fatalf("breakeven long: want 100.1, got %.4f", got)
	}
	bare := &positionProtectionState{}
	if got := partialRebuildStopPrice(bare, "long", 100, 0.001, true); got != 100.1 {
		t.Fatalf("deferred with no active stop: want breakeven fallback 100.1, got %.4f", got)
	}
	short := &positionProtectionState{ActiveStopLoss: 102, DynamicStop: 102.5}
	if got := partialRebuildStopPrice(short, "short", 100, 0.001, true); got != 102 {
		t.Fatalf("deferred short: want kept active stop 102, got %.4f", got)
	}
}

func TestU29TP0CloseRatio(t *testing.T) {
	e := u29Engine()
	ratio, _, ok := e.partial(protectionTP0)
	if !ok || ratio != 0.20 {
		t.Fatalf("TP0 close ratio: want 0.20, got %.4f (ok=%v)", ratio, ok)
	}
}
