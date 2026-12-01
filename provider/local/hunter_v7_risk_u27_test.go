package local

import "testing"

// U27: directional extension must be priced by AssessV7Risk. Before U27 a
// +22.9% 24h long stretched +13% above its 15m EMA99 scored risk 0
// (USELESSUSDT 2026-12-01) because the first volatility band starts at
// |change24h| > 25 and no EMA-stretch term existed.
func TestU27AssessV7RiskExtension(t *testing.T) {
	mkSig := func(dir V7Direction) *V7SignalOutput {
		return &V7SignalOutput{Symbol: "USELESSUSDT", Direction: dir}
	}
	hasTag := func(sig *V7SignalOutput, tag string) bool {
		for _, tg := range sig.RiskTags {
			if tg == tag {
				return true
			}
		}
		return false
	}

	// USELESS counterfactual: +22.85% 24h, price 0.0923 vs EMA99 0.08143
	// (+13.35% stretch) -> 10 (move) + 20 (stretch) = 30, both tags.
	ctx := &V7SymbolContext{CurrentPrice: 0.0923, Change24h: 22.85, EMA99_15m: 0.08143}
	sig := mkSig(V7DirLong)
	if got := AssessV7Risk(sig, ctx); got != 30 {
		t.Fatalf("risk = %.1f, want 30", got)
	}
	if !hasTag(sig, V7RiskTagExtensionMove24h) || !hasTag(sig, V7RiskTagExtensionEMAStretch) {
		t.Fatalf("tags = %v, want both extension tags", sig.RiskTags)
	}

	// Mild extension: +21% move, +9% stretch -> 10 + 10 = 20.
	ctx = &V7SymbolContext{CurrentPrice: 1.09, Change24h: 21, EMA99_15m: 1.0}
	sig = mkSig(V7DirLong)
	if got := AssessV7Risk(sig, ctx); got != 20 {
		t.Fatalf("risk = %.1f, want 20", got)
	}

	// Below both thresholds: no extension points, no tags.
	ctx = &V7SymbolContext{CurrentPrice: 1.079, Change24h: 19.9, EMA99_15m: 1.0}
	sig = mkSig(V7DirLong)
	if got := AssessV7Risk(sig, ctx); got != 0 {
		t.Fatalf("risk = %.1f, want 0", got)
	}
	if hasTag(sig, V7RiskTagExtensionMove24h) || hasTag(sig, V7RiskTagExtensionEMAStretch) {
		t.Fatalf("tags = %v, want none", sig.RiskTags)
	}

	// Short mirror: -22.85% 24h, price 13.35% below EMA99 -> 30, both tags.
	ctx = &V7SymbolContext{CurrentPrice: 0.08143, Change24h: -22.85, EMA99_15m: 0.09403}
	sig = mkSig(V7DirShort)
	if got := AssessV7Risk(sig, ctx); got != 30 {
		t.Fatalf("short risk = %.1f, want 30", got)
	}
	if !hasTag(sig, V7RiskTagExtensionMove24h) || !hasTag(sig, V7RiskTagExtensionEMAStretch) {
		t.Fatalf("short tags = %v, want both extension tags", sig.RiskTags)
	}

	// Direction discipline: a LONG after a -22% day is not "extended" in
	// its own direction; section 8 adds nothing (section 1 bands aside,
	// |change| 22 < 25 so the total stays 0).
	ctx = &V7SymbolContext{CurrentPrice: 1.0, Change24h: -22, EMA99_15m: 1.30}
	sig = mkSig(V7DirLong)
	if got := AssessV7Risk(sig, ctx); got != 0 {
		t.Fatalf("counter-direction risk = %.1f, want 0", got)
	}
}
