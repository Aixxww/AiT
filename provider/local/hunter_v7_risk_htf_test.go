package local

import (
	"testing"

	"github.com/Aixxww/AiT/store"
)

// U34 (C3'): deterministic higher-timeframe structure conflict tag.
func TestU34StampV7HTFStructureConflict(t *testing.T) {
	// LONG with price below the 15m VWAP: conflict (the AGT pattern).
	sig := &V7SignalOutput{Direction: V7DirLong}
	ctx := &V7SymbolContext{CurrentPrice: 0.99, VWAP15m: 1.0, EMA20_1h: 1.0, EMA60_1h: 0.99}
	if !StampV7HTFStructureConflict(sig, ctx) {
		t.Fatal("long below 15m VWAP should be stamped")
	}
	found := false
	for _, tag := range sig.RiskTags {
		if tag == store.V7RiskTagHTFStructureConflict {
			found = true
		}
	}
	if !found {
		t.Fatalf("tag missing in %v", sig.RiskTags)
	}
	// Idempotent.
	if !StampV7HTFStructureConflict(sig, ctx) {
		t.Fatal("second stamp should still report conflict")
	}
	count := 0
	for _, tag := range sig.RiskTags {
		if tag == store.V7RiskTagHTFStructureConflict {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("tag duplicated: %v", sig.RiskTags)
	}

	// LONG aligned with structure: no tag.
	sig2 := &V7SignalOutput{Direction: V7DirLong}
	ctx2 := &V7SymbolContext{CurrentPrice: 1.01, VWAP15m: 1.0, EMA20_1h: 1.0, EMA60_1h: 0.99}
	if StampV7HTFStructureConflict(sig2, ctx2) {
		t.Fatal("aligned long must not be stamped")
	}

	// SHORT against a rising 1h structure: conflict via the EMA leg.
	sig3 := &V7SignalOutput{Direction: V7DirShort}
	ctx3 := &V7SymbolContext{CurrentPrice: 1.0, VWAP15m: 0, EMA20_1h: 1.0, EMA60_1h: 0.99}
	if !StampV7HTFStructureConflict(sig3, ctx3) {
		t.Fatal("short against rising 1h EMA structure should be stamped")
	}

	// Missing data must not fabricate a conflict.
	sig4 := &V7SignalOutput{Direction: V7DirLong}
	if StampV7HTFStructureConflict(sig4, &V7SymbolContext{}) {
		t.Fatal("empty context must not be stamped")
	}
}
