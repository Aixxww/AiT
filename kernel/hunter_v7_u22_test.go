package kernel

import (
	"encoding/json"
	"math"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// U22: the live RR floor is evaluated fee-net under the OD-2 convention
// (store.V7FeeNetRRAtTP1): round-trip cost deducted from the reward,
// added to the risk. These tests pin the kernel gate to the tracker's
// arithmetic, the boundary flip, the unset-cost fallback, the verdict
// record's fee-net/gross split, and replay the 23 run-2 verdicts.

func u22TestCoin(direction string, ref, stop, target float64) CandidateCoin {
	return CandidateCoin{
		Symbol:             "U22USDT",
		Direction:          direction,
		V7RRReferencePrice: ref,
		V7Invalidation:     local.V7InvalidationRule{Price: stop},
		V7Targets:          []local.V7Target{{Price: target}},
	}
}

func u22TestGeometry(costPct float64) HunterV7ExecutionGeometry {
	return HunterV7ExecutionGeometry{
		MinRR:         1.2,
		MinSLMovePct:  0.5, // below the fixture's 2% raw risk: no stop-floor binding
		MaxTPMovePct:  10,  // above the fixture's rewards: no TP-cap binding
		FeeNetCostPct: costPct,
	}
}

// With neither the TP cap nor the stop floor binding, the backend eval
// must reproduce store.V7FeeNetRRAtTP1 on identical inputs, for both
// directions and for default and custom costs.
func TestU22BackendRRMatchesFeeNetHelper(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  string
		cost float64
	}{
		{"long_default_cost", "LONG", store.DefaultV7FeeNetCostPct},
		{"short_default_cost", "SHORT", store.DefaultV7FeeNetCostPct},
		{"long_custom_cost", "LONG", 0.003},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var coin CandidateCoin
			if tc.dir == "LONG" {
				coin = u22TestCoin("LONG", 100, 98, 103)
			} else {
				coin = u22TestCoin("SHORT", 100, 102, 97)
			}
			res := hunterV7BackendCappedRREval(coin, u22TestGeometry(tc.cost), true)
			if !res.ok {
				t.Fatalf("eval not ok: %+v", res)
			}
			want, ok := store.V7FeeNetRRAtTP1(100, coin.V7Invalidation.Price, coin.V7Targets[0].Price, tc.cost)
			if !ok {
				t.Fatalf("helper not ok")
			}
			if math.Abs(res.rr-want) > 1e-9 {
				t.Fatalf("fee-net rr = %.12f, helper %.12f", res.rr, want)
			}
			if math.Abs(res.grossRR-1.5) > 1e-9 {
				t.Fatalf("gross rr = %.12f, want 1.5 (3%% / 2%%)", res.grossRR)
			}
			if res.feeNetCostPct != tc.cost {
				t.Fatalf("fee_net_cost_pct = %v, want %v", res.feeNetCostPct, tc.cost)
			}
		})
	}
}

// Boundary flip: gross RR 1.22 clears the 1.2 floor, fee-net RR
// (2.44 - 0.15) / (2 + 0.15) = 1.0651 does not. Pre-U22 this candidate
// passed; the fee-net gate must now report it below the floor.
func TestU22BoundaryFlipGrossPassesFeeNetFails(t *testing.T) {
	coin := u22TestCoin("LONG", 100, 98, 102.44)
	rr, floor, ok := hunterV7BackendCappedRR(coin, u22TestGeometry(store.DefaultV7FeeNetCostPct))
	if !ok {
		t.Fatalf("eval not ok")
	}
	if floor != 1.2 {
		t.Fatalf("floor = %v, want 1.2", floor)
	}
	wantNet := (2.44 - 0.15) / (2.0 + 0.15)
	if math.Abs(rr-wantNet) > 1e-9 {
		t.Fatalf("fee-net rr = %.12f, want %.12f", rr, wantNet)
	}
	if rr >= floor {
		t.Fatalf("fee-net rr %.6f must be below floor %.2f (flip)", rr, floor)
	}
	res := hunterV7BackendCappedRREval(coin, u22TestGeometry(store.DefaultV7FeeNetCostPct), false)
	if res.grossRR < floor {
		t.Fatalf("gross rr %.6f must clear floor %.2f (pre-U22 pass)", res.grossRR, floor)
	}
}

