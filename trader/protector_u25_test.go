package trader

// U25: EarlyLossDisabled turns off only the early-loss branch of
// protector rule 1; the hard-loss backstop keeps firing.

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/store"
)

func TestU25EarlyLossDisabled(t *testing.T) {
	now := time.Now()
	// CVC-shaped position: opened 5 minutes ago, planned stop ROE -21%
	// (2.1% price at 10x), currently at -9% ROE — inside the early-loss
	// line (-8%) but far from the slack-pushed backstop (-23.1%).
	state := &positionProtectionState{
		InitialQuantity:       1,
		PlannedStopLossROEPct: -21,
		OpenedAt:              now.Add(-5 * time.Minute),
	}
	pos := state.protectorPos("long", 10)

	enabled := newProtectorEngine(store.EffectiveProtector(nil))
	if a, _ := enabled.choose(state, pos, -9, -0.9, now); a != protectionHardLossClose {
		t.Fatalf("enabled: early loss must fire at -9%% ROE in the window, got %q", a)
	}

	disabled := newProtectorEngine(store.EffectiveProtector(&store.ProtectorConfig{EarlyLossDisabled: true}))
	if a, _ := disabled.choose(state, pos, -9, -0.9, now); a == protectionHardLossClose {
		t.Fatal("disabled: early loss must not fire at -9% ROE in the window")
	}
	// The backstop still fires beyond plan x slack (-21 x 1.1 = -23.1).
	if a, _ := disabled.choose(state, pos, -24, -2.4, now); a != protectionHardLossClose {
		t.Fatalf("disabled: hard-loss backstop must still fire at -24%%, got %q", a)
	}

	// No planned stop: flat -12% backstop; early line at -8% in window.
	noPlan := &positionProtectionState{InitialQuantity: 1, OpenedAt: now.Add(-5 * time.Minute)}
	noPlanPos := noPlan.protectorPos("long", 10)
	if a, _ := enabled.choose(noPlan, noPlanPos, -9, -0.9, now); a != protectionHardLossClose {
		t.Fatalf("enabled, no plan: early loss must fire at -9%%, got %q", a)
	}
	if a, _ := disabled.choose(noPlan, noPlanPos, -9, -0.9, now); a == protectionHardLossClose {
		t.Fatal("disabled, no plan: -9% must not fire hard loss (backstop is -12%)")
	}
	if a, _ := disabled.choose(noPlan, noPlanPos, -13, -1.3, now); a != protectionHardLossClose {
		t.Fatalf("disabled, no plan: backstop must fire at -13%%, got %q", a)
	}
}
