package local

import (
	"math"
	"testing"

	"github.com/Aixxww/AiT/store"
)

// U22 (router side): the RR values the floor checks consume — finalize
// demotion, confirmation summary — are fee-net under the OD-2 convention
// (store.V7FeeNetRRAtTP1). The price-only v7SignalRiskReward remains for
// scoring heuristics (readiness / momentum timing bands).

func u22Sig(direction V7Direction, stop, target float64) *V7SignalOutput {
	return &V7SignalOutput{
		Symbol:       "U22USDT",
		Direction:    direction,
		SetupType:    V7SetupTrendBreakoutLong,
		Invalidation: V7InvalidationRule{Price: stop},
		Targets:      []V7Target{{Price: target}},
	}
}

// The fee-net variant must reproduce the store helper on identical
// inputs (same entry / stop / target / cost), both directions.
func TestU22SignalRiskRewardFeeNetMatchesHelper(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  V7Direction
		stop float64
		tp   float64
	}{
		{"long", V7DirLong, 98, 103},
		{"short", V7DirShort, 102, 97},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := u22Sig(tc.dir, tc.stop, tc.tp)
			got, ok := v7SignalRiskRewardFeeNet(sig, 100, store.DefaultV7FeeNetCostPct)
			if !ok {
				t.Fatalf("fee-net rr not computable")
			}
			want, wok := store.V7FeeNetRRAtTP1(100, tc.stop, tc.tp, store.DefaultV7FeeNetCostPct)
			if !wok {
				t.Fatalf("helper not computable")
			}
			if math.Abs(got-want) > 1e-9 {
				t.Fatalf("fee-net rr = %.12f, helper %.12f", got, want)
			}
			gross, gok := v7SignalRiskReward(sig, 100)
			if !gok || math.Abs(gross-1.5) > 1e-9 {
				t.Fatalf("gross rr = %.12f (ok=%v), want 1.5", gross, gok)
			}
			if got >= gross {
				t.Fatalf("fee-net %.6f must be below gross %.6f", got, gross)
			}
		})
	}
}

// Boundary flip at finalize: gross RR 1.22 clears the default 1.2
// floor, fee-net RR 1.0651 does not, so the signal must be demoted to
// invalid_rr under the default (unset) cost config; a comfortably
// profitable geometry stays valid.
func TestU22FinalizeDemotesFeeNetBelowFloor(t *testing.T) {
	mk := func(target float64) *V7SignalOutput {
		return &V7SignalOutput{
			Symbol:         "U22USDT",
			Direction:      V7DirLong,
			SetupType:      V7SetupTrendBreakoutLong,
			Status:         V7StatusWaitConfirm,
			SetupScore:     80,
			TimingScore:    60,
			RiskScore:      0,
			LiquidityScore: 100,
			EntryMode:      V7EntryBreakout,
			EntryZone:      V7PriceZone{Lower: 99, Upper: 101},
			Invalidation:   V7InvalidationRule{Price: 98},
			Targets:        []V7Target{{Price: target}},
		}
	}
	ctx := &V7SymbolContext{CurrentPrice: 100}
	cfg := DefaultV7Config() // floor 1.2, cost unset -> default 0.0015

	flip := mk(102.44)
	finalizeV7SignalForExecution(flip, ctx, cfg)
	if flip.ExecutionQuality != V7ExecInvalidRR {
		t.Fatalf("fee-net-below-floor signal quality = %q, want %q", flip.ExecutionQuality, V7ExecInvalidRR)
	}

	control := mk(103.5) // gross 1.75, fee-net ~1.558: clears the floor
	finalizeV7SignalForExecution(control, ctx, cfg)
	if control.ExecutionQuality == V7ExecInvalidRR {
		t.Fatalf("control signal wrongly demoted to invalid_rr")
	}
}

// The confirmation summary RR — the value the kernel floor check and
// the payload consume — is the fee-net value.
func TestU22ConfirmationSummaryRRIsFeeNet(t *testing.T) {
	sig := u22Sig(V7DirLong, 98, 103)
	sig.SetupType = V7SetupTrendBreakoutLong
	ctx := &V7SymbolContext{CurrentPrice: 100}
	summary := EvaluateV7Confirmations(sig, ctx, DefaultV7Config())
	want, _ := store.V7FeeNetRRAtTP1(100, 98, 103, store.DefaultV7FeeNetCostPct)
	if math.Abs(summary.RR-want) > 1e-9 {
		t.Fatalf("summary.RR = %.12f, want fee-net %.12f", summary.RR, want)
	}
}

// Displacement geometry: fee-net transform on the zone-midpoint entry,
// mirroring the helper; cost 0 reproduces the price-only value.
func TestU22DisplacementFeeNet(t *testing.T) {
	sig := &V7SignalOutput{
		Symbol:       "U22USDT",
		Direction:    V7DirLong,
		SetupType:    V7SetupDisplacementLong,
		EntryZone:    V7PriceZone{Lower: 98, Upper: 102}, // midpoint 100
		Invalidation: V7InvalidationRule{Price: 98},
		Targets:      []V7Target{{Price: 102.44}},
	}
	ctx := &V7SymbolContext{CurrentPrice: 100}
	got, ok := displacementBestRR(sig, ctx, store.DefaultV7FeeNetCostPct)
	if !ok {
		t.Fatalf("displacement best rr not computable")
	}
	want, wok := store.V7FeeNetRRAtTP1(100, 98, 102.44, store.DefaultV7FeeNetCostPct)
	if !wok || math.Abs(got-want) > 1e-9 {
		t.Fatalf("displacement fee-net rr = %.12f, helper %.12f", got, want)
	}
	gross, gok := displacementBestRR(sig, ctx, 0)
	if !gok || math.Abs(gross-1.22) > 1e-9 {
		t.Fatalf("displacement gross rr = %.12f (ok=%v), want 1.22", gross, gok)
	}
	// The floor pass with the default cost must now reject this geometry
	// (gross 1.22 >= 1.2 but fee-net 1.0651 < 1.2).
	applyDisplacementRRFloor(sig, ctx, 1.2, store.DefaultV7FeeNetCostPct)
	if sig.ExecutionQuality != V7ExecInvalidRR {
		t.Fatalf("displacement quality = %q, want %q", sig.ExecutionQuality, V7ExecInvalidRR)
	}
}