// An unset geometry cost falls back to store.DefaultV7FeeNetCostPct,
// exactly like EffectiveV7OutcomeTags; an explicit cost overrides it.
func TestU22UnsetCostFallsBackToDefault(t *testing.T) {
	coin := u22TestCoin("LONG", 100, 98, 103)
	res := hunterV7BackendCappedRREval(coin, u22TestGeometry(0), false)
	if res.feeNetCostPct != store.DefaultV7FeeNetCostPct {
		t.Fatalf("unset cost resolved to %v, want default %v", res.feeNetCostPct, store.DefaultV7FeeNetCostPct)
	}
	want, _ := store.V7FeeNetRRAtTP1(100, 98, 103, store.DefaultV7FeeNetCostPct)
	if math.Abs(res.rr-want) > 1e-9 {
		t.Fatalf("fee-net rr = %.12f, helper(default) %.12f", res.rr, want)
	}
	res = hunterV7BackendCappedRREval(coin, u22TestGeometry(0.003), false)
	if res.feeNetCostPct != 0.003 {
		t.Fatalf("explicit cost = %v, want 0.003", res.feeNetCostPct)
	}
}

// The persisted verdict record carries the fee-net value as capped_rr,
// the price-only value explicitly as gross_capped_rr, and the cost used.
func TestU22VerdictRecordCarriesFeeNetAndGross(t *testing.T) {
	coin := u22TestCoin("LONG", 100, 98, 102.44)
	rec := buildHunterV7RRVerdictRecord(coin, u22TestGeometry(store.DefaultV7FeeNetCostPct),
		"backend_rr_infeasible", HunterV7RRVerdictStagePromptFinal, 7, time.Unix(1700000000, 0))
	if !rec.OK {
		t.Fatalf("record not ok: %+v", rec)
	}
	wantNet := (2.44 - 0.15) / (2.0 + 0.15)
	if math.Abs(rec.CappedRR-wantNet) > 1e-9 {
		t.Fatalf("capped_rr = %.12f, want fee-net %.12f", rec.CappedRR, wantNet)
	}
	if math.Abs(rec.GrossCappedRR-1.22) > 1e-9 {
		t.Fatalf("gross_capped_rr = %.12f, want 1.22", rec.GrossCappedRR)
	}
	if rec.FeeNetCostPct != store.DefaultV7FeeNetCostPct {
		t.Fatalf("fee_net_cost_pct = %v, want %v", rec.FeeNetCostPct, store.DefaultV7FeeNetCostPct)
	}
}

// --- Run-2 replay over the 23 persisted verdicts (rr2b.json) ---

type u22ReplayRow struct {
	Symbol        string  `json:"symbol"`
	Direction     string  `json:"direction"`
	SetupType     string  `json:"setup_type"`
	SignalClass   string  `json:"signal_class"`
	Stack         string  `json:"stack"`
	RefPrice      float64 `json:"reference_price"`
	InvalPrice    float64 `json:"invalidation_price"`
	BestReward    float64 `json:"best_reward_pct"`
	EffRisk       float64 `json:"effective_risk_pct"`
	CappedRR      float64 `json:"capped_rr"`
	MinRRFloor    float64 `json:"min_rr_floor"`
	ResolvedMinRR float64 `json:"resolved_min_rr"`
	ResolvedMinSL float64 `json:"resolved_min_sl_move_pct"`
	ResolvedMaxTP float64 `json:"resolved_max_tp_move_pct"`
	TargetsJSON   string  `json:"target_rewards_json"`
	OK            int     `json:"ok"`
	Reason        string  `json:"reason"`
}

