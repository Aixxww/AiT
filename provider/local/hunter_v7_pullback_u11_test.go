package local

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
)

func TestU11_ClosedBarReenteredEntryZone(t *testing.T) {
	zone := V7PriceZone{Lower: 100.0, Upper: 102.0}
	cases := []struct {
		name string
		dir  V7Direction
		bar  V7Bar
		want bool
	}{
		{"short_below_zone_no_reentry", V7DirShort, V7Bar{Open: 99.5, High: 99.9, Low: 98.8, Close: 99.0}, false},
		// F2: a wick-only touch of Lower closing outside [100, 102] is NOT re-entry.
		{"short_wick_touch_close_below_not_reentry", V7DirShort, V7Bar{Open: 99.5, High: 100.0, Low: 99.2, Close: 99.82}, false},
		{"short_close_exact_lower_edge_reentry", V7DirShort, V7Bar{Open: 99.5, High: 100.2, Low: 99.4, Close: 100.0}, true},
		{"short_inside_zone_reentry", V7DirShort, V7Bar{Open: 99.6, High: 101.2, Low: 99.5, Close: 100.8}, true},
		{"short_gapped_above_zone", V7DirShort, V7Bar{Open: 102.5, High: 103.5, Low: 102.2, Close: 103.0}, false},
		{"long_above_zone_no_reentry", V7DirLong, V7Bar{Open: 102.5, High: 103.2, Low: 102.1, Close: 103.0}, false},
		// F2: a wick-only touch of Upper closing outside [100, 102] is NOT re-entry.
		{"long_wick_touch_close_above_not_reentry", V7DirLong, V7Bar{Open: 102.5, High: 102.8, Low: 102.0, Close: 102.6}, false},
		{"long_close_exact_upper_edge_reentry", V7DirLong, V7Bar{Open: 102.5, High: 102.8, Low: 101.8, Close: 102.0}, true},
		{"long_inside_zone_reentry", V7DirLong, V7Bar{Open: 102.4, High: 102.5, Low: 100.8, Close: 101.5}, true},
		{"long_gapped_below_zone", V7DirLong, V7Bar{Open: 99.5, High: 99.8, Low: 98.5, Close: 99.0}, false},
		{"invalid_high_lt_low", V7DirShort, V7Bar{Open: 100.5, High: 100.0, Low: 101.0, Close: 100.5}, false},
		{"invalid_dir", V7Direction(""), V7Bar{Open: 100.5, High: 101.0, Low: 100.0, Close: 100.5}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := V7ClosedBarReenteredEntryZone(tc.bar, zone, tc.dir); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	// Inverted zone is normalized cleanly when Close lies inside [100, 102].
	if !V7ClosedBarReenteredEntryZone(V7Bar{High: 101.0, Low: 99.5, Close: 100.5}, V7PriceZone{Lower: 102.0, Upper: 100.0}, V7DirShort) {
		t.Fatalf("expected inverted zone to normalize")
	}
}

func TestU11_PullbackRejectionPredicate_ShortAndLong(t *testing.T) {
	zone := V7PriceZone{Lower: 100.0, Upper: 102.0}
	mkFacts := func(dir V7Direction, tf string, bar V7Bar, spot float64) V7ConfirmFacts {
		sum, ok := V7TimeframeFactsFromBars(tf, []V7Bar{bar}, 0)
		if !ok {
			t.Fatalf("V7TimeframeFactsFromBars failed for %+v", bar)
		}
		return V7ConfirmFacts{
			Direction:  dir,
			SetupType:  V7SetupAltLadderShort,
			Price:      spot,
			EntryZone:  zone,
			Timeframes: map[string]V7ExecutionTimeframeSummary{tf: sum},
		}
	}

	// SHORT valid rejection: Close < Open, lower half ((101.6-100.4)/(101.6-100.2) = 0.857 >= 0.50), Close <= 102.0.
	// Deliberately pass spot Price = 103.5 (above zone) to prove spot price is NEVER read.
	fShortPass := mkFacts(V7DirShort, "5m", V7Bar{
		OpenTime: 1_700_000_000_000, CloseTime: 1_700_000_299_999,
		Open: 101.2, High: 101.6, Low: 100.2, Close: 100.4,
	}, 103.5)
	chk, known, ok := V7EvaluateSharedConfirmation(V7ConfirmPullbackRejection, fShortPass)
	if !ok || !known || !chk.Passed {
		t.Fatalf("expected short rejection pass, got ok=%v known=%v chk=%+v", ok, known, chk)
	}
	if chk.Evidence == nil || !chk.Evidence.ClosedOnly || chk.Evidence.DecidingTF != "5m" || chk.Evidence.ReferenceEdge != 100.0 {
		t.Fatalf("unexpected evidence: %+v", chk.Evidence)
	}

	// SHORT exact 50% boundary: (101.6-101.0)/(101.6-100.4) = 0.50 -> passes.
	fShortBoundary := mkFacts(V7DirShort, "5m", V7Bar{Open: 101.2, High: 101.6, Low: 100.4, Close: 101.0}, 100.0)
	if chk, known, ok := V7EvaluateSharedConfirmation(V7ConfirmPullbackRejection, fShortBoundary); !ok || !known || !chk.Passed {
		t.Fatalf("expected 50%% lower-half boundary pass, got %+v", chk)
	}

	// SHORT failures: bullish bar, upper-half bearish hammer, close above zone top,
	// flat bar, and F2 locality violations (strictly below zone, wick-only touch
	// closing below Lower, far-below breakdown bar).
	shortFails := []struct {
		name string
		bar  V7Bar
	}{
		{"bullish_bar", V7Bar{Open: 100.2, High: 101.5, Low: 100.0, Close: 101.3}},
		{"equal_open_close_doji", V7Bar{Open: 100.5, High: 101.5, Low: 100.4, Close: 100.5}},
		{"bearish_but_upper_half_hammer", V7Bar{Open: 101.4, High: 101.5, Low: 100.0, Close: 101.1}}, // (101.5-101.1)/1.5 = 0.267 < 0.50
		{"bearish_close_above_zone_upper", V7Bar{Open: 102.8, High: 103.0, Low: 102.0, Close: 102.1}},
		{"flat_zero_range", V7Bar{Open: 101.0, High: 101.0, Low: 101.0, Close: 101.0}},
		{"strictly_below_zone_ap1_exploit", V7Bar{Open: 99.80, High: 99.82, Low: 99.55, Close: 99.60}},
		{"wick_touch_close_below_lower_ap1_note1", V7Bar{Open: 99.95, High: 100.00, Low: 99.55, Close: 99.60}},
		{"far_below_zone_ap1_note2", V7Bar{Open: 96.00, High: 96.10, Low: 94.00, Close: 94.20}},
	}
	for _, tc := range shortFails {
		t.Run("short_"+tc.name, func(t *testing.T) {
			chk, known, ok := V7EvaluateSharedConfirmation(V7ConfirmPullbackRejection, mkFacts(V7DirShort, "5m", tc.bar, 99.5))
			if !ok || !known || chk.Passed {
				t.Fatalf("expected fail, got ok=%v known=%v chk=%+v", ok, known, chk)
			}
		})
	}

	// LONG valid rejection (15m bar): Close > Open, upper half ((101.6-100.4)/(101.8-100.4) = 0.857 >= 0.50), Close >= 100.0.
	fLongPass := mkFacts(V7DirLong, "15m", V7Bar{
		OpenTime: 1_700_000_000_000, CloseTime: 1_700_000_899_999,
		Open: 100.8, High: 101.8, Low: 100.4, Close: 101.6,
	}, 98.0)
	chkL, knownL, okL := V7EvaluateSharedConfirmation(V7ConfirmPullbackRejection, fLongPass)
	if !okL || !knownL || !chkL.Passed {
		t.Fatalf("expected long rejection pass, got ok=%v known=%v chk=%+v", okL, knownL, chkL)
	}
	if chkL.Evidence == nil || chkL.Evidence.DecidingTF != "15m" || chkL.Evidence.ReferenceEdge != 102.0 {
		t.Fatalf("unexpected long evidence: %+v", chkL.Evidence)
	}

	// LONG failures: bearish bar, lower-half shooting star, close below zone lower,
	// and F2 locality violations (strictly above zone, wick-only touch closing above Upper).
	longFails := []struct {
		name string
		bar  V7Bar
	}{
		{"bearish_bar", V7Bar{Open: 101.5, High: 101.8, Low: 100.4, Close: 100.6}},
		{"bullish_but_lower_half_shooting_star", V7Bar{Open: 100.2, High: 102.0, Low: 100.0, Close: 100.5}}, // (100.5-100.0)/2.0 = 0.25 < 0.50
		{"bullish_close_below_zone_lower", V7Bar{Open: 99.0, High: 99.9, Low: 98.8, Close: 99.8}},
		{"strictly_above_zone", V7Bar{Open: 102.2, High: 103.5, Low: 102.1, Close: 103.3}},
		{"wick_touch_close_above_upper", V7Bar{Open: 102.1, High: 102.9, Low: 102.0, Close: 102.7}},
	}
	for _, tc := range longFails {
		t.Run("long_"+tc.name, func(t *testing.T) {
			chk, known, ok := V7EvaluateSharedConfirmation(V7ConfirmPullbackRejection, mkFacts(V7DirLong, "15m", tc.bar, 102.5))
			if !ok || !known || chk.Passed {
				t.Fatalf("expected long fail, got ok=%v known=%v chk=%+v", ok, known, chk)
			}
		})
	}

	// Missing closed bars -> known, failed (consistent with U5 fail-closed).
	chkMissing, knownMissing, okMissing := V7EvaluateSharedConfirmation(V7ConfirmPullbackRejection, V7ConfirmFacts{
		Direction: V7DirShort, EntryZone: zone, Timeframes: map[string]V7ExecutionTimeframeSummary{},
	})
	if !okMissing || !knownMissing || chkMissing.Passed || chkMissing.Evidence == nil || chkMissing.Evidence.DecidingTF != "none" {
		t.Fatalf("missing closed bars must fail closed: ok=%v known=%v chk=%+v", okMissing, knownMissing, chkMissing)
	}

	// Verify V7ConfirmPullbackRejection is NOT a P0-2 breakout trigger code and NOT refresh-satisfiable.
	if V7ConfirmIsClosedBarTrigger(V7ConfirmPullbackRejection) {
		t.Fatalf("pullback rejection code must not widen P0-2 V7ConfirmIsClosedBarTrigger")
	}
	if V7ConfirmRefreshSatisfiable(V7ConfirmPullbackRejection) {
		t.Fatalf("pullback rejection code must not be waived by decision-time REST refresh")
	}
}

func TestU11_V7ClosedKlinesForTF_DropsFormingBar(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	bars := []datafetch.Kline{
		{OpenTime: t0.UnixMilli(), CloseTime: t0.Add(5*time.Minute).UnixMilli() - 1, Close: 100},
		{OpenTime: t0.Add(5 * time.Minute).UnixMilli(), CloseTime: t0.Add(10*time.Minute).UnixMilli() - 1, Close: 99},
	}
	// At 10:07:30, bar 1 is closed, bar 2 is still forming.
	closed := V7ClosedKlinesForTF(bars, "5m", t0.Add(7*time.Minute+30*time.Second).UnixMilli())
	if len(closed) != 1 || closed[0].Close != 100 {
		t.Fatalf("expected only first closed bar, got %+v", closed)
	}
	// At 10:10:00, both are closed.
	closedBoth := V7ClosedKlinesForTF(bars, "5m", t0.Add(10*time.Minute).UnixMilli())
	if len(closedBoth) != 2 {
		t.Fatalf("expected 2 closed bars at 10:10:00, got %d", len(closedBoth))
	}
}
