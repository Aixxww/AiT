package trader

import (
	"strings"
	"testing"

	"github.com/Aixxww/AiT/kernel"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U14 — Execution-veto byte-identity tests:
// Verifies that scan-time payload hard-block annotations are purely advisory
// duplication and NEVER weaken, move, bypass, or alter execution-time guard
// outcomes in trader/.
// ============================================================================

func newU14GuardAutoTrader(customGuards map[string]store.SetupGuardConfig) *AutoTrader {
	cfg := store.GetDefaultStrategyConfig("en")
	cfg.CoinSource.SourceType = "hunter_v7"
	if customGuards != nil {
		cfg.RiskControl.SetupGuard = customGuards
	}
	return &AutoTrader{
		name: "u14-test",
		config: AutoTraderConfig{
			StrategyConfig: &cfg,
		},
	}
}

func u14GuardContextAndDecision(cand kernel.CandidateCoin, action string, price, sl, tp float64) (*kernel.Context, *kernel.Decision) {
	dec := &kernel.Decision{
		Symbol:                   cand.Symbol,
		Action:                   action,
		Leverage:                 10,
		PositionSizeUSD:          50,
		Price:                    price,
		StopLoss:                 sl,
		TakeProfit:               tp,
		Confidence:               82,
		SelectedHunterV7SignalID: cand.V7SignalID,
		SelectedHunterV7Setup:    cand.V7SetupType,
		SelectedHunterV7Tier:     cand.V7ExecutionTier,
	}
	ctx := &kernel.Context{
		CandidateCoins: []kernel.CandidateCoin{cand},
	}
	return ctx, dec
}

// TestU14_ExecutionVetoByteIdentical_FailingAndPassing compares execution guard
// outcomes BEFORE (no U14 annotation) and AFTER (U14 scan-time annotation
// populated) for both failing and passing candidates across audited guards,
// asserting exact byte-identical errors, blocked reason codes, and pass/fail.
func TestU14_ExecutionVetoByteIdentical_FailingAndPassing(t *testing.T) {
	at := newU14GuardAutoTrader(nil)
	labZone := local.V7PriceZone{Lower: 0.03475827437358299, Upper: 0.035329412056607876}
	labFailPrice := labZone.Lower + 0.028*(labZone.Upper-labZone.Lower) // zone_pos = 2.8% < min 40%
	labPassPrice := labZone.Lower + 0.55*(labZone.Upper-labZone.Lower)  // zone_pos = 55.0% >= min 40%

	baseShort := func(symbol, setup string, zone local.V7PriceZone, price float64) kernel.CandidateCoin {
		return kernel.CandidateCoin{
			Symbol:             symbol,
			Direction:          "SHORT",
			V7SignalID:         "sig-u14-" + strings.ToLower(symbol),
			V7SetupType:        setup,
			V7MarketRegime:     "trend_down",
			V7ExecutionTier:    "EXECUTABLE",
			V7TierReason:       "alt_ladder_short_ready_strong_confirmed",
			V7Confidence:       "B",
			V7EntryZone:        zone,
			V7Invalidation:     local.V7InvalidationRule{Price: zone.Upper * 1.03},
			V7RequiredConfirms: []string{"live_price_in_entry_zone", "taker_buy_15m_lt_0_48"},
			V7ReasonCodes:      []string{setup},
			V7RiskTags:         []string{"execution_stop_tightened"},
			V7PriceContext:     &local.V7PriceContext{Last: price},
			V7DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: 0.41, OIChange1h: -0.6, OIChange4h: -1.2},
			V7ConfirmSummary:   &local.V7ConfirmationSummary{PassedHard: true, PassedReview: true},
		}
	}

	baseLong := func(symbol, setup string, zone local.V7PriceZone, price float64) kernel.CandidateCoin {
		c := baseShort(symbol, setup, zone, price)
		c.Direction = "LONG"
		c.V7MarketRegime = "trend_up"
		c.V7TierReason = "readiness_ready"
		c.V7Invalidation = local.V7InvalidationRule{Price: zone.Lower * 0.97}
		c.V7RequiredConfirms = []string{"live_price_in_entry_zone", "taker_buy_15m_gt_0_52"}
		c.V7DerivativesCtx = &local.V7DerivativesContext{TakerBuy15m: 0.61, OIChange1h: -0.6, OIChange4h: -1.2}
		return c
	}

	cases := []struct {
		name           string
		cand           kernel.CandidateCoin
		action         string
		price, sl, tp  float64
		wantScanGuard  string // empty = passing
		wantExecErrSub string // empty = must pass execution guard
	}{
		{
			name:           "failing_min_zone_pos_short_run2_labusdt",
			cand:           baseShort("LABUSDT", "alt_ladder_breakdown_short", labZone, labFailPrice),
			action:         "open_short",
			price:          labFailPrice,
			sl:             labZone.Upper * 1.03,
			tp:             labZone.Lower * 0.95,
			wantScanGuard:  kernel.V7ScanGuardMinZonePosShort,
			wantExecErrSub: "zone_pos 2.8%, min 40%",
		},
		{
			name:           "passing_min_zone_pos_short_labusdt",
			cand:           baseShort("LABUSDT", "alt_ladder_breakdown_short", labZone, labPassPrice),
			action:         "open_short",
			price:          labPassPrice,
			sl:             labZone.Upper * 1.03,
			tp:             labZone.Lower * 0.95,
			wantScanGuard:  "",
			wantExecErrSub: "",
		},
		{
			name:           "failing_max_zone_pos_long",
			cand:           baseLong("ALTUSDT", "alt_ladder_momentum_long", local.V7PriceZone{Lower: 100, Upper: 110}, 108.5),
			action:         "open_long",
			price:          108.5,
			sl:             97.0,
			tp:             115.0,
			wantScanGuard:  kernel.V7ScanGuardMaxZonePosLong,
			wantExecErrSub: "zone_pos 85.0%, max 72%",
		},
		{
			name:           "passing_max_zone_pos_long",
			cand:           baseLong("ALTUSDT", "alt_ladder_momentum_long", local.V7PriceZone{Lower: 100, Upper: 110}, 105.0),
			action:         "open_long",
			price:          105.0,
			sl:             97.0,
			tp:             115.0,
			wantScanGuard:  "",
			wantExecErrSub: "",
		},
		{
			name:           "failing_live_price_outside_entry_zone",
			cand:           baseLong("EZUSDT", "leader_momentum_long", local.V7PriceZone{Lower: 100, Upper: 110}, 112.0),
			action:         "open_long",
			price:          112.0,
			sl:             97.0,
			tp:             118.0,
			wantScanGuard:  kernel.V7ScanGuardLivePriceInEntryZone,
			wantExecErrSub: "outside entry zone",
		},
		{
			name:           "failing_whale_flow_zone_pos_max",
			cand:           baseLong("WHALEUSDT", "whale_flow_reversal", local.V7PriceZone{Lower: 100, Upper: 110}, 106.25),
			action:         "open_long",
			price:          106.25,
			sl:             97.0,
			tp:             115.0,
			wantScanGuard:  kernel.V7ScanGuardWhaleFlowZonePosMax,
			wantExecErrSub: "exceeds 45% confirmation limit",
		},
		{
			name: "failing_require_oi_flush",
			cand: func() kernel.CandidateCoin {
				c := baseShort("FRUSDT", "funding_reversal", local.V7PriceZone{Lower: 100, Upper: 110}, 106.0)
				c.V7DerivativesCtx = &local.V7DerivativesContext{OIChange1h: 1.2, OIChange4h: 0.5, TakerBuy15m: 0.42}
				return c
			}(),
			action:         "open_short",
			price:          106.0,
			sl:             113.0,
			tp:             98.0,
			wantScanGuard:  kernel.V7ScanGuardRequireOIFlush,
			wantExecErrSub: "OI is still building",
		},
		{
			name: "failing_risk_tag_combo_high_vol_stop_tightened",
			cand: func() kernel.CandidateCoin {
				c := baseLong("CMBUSDT", "leader_momentum_long", local.V7PriceZone{Lower: 100, Upper: 110}, 104.0)
				c.V7RiskTags = []string{"high_volatility", "execution_stop_tightened"}
				return c
			}(),
			action:         "open_long",
			price:          104.0,
			sl:             97.0,
			tp:             115.0,
			wantScanGuard:  kernel.V7ScanGuardRiskComboHighVolStopTight,
			wantExecErrSub: "wait_only_risk_combo",
		},
	}

	geom := kernel.HunterV7ExecutionGeometryForConfig(at.config.StrategyConfig)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blocks := kernel.EvaluateHunterV7ScanGuardBlocks(tc.cand, tc.price, []kernel.CandidateCoin{tc.cand}, geom)
			if tc.wantScanGuard == "" {
				if len(blocks) != 0 {
					t.Fatalf("expected no scan-time annotation, got %+v", blocks)
				}
			} else {
				found := false
				for _, b := range blocks {
					if b.Guard == tc.wantScanGuard && b.Status == kernel.HunterV7ExecutionGuardBlockStatusNonExecutableNow {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected scan-time annotation %q, got %+v", tc.wantScanGuard, blocks)
				}
			}

			// BEFORE: candidate WITHOUT U14 V7ScanGuardBlocks attached.
			candBefore := tc.cand
			candBefore.V7ScanGuardBlocks = nil
			ctxBefore, decBefore := u14GuardContextAndDecision(candBefore, tc.action, tc.price, tc.sl, tc.tp)
			outBefore := at.evaluateHunterV7ExecutionGuard(ctxBefore, decBefore)

			// AFTER: candidate WITH U14 V7ScanGuardBlocks attached.
			candAfter := tc.cand
			candAfter.V7ScanGuardBlocks = blocks
			ctxAfter, decAfter := u14GuardContextAndDecision(candAfter, tc.action, tc.price, tc.sl, tc.tp)
			outAfter := at.evaluateHunterV7ExecutionGuard(ctxAfter, decAfter)

			// Assert byte-identical error & blocked reason code between before and after.
			errStr := func(err error) string {
				if err == nil {
					return ""
				}
				return err.Error()
			}
			if errStr(outBefore.Err) != errStr(outAfter.Err) {
				t.Fatalf("execution guard error diverged:\n before=%q\n after =%q", errStr(outBefore.Err), errStr(outAfter.Err))
			}
			if outBefore.BlockedReasonCode != outAfter.BlockedReasonCode ||
				outBefore.SoleClosedBarConfirmCode != outAfter.SoleClosedBarConfirmCode {
				t.Fatalf("execution guard outcome metadata diverged: before=%+v after=%+v", outBefore, outAfter)
			}

			if tc.wantExecErrSub == "" {
				if outAfter.Err != nil {
					t.Fatalf("expected execution guard pass, got: %v", outAfter.Err)
				}
			} else {
				if outAfter.Err == nil || !strings.Contains(outAfter.Err.Error(), tc.wantExecErrSub) {
					t.Fatalf("expected execution guard error containing %q, got: %v", tc.wantExecErrSub, outAfter.Err)
				}
			}
		})
	}
}

