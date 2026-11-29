package local

import (
	"math"
	"testing"
)

// ============================================================================
// Unit U10 (P1-2) — Continuation tolerance band & trigger derivation tests
// ============================================================================

func TestU10_EffectiveEntryZoneAndPriceInside_LongAndShort(t *testing.T) {
	zone := V7PriceZone{Lower: 100.0, Upper: 102.0}
	atr := 2.0
	band := V7ContinuationZoneBandATRMult * atr // 0.35 * 2.0 = 0.70

	t.Run("long_continuation_breakout_side_only", func(t *testing.T) {
		lo, hi, ok := V7EffectiveEntryZone(zone, V7DirLong, V7SetupAltLadderLong, atr)
		if !ok {
			t.Fatalf("expected valid effective zone")
		}
		if lo != 100.0 || math.Abs(hi-(102.0+band)) > 1e-9 {
			t.Fatalf("LONG effective zone = [%v, %v], want [100, %v]", lo, hi, 102.0+band)
		}

		cases := []struct {
			name  string
			price float64
			want  bool
		}{
			{"inside_raw", 101.0, true},
			{"at_raw_lower", 100.0, true},
			{"at_raw_upper", 102.0, true},
			{"within_band_above_upper", 102.0 + band*0.5, true},
			{"at_band_edge", 102.0 + band, true},
			{"beyond_band_above_upper", 102.0 + band + 0.01, false},
			{"opposite_pullback_side_below_lower_not_expanded", 100.0 - band*0.1, false},
		}
		for _, tc := range cases {
			got := V7PriceInsideEntryZone(tc.price, zone, V7DirLong, V7SetupAltLadderLong, atr)
			if got != tc.want {
				t.Errorf("%s (price=%.4f): got %v, want %v", tc.name, tc.price, got, tc.want)
			}
		}
	})

	t.Run("short_continuation_breakdown_side_only", func(t *testing.T) {
		lo, hi, ok := V7EffectiveEntryZone(zone, V7DirShort, V7SetupAltLadderShort, atr)
		if !ok {
			t.Fatalf("expected valid effective zone")
		}
		if math.Abs(lo-(100.0-band)) > 1e-9 || hi != 102.0 {
			t.Fatalf("SHORT effective zone = [%v, %v], want [%v, 102]", lo, hi, 100.0-band)
		}

		cases := []struct {
			name  string
			price float64
			want  bool
		}{
			{"inside_raw", 101.0, true},
			{"at_raw_lower", 100.0, true},
			{"at_raw_upper", 102.0, true},
			{"within_band_below_lower", 100.0 - band*0.5, true},
			{"at_band_edge", 100.0 - band, true},
			{"beyond_band_below_lower", 100.0 - band - 0.01, false},
			{"opposite_pullback_side_above_upper_not_expanded", 102.0 + band*0.1, false},
		}
		for _, tc := range cases {
			got := V7PriceInsideEntryZone(tc.price, zone, V7DirShort, V7SetupAltLadderShort, atr)
			if got != tc.want {
				t.Errorf("%s (price=%.4f): got %v, want %v", tc.name, tc.price, got, tc.want)
			}
		}
	})
}

