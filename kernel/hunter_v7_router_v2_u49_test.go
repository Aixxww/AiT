package kernel

import "testing"

// U49: under router v2 enforce (unified=true), a Task-2 candidate
// loses its exemptions — the required-confirmation wait applies
// and the native tier rules decide. Legacy mode is byte-identical
// to the pre-U49 function.
func TestU49T2UnifiedRouting(t *testing.T) {
	g := defaultGeometry()
	coin := t2Coin("ignition_early_long", "TRIGGERED")
	coin.V7RequiredConfirms = []string{"live_price_in_entry_zone"}
	coin.V7ConfirmSummary = nil

	legacyTier, legacyReason := classifyHunterV7CandidateTierWithGeometry(coin, g)
	if legacyTier != "REVIEWABLE" || legacyReason != "t2_trigger_triggered" {
		t.Fatalf("legacy T2 = %s/%s, want REVIEWABLE/t2_trigger_triggered", legacyTier, legacyReason)
	}
	modeTier, modeReason := classifyHunterV7CandidateTierWithGeometryMode(coin, g, false)
	if modeTier != legacyTier || modeReason != legacyReason {
		t.Fatalf("mode(false) = %s/%s, want legacy %s/%s", modeTier, modeReason, legacyTier, legacyReason)
	}
	uniTier, uniReason := classifyHunterV7CandidateTierWithGeometryMode(coin, g, true)
	if uniReason == "t2_trigger_triggered" {
		t.Fatalf("unified T2 still tiered by the T2 rule: %s/%s", uniTier, uniReason)
	}
	// The unification invariant: a unified T2 candidate tiers
	// exactly like the same candidate with the stack cleared
	// (including the native missing-data cap that preempts the
	// confirmation wait for this coin).
	twin := coin
	twin.V7Stack = ""
	twTier, twReason := classifyHunterV7CandidateTierWithGeometry(twin, g)
	if uniTier != twTier || uniReason != twReason {
		t.Fatalf("unified T2 = %s/%s, native twin = %s/%s — must be identical", uniTier, uniReason, twTier, twReason)
	}
	// A native candidate is unaffected by the flag.
	native := stopCoin("", 1.0, 3.0)
	native.V7SetupType = "leader_momentum_long"
	native.V7Status = "candidate"
	native.V7RequiredConfirms = []string{"live_price_in_entry_zone"}
	aTier, aReason := classifyHunterV7CandidateTierWithGeometryMode(native, g, false)
	bTier, bReason := classifyHunterV7CandidateTierWithGeometryMode(native, g, true)
	if aTier != bTier || aReason != bReason {
		t.Fatalf("native changed under unified: %s/%s vs %s/%s", aTier, aReason, bTier, bReason)
	}
}