// TestU14_LiveOpenGuardByteIdentical_RangeExpansionShort verifies that
// validateHunterV7LiveOpenGuard static checks for range_expansion_event SHORT
// produce byte-identical veto errors with and without U14 annotations.
func TestU14_LiveOpenGuardByteIdentical_RangeExpansionShort(t *testing.T) {
	at := newU14GuardAutoTrader(nil)
	zone := local.V7PriceZone{Lower: 100, Upper: 110}
	cand := kernel.CandidateCoin{
		Symbol:           "REUSDT",
		Direction:        "SHORT",
		V7SignalID:       "sig-u14-re",
		V7SetupType:      "range_expansion_event",
		V7ExecutionTier:  "EXECUTABLE",
		V7EntryZone:      zone,
		V7PriceContext:   &local.V7PriceContext{Last: 108.5},
		V7Readiness:      &local.V7ExecutionReadiness{EntryZonePos: 85.0},
		V7DerivativesCtx: &local.V7DerivativesContext{TakerBuy15m: 0.42},
	}
	geom := kernel.HunterV7ExecutionGeometryForConfig(at.config.StrategyConfig)
	blocks := kernel.EvaluateHunterV7ScanGuardBlocks(cand, 108.5, []kernel.CandidateCoin{cand}, geom)
	if len(blocks) != 1 || blocks[0].Guard != kernel.V7ScanGuardRangeExpShortZonePosMax {
		t.Fatalf("expected range_expansion_short_zone_pos_max block, got %+v", blocks)
	}

	ctxBefore, decBefore := u14GuardContextAndDecision(cand, "open_short", 108.5, 113.0, 98.0)
	errBefore := at.validateHunterV7LiveOpenGuard(ctxBefore, decBefore, "short", 108.5, 108.5)

	candAfter := cand
	candAfter.V7ScanGuardBlocks = blocks
	ctxAfter, decAfter := u14GuardContextAndDecision(candAfter, "open_short", 108.5, 113.0, 98.0)
	errAfter := at.validateHunterV7LiveOpenGuard(ctxAfter, decAfter, "short", 108.5, 108.5)

	if errBefore == nil || errAfter == nil || errBefore.Error() != errAfter.Error() {
		t.Fatalf("live open guard mismatch: before=%v after=%v", errBefore, errAfter)
	}
	if !strings.Contains(errAfter.Error(), "exceeds 80% rebound-risk limit") {
		t.Fatalf("unexpected live open guard error: %v", errAfter)
	}
}