func TestU10_FailClosedOnZeroOrMissingATRAndNonContinuation(t *testing.T) {
	zone := V7PriceZone{Lower: 100.0, Upper: 102.0}
	withinBandShort := 99.7 // 0.30 below lower (within 0.35*2.0=0.70 if band applied)
	withinBandLong := 102.3 // 0.30 above upper

	// ATR <= 0, NaN, Inf must fail closed to the raw zone (no band).
	for _, badATR := range []float64{0, -1.5, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if V7PriceInsideEntryZone(withinBandShort, zone, V7DirShort, V7SetupAltLadderShort, badATR) {
			t.Errorf("SHORT with bad ATR=%v must fail closed to raw zone", badATR)
		}
		if V7PriceInsideEntryZone(withinBandLong, zone, V7DirLong, V7SetupAltLadderLong, badATR) {
			t.Errorf("LONG with bad ATR=%v must fail closed to raw zone", badATR)
		}
		if !V7PriceInsideEntryZone(101.0, zone, V7DirShort, V7SetupAltLadderShort, badATR) {
			t.Errorf("raw-zone interior must still pass with bad ATR=%v", badATR)
		}
	}

	// Non-continuation setups (REVERSAL, CONTEXT, mms_trend_ride_long, unknown)
	// must fail closed to the raw zone even with positive ATR.
	nonCont := []V7SetupType{
		V7SetupType("trend_pullback_short"),
		V7SetupType("t2_trend_pullback_short"),
		V7SetupPanicReversalLong,
		V7SetupPullbackLong,
		V7SetupFundingReversal,
		V7SetupRangeReversion,
		V7SetupMMSTrendRideLong,
		V7SetupType("unknown_setup"),
		V7SetupType(""),
	}
	for _, setup := range nonCont {
		if V7IsContinuationSetup(setup) {
			t.Errorf("V7IsContinuationSetup(%q) = true, want false", setup)
		}
		if V7PriceInsideEntryZone(withinBandShort, zone, V7DirShort, setup, 2.0) {
			t.Errorf("non-continuation %q SHORT must not receive tolerance band", setup)
		}
		if V7PriceInsideEntryZone(withinBandLong, zone, V7DirLong, setup, 2.0) {
			t.Errorf("non-continuation %q LONG must not receive tolerance band", setup)
		}
		if !V7PriceInsideEntryZone(101.0, zone, V7DirShort, setup, 2.0) {
			t.Errorf("non-continuation %q raw interior should still be inside", setup)
		}
	}

	// Continuation setups (IMPULSE, TRIGGER, t2_ prefixed, mms_squeeze_engine_long).
	cont := []V7SetupType{
		V7SetupAltLadderShort,
		V7SetupAltLadderLong,
		V7SetupBreakdownShort,
		V7SetupLeaderMomentumLong,
		V7SetupTrendBreakoutLong,
		V7SetupMMSSqueezeLong,
		V7SetupType("momentum_continuation_short"),
		V7SetupType("t2_momentum_continuation_short"),
		V7SetupType("ignition_early_long"),
		V7SetupType("t2_ignition_early_long"),
	}
	for _, setup := range cont {
		if !V7IsContinuationSetup(setup) {
			t.Errorf("V7IsContinuationSetup(%q) = false, want true", setup)
		}
	}

	// Invalid/empty zones and invalid prices always return false.
	if V7PriceInsideEntryZone(100, V7PriceZone{}, V7DirLong, V7SetupAltLadderLong, 2.0) {
		t.Errorf("empty zone must return false")
	}
	if V7PriceInsideEntryZone(0, zone, V7DirLong, V7SetupAltLadderLong, 2.0) {
		t.Errorf("zero price must return false")
	}
	if V7PriceInsideEntryZone(math.NaN(), zone, V7DirLong, V7SetupAltLadderLong, 2.0) {
		t.Errorf("NaN price must return false")
	}
	// Reversed zone is normalized.
	revZone := V7PriceZone{Lower: 102.0, Upper: 100.0}
	if !V7PriceInsideEntryZone(withinBandShort, revZone, V7DirShort, V7SetupAltLadderShort, 2.0) {
		t.Errorf("reversed zone should normalize and apply SHORT band")
	}
}

func TestU10_ATR15mFromMetadata_No1hFallback(t *testing.T) {
	zone := V7PriceZone{Lower: 99, Upper: 101}
	// 15m execution context takes precedence.
	execCtx := &V7ExecutionContext{
		Timeframes: map[string]V7ExecutionTimeframeSummary{
			"15m": {HasATR: true, ATRPct: 2.0, LastClose: 100},
			"1h":  {HasATR: true, ATRPct: 5.0, LastClose: 100},
		},
	}
	if got := V7ATR15mFromMetadata(zone, execCtx, 1.5, 100); math.Abs(got-2.0) > 1e-9 {
		t.Fatalf("expected 15m execCtx ATR=2.0, got %v", got)
	}
	// Falls back to T2 ATR15mPct when 15m execCtx is absent.
	execOnly1h := &V7ExecutionContext{
		Timeframes: map[string]V7ExecutionTimeframeSummary{
			"1h": {HasATR: true, ATRPct: 5.0, LastClose: 100},
		},
	}
	if got := V7ATR15mFromMetadata(zone, execOnly1h, 1.5, 100); math.Abs(got-1.5) > 1e-9 {
		t.Fatalf("expected T2 ATR15mPct=1.5, got %v", got)
	}
	// Never falls back to 1h ATR when both 15m execCtx and ATR15mPct are missing.
	if got := V7ATR15mFromMetadata(zone, execOnly1h, 0, 100); got != 0 {
		t.Fatalf("must not fall back to 1h ATR, got %v", got)
	}
}

