package trader

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/provider/local"
)

// ============================================================================
// Unit U36' — F1 wrong-side three-stage handling:
//   stage 1: snapshot-price wrong-side refusal is revalidated against a REST
//            micro-refreshed live price (orchestrated by the caller);
//   stage 2: after refresh, a miss <= 0.1% clamps the trigger onto the
//            refreshed live price and registers;
//   stage 3: a larger miss stays refused, with the deviation carried in a
//            typed error (wrong_side_deviation_pct) for audit sampling.
// Live cases: AKE cycle 201 long missed by 0.02% (snapshot lag), LIGHT cycle
// 200 short missed by 0.64% (genuinely past the trigger).
// ============================================================================

func u36ShortTrigger(triggerPrice float64) *kernel.DecisionTrigger {
	return &kernel.DecisionTrigger{
		TriggerPrice:      triggerPrice,
		RequiredClose:     "5m_or_15m_close_below_trigger",
		ExpiresInBars:     6,
		ActionIfTriggered: "open_short",
	}
}

func u36LongTrigger(triggerPrice float64) *kernel.DecisionTrigger {
	return &kernel.DecisionTrigger{
		TriggerPrice:      triggerPrice,
		RequiredClose:     "5m_or_15m_close_above_trigger",
		ExpiresInBars:     6,
		ActionIfTriggered: "open_long",
	}
}

func u36Validate(t *testing.T, ctx *kernel.Context, dec *kernel.Decision, side string) (resolvedLLMTrigger, error) {
	t.Helper()
	candidate := hunterV7CandidateForDecision(ctx, dec)
	if candidate == nil {
		t.Fatalf("fixture candidate not found for %s", dec.Symbol)
	}
	return validateHunterV7LLMTrigger(ctx, candidate, dec, side)
}

func u36ValidateAtPrice(t *testing.T, ctx *kernel.Context, dec *kernel.Decision, side string, override float64, refreshed bool) (resolvedLLMTrigger, error) {
	t.Helper()
	candidate := hunterV7CandidateForDecision(ctx, dec)
	if candidate == nil {
		t.Fatalf("fixture candidate not found for %s", dec.Symbol)
	}
	return validateHunterV7LLMTriggerAtPrice(ctx, candidate, dec, side, override, refreshed)
}

func u36AssertWrongSide(t *testing.T, err error, wantDevPct float64) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected wrong-side refusal, got success")
	}
	var wsErr *llmTriggerWrongSideError
	if !errors.As(err, &wsErr) {
		t.Fatalf("expected *llmTriggerWrongSideError, got %T: %v", err, err)
	}
	if math.Abs(wsErr.DeviationPct-wantDevPct) > 0.005 {
		t.Fatalf("deviation pct: got %.4f%%, want ~%.4f%%", wsErr.DeviationPct, wantDevPct)
	}
	if !strings.Contains(err.Error(), "wrong_side_deviation_pct=") {
		t.Fatalf("error text must carry the deviation sample for audits, got: %v", err)
	}
}

