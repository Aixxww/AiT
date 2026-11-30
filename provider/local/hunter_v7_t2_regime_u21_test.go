package local

import (
	"testing"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U21 — T2 regime-direction tagging unified with native AssessV7Risk
// ============================================================================

func u21CountTag(tags []string, target string) int {
	n := 0
	for _, tag := range tags {
		if tag == target {
			n++
		}
	}
	return n
}

// TestU21_T2AndNativeRegimeTagExactParity verifies that V7T2Signal.ToV7SignalOutput
// stamps store.V7RiskTagRegimeAgainstDirection under the exact same
// (direction, market_regime) matrix as native AssessV7Risk — including
// counter-trend (LONG+trend_down, SHORT+trend_up), aligned (LONG+trend_up,
// SHORT+trend_down), empty/unknown regimes, and non-directional regimes
// (panic_dump, market_pullback, mania_pump, range, mixed, compression,
// rotation, trend_continuation).
func TestU21_T2AndNativeRegimeTagExactParity(t *testing.T) {
	directions := []V7Direction{V7DirLong, V7DirShort, ""}
	regimes := []V7MarketRegime{
		V7RegimeTrendUp,
		V7RegimeTrendDown,
		V7RegimeTrendContinuation,
		V7RegimeRange,
		V7RegimeCompression,
		V7RegimePanicDump,
		V7RegimePullback,
		V7RegimeManiaPump,
		V7RegimeRotation,
		V7RegimeMixed,
		"",
		V7MarketRegime("BULL"),
		V7MarketRegime("unknown_regime"),
	}

	for _, dir := range directions {
		for _, regime := range regimes {
			name := string(dir) + "_" + string(regime)
			if dir == "" {
				name = "empty_dir_" + string(regime)
			}
			if regime == "" {
				name += "empty_regime"
			}
			t.Run(name, func(t *testing.T) {
				wantStamp := (dir == V7DirLong && regime == V7RegimeTrendDown) ||
					(dir == V7DirShort && regime == V7RegimeTrendUp)

				// 1. Shared predicate.
				if got := V7RegimeAgainstDirection(dir, regime); got != wantStamp {
					t.Fatalf("V7RegimeAgainstDirection(%q, %q) = %v, want %v", dir, regime, got, wantStamp)
				}

				// 2. Native AssessV7Risk path.
				nativeSig := &V7SignalOutput{
					Symbol:       "BTCUSDT",
					Direction:    dir,
					MarketRegime: regime,
				}
				nativeRisk := AssessV7Risk(nativeSig, &V7SymbolContext{})
				nativeCount := u21CountTag(nativeSig.RiskTags, store.V7RiskTagRegimeAgainstDirection)
				wantCount := 0
				if wantStamp {
					wantCount = 1
				}
				if nativeCount != wantCount {
					t.Fatalf("native AssessV7Risk tag count = %d, want %d (tags=%v)", nativeCount, wantCount, nativeSig.RiskTags)
				}
				wantRisk := 0.0
				if wantStamp {
					wantRisk = 15
				}
				if nativeRisk != wantRisk {
					t.Fatalf("native AssessV7Risk score = %v, want %v", nativeRisk, wantRisk)
				}

				// 3. T2 ToV7SignalOutput and ToV7SignalOutputWithLifecycle paths.
				t2Sig := u1Sig("ignition_early_long", string(dir), 85)
				if dir == V7DirShort {
					t2Sig = u1Sig("ignition_early_short", string(dir), 85)
				}
				t2Out := t2Sig.ToV7SignalOutput(regime)
				t2Count := u21CountTag(t2Out.RiskTags, store.V7RiskTagRegimeAgainstDirection)
				if t2Count != nativeCount {
					t.Fatalf("T2 ToV7SignalOutput tag count = %d != native %d (tags=%v)", t2Count, nativeCount, t2Out.RiskTags)
				}

				for _, state := range []string{"WATCH", "ARMED", "TRIGGERED"} {
					lcOut := t2Sig.ToV7SignalOutputWithLifecycle(regime, state)
					lcCount := u21CountTag(lcOut.RiskTags, store.V7RiskTagRegimeAgainstDirection)
					if lcCount != nativeCount {
						t.Fatalf("T2 ToV7SignalOutputWithLifecycle(%q, %s) tag count = %d != native %d (tags=%v)",
							regime, state, lcCount, nativeCount, lcOut.RiskTags)
					}
				}
			})
		}
	}
}

// TestU21_RunV7T2Module_FreshAndFreshlyTriggeredStamping verifies end-to-end
// RunV7T2Module emissions: fresh detections, FreshlyTriggered re-emissions,
// SetupPrefix toggling, and marking-only invariance (no score/status/tier/geometry changes).
func TestU21_RunV7T2Module_FreshAndFreshlyTriggeredStamping(t *testing.T) {
	ss := t2AdapterMomentumSnapshot(true)
	snap := ta1Snapshot(ss)

	// Baseline unstamped run (aligned trend_up for LONG signal).
	alignedOut := RunV7T2Module(snap, &V7T2Config{Enabled: true}, NewV7T2EventStore(), nil, V7RegimeTrendUp, u1T0)
	if len(alignedOut) != 1 {
		t.Fatalf("aligned RunV7T2Module emitted %d, want 1", len(alignedOut))
	}
	if alignedOut[0].Direction != V7DirLong {
		t.Fatalf("fixture sanity: expected LONG, got %q", alignedOut[0].Direction)
	}
	if u21CountTag(alignedOut[0].RiskTags, store.V7RiskTagRegimeAgainstDirection) != 0 {
		t.Fatalf("aligned LONG in trend_up must not be stamped: %v", alignedOut[0].RiskTags)
	}

	// Counter-trend run (trend_down for LONG signal) — both with and without SetupPrefix.
	for _, prefix := range []bool{false, true} {
		ctOut := RunV7T2Module(snap, &V7T2Config{Enabled: true, SetupPrefix: prefix}, NewV7T2EventStore(), nil, V7RegimeTrendDown, u1T0)
		if len(ctOut) != 1 {
			t.Fatalf("prefix=%v counter-trend RunV7T2Module emitted %d, want 1", prefix, len(ctOut))
		}
		got := ctOut[0]
		if u21CountTag(got.RiskTags, store.V7RiskTagRegimeAgainstDirection) != 1 {
			t.Fatalf("prefix=%v counter-trend LONG in trend_down must have exactly 1 regime_against_direction tag: %v", prefix, got.RiskTags)
		}
		// Marking only: scoring, status, entry mode, risk score/level, and geometry untouched.
		base := alignedOut[0]
		if got.SetupScore != base.SetupScore ||
			got.AIPriority != base.AIPriority ||
			got.RiskScore != base.RiskScore ||
			got.RiskLevel != base.RiskLevel ||
			got.Status != base.Status ||
			got.Confidence != base.Confidence ||
			got.EntryMode != base.EntryMode ||
			got.LifecycleState != base.LifecycleState ||
			got.TriggerPrice != base.TriggerPrice ||
			got.EntryZone != base.EntryZone ||
			got.Invalidation != base.Invalidation ||
			len(got.Targets) != len(base.Targets) {
			t.Fatalf("prefix=%v marking mutated non-tag fields:\n got  %+v\n base %+v", prefix, got, base)
		}
	}

	// Non-directional (panic_dump) and empty regimes must NOT stamp.
	for _, regime := range []V7MarketRegime{V7RegimePanicDump, V7RegimePullback, V7RegimeRange, ""} {
		out := RunV7T2Module(snap, &V7T2Config{Enabled: true}, NewV7T2EventStore(), nil, regime, u1T0)
		if len(out) != 1 {
			t.Fatalf("regime=%q RunV7T2Module emitted %d, want 1", regime, len(out))
		}
		if u21CountTag(out[0].RiskTags, store.V7RiskTagRegimeAgainstDirection) != 0 {
			t.Fatalf("regime=%q LONG must not be stamped: %v", regime, out[0].RiskTags)
		}
	}

	// FreshlyTriggered re-emission path (detector silent on trigger scan):
	// uses the trigger scan's current v7Regime.
	t.Run("freshly_triggered_counter_trend_stamped", func(t *testing.T) {
		st, ev := u1Store(t, u1Sig("ignition_early_long", "LONG", 70))
		triggerSnap := ta1Snapshot(&datafetch.SymbolSnapshot{Symbol: "AUSDT", Price: 100})
		out := RunV7T2Module(triggerSnap, &V7T2Config{Enabled: true}, st, nil, V7RegimeTrendDown, at(3))
		if ev.Status != "TRIGGERED" || len(out) != 1 || out[0].LifecycleState != "TRIGGERED" {
			t.Fatalf("expected FreshlyTriggered re-emission, status=%s out=%+v", ev.Status, out)
		}
		if u21CountTag(out[0].RiskTags, store.V7RiskTagRegimeAgainstDirection) != 1 {
			t.Fatalf("FreshlyTriggered LONG in trend_down must carry regime_against_direction: %v", out[0].RiskTags)
		}
		if u21CountTag(out[0].RiskTags, "t2_triggered") != 1 {
			t.Fatalf("FreshlyTriggered must preserve t2_triggered tag: %v", out[0].RiskTags)
		}
	})

	t.Run("freshly_triggered_aligned_not_stamped", func(t *testing.T) {
		st, ev := u1Store(t, u1Sig("ignition_early_long", "LONG", 70))
		triggerSnap := ta1Snapshot(&datafetch.SymbolSnapshot{Symbol: "AUSDT", Price: 100})
		out := RunV7T2Module(triggerSnap, &V7T2Config{Enabled: true}, st, nil, V7RegimeTrendUp, at(3))
		if ev.Status != "TRIGGERED" || len(out) != 1 {
			t.Fatalf("expected FreshlyTriggered re-emission, status=%s out=%+v", ev.Status, out)
		}
		if u21CountTag(out[0].RiskTags, store.V7RiskTagRegimeAgainstDirection) != 0 {
			t.Fatalf("FreshlyTriggered LONG in trend_up must not carry regime_against_direction: %v", out[0].RiskTags)
		}
	})
}

// TestU21_StampV7RegimeAgainstDirection_IdempotentAndNoNativeDoubleStamp confirms
// repeated stamping never duplicates the tag and nil input is safe.
func TestU21_StampV7RegimeAgainstDirection_IdempotentAndNoNativeDoubleStamp(t *testing.T) {
	if StampV7RegimeAgainstDirection(nil) {
		t.Fatal("nil signal must return false")
	}
	sig := &V7SignalOutput{
		Symbol:       "ETHUSDT",
		Direction:    V7DirShort,
		MarketRegime: V7RegimeTrendUp,
	}
	if !StampV7RegimeAgainstDirection(sig) {
		t.Fatal("expected SHORT in trend_up to match")
	}
	if !StampV7RegimeAgainstDirection(sig) {
		t.Fatal("expected second call to still report counter-trend true")
	}
	if n := u21CountTag(sig.RiskTags, store.V7RiskTagRegimeAgainstDirection); n != 1 {
		t.Fatalf("expected exactly 1 tag after repeated stamp, got %d (%v)", n, sig.RiskTags)
	}

	// Native AssessV7Risk on a clean signal stamps once (no double stamp).
	native := &V7SignalOutput{
		Symbol:       "SOLUSDT",
		Direction:    V7DirLong,
		MarketRegime: V7RegimeTrendDown,
	}
	risk := AssessV7Risk(native, &V7SymbolContext{})
	if risk != 15 {
		t.Fatalf("native risk = %v, want 15", risk)
	}
	if n := u21CountTag(native.RiskTags, store.V7RiskTagRegimeAgainstDirection); n != 1 {
		t.Fatalf("native tag count = %d, want 1 (%v)", n, native.RiskTags)
	}
}