func TestU10_DeriveContinuationTriggerPrice(t *testing.T) {
	zone := V7PriceZone{Lower: 100.0, Upper: 102.0}
	atr := 2.0

	// U10b Fix 2: LONG continuation anchors derived trigger to raw zone.Upper
	// (matching v7ClosedBarThroughEdgePredicate and keeping trigger in [Lower, Upper]
	// with the k*ATR tolerance band providing headroom beyond the trigger).
	longTrig, ok := V7DeriveContinuationTriggerPrice(zone, V7DirLong, V7SetupAltLadderLong, atr)
	if !ok || math.Abs(longTrig-102.0) > 1e-9 {
		t.Fatalf("LONG trigger = (%v, %v), want (102.0, true)", longTrig, ok)
	}
	if longTrig < zone.Lower || longTrig > zone.Upper {
		t.Fatalf("LONG trigger %v must lie within raw zone [%v, %v]", longTrig, zone.Lower, zone.Upper)
	}

	// SHORT continuation anchors derived trigger to raw zone.Lower.
	shortTrig, ok := V7DeriveContinuationTriggerPrice(zone, V7DirShort, V7SetupAltLadderShort, atr)
	if !ok || math.Abs(shortTrig-100.0) > 1e-9 {
		t.Fatalf("SHORT trigger = (%v, %v), want (100.0, true)", shortTrig, ok)
	}
	if shortTrig < zone.Lower || shortTrig > zone.Upper {
		t.Fatalf("SHORT trigger %v must lie within raw zone [%v, %v]", shortTrig, zone.Lower, zone.Upper)
	}

	// Inverted zone is normalized before selecting raw directional edge.
	invZone := V7PriceZone{Lower: 102.0, Upper: 100.0}
	if got, ok := V7DeriveContinuationTriggerPrice(invZone, V7DirLong, V7SetupAltLadderLong, atr); !ok || math.Abs(got-102.0) > 1e-9 {
		t.Fatalf("inverted LONG trigger = (%v, %v), want (102.0, true)", got, ok)
	}
	if got, ok := V7DeriveContinuationTriggerPrice(invZone, V7DirShort, V7SetupAltLadderShort, atr); !ok || math.Abs(got-100.0) > 1e-9 {
		t.Fatalf("inverted SHORT trigger = (%v, %v), want (100.0, true)", got, ok)
	}

	// Refusal cases: must return (0, false) and NEVER fabricate a price.
	refusals := []struct {
		name  string
		zone  V7PriceZone
		dir   V7Direction
		setup V7SetupType
		atr   float64
	}{
		{"empty_zone", V7PriceZone{}, V7DirShort, V7SetupAltLadderShort, 2.0},
		{"zero_lower", V7PriceZone{Lower: 0, Upper: 102}, V7DirShort, V7SetupAltLadderShort, 2.0},
		{"zero_upper", V7PriceZone{Lower: 100, Upper: 0}, V7DirLong, V7SetupAltLadderLong, 2.0},
		{"negative_lower", V7PriceZone{Lower: -1, Upper: 102}, V7DirShort, V7SetupAltLadderShort, 2.0},
		{"nan_zone", V7PriceZone{Lower: math.NaN(), Upper: 102}, V7DirShort, V7SetupAltLadderShort, 2.0},
		{"inf_zone", V7PriceZone{Lower: 100, Upper: math.Inf(1)}, V7DirLong, V7SetupAltLadderLong, 2.0},
		{"zero_atr", zone, V7DirShort, V7SetupAltLadderShort, 0},
		{"negative_atr", zone, V7DirLong, V7SetupAltLadderLong, -1.0},
		{"nan_atr", zone, V7DirShort, V7SetupAltLadderShort, math.NaN()},
		{"inf_atr", zone, V7DirShort, V7SetupAltLadderShort, math.Inf(1)},
		{"non_continuation_reversal", zone, V7DirShort, V7SetupType("trend_pullback_short"), 2.0},
		{"non_continuation_context", zone, V7DirShort, V7SetupFundingReversal, 2.0},
		{"unknown_direction", zone, V7Direction(""), V7SetupAltLadderShort, 2.0},
	}
	for _, tc := range refusals {
		got, ok := V7DeriveContinuationTriggerPrice(tc.zone, tc.dir, tc.setup, tc.atr)
		if ok || got != 0 {
			t.Errorf("%s: got (%v, %v), want refusal (0, false)", tc.name, got, ok)
		}
	}
}