// For every stored run-2 verdict: (1) the stored terms must recompute
// the stored (gross) capped_rr, validating the term extraction; (2) the
// U22 fee transform on those terms gives the post-U22 verdict value —
// count floor flips and the RR delta distribution; (3) where the
// production eval, fed the reconstructed candidate and the row's
// resolved geometry, reproduces the stored gross RR, its fee-net RR
// must equal the terms-based fee-net value.
func TestU22Run2Replay(t *testing.T) {
	raw, err := os.ReadFile("/home/hatch/workspace/ait-live-postmortem-20261128/run2/rr2b.json")
	if err != nil {
		t.Skipf("run2 verdict export not available: %v", err)
	}
	var rows []u22ReplayRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("unmarshal rr2b.json: %v", err)
	}
	if len(rows) != 23 {
		t.Fatalf("want 23 run-2 verdicts, got %d", len(rows))
	}
	feePct := store.DefaultV7FeeNetCostPct * 100
	var deltas []float64
	flipsPassToFail, flipsFailToPass := 0, 0
	evalMatched := 0
	for i, row := range rows {
		if row.EffRisk <= 0 {
			t.Fatalf("row %d (%s): effective_risk_pct <= 0", i, row.Symbol)
		}
		gross := row.BestReward / row.EffRisk
		if math.Abs(gross-row.CappedRR) > 1e-6 {
			t.Fatalf("row %d (%s): stored terms recompute gross %.9f, stored capped_rr %.9f", i, row.Symbol, gross, row.CappedRR)
		}
		net := (row.BestReward - feePct) / (row.EffRisk + feePct)
		if net > gross+1e-12 {
			t.Fatalf("row %d (%s): fee-net %.9f exceeds gross %.9f", i, row.Symbol, net, gross)
		}
		deltas = append(deltas, net-row.CappedRR)
		wasPass, isPass := row.CappedRR >= row.MinRRFloor, net >= row.MinRRFloor
		switch {
		case wasPass && !isPass:
			flipsPassToFail++
		case !wasPass && isPass:
			flipsFailToPass++
		}

		// Production-eval cross-check (native stack only; T2 rows resolve
		// their floors through the T2 plumbing, not the row's geometry).
		if row.Stack == "t2" {
			continue
		}
		var terms []store.HunterV7RRTargetTerm
		if err := json.Unmarshal([]byte(row.TargetsJSON), &terms); err != nil || len(terms) == 0 {
			continue
		}
		coin := CandidateCoin{
			Symbol:             row.Symbol,
			Direction:          row.Direction,
			V7SetupType:        row.SetupType,
			V7SignalClass:      row.SignalClass,
			V7RRReferencePrice: row.RefPrice,
			V7Invalidation:     local.V7InvalidationRule{Price: row.InvalPrice},
		}
		for _, term := range terms {
			coin.V7Targets = append(coin.V7Targets, local.V7Target{Price: term.Price})
		}
		geometry := HunterV7ExecutionGeometry{
			MinRR:          row.ResolvedMinRR,
			MinSLMovePct:   row.ResolvedMinSL,
			MaxTPMovePct:   row.ResolvedMaxTP,
			ClassProfiles:  map[string]store.V7ClassRiskProfile{},
			SetupOverrides: map[string]store.V7SetupGeometryOverride{},
			FeeNetCostPct:  store.DefaultV7FeeNetCostPct,
		}
		res := hunterV7BackendCappedRREval(coin, geometry, false)
		if !res.ok || math.Abs(res.grossRR-row.CappedRR) > 1e-6*math.Max(1, row.CappedRR) {
			continue // reconstruction does not reproduce this row; terms replay above still covers it
		}
		evalMatched++
		if math.Abs(res.rr-net) > 1e-6 {
			t.Fatalf("row %d (%s): eval fee-net %.9f, terms fee-net %.9f", i, row.Symbol, res.rr, net)
		}
	}
	sort.Float64s(deltas)
	median := deltas[len(deltas)/2]
	t.Logf("run2 replay: 23 verdicts, flips pass->fail=%d fail->pass=%d, RR delta min=%.4f median=%.4f max=%.4f, eval cross-check matched %d rows",
		flipsPassToFail, flipsFailToPass, deltas[0], median, deltas[len(deltas)-1], evalMatched)
	if flipsFailToPass != 0 {
		t.Fatalf("fee-net RR can never flip a gross fail to a pass, got %d", flipsFailToPass)
	}
	if evalMatched == 0 {
		t.Fatalf("production-eval cross-check matched no rows; reconstruction is broken")
	}
}

// ---------------------------------------------------------------------------
// U22 fix: the decision validator (validateDecisionForMode) is LIVE on the
// V7 parse path — parseFullDecisionResponseWithTiers ->
// demoteInvalidDecisions -> validateDecisionForMode — and its RR floor
// comparison now applies the same fee-net conversion. (The original U22
// inventory misclassified the family as dead code; only the
// validateDecisions / validateDecision wrappers are production-dead.)
// ---------------------------------------------------------------------------

// The validator's fee-net conversion (decisionFeeNetRiskReward, the exact
// helper validateDecisionForMode delegates to) is arithmetically
// identical to store.V7FeeNetRRAtTP1 on identical prices, for both
// directions and for default and custom costs.
func TestU22FixValidatorRRMatchesFeeNetHelper(t *testing.T) {
	for _, tc := range []struct {
		name            string
		entry, stop, tp float64
		short           bool
		cost            float64
	}{
		{"long_default_cost", 100, 98, 103, false, store.DefaultV7FeeNetCostPct},
		{"short_default_cost", 100, 102, 97, true, store.DefaultV7FeeNetCostPct},
		{"long_custom_cost", 100, 98, 103, false, 0.003},
		{"short_custom_cost", 100, 102, 97.4, true, 0.003},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var riskPercent, rewardPercent float64
			if tc.short {
				riskPercent = (tc.stop - tc.entry) / tc.entry * 100
				rewardPercent = (tc.entry - tc.tp) / tc.entry * 100
			} else {
				riskPercent = (tc.entry - tc.stop) / tc.entry * 100
				rewardPercent = (tc.tp - tc.entry) / tc.entry * 100
			}
			got := decisionFeeNetRiskReward(riskPercent, rewardPercent, tc.cost)
			want, ok := store.V7FeeNetRRAtTP1(tc.entry, tc.stop, tc.tp, tc.cost)
			if !ok {
				t.Fatalf("helper rejected the fixture")
			}
			if math.Abs(got-want) > 1e-9 {
				t.Fatalf("validator fee-net RR %.12f, helper %.12f", got, want)
			}
		})
	}
}

