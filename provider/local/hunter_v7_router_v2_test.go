package local

import "testing"

func u49Signal(symbol string, setup V7SetupType, liq, prio, entry, stop, tp1 float64) V7SignalOutput {
	return V7SignalOutput{
		Symbol:         symbol,
		SetupType:      setup,
		Direction:      V7DirLong,
		Status:         V7StatusCandidate,
		EntryMode:      V7EntryImmediate,
		LiquidityScore: liq,
		AIPriority:     prio,
		PriceCtx:       &V7PriceContext{Last: entry},
		Invalidation:   V7InvalidationRule{Price: stop},
		TP1Price:       tp1,
	}
}

func TestU49GradesClassesWindows(t *testing.T) {
	if g := RouterV2FamilyGrade(V7SetupAltLadderLong); g != "A" {
		t.Fatalf("alt_ladder grade = %s, want A", g)
	}
	if g := RouterV2FamilyGrade(V7SetupRangeExpansion); g != "B" {
		t.Fatalf("range_expansion grade = %s, want B", g)
	}
	if g := RouterV2FamilyGrade(V7SetupLeaderMomentumLong); g != "C" {
		t.Fatalf("leader grade = %s, want C", g)
	}
	if c := RouterV2SetupClass(V7SetupLeaderMomentumLong); c != "IMPULSE" {
		t.Fatalf("leader class = %s, want IMPULSE", c)
	}
	if c := RouterV2SetupClass(V7SetupTrendBreakoutLong); c != "TRIGGER" {
		t.Fatalf("breakout class = %s, want TRIGGER", c)
	}
	if c := RouterV2SetupClass(V7SetupPanicReversalLong); c != "REVERSAL" {
		t.Fatalf("panic class = %s, want REVERSAL", c)
	}
	if w := RouterV2ClassWindowMinutes(V7SetupLeaderMomentumLong); w != 75 {
		t.Fatalf("impulse window = %d, want 75", w)
	}
	if w := RouterV2ClassWindowMinutes(V7SetupTrendBreakoutLong); w != 30 {
		t.Fatalf("trigger window = %d, want 30", w)
	}
	if w := RouterV2ClassWindowMinutes(V7SetupPanicReversalLong); w != 0 {
		t.Fatalf("reversal window = %d, want 0", w)
	}
}

func TestU49StretchAndPassModes(t *testing.T) {
	ctx := &V7SymbolContext{CurrentPrice: 110, BBMiddle15m: 100, ATR15m: 2.5, ATR1h: 4, Change1h: 1}
	stretch, impulse := RouterV2StretchMetrics(&V7SignalOutput{}, ctx)
	if stretch != 4.0 {
		t.Fatalf("stretch = %v, want 4.0", stretch)
	}
	if impulse != 0.275 {
		t.Fatalf("impulse = %v, want 0.275", impulse)
	}

	mk := func(mode string) V7Config {
		cfg := DefaultV7Config()
		cfg.RouterV2Mode = mode
		return cfg
	}
	// Shadow: verdict stamped, entry mode untouched.
	sig := u49Signal("AAA", V7SetupLeaderMomentumLong, 80, 50, 110, 105, 120)
	applyRouterV2Pass(&sig, ctx, mk("shadow"))
	if !sig.RouterV2Stretched || sig.EntryMode != V7EntryImmediate || sig.Status != V7StatusCandidate {
		t.Fatalf("shadow must stamp only: stretched=%v mode=%s status=%s", sig.RouterV2Stretched, sig.EntryMode, sig.Status)
	}
	// Enforce: stretched -> pullback conditional + wait-confirm.
	sig = u49Signal("AAA", V7SetupLeaderMomentumLong, 80, 50, 110, 105, 120)
	applyRouterV2Pass(&sig, ctx, mk("enforce"))
	if sig.EntryMode != V7EntryBreakout || sig.Status != V7StatusWaitConfirm {
		t.Fatalf("enforce stretch: mode=%s status=%s, want breakout/wait_confirm", sig.EntryMode, sig.Status)
	}
	// Enforce, calm context: IMPULSE class still converts
	// immediate -> pullback; REVERSAL converts to wait_confirm.
	calm := &V7SymbolContext{CurrentPrice: 100, BBMiddle15m: 100, ATR15m: 2.5, ATR1h: 4}
	sig = u49Signal("BBB", V7SetupLeaderMomentumLong, 80, 50, 100, 97, 106)
	applyRouterV2Pass(&sig, calm, mk("enforce"))
	if sig.RouterV2Stretched || sig.EntryMode != V7EntryBreakout {
		t.Fatalf("impulse class policy: stretched=%v mode=%s", sig.RouterV2Stretched, sig.EntryMode)
	}
	sig = u49Signal("CCC", V7SetupPanicReversalLong, 80, 50, 100, 97, 106)
	applyRouterV2Pass(&sig, calm, mk("enforce"))
	if sig.EntryMode != V7EntryWaitConfirm {
		t.Fatalf("reversal class policy: mode=%s, want wait_confirm", sig.EntryMode)
	}
	// Off: nothing stamped.
	sig = u49Signal("AAA", V7SetupLeaderMomentumLong, 80, 50, 110, 105, 120)
	applyRouterV2Pass(&sig, ctx, mk("off"))
	if sig.RouterV2Stretched || sig.RouterV2RoomOK {
		t.Fatalf("off must not stamp: %+v", sig)
	}
}

func TestU49ShortlistRoomSortAndLiquidityFloor(t *testing.T) {
	cfg := DefaultV7Config()
	cfg.RouterV2Mode = "enforce"
	cfg.MinAIPriority = 95 // legacy gate would drop everything below
	// HI-PRIO: priority 99, thin room (tp1 101 vs stop 98 -> room ~0.24)
	hi := u49Signal("HIP", V7SetupLeaderMomentumLong, 90, 99, 100, 98, 101)
	// LO-PRIO: priority 10, wide room (tp1 112 -> room ~5.7)
	lo := u49Signal("LOP", V7SetupLeaderMomentumLong, 90, 10, 100, 98, 112)
	// THIN: below the liquidity floor (0 < 60 < 70)
	thin := u49Signal("THN", V7SetupLeaderMomentumLong, 60, 99, 100, 98, 112)
	out := filterV7SignalsForLLMPriority([]V7SignalOutput{hi, lo, thin}, cfg)
	if len(out) != 2 {
		t.Fatalf("kept %d signals, want 2 (floor drops THN, no priority gate)", len(out))
	}
	if out[0].Symbol != "LOP" || out[1].Symbol != "HIP" {
		t.Fatalf("order = %s,%s, want LOP,HIP (room desc)", out[0].Symbol, out[1].Symbol)
	}
	// Legacy mode unchanged: the priority gate applies (LOP
	// dropped), the liquidity floor does not (THN kept).
	cfg.RouterV2Mode = "shadow"
	out = filterV7SignalsForLLMPriority([]V7SignalOutput{hi, lo, thin}, cfg)
	if len(out) != 2 {
		t.Fatalf("legacy shortlist kept %d, want 2 (HIP+THN)", len(out))
	}
	for _, s := range out {
		if s.Symbol == "LOP" {
			t.Fatalf("legacy shortlist must drop LOP at the priority gate")
		}
	}
}