func TestU10_SharedConfirmPredicateLivePriceInEntryZone(t *testing.T) {
	zone := V7PriceZone{Lower: 100.0, Upper: 102.0}
	atr := 2.0
	band := V7ContinuationZoneBandATRMult * atr // 0.70

	// Within-band SHORT continuation passes live_price_in_entry_zone.
	chk, known, ok := V7EvaluateSharedConfirmation("live_price_in_entry_zone", V7ConfirmFacts{
		Direction: V7DirShort,
		SetupType: V7SetupAltLadderShort,
		Price:     100.0 - band*0.5,
		EntryZone: zone,
		ATR15m:    atr,
	})
	if !ok || !known || !chk.Passed {
		t.Fatalf("within-band SHORT should pass live_price_in_entry_zone, got passed=%v known=%v ok=%v", chk.Passed, known, ok)
	}

	// Beyond-band SHORT continuation fails live_price_in_entry_zone.
	chk, known, ok = V7EvaluateSharedConfirmation("live_price_in_entry_zone", V7ConfirmFacts{
		Direction: V7DirShort,
		SetupType: V7SetupAltLadderShort,
		Price:     100.0 - band - 0.05,
		EntryZone: zone,
		ATR15m:    atr,
	})
	if !ok || !known || chk.Passed {
		t.Fatalf("beyond-band SHORT should fail live_price_in_entry_zone, got passed=%v known=%v ok=%v", chk.Passed, known, ok)
	}

	// Zero ATR fails closed to raw zone.
	chk, known, ok = V7EvaluateSharedConfirmation("live_price_in_entry_zone", V7ConfirmFacts{
		Direction: V7DirShort,
		SetupType: V7SetupAltLadderShort,
		Price:     100.0 - band*0.5,
		EntryZone: zone,
		ATR15m:    0,
	})
	if !ok || !known || chk.Passed {
		t.Fatalf("zero-ATR SHORT below raw lower must fail live_price_in_entry_zone, got passed=%v known=%v ok=%v", chk.Passed, known, ok)
	}

	// Single-price zone with zero ATR returns known=false (fail-closed); with
	// positive ATR on continuation setup returns known=true and applies band.
	_, known, _ = V7EvaluateSharedConfirmation("live_price_in_entry_zone", V7ConfirmFacts{
		Direction: V7DirLong,
		SetupType: V7SetupType("ignition_early_long"),
		Price:     100.2,
		EntryZone: V7PriceZone{Lower: 100, Upper: 100},
		ATR15m:    0,
	})
	if known {
		t.Fatalf("single-price zone with zero ATR must report known=false")
	}
	chk, known, _ = V7EvaluateSharedConfirmation("live_price_in_entry_zone", V7ConfirmFacts{
		Direction: V7DirLong,
		SetupType: V7SetupType("ignition_early_long"),
		Price:     100.2,
		EntryZone: V7PriceZone{Lower: 100, Upper: 100},
		ATR15m:    1.25, // band = 0.4375 -> [100, 100.4375]
	})
	if !known || !chk.Passed {
		t.Fatalf("single-price continuation zone with ATR=1.25 should pass at 100.2, got known=%v passed=%v", known, chk.Passed)
	}
}