// AKE pattern (short mirror): the snapshot price sits 0.02% past the trigger.
// The snapshot-price validation must refuse with a typed, measured error —
// no clamping happens before a refresh.
func TestU36_WrongSideSnapshotRefusalIsTypedAndMeasured(t *testing.T) {
	ctx, dec := u12NonStampedShortCase(99.78,
		[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
		u36ShortTrigger(99.8))
	_, err := u36Validate(t, ctx, dec, "short")
	u36AssertWrongSide(t, err, 0.02)
}

// Stage 1 outcome A: the refreshed price is back on the approaching side —
// the original trigger registers unchanged, no clamp.
func TestU36_RefreshedPriceBackOnApproachingSideRegistersOriginalTrigger(t *testing.T) {
	ctx, dec := u12NonStampedShortCase(99.78,
		[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
		u36ShortTrigger(99.8))
	res, err := u36ValidateAtPrice(t, ctx, dec, "short", 99.85, true)
	if err != nil {
		t.Fatalf("expected registration after refresh, got %v", err)
	}
	if res.wrongSideClamped {
		t.Fatalf("no clamp expected when refreshed price is on the approaching side")
	}
	if res.triggerPrice != 99.8 {
		t.Fatalf("trigger must stay at the LLM price 99.8, got %.8f", res.triggerPrice)
	}
}

// Stage 2 (AKE pattern): refreshed price still wrong side by 0.02% — the
// trigger clamps onto the refreshed live price and registers.
func TestU36_RefreshedWrongSideWithinToleranceClampsTrigger(t *testing.T) {
	ctx, dec := u12NonStampedShortCase(99.78,
		[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
		u36ShortTrigger(99.8))
	res, err := u36ValidateAtPrice(t, ctx, dec, "short", 99.78, true)
	if err != nil {
		t.Fatalf("expected clamped registration, got %v", err)
	}
	if !res.wrongSideClamped {
		t.Fatalf("expected wrongSideClamped marker")
	}
	if res.triggerPrice != 99.78 {
		t.Fatalf("trigger must clamp onto refreshed live price 99.78, got %.8f", res.triggerPrice)
	}
	if math.Abs(res.wrongSideDeviationPct-0.02) > 0.005 {
		t.Fatalf("recorded deviation: got %.4f%%, want ~0.02%%", res.wrongSideDeviationPct)
	}
}

// Stage 3 (LIGHT pattern): refreshed price wrong side by 0.64% — still
// refused, deviation recorded. Converting this to a market open was rejected
// in review (it would chase price and save neither case class).
func TestU36_RefreshedWrongSideBeyondToleranceStaysRefused(t *testing.T) {
	ctx, dec := u12NonStampedShortCase(99.16,
		[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
		u36ShortTrigger(99.8))
	_, err := u36ValidateAtPrice(t, ctx, dec, "short", 99.16, true)
	u36AssertWrongSide(t, err, 0.64)
}

// Order guarantee: without a refresh, even a 0.02% miss is refused — the
// clamp may only ever consume a refreshed price, never the stale snapshot.
func TestU36_NoClampWithoutRefresh(t *testing.T) {
	ctx, dec := u12NonStampedShortCase(99.78,
		[]local.V7ConfirmationCheck{{Code: "5m_or_15m_close_below_trigger", Passed: false}},
		u36ShortTrigger(99.8))
	_, err := u36ValidateAtPrice(t, ctx, dec, "short", 99.78, false)
	u36AssertWrongSide(t, err, 0.02)
}

// Long mirror of stage 2: AKE was a long; snapshot 0.02% past the trigger,
// refreshed price unchanged, clamp registers at the live price.
func TestU36_LongWrongSideClampsAfterRefresh(t *testing.T) {
	req := []string{"live_price_in_entry_zone", "5m_or_15m_close_above_trigger"}
	miss := []local.V7ConfirmationCheck{{Code: "5m_or_15m_close_above_trigger", Passed: false}}
	ctx, dec := u12NonStampedLongCase(102.2204, req, miss, u36LongTrigger(102.2))

	_, err := u36Validate(t, ctx, dec, "long")
	u36AssertWrongSide(t, err, 0.02)

	res, err := u36ValidateAtPrice(t, ctx, dec, "long", 102.2204, true)
	if err != nil {
		t.Fatalf("expected clamped registration, got %v", err)
	}
	if !res.wrongSideClamped || res.triggerPrice != 102.2204 {
		t.Fatalf("expected clamp onto 102.2204, got clamped=%v trigger=%.8f", res.wrongSideClamped, res.triggerPrice)
	}
}

// The clamp is not a geometry bypass: if clamping the trigger onto the live
// price puts it on the wrong side of take_profit, registration still refuses.
func TestU36_ClampDoesNotBypassTakeProfitGeometry(t *testing.T) {
	req := []string{"live_price_in_entry_zone", "5m_or_15m_close_above_trigger"}
	miss := []local.V7ConfirmationCheck{{Code: "5m_or_15m_close_above_trigger", Passed: false}}
	ctx, dec := u12NonStampedLongCase(102.2204, req, miss, u36LongTrigger(102.2))
	dec.TakeProfit = 102.21 // below the clamped trigger 102.2204
	_, err := u36ValidateAtPrice(t, ctx, dec, "long", 102.2204, true)
	if err == nil {
		t.Fatalf("expected refusal: clamped trigger is past take_profit")
	}
	var wsErr *llmTriggerWrongSideError
	if errors.As(err, &wsErr) {
		t.Fatalf("refusal must come from the take-profit geometry check, not F1: %v", err)
	}
	if !strings.Contains(err.Error(), "take_profit") {
		t.Fatalf("expected take_profit geometry refusal, got: %v", err)
	}
}

// Deviation helper sanity: symmetric, trigger-relative, zero-safe.
func TestU36_WrongSideDeviationPctHelper(t *testing.T) {
	if got := hunterV7WrongSideDeviationPct(100, 100.02); math.Abs(got-0.02) > 1e-9 {
		t.Fatalf("got %.6f, want 0.02", got)
	}
	if got := hunterV7WrongSideDeviationPct(100, 99.98); math.Abs(got-0.02) > 1e-9 {
		t.Fatalf("got %.6f, want 0.02", got)
	}
	if got := hunterV7WrongSideDeviationPct(0, 100); got != 0 {
		t.Fatalf("got %.6f, want 0 for zero trigger", got)
	}
}