// Boundary flip at the validator layer: a decision whose gross RR clears
// the floor but whose fee-net RR does not is rejected with the fee-net
// error (and demoted through the parse path); a fee-net-passing decision
// survives. An unset cost resolves to the store default; a larger
// configured cost flips a default-passing decision.
func TestU22FixValidatorFeeNetFlip(t *testing.T) {
	priceMap := map[string]float64{"XUSDT": 100}
	floor := FixedDecisionRRFloor(1.2)
	mk := func(action string, sl, tp float64) *Decision {
		return &Decision{Symbol: "XUSDT", Action: action, Leverage: 5, PositionSizeUSD: 100,
			StopLoss: sl, TakeProfit: tp, Confidence: 80, Reasoning: "t"}
	}
	// LONG: risk 2% (SL 98), reward 2.6% (TP 102.6) -> gross RR 1.30
	// clears the 1.2 floor, fee-net ≈1.14 does not.
	err := validateDecision(mk("open_long", 98, 102.6), 1000, 20, 20, 10, 10, nil, priceMap, floor, 0, store.DefaultV7FeeNetCostPct)
	if err == nil || !strings.Contains(err.Error(), "fee-net risk/reward ratio too low (1.14:1)") {
		t.Fatalf("gross-passing / fee-net-failing long must be rejected with the fee-net ratio, got %v", err)
	}
	// Same shape SHORT: risk 2% (SL 102), reward 2.6% (TP 97.4).
	err = validateDecision(mk("open_short", 102, 97.4), 1000, 20, 20, 10, 10, nil, priceMap, floor, 0, store.DefaultV7FeeNetCostPct)
	if err == nil || !strings.Contains(err.Error(), "fee-net risk/reward ratio too low") {
		t.Fatalf("gross-passing / fee-net-failing short must be rejected, got %v", err)
	}
	// Fee-net pass: reward 3% (TP 103) -> fee-net ≈1.33 >= 1.2.
	if err := validateDecision(mk("open_long", 98, 103), 1000, 20, 20, 10, 10, nil, priceMap, floor, 0, store.DefaultV7FeeNetCostPct); err != nil {
		t.Fatalf("fee-net-passing long must survive, got %v", err)
	}
	// An unset cost (0) resolves to the store default: same flip.
	if err := validateDecision(mk("open_long", 98, 102.6), 1000, 20, 20, 10, 10, nil, priceMap, floor, 0, 0); err == nil {
		t.Fatal("unset cost must resolve to the default and still flip the gross-passing decision")
	}
	// A larger configured cost (1% round trip) flips the default-passing
	// TP 103 shape: (3 - 1) / (2 + 1) = 0.67 < 1.2.
	if err := validateDecision(mk("open_long", 98, 103), 1000, 20, 20, 10, 10, nil, priceMap, floor, 0, 0.01); err == nil {
		t.Fatal("a 1% configured cost must flip the TP 103 decision")
	}
	// End to end: through the parse path the flipped open is demoted to
	// wait with the fee-net RR rejection; the fee-net-passing open
	// survives untouched.
	resp := `<decision>[{"symbol":"XUSDT","action":"open_long","leverage":5,"position_size_usd":100,"stop_loss":98,"take_profit":102.6,"confidence":80,"reasoning":"gross passes, fee-net fails"},` +
		`{"symbol":"XUSDT","action":"open_long","leverage":5,"position_size_usd":100,"stop_loss":98,"take_profit":103,"confidence":80,"reasoning":"fee-net passes"}]</decision>`
	fd, err := parseFullDecisionResponse(resp, 1000, 20, 20, 10, 10, nil, false, priceMap, floor, 0, store.DefaultV7FeeNetCostPct)
	if err != nil || len(fd.Decisions) != 2 {
		t.Fatalf("parse: %v %+v", err, fd)
	}
	if got := fd.Decisions[0]; got.Action != "wait" || got.RejectedAction != "open_long" || !strings.Contains(got.ValidatorRejection, "fee-net risk/reward") {
		t.Fatalf("flipped open must be demoted with the fee-net RR rejection, got %+v", got)
	}
	if got := fd.Decisions[1]; got.Action != "open_long" || got.ValidatorRejection != "" {
		t.Fatalf("fee-net-passing open must survive, got %+v", got)
	}
}