// TestU10_KConstantMatchesEmpiricalMeasurement locks the empirical k = 0.35
// (cap = 0.50) measured by u10_measure_k.py over the 2026-11-28 live run
// (sig.jsonl, dr.jsonl, m4/results.json, m4/klines/*.json) and replays the
// recorded boundary cases so any accidental drift in k or side-awareness fails
// immediately.
func TestU10_KConstantMatchesEmpiricalMeasurement(t *testing.T) {
	if V7ContinuationZoneBandATRMult != 0.35 {
		t.Fatalf("V7ContinuationZoneBandATRMult = %v, want locked empirical value 0.35", V7ContinuationZoneBandATRMult)
	}
	if V7ContinuationZoneBandATRMultCap != 0.50 {
		t.Fatalf("V7ContinuationZoneBandATRMultCap = %v, want locked hard cap 0.50", V7ContinuationZoneBandATRMultCap)
	}
	if V7ContinuationZoneBandATRMult <= 0 || V7ContinuationZoneBandATRMult > V7ContinuationZoneBandATRMultCap {
		t.Fatalf("k=%v must lie in (0, cap=%v]", V7ContinuationZoneBandATRMult, V7ContinuationZoneBandATRMultCap)
	}

	// Replayed recorded live cases from 2026-11-28 sig.jsonl / dr.jsonl / m4:
	// atr15m recovered from altLadderShortEntryZone (width / 0.495) and
	// breakdownMomentumShortEntryZone (width / 0.5075).
	recorded := []struct {
		name  string
		setup V7SetupType
		zone  V7PriceZone
		atr   float64
		price float64
		want  bool
	}{
		// All 6 winning contested breakout-side native cases (<= 0.35 ATR).
		// Note on C42_ME: floor-bound recovered ATR (pad/0.45) is an UPPER bound
		// on true ATR15m, so 0.042 is a LOWER bound on dist/ATR (true ~0.04–0.06 << 0.35).
		{"C18_ICNT_win_0.031ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.29349856, Upper: 0.29664594}, (0.29664594 - 0.29349856) / 0.495, 0.2933, true},
		{"C06_RIF_win_0.032ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.034936, Upper: 0.035181}, (0.035181 - 0.034936) / 0.495, 0.03492, true},
		{"C42_ME_win_0.042ATR_floor_lb", V7SetupAltLadderShort, V7PriceZone{Lower: 0.03744121, Upper: 0.03768884}, (0.03768884 - 0.03744121) / 0.495, 0.03742, true},
		{"C16_BLESS_win_0.058ATR", V7SetupBreakdownShort, V7PriceZone{Lower: 0.01381681, Upper: 0.01394954}, (0.01394954 - 0.01381681) / 0.5075, 0.01381681 / 1.0011, true},
		{"C02_ICNT_win_0.083ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.29695500, Upper: 0.30086785}, (0.30086785 - 0.29695500) / 0.495, 0.2963, true},
		{"C17_WLFI_win_0.348ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.0351052, Upper: 0.0353402}, (0.0353402 - 0.0351052) / 0.495, 0.03494, true},
		// Extended breakout-side stop-outs (> 0.35 ATR):
		{"C27_BLUR_stop_0.3504ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.00667346, Upper: 0.00684785}, (0.00684785 - 0.00667346) / 0.495, 0.00655, false},
		{"C31_PONS_stop_0.400ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.1006455, Upper: 0.1014453}, (0.1014453 - 0.1006455) / 0.495, 0.1000, false},
		{"C33_LISTA_stop_0.419ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.086337, Upper: 0.086912}, (0.086912 - 0.086337) / 0.495, 0.08585, false},
		{"C41_INIT_stop_0.729ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.084807, Upper: 0.085572}, (0.085572 - 0.084807) / 0.495, 0.08368, false},
		// Pullback/stop-side out-of-zone losses (must NEVER be expanded):
		{"C42_RIF_pullback_stop_0.337ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.035763, Upper: 0.036225}, (0.036225 - 0.035763) / 0.495, 0.03654, false},
		{"C21_BULLA_pullback_stop_0.637ATR", V7SetupAltLadderShort, V7PriceZone{Lower: 0.057664, Upper: 0.058437}, (0.058437 - 0.057664) / 0.495, 0.05943, false},
	}

	for _, tc := range recorded {
		got := V7PriceInsideEntryZone(tc.price, tc.zone, V7DirShort, tc.setup, tc.atr)
		if got != tc.want {
			t.Errorf("%s: V7PriceInsideEntryZone = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestU10b_RouterZonePosDoesNotDowngradeWithinBandBreakout(t *testing.T) {
	// long_squeeze_short is an IMPULSE continuation setup with router MinZonePosShort = 60.
	// Zone [100, 102], ATR15m = 2.0 -> effZone SHORT = [99.30, 102.0].
	cfg := DefaultV7Config()
	makeCase := func(price float64) (*V7SignalOutput, *V7SymbolContext) {
		sig := &V7SignalOutput{
			Symbol:       "SQZUSDT",
			Direction:    V7DirShort,
			SetupType:    V7SetupLongSqueezeShort,
			Status:       V7StatusCandidate,
			EntryMode:    V7EntryImmediate,
			TimingScore:  70,
			EntryZone:    V7PriceZone{Lower: 100.0, Upper: 102.0},
			Invalidation: V7InvalidationRule{Price: 104.0},
			Targets:      []V7Target{{Price: 93.0}},
			TP1Price:     93.0,
		}
		ctx := &V7SymbolContext{
			Symbol:       "SQZUSDT",
			CurrentPrice: price,
			ATR15m:       2.0,
		}
		return sig, ctx
	}

	// 1. Within-band breakout price (99.60 < 100.0, >= 99.30): MinZonePosShort must NOT downgrade or fail review.
	sigBand, ctxBand := makeCase(99.60)
	if !V7PriceInContinuationBreakoutBand(99.60, sigBand.EntryZone, sigBand.Direction, sigBand.SetupType, 2.0) {
		t.Fatalf("expected 99.60 to be in continuation breakout band")
	}
	finalizeV7SignalForExecution(sigBand, ctxBand, cfg)
	if sigBand.ExecutionQuality == V7ExecWatchOnly {
		t.Fatalf("within-band long_squeeze_short must not be downgraded to watch_only, got %s (reasons=%v)", sigBand.ExecutionQuality, sigBand.ReasonCodes)
	}
	if sigBand.ConfirmSummary == nil || !sigBand.ConfirmSummary.PassedReview {
		t.Fatalf("within-band long_squeeze_short must pass review, got summary=%+v", sigBand.ConfirmSummary)
	}

	// 2. Shallow in-raw-zone price (100.40 -> pos 20% < 60%): MinZonePosShort MUST still downgrade & fail review.
	sigShallow, ctxShallow := makeCase(100.40)
	if V7PriceInContinuationBreakoutBand(100.40, sigShallow.EntryZone, sigShallow.Direction, sigShallow.SetupType, 2.0) {
		t.Fatalf("in-raw-zone price must not be classified as breakout band")
	}
	finalizeV7SignalForExecution(sigShallow, ctxShallow, cfg)
	if sigShallow.ExecutionQuality != V7ExecWatchOnly {
		t.Fatalf("shallow in-raw-zone long_squeeze_short must remain watch_only, got %s", sigShallow.ExecutionQuality)
	}
	if sigShallow.ConfirmSummary == nil || sigShallow.ConfirmSummary.PassedReview {
		t.Fatalf("shallow in-raw-zone long_squeeze_short must fail short_entry_zone_retest")
	}

	// 3. Beyond-band price (99.10 < 99.30): MinZonePosShort MUST still downgrade & fail review.
	sigOut, ctxOut := makeCase(99.10)
	if V7PriceInContinuationBreakoutBand(99.10, sigOut.EntryZone, sigOut.Direction, sigOut.SetupType, 2.0) {
		t.Fatalf("beyond-band price must not be classified as breakout band")
	}
	finalizeV7SignalForExecution(sigOut, ctxOut, cfg)
	if sigOut.ExecutionQuality != V7ExecWatchOnly {
		t.Fatalf("beyond-band long_squeeze_short must be watch_only, got %s", sigOut.ExecutionQuality)
	}
	if sigOut.ConfirmSummary == nil || sigOut.ConfirmSummary.PassedReview {
		t.Fatalf("beyond-band long_squeeze_short must fail review")
	}
}

func TestU10c_V7ScoringATR15mValidationAndFallback(t *testing.T) {
	sigExecCtx := &V7ExecutionContext{
		Timeframes: map[string]V7ExecutionTimeframeSummary{
			"15m": {Timeframe: "15m", HasATR: true, ATRPct: 2.0, LastClose: 100.0},
		},
	}
	sig := &V7SignalOutput{
		EntryZone:        V7PriceZone{Lower: 100.0, Upper: 102.0},
		ExecutionContext: sigExecCtx,
	}

	// Non-finite ctx.ATR15m (+Inf / NaN) must be rejected by v7ValidPositive and
	// fall back cleanly to sig.ExecutionContext when ctx.ExecutionContext is nil.
	for _, badATR := range []float64{math.Inf(1), math.NaN(), 0, -1.5} {
		got := v7ScoringATR15m(sig, &V7SymbolContext{
			CurrentPrice: 100.0,
			ATR15m:       badATR,
		})
		if math.Abs(got-2.0) > 1e-9 {
			t.Fatalf("v7ScoringATR15m(badATR=%v, nil ctx.ExecutionContext) = %v, want 2.0 from sig.ExecutionContext", badATR, got)
		}
	}

	// Nil ctx still falls back to sig.ExecutionContext.
	if got := v7ScoringATR15m(sig, nil); math.Abs(got-2.0) > 1e-9 {
		t.Fatalf("v7ScoringATR15m(sig, nil) = %v, want 2.0", got)
	}
}
