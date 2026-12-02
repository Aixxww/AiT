package trader

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/market"
	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Unit U10 (P1-2) — Payload / guard agreement & hard-constraint regression tests
// ============================================================================

type u10PayloadGeoExtract struct {
	ExecutionGeometry *struct {
		InsideEntryZone       bool    `json:"inside_entry_zone"`
		PriceOutsideEntryZone bool    `json:"price_outside_entry_zone"`
		TriggerPrice          float64 `json:"trigger_price"`
	} `json:"execution_geometry"`
}

func u10TryExtractPayloadGeo(t *testing.T, prompt string, symbol string) (u10PayloadGeoExtract, bool) {
	t.Helper()
	const prefix = "hunter_v7_signal_json: "
	for _, line := range strings.Split(prompt, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		raw := strings.TrimPrefix(line, prefix)
		var peek struct {
			Symbol string `json:"symbol"`
		}
		if err := json.Unmarshal([]byte(raw), &peek); err != nil {
			continue
		}
		if peek.Symbol == symbol {
			var out u10PayloadGeoExtract
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				t.Fatalf("unmarshal payload for %s: %v", symbol, err)
			}
			return out, true
		}
	}
	return u10PayloadGeoExtract{}, false
}

func u10ExtractPayloadGeo(t *testing.T, prompt string, symbol string) u10PayloadGeoExtract {
	t.Helper()
	out, ok := u10TryExtractPayloadGeo(t, prompt, symbol)
	if !ok {
		t.Fatalf("did not find hunter_v7_signal_json line for %s in prompt", symbol)
	}
	return out
}

func u10BuildGuardCandidate(symbol, dir, setup string, zone local.V7PriceZone, price, atr15mPct float64, missingZoneInSummary bool) kernel.CandidateCoin {
	execCtx := &local.V7ExecutionContext{
		Timeframes: map[string]local.V7ExecutionTimeframeSummary{},
	}
	if atr15mPct > 0 {
		execCtx.Timeframes["15m"] = local.V7ExecutionTimeframeSummary{
			Timeframe: "15m",
			HasATR:    true,
			ATRPct:    atr15mPct,
			LastClose: (zone.Lower + zone.Upper) / 2,
		}
	}
	// U39: stop offset 1.0 → 1.3. At the within-band prices (±0.30
	// beyond the zone edge) the old offset produced a 1.79–1.81%
	// stop, which the deleted widening simulation used to lift over
	// the 2.0% floor; honest geometry demotes those candidates
	// before the band logic this file tests is ever reached.
	stop := zone.Lower - 1.3
	tp1 := zone.Upper + 4.5
	regime := "trend_up"
	taker := 0.58
	trigger := zone.Upper
	if dir == "SHORT" {
		stop = zone.Upper + 1.3
		tp1 = zone.Lower - 4.5
		regime = "trend_down"
		taker = 0.42
		trigger = zone.Lower
	}
	stack := local.V7StackT2
	sigClass := store.V7ClassImpulse
	tierReason := "t2_impulse_triggered"
	if setup == "trend_pullback_short" {
		sigClass = store.V7ClassReversal
		tierReason = "t2_reversal_triggered"
	} else if setup == "alt_ladder_breakdown_short" || setup == "breakdown_momentum_short" || setup == "alt_ladder_momentum_long" {
		stack = ""
		trigger = 0
		tierReason = "native_continuation_ready"
	}
	requiredConfirms := []string{"live_price_in_entry_zone"}
	if setup == "breakdown_momentum_short" {
		// U10c Fix B: real production V7EntryFastConfirm RequiredConfirms (no live_price_in_entry_zone).
		requiredConfirms = []string{
			"5m_or_15m_close_below_trigger",
			"taker_buy_15m_lt_0_48",
			"no_immediate_reclaim_of_trigger_level",
		}
	}
	summary := &local.V7ConfirmationSummary{
		PassedHard:   true,
		PassedReview: !missingZoneInSummary,
	}
	if missingZoneInSummary {
		summary.MissingReview = []local.V7ConfirmationCheck{
			{Code: "live_price_in_entry_zone", Passed: false, Severity: local.V7ConfirmReviewWait},
		}
	}
	reasons := []string{"fresh_micro_confirmed", "fresh_rest_confirmed"}
	if setup == "alt_ladder_breakdown_short" {
		reasons = append(reasons, "alt_ladder_breakdown_short", "alt_ladder_downshift_early", "alt_ladder_taker_sell", "alt_ladder_new_shorts", "no_new_high_after_rejection")
	}
	return kernel.CandidateCoin{
		Symbol:             symbol,
		Sources:            []string{"hunter"},
		Direction:          dir,
		V7SignalID:         "sig-" + strings.ToLower(symbol),
		V7Stack:            stack,
		V7SignalClass:      sigClass,
		V7LifecycleState:   "TRIGGERED",
		V7TriggerPrice:     trigger,
		V7SetupType:        setup,
		V7ExecutionTier:    "REVIEWABLE",
		V7TierReason:       tierReason,
		V7ExecutionQuality: "ready",
		V7Status:           "candidate",
		V7Confidence:       "HIGH",
		V7RiskLevel:        "LOW",
		V7MarketRegime:     regime,
		V7AIPriority:       80,
		V7SetupScore:       82,
		V7TimingScore:      75,
		V7LiquidityScore:   90,
		V7RiskScore:        15,
		V7EntryZone:        zone,
		V7Invalidation:     local.V7InvalidationRule{Price: stop, Reason: "structure_stop"},
		V7Targets:          []local.V7Target{{Price: tp1}},
		V7TP1Price:         tp1,
		V7RequiredConfirms: requiredConfirms,
		V7ConfirmSummary:   summary,
		V7ReasonCodes:      reasons,
		V7PriceContext:     &local.V7PriceContext{Last: price},
		V7DerivativesCtx:   &local.V7DerivativesContext{TakerBuy15m: taker},
		V7ExecutionContext: execCtx,
	}
}

func TestU10_PayloadAndGuardAgreement(t *testing.T) {
	// Entry zone [100.0, 100.5], mid=100.25, ATR15mPct=1.5 -> ATR15m = 1.50375, band = 0.35 * 1.50375 = 0.5263125.
	// LONG  effective zone: [100.0000, 101.0263]
	// SHORT effective zone: [ 99.4737, 100.5000]
	zone := local.V7PriceZone{Lower: 100.0, Upper: 100.5}

	cases := []struct {
		name      string
		symbol    string
		dir       string
		action    string
		setup     string
		atr15mPct float64
		price     float64
		wantPass  bool
	}{
		{
			name:      "long_continuation_within_band_passes_both",
			symbol:    "LONGBANDUSDT",
			dir:       "LONG",
			action:    "open_long",
			setup:     "momentum_continuation_long",
			atr15mPct: 1.5,
			price:     100.80, // +0.30 <= +0.5263
			wantPass:  true,
		},
		{
			name:      "long_continuation_beyond_band_fails_both",
			symbol:    "LONGOUTUSDT",
			dir:       "LONG",
			action:    "open_long",
			setup:     "momentum_continuation_long",
			atr15mPct: 1.5,
			price:     101.20, // +0.70 > +0.5263
			wantPass:  false,
		},
		{
			name:      "long_continuation_stop_side_not_expanded_fails_both",
			symbol:    "LONGSTOPUSDT",
			dir:       "LONG",
			action:    "open_long",
			setup:     "momentum_continuation_long",
			atr15mPct: 1.5,
			price:     99.80, // below raw lower, stop side
			wantPass:  false,
		},
		{
			name:      "short_continuation_within_band_passes_both",
			symbol:    "SHORTBANDUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "momentum_continuation_short",
			atr15mPct: 1.5,
			price:     99.70, // -0.30 >= -0.5263
			wantPass:  true,
		},
		{
			name:      "short_continuation_beyond_band_fails_both",
			symbol:    "SHORTOUTUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "momentum_continuation_short",
			atr15mPct: 1.5,
			price:     99.30, // -0.70 < -0.5263
			wantPass:  false,
		},
		{
			name:      "short_continuation_stop_side_not_expanded_fails_both",
			symbol:    "SHORTSTOPUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "momentum_continuation_short",
			atr15mPct: 1.5,
			price:     100.70, // above raw upper, stop side
			wantPass:  false,
		},
		{
			name:      "short_continuation_zero_atr_fails_closed_both",
			symbol:    "NOATRUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "momentum_continuation_short",
			atr15mPct: 0,
			price:     99.70,
			wantPass:  false,
		},
		{
			name:      "non_continuation_reversal_no_band_fails_both",
			symbol:    "REVUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "trend_pullback_short",
			atr15mPct: 1.5,
			price:     99.70,
			wantPass:  false,
		},
		// U10b Fix 1: guarded native continuation setups (BuiltinSetupGuards MinZonePosShort / MaxZonePosLong).
		{
			name:      "native_alt_ladder_breakdown_short_within_band_passes_both",
			symbol:    "LADSHBANDUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "alt_ladder_breakdown_short",
			atr15mPct: 1.5,
			price:     99.70, // -0.30 >= -0.5263, clamped raw zone_pos=0% but exempt in breakout band
			wantPass:  true,
		},
		{
			name:      "native_alt_ladder_breakdown_short_beyond_band_fails_both",
			symbol:    "LADSHOUTUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "alt_ladder_breakdown_short",
			atr15mPct: 1.5,
			price:     99.30, // -0.70 < -0.5263
			wantPass:  false,
		},
		{
			name:      "native_breakdown_momentum_short_within_band_passes_both",
			symbol:    "BRKBANDUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "breakdown_momentum_short",
			atr15mPct: 1.5,
			price:     99.70, // clamped raw zone_pos=0%, MinZonePosShort=45 exempt in breakout band
			wantPass:  true,
		},
		{
			name:      "native_breakdown_momentum_short_beyond_band_fails_both",
			symbol:    "BRKOUTUSDT",
			dir:       "SHORT",
			action:    "open_short",
			setup:     "breakdown_momentum_short",
			atr15mPct: 1.5,
			price:     99.30,
			wantPass:  false,
		},
		{
			name:      "native_alt_ladder_momentum_long_within_band_passes_both",
			symbol:    "LADLNGBANDUSDT",
			dir:       "LONG",
			action:    "open_long",
			setup:     "alt_ladder_momentum_long",
			atr15mPct: 1.5,
			price:     100.80, // clamped raw zone_pos=100%, MaxZonePosLong=72 exempt in breakout band
			wantPass:  true,
		},
		{
			name:      "native_alt_ladder_momentum_long_beyond_band_fails_both",
			symbol:    "LADLNGOUTUSDT",
			dir:       "LONG",
			action:    "open_long",
			setup:     "alt_ladder_momentum_long",
			atr15mPct: 1.5,
			price:     101.20,
			wantPass:  false,
		},
	}

	cfg := store.GetDefaultStrategyConfig("en")
	cfg.CoinSource.SourceType = "hunter_v7"
	engine := kernel.NewStrategyEngine(&cfg)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at, _ := p02Trader(t, "u10-"+tc.symbol, false, nil, tc.price)

			// 1. Payload check via real kernel prompt builder.
			candPrompt := u10BuildGuardCandidate(tc.symbol, tc.dir, tc.setup, zone, tc.price, tc.atr15mPct, false)
			ctxPrompt := &kernel.Context{
				CurrentTime:    "2026-11-28 08:00:00",
				Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
				CandidateCoins: []kernel.CandidateCoin{candPrompt},
				MarketDataMap: map[string]*market.Data{
					tc.symbol: {Symbol: tc.symbol, CurrentPrice: tc.price},
				},
			}
			prompt := engine.BuildUserPrompt(ctxPrompt)
			payloadInside := kernel.HunterV7CandidateInsideEntryZone(candPrompt, tc.price)
			if payloadInside != tc.wantPass {
				t.Fatalf("HunterV7CandidateInsideEntryZone = %v, want %v", payloadInside, tc.wantPass)
			}
			if geo, hasJSON := u10TryExtractPayloadGeo(t, prompt, tc.symbol); hasJSON {
				if geo.ExecutionGeometry == nil {
					t.Fatalf("missing execution_geometry in payload")
				}
				if geo.ExecutionGeometry.InsideEntryZone != tc.wantPass {
					t.Fatalf("payload inside_entry_zone = %v, want %v", geo.ExecutionGeometry.InsideEntryZone, tc.wantPass)
				}
				if geo.ExecutionGeometry.PriceOutsideEntryZone != !tc.wantPass {
					t.Fatalf("payload price_outside_entry_zone = %v, want %v", geo.ExecutionGeometry.PriceOutsideEntryZone, !tc.wantPass)
				}
			} else if tc.wantPass {
				t.Fatalf("expected expanded hunter_v7_signal_json for passing candidate %s", tc.symbol)
			} else if !strings.Contains(prompt, tc.symbol) {
				// Native out-of-band candidates demote live_price_in_entry_zone into MissingReview
				// (U10b Fix 4) and downgrade to WATCH rather than expanding an open-review payload.
				t.Fatalf("expected WATCH mention for demoted out-of-band candidate %s", tc.symbol)
			}

			// 2. Guard check (path A: summary passed at scan time -> post-sizing checks:
			//    validateHunterV7EntryZone when live_price_in_entry_zone is required, or
			//    BuiltinSetupGuards MinZonePosShort / MaxZonePosLong on V7EntryFastConfirm setups).
			candGuard := u10BuildGuardCandidate(tc.symbol, tc.dir, tc.setup, zone, tc.price, tc.atr15mPct, false)
			requiresLiveZone := containsStringValue(candGuard.V7RequiredConfirms, "live_price_in_entry_zone")
			ctxGuard := &kernel.Context{
				Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
				CandidateCoins: []kernel.CandidateCoin{candGuard},
				MarketDataMap: map[string]*market.Data{
					tc.symbol: {Symbol: tc.symbol, CurrentPrice: tc.price},
				},
			}
			dec := &kernel.Decision{
				Symbol:                   tc.symbol,
				Action:                   tc.action,
				Price:                    tc.price,
				PositionSizeUSD:          50,
				Leverage:                 5,
				Confidence:               80,
				SelectedHunterV7SignalID: candGuard.V7SignalID,
			}
			outA := at.evaluateHunterV7ExecutionGuard(ctxGuard, dec)
			if tc.wantPass && outA.Err != nil {
				t.Fatalf("guard path A expected PASS, got err: %v", outA.Err)
			}
			wantErrSubstr := "live_price_in_entry_zone"
			if !requiresLiveZone {
				wantErrSubstr = "zone_pos"
			}
			if !tc.wantPass && outA.Err == nil {
				t.Fatalf("guard path A expected BLOCK (%s), got nil", wantErrSubstr)
			}
			if !tc.wantPass && !strings.Contains(outA.Err.Error(), wantErrSubstr) {
				t.Fatalf("guard path A blocked with unexpected reason (want %q): %v", wantErrSubstr, outA.Err)
			}

			// 3. End-to-end live-confirm path (only applicable for setups whose RequiredConfirms
			//    include live_price_in_entry_zone: scan-time MissingReview has live_price_in_entry_zone,
			//    settled during BuildUserPrompt via shared V7PriceInsideEntryZone, then verified by guard).
			if requiresLiveZone {
				candLive := u10BuildGuardCandidate(tc.symbol, tc.dir, tc.setup, zone, tc.price, tc.atr15mPct, true)
				ctxLive := &kernel.Context{
					CurrentTime:    "2026-11-28 08:00:00",
					Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
					CandidateCoins: []kernel.CandidateCoin{candLive},
					MarketDataMap: map[string]*market.Data{
						tc.symbol: {Symbol: tc.symbol, CurrentPrice: tc.price},
					},
				}
				promptLive := engine.BuildUserPrompt(ctxLive)
				if geoLive, hasJSON := u10TryExtractPayloadGeo(t, promptLive, tc.symbol); hasJSON {
					if geoLive.ExecutionGeometry == nil || geoLive.ExecutionGeometry.InsideEntryZone != tc.wantPass {
						t.Fatalf("live-confirm payload inside_entry_zone = %+v, want %v", geoLive.ExecutionGeometry, tc.wantPass)
					}
				} else if tc.wantPass {
					t.Fatalf("expected expanded live-confirm payload for passing candidate %s", tc.symbol)
				}
				outB := at.evaluateHunterV7ExecutionGuard(ctxLive, dec)
				if tc.wantPass && outB.Err != nil {
					t.Fatalf("guard path B (post-prompt live confirm) expected PASS, got err: %v", outB.Err)
				}
				if !tc.wantPass && outB.Err == nil {
					t.Fatalf("guard path B (post-prompt live confirm) expected BLOCK, got nil")
				}

				// 4. Direct agreement between validateHunterV7EntryZone and payload inside_entry_zone.
				zoneErr := validateHunterV7EntryZone(&candGuard, dec, tc.price)
				if (zoneErr == nil) != payloadInside {
					t.Fatalf("payload/guard disagreement: payload inside=%v, validateHunterV7EntryZone err=%v",
						payloadInside, zoneErr)
				}
			} else {
				// For V7EntryFastConfirm setups (e.g. breakdown_momentum_short), validateHunterV7EntryZone
				// is a no-op; verify direct agreement between payload inside_entry_zone and
				// validateHunterV7LiveOpenGuard (which enforces MinZonePosShort / MaxZonePosLong
				// outside the raw zone when not in the breakout band).
				if zoneErr := validateHunterV7EntryZone(&candGuard, dec, tc.price); zoneErr != nil {
					t.Fatalf("expected validateHunterV7EntryZone to be a no-op without live_price_in_entry_zone, got %v", zoneErr)
				}
				liveErr := at.validateHunterV7LiveOpenGuard(ctxGuard, dec, strings.ToLower(tc.dir), tc.price, tc.price)
				if (liveErr == nil) != payloadInside {
					t.Fatalf("payload/live-guard disagreement: payload inside=%v, validateHunterV7LiveOpenGuard err=%v",
						payloadInside, liveErr)
				}
				if !tc.wantPass && !strings.Contains(liveErr.Error(), "zone_pos") {
					t.Fatalf("expected validateHunterV7LiveOpenGuard to block via zone_pos, got %v", liveErr)
				}
			}
		})
	}

	// U10b Fix 1: shallow prices INSIDE the raw zone must STILL be blocked by
	// BuiltinSetupGuards MinZonePosShort / MaxZonePosLong as before.
	shallowCases := []struct {
		name   string
		symbol string
		dir    string
		action string
		setup  string
		price  float64
	}{
		{"alt_ladder_short_raw_shallow_10pct", "SHALLOW1USDT", "SHORT", "open_short", "alt_ladder_breakdown_short", 100.05}, // 10% < 40%
		{"breakdown_short_raw_shallow_20pct", "SHALLOW2USDT", "SHORT", "open_short", "breakdown_momentum_short", 100.10},    // 20% < 45%
		{"alt_ladder_long_raw_high_90pct", "SHALLOW3USDT", "LONG", "open_long", "alt_ladder_momentum_long", 100.45},         // 90% > 72%
	}
	for _, sc := range shallowCases {
		t.Run(sc.name, func(t *testing.T) {
			at, _ := p02Trader(t, "u10-"+sc.symbol, false, nil, sc.price)
			cand := u10BuildGuardCandidate(sc.symbol, sc.dir, sc.setup, zone, sc.price, 1.5, false)
			ctxGuard := &kernel.Context{
				Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
				CandidateCoins: []kernel.CandidateCoin{cand},
				MarketDataMap: map[string]*market.Data{
					sc.symbol: {Symbol: sc.symbol, CurrentPrice: sc.price},
				},
			}
			dec := &kernel.Decision{
				Symbol:                   sc.symbol,
				Action:                   sc.action,
				Price:                    sc.price,
				PositionSizeUSD:          50,
				Leverage:                 5,
				Confidence:               80,
				SelectedHunterV7SignalID: cand.V7SignalID,
			}
			out := at.evaluateHunterV7ExecutionGuard(ctxGuard, dec)
			if out.Err == nil || !strings.Contains(out.Err.Error(), "zone_pos") {
				t.Fatalf("%s: expected MinZonePos/MaxZonePos block for in-raw-zone shallow price, got %v", sc.name, out.Err)
			}
		})
	}
}

func TestU10_GuardZeroDecisionPriceUsesMarketDataRefConsistently(t *testing.T) {
	// When decision.Price == 0, guard zone checks resolve the live price from
	// ctx.MarketDataMap consistently with the shared tolerance-band helper:
	// within-band (99.60 >= 99.293) passes, beyond-band (99.10 < 99.293) blocks.
	zone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}
	cand := u10BuildGuardCandidate("REFTESTUSDT", "SHORT", "momentum_continuation_short", zone, 101.0, 2.0, false)
	dec := &kernel.Decision{
		Symbol:                   "REFTESTUSDT",
		Action:                   "open_short",
		Price:                    0, // relies on MarketDataMap fallback
		PositionSizeUSD:          50,
		Leverage:                 5,
		Confidence:               80,
		SelectedHunterV7SignalID: cand.V7SignalID,
	}

	ctxIn := &kernel.Context{
		Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
		CandidateCoins: []kernel.CandidateCoin{cand},
		MarketDataMap: map[string]*market.Data{
			"REFTESTUSDT": {Symbol: "REFTESTUSDT", CurrentPrice: 99.60},
		},
	}
	atIn, _ := p02Trader(t, "u10-ref-in", false, nil, 99.60)
	if out := atIn.evaluateHunterV7ExecutionGuard(ctxIn, dec); out.Err != nil {
		t.Fatalf("expected guard PASS when MarketDataMap price 99.60 is within band, got: %v", out.Err)
	}

	ctxOut := &kernel.Context{
		Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
		CandidateCoins: []kernel.CandidateCoin{cand},
		MarketDataMap: map[string]*market.Data{
			"REFTESTUSDT": {Symbol: "REFTESTUSDT", CurrentPrice: 99.10},
		},
	}
	atOut, _ := p02Trader(t, "u10-ref-out", false, nil, 99.10)
	out := atOut.evaluateHunterV7ExecutionGuard(ctxOut, dec)
	if out.Err == nil || !strings.Contains(out.Err.Error(), "live_price_in_entry_zone") {
		t.Fatalf("expected guard BLOCK (live_price_in_entry_zone) when MarketDataMap price 99.10 is beyond band, got: %v", out.Err)
	}
}

func TestU10_HardConstraintsUntouched_U9RerouteAndDriftCap(t *testing.T) {
	// 1. U9 reroute trigger anchoring MUST remain on the raw predicate edge
	//    (EntryZone.Lower for SHORT, EntryZone.Upper for LONG), NOT band-shifted.
	zone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}
	candShort := u10BuildGuardCandidate("U9SHORTUSDT", "SHORT", "alt_ladder_breakdown_short", zone, 101.0, 2.0, false)
	candShort.V7Stack = ""
	candShort.V7TriggerPrice = 0
	if got := hunterV7RerouteTriggerPrice(&candShort, nil, "short"); got != 100.0 {
		t.Fatalf("U9 reroute SHORT trigger = %v, want raw zone.Lower 100.0 (untouched)", got)
	}
	// Display trigger anchors to raw zone edge (U10b Fix 2: zone.Lower=100.0 for SHORT, zone.Upper=102.0 for LONG)
	// and refuses when ATR is zero (unlike U9 reroute which does not depend on ATR).
	if disp := kernel.HunterV7DisplayTriggerPrice(candShort); math.Abs(disp-100.0) > 1e-9 {
		t.Fatalf("expected derived SHORT display trigger == raw zone.Lower 100.0, got %v", disp)
	}
	candShortNoATR := candShort
	candShortNoATR.V7ExecutionContext = nil
	if disp := kernel.HunterV7DisplayTriggerPrice(candShortNoATR); disp != 0 {
		t.Fatalf("expected zero-ATR display trigger refusal (0), got %v", disp)
	}

	candLong := u10BuildGuardCandidate("U9LONGUSDT", "LONG", "alt_ladder_momentum_long", zone, 101.0, 2.0, false)
	candLong.V7Stack = ""
	candLong.V7TriggerPrice = 0
	if got := hunterV7RerouteTriggerPrice(&candLong, nil, "long"); got != 102.0 {
		t.Fatalf("U9 reroute LONG trigger = %v, want raw zone.Upper 102.0 (untouched)", got)
	}
	if disp := kernel.HunterV7DisplayTriggerPrice(candLong); math.Abs(disp-102.0) > 1e-9 {
		t.Fatalf("expected derived LONG display trigger == raw zone.Upper 102.0, got %v", disp)
	}

	// 2. Entry-drift cap default MUST remain 0.5% and enforce >0.5% rejection.
	if store.DefaultHunterV7MaxEntryDriftPct != 0.5 {
		t.Fatalf("DefaultHunterV7MaxEntryDriftPct = %v, want untouched 0.5", store.DefaultHunterV7MaxEntryDriftPct)
	}
	at, _ := p02Trader(t, "u10-drift", false, nil, 100.0)
	dec := &kernel.Decision{Symbol: "DRIFTUSDT", Action: "open_short", Price: 100.0}
	if err := at.checkEntryPriceDrift(dec, 100.45); err != nil {
		t.Fatalf("0.45%% drift should pass 0.5%% cap, got: %v", err)
	}
	if err := at.checkEntryPriceDrift(dec, 100.55); err == nil {
		t.Fatalf("0.55%% drift must still be rejected by untouched 0.5%% drift cap")
	}
}

func TestU10b_LiveOpenGuardAndU9FirePathZoneCheck(t *testing.T) {
	// Zone [100.0, 102.0], mid=101.0, ATR15mPct=2.0 -> ATR15m=2.02, band=0.35*2.02=0.707.
	// SHORT effective zone: [99.293, 102.0].
	zone := local.V7PriceZone{Lower: 100.0, Upper: 102.0}

	t.Run("direct_preflight_blocks_live_price_beyond_band_and_allows_within_band", func(t *testing.T) {
		// Candidate guard-approved at decision.Price = 99.60 (within band [99.293, 102.0]).
		cand := u10BuildGuardCandidate("LIVEZONEUSDT", "SHORT", "alt_ladder_breakdown_short", zone, 99.60, 2.0, false)
		ctx := &kernel.Context{
			Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
			CandidateCoins: []kernel.CandidateCoin{cand},
			MarketDataMap:  map[string]*market.Data{"LIVEZONEUSDT": {Symbol: "LIVEZONEUSDT", CurrentPrice: 99.60}},
		}
		makeDec := func() *kernel.Decision {
			return &kernel.Decision{
				Symbol:                   "LIVEZONEUSDT",
				Action:                   "open_short",
				Price:                    99.60,
				StopLoss:                 101.70, // ~2.5% stop distance at 99.20 -> RR ~1.40 >= 1.2 after 3.5% TP cap
				TakeProfit:               95.0,
				PositionSizeUSD:          50,
				Leverage:                 5,
				Confidence:               80,
				SelectedHunterV7SignalID: cand.V7SignalID,
			}
		}

		// 1. Live orderbook price drifts to 99.20: drift is 0.402% <= 0.5% cap (drift check passes),
		//    but 99.20 < 99.293 is BEYOND the effective zone -> blocked at preflight by live_price_in_entry_zone.
		atBeyond, _ := p02Trader(t, "u10b-live-beyond", false, nil, 99.20)
		decBeyond := makeDec()
		if out := atBeyond.evaluateHunterV7ExecutionGuard(ctx, decBeyond); out.Err != nil {
			t.Fatalf("t0 guard should approve 99.60, got: %v", out.Err)
		}
		_, _, err := atBeyond.refreshHunterV7OpenPreflight(ctx, decBeyond, 99.20, 99.60, "short")
		if err == nil || !strings.Contains(err.Error(), "live_price_in_entry_zone") {
			t.Fatalf("expected preflight live_price_in_entry_zone block at 99.20, got: %v", err)
		}

		// 2. Live orderbook price drifts to 99.40: drift is 0.201% <= 0.5% AND 99.40 >= 99.293 (within band) -> passes preflight.
		atWithin, _ := p02Trader(t, "u10b-live-within", false, nil, 99.40)
		decWithin := makeDec()
		if _, _, err := atWithin.refreshHunterV7OpenPreflight(ctx, decWithin, 99.40, 99.60, "short"); err != nil {
			t.Fatalf("expected within-band live price 99.40 to pass preflight, got: %v", err)
		}

		// 3. Live orderbook price drifts to 99.00 (0.602% > 0.45% micro-drift / 0.5% drift cap):
		//    existing drift error precedence is preserved ahead of live_price_in_entry_zone.
		atDrift, _ := p02Trader(t, "u10b-live-drift", false, nil, 99.00)
		decDrift := makeDec()
		_, _, err = atDrift.refreshHunterV7OpenPreflight(ctx, decDrift, 99.00, 99.60, "short")
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "drift") || strings.Contains(err.Error(), "live_price_in_entry_zone") {
			t.Fatalf("expected drift-cap precedence at 99.00, got: %v", err)
		}
	})

	t.Run("u9_fire_path_uses_fire_time_price_not_stale_decision_price", func(t *testing.T) {
		t0 := time.Now().Add(-2 * time.Minute).Truncate(time.Minute)
		m := t0.Add(time.Minute)
		bar := func(open time.Time, high, low, close float64) datafetch.Kline {
			return datafetch.Kline{
				OpenTime:  open.UnixMilli(),
				CloseTime: open.Add(time.Minute).UnixMilli(),
				Open:      (high + low) / 2,
				High:      high,
				Low:       low,
				Close:     close,
			}
		}

		buildPending := func(staleDecisionPrice float64) *hunterV7PendingEntry {
			cand := u10BuildGuardCandidate("U9FIREUSDT", "SHORT", "alt_ladder_breakdown_short", zone, staleDecisionPrice, 2.0, false)
			cand.V7ExecutionTier = "EXECUTABLE"
			cand.V7RequiredConfirms = []string{"live_price_in_entry_zone", "5m_or_15m_close_below_trigger"}
			cand.V7ConfirmSummary = &local.V7ConfirmationSummary{
				PassedHard:   true,
				PassedReview: false,
				MissingReview: []local.V7ConfirmationCheck{
					{Code: "5m_or_15m_close_below_trigger", Passed: false, Severity: local.V7ConfirmReviewWait},
				},
			}
			return &hunterV7PendingEntry{
				Decision: kernel.Decision{
					Symbol:                    "U9FIREUSDT",
					Action:                    "open_short",
					Price:                     staleDecisionPrice,
					StopLoss:                  103.0,
					TakeProfit:                95.0,
					PositionSizeUSD:           50,
					Leverage:                  5,
					Confidence:                80,
					SelectedHunterV7SignalID:  cand.V7SignalID,
					HunterV7TriggerPrice:      100.0,
					HunterV7DriftReference:    store.V7DriftReferenceTrigger,
					HunterV7InvalidationPrice: 103.0,
				},
				Candidate:         cand,
				Side:              "short",
				Trigger:           100.0,
				Invalidation:      103.0,
				CreatedAt:         t0,
				ExpiresAt:         t0.Add(15 * time.Minute),
				ReroutedFromGuard: true,
				ReroutedBlockCode: "5m_or_15m_close_below_trigger",
			}
		}

		// Case A: stale out-of-band decision.Price (99.0 < 99.293), but fire-time symbol price is IN-BAND (99.60) -> PASSES.
		atPass, _ := p02Trader(t, "u10b-u9-pass", true, nil, 99.60)
		var execCallsPass int
		atPass.conditional.execute = func(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction) error {
			execCallsPass++
			return atPass.validateHunterV7LiveOpenGuard(ctx, decision, side, 99.60, decision.Price)
		}
		atPass.conditional.pending = map[string]*hunterV7PendingEntry{
			pendingEntryKey("U9FIREUSDT", "short"): buildPending(99.0), // stale decision.Price out-of-band!
		}
		atPass.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				bar(m, 100.2, 99.5, 99.60),
				bar(m.Add(time.Minute), 100.1, 99.55, 99.75),
				bar(m.Add(2*time.Minute), 100.0, 99.52, 99.70),
				bar(m.Add(3*time.Minute), 99.9, 99.51, 99.65),
				bar(m.Add(4*time.Minute), 99.8, 99.5, 99.60),
			}
		}
		atPass.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{bar5m(m, 100.2, 99.5, 99.60)}
		}
		atPass.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "U9FIREUSDT", Price: 99.60, Timestamp: time.Now().Add(-2 * time.Second)}
		}
		atPass.checkHunterV7ConditionalEntries(m.Add(5*time.Minute + 5*time.Second))
		if execCallsPass != 1 {
			t.Fatalf("U9 fire with stale out-of-band decision.Price but in-band fire price 99.60 must pass, execCalls=%d", execCallsPass)
		}

		// Case B: stale in-zone decision.Price (101.0), but fire-time symbol price is OUT-OF-BAND (99.0 < 99.293) -> BLOCKS.
		atBlock, _ := p02Trader(t, "u10b-u9-block", true, nil, 99.0)
		var execCallsBlock int
		atBlock.conditional.execute = func(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction) error {
			execCallsBlock++
			return atBlock.validateHunterV7LiveOpenGuard(ctx, decision, side, 99.0, decision.Price)
		}
		atBlock.conditional.pending = map[string]*hunterV7PendingEntry{
			pendingEntryKey("U9FIREUSDT", "short"): buildPending(101.0), // stale decision.Price in-zone!
		}
		atBlock.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				bar(m, 100.1, 98.9, 99.0),
				bar(m.Add(time.Minute), 100.0, 98.95, 99.20),
				bar(m.Add(2*time.Minute), 99.8, 98.92, 99.10),
				bar(m.Add(3*time.Minute), 99.6, 98.91, 99.05),
				bar(m.Add(4*time.Minute), 99.4, 98.9, 99.0),
			}
		}
		atBlock.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{bar5m(m, 100.1, 98.9, 99.0)}
		}
		atBlock.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "U9FIREUSDT", Price: 99.0, Timestamp: time.Now().Add(-2 * time.Second)}
		}
		atBlock.checkHunterV7ConditionalEntries(m.Add(5*time.Minute + 5*time.Second))
		if execCallsBlock != 0 {
			t.Fatalf("U9 fire with stale in-zone decision.Price but out-of-band fire price 99.0 must block before exec, execCalls=%d", execCallsBlock)
		}
	})

	// U10c Fix A & B: V7EntryFastConfirm setup (breakdown_momentum_short — NO live_price_in_entry_zone
	// in RequiredConfirms; BuiltinSetupGuards MinZonePosShort=45).
	t.Run("breakdown_momentum_short_direct_preflight_beyond_band_blocked", func(t *testing.T) {
		cand := u10BuildGuardCandidate("BRKPREUSDT", "SHORT", "breakdown_momentum_short", zone, 99.60, 2.0, false)
		if containsStringValue(cand.V7RequiredConfirms, "live_price_in_entry_zone") {
			t.Fatalf("precondition failed: breakdown_momentum_short must not carry live_price_in_entry_zone, got %v", cand.V7RequiredConfirms)
		}
		ctx := &kernel.Context{
			Account:        kernel.AccountInfo{TotalEquity: 1000, AvailableBalance: 1000},
			CandidateCoins: []kernel.CandidateCoin{cand},
			MarketDataMap:  map[string]*market.Data{"BRKPREUSDT": {Symbol: "BRKPREUSDT", CurrentPrice: 99.60}},
		}
		makeDec := func(px float64) *kernel.Decision {
			return &kernel.Decision{
				Symbol:                   "BRKPREUSDT",
				Action:                   "open_short",
				Price:                    px,
				StopLoss:                 101.70,
				TakeProfit:               95.0,
				PositionSizeUSD:          50,
				Leverage:                 5,
				Confidence:               80,
				SelectedHunterV7SignalID: cand.V7SignalID,
			}
		}

		// (a) Approved at 99.60 (within band [99.293, 102.0]), then orderbook finalPrice drifts
		//     to 99.20 (drift 0.402% <= 0.5%, beyond band 99.20 < 99.293) -> blocked via MinZonePosShort.
		atBeyond, _ := p02Trader(t, "u10c-brk-beyond", false, nil, 99.20)
		decBeyond := makeDec(99.60)
		if out := atBeyond.evaluateHunterV7ExecutionGuard(ctx, decBeyond); out.Err != nil {
			t.Fatalf("t0 guard should approve breakdown_momentum_short at 99.60, got: %v", out.Err)
		}
		if err := validateHunterV7EntryZone(&cand, decBeyond, 99.20); err != nil {
			t.Fatalf("expected validateHunterV7EntryZone to be a no-op for breakdown_momentum_short, got: %v", err)
		}
		_, _, err := atBeyond.refreshHunterV7OpenPreflight(ctx, decBeyond, 99.20, 99.60, "short")
		if err == nil || !strings.Contains(err.Error(), "zone_pos") {
			t.Fatalf("expected preflight zone_pos block for breakdown_momentum_short beyond band at 99.20, got: %v", err)
		}

		// Within-band live price 99.40 (drift 0.201% <= 0.5%, >= 99.293) -> passes preflight.
		atWithin, _ := p02Trader(t, "u10c-brk-within", false, nil, 99.40)
		decWithin := makeDec(99.60)
		if _, _, err := atWithin.refreshHunterV7OpenPreflight(ctx, decWithin, 99.40, 99.60, "short"); err != nil {
			t.Fatalf("expected within-band live price 99.40 to pass preflight, got: %v", err)
		}

		// Drift precedence preserved when live price 99.00 exceeds drift cap (0.602% > 0.5%).
		atDrift, _ := p02Trader(t, "u10c-brk-drift", false, nil, 99.00)
		decDrift := makeDec(99.60)
		_, _, err = atDrift.refreshHunterV7OpenPreflight(ctx, decDrift, 99.00, 99.60, "short")
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "drift") || strings.Contains(err.Error(), "zone_pos") {
			t.Fatalf("expected drift-cap precedence at 99.00, got: %v", err)
		}

		// In-raw-zone behavior unchanged in validateHunterV7LiveOpenGuard: livePrice inside [100, 102]
		// is not re-gated by the live guard's outside-raw-zone check.
		decInRaw := makeDec(101.0)
		if err := atWithin.validateHunterV7LiveOpenGuard(ctx, decInRaw, "short", 100.50, 101.0); err != nil {
			t.Fatalf("expected in-raw-zone live price 100.50 to remain unchanged in validateHunterV7LiveOpenGuard, got: %v", err)
		}
	})

	t.Run("breakdown_momentum_short_u9_fire_beyond_band_blocked_and_within_band_passes", func(t *testing.T) {
		t0 := time.Now().Add(-2 * time.Minute).Truncate(time.Minute)
		m := t0.Add(time.Minute)
		bar := func(open time.Time, high, low, close float64) datafetch.Kline {
			return datafetch.Kline{
				OpenTime:  open.UnixMilli(),
				CloseTime: open.Add(time.Minute).UnixMilli(),
				Open:      (high + low) / 2,
				High:      high,
				Low:       low,
				Close:     close,
			}
		}

		buildPending := func(staleDecisionPrice, atr15mPct float64) *hunterV7PendingEntry {
			cand := u10BuildGuardCandidate("BRKU9USDT", "SHORT", "breakdown_momentum_short", zone, staleDecisionPrice, atr15mPct, false)
			cand.V7ExecutionTier = "EXECUTABLE"
			cand.V7ConfirmSummary = &local.V7ConfirmationSummary{
				PassedHard:   true,
				PassedReview: false,
				MissingReview: []local.V7ConfirmationCheck{
					{Code: "5m_or_15m_close_below_trigger", Passed: false, Severity: local.V7ConfirmReviewWait},
				},
			}
			return &hunterV7PendingEntry{
				Decision: kernel.Decision{
					Symbol:                    "BRKU9USDT",
					Action:                    "open_short",
					Price:                     staleDecisionPrice,
					StopLoss:                  103.0,
					TakeProfit:                95.0,
					PositionSizeUSD:           50,
					Leverage:                  5,
					Confidence:                80,
					SelectedHunterV7SignalID:  cand.V7SignalID,
					HunterV7TriggerPrice:      100.0,
					HunterV7DriftReference:    store.V7DriftReferenceTrigger,
					HunterV7InvalidationPrice: 103.0,
				},
				Candidate:         cand,
				Side:              "short",
				Trigger:           100.0,
				Invalidation:      103.0,
				CreatedAt:         t0,
				ExpiresAt:         t0.Add(15 * time.Minute),
				ReroutedFromGuard: true,
				ReroutedBlockCode: "5m_or_15m_close_below_trigger",
			}
		}

		// (b) U9 fire with firePrice beyond the band (99.0 < 99.293) while stale decision.Price=101.0
		//     was inside the raw zone -> MUST block at fire-time guard (no fallback to stale decision.Price).
		atBlock, _ := p02Trader(t, "u10c-brk-u9-block", true, nil, 99.0)
		var execCallsBlock int
		atBlock.conditional.execute = func(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction) error {
			execCallsBlock++
			return atBlock.validateHunterV7LiveOpenGuard(ctx, decision, side, 99.0, decision.Price)
		}
		atBlock.conditional.pending = map[string]*hunterV7PendingEntry{
			pendingEntryKey("BRKU9USDT", "short"): buildPending(101.0, 2.0),
		}
		atBlock.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				bar(m, 100.1, 98.9, 99.0),
				bar(m.Add(time.Minute), 100.0, 98.95, 99.20),
				bar(m.Add(2*time.Minute), 99.8, 98.92, 99.10),
				bar(m.Add(3*time.Minute), 99.6, 98.91, 99.05),
				bar(m.Add(4*time.Minute), 99.4, 98.9, 99.0),
			}
		}
		atBlock.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{bar5m(m, 100.1, 98.9, 99.0)}
		}
		atBlock.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "BRKU9USDT", Price: 99.0, Timestamp: time.Now().Add(-2 * time.Second)}
		}
		atBlock.checkHunterV7ConditionalEntries(m.Add(5*time.Minute + 5*time.Second))
		if execCallsBlock != 0 {
			t.Fatalf("breakdown_momentum_short U9 fire beyond band (99.0 < 99.293) must block before exec even with in-zone stale decision.Price=101.0, execCalls=%d", execCallsBlock)
		}

		// Zero-ATR fail-closed check: stale decision.Price=101.0 in-zone, firePrice=99.60 below rawLower
		// with atr15mPct=0 -> MUST fail closed and block (no fallback to stale decision.Price).
		atZeroATR, _ := p02Trader(t, "u10c-brk-u9-noatr", true, nil, 99.60)
		var execCallsZeroATR int
		atZeroATR.conditional.execute = func(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction) error {
			execCallsZeroATR++
			return atZeroATR.validateHunterV7LiveOpenGuard(ctx, decision, side, 99.60, decision.Price)
		}
		atZeroATR.conditional.pending = map[string]*hunterV7PendingEntry{
			pendingEntryKey("BRKU9USDT", "short"): buildPending(101.0, 0),
		}
		atZeroATR.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				bar(m, 100.2, 99.5, 99.60),
				bar(m.Add(time.Minute), 100.1, 99.55, 99.75),
				bar(m.Add(2*time.Minute), 100.0, 99.52, 99.70),
				bar(m.Add(3*time.Minute), 99.9, 99.51, 99.65),
				bar(m.Add(4*time.Minute), 99.8, 99.5, 99.60),
			}
		}
		atZeroATR.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{bar5m(m, 100.2, 99.5, 99.60)}
		}
		atZeroATR.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "BRKU9USDT", Price: 99.60, Timestamp: time.Now().Add(-2 * time.Second)}
		}
		atZeroATR.checkHunterV7ConditionalEntries(m.Add(5*time.Minute + 5*time.Second))
		if execCallsZeroATR != 0 {
			t.Fatalf("breakdown_momentum_short U9 fire with zero ATR below raw lower must fail closed, execCalls=%d", execCallsZeroATR)
		}

		// (c) U9 fire with firePrice within the band (99.60 >= 99.293) and realistic ATR (2.0%) -> PASSES.
		atPass, _ := p02Trader(t, "u10c-brk-u9-pass", true, nil, 99.60)
		var execCallsPass int
		atPass.conditional.execute = func(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction) error {
			execCallsPass++
			return atPass.validateHunterV7LiveOpenGuard(ctx, decision, side, 99.60, decision.Price)
		}
		atPass.conditional.pending = map[string]*hunterV7PendingEntry{
			pendingEntryKey("BRKU9USDT", "short"): buildPending(101.0, 2.0),
		}
		atPass.conditional.bars = func(string) []datafetch.Kline {
			return []datafetch.Kline{
				bar(m, 100.2, 99.5, 99.60),
				bar(m.Add(time.Minute), 100.1, 99.55, 99.75),
				bar(m.Add(2*time.Minute), 100.0, 99.52, 99.70),
				bar(m.Add(3*time.Minute), 99.9, 99.51, 99.65),
				bar(m.Add(4*time.Minute), 99.8, 99.5, 99.60),
			}
		}
		atPass.conditional.barsByTF = func(string, string) []datafetch.Kline {
			return []datafetch.Kline{bar5m(m, 100.2, 99.5, 99.60)}
		}
		atPass.conditional.latest = func(string) *datafetch.SymbolSnapshot {
			return &datafetch.SymbolSnapshot{Symbol: "BRKU9USDT", Price: 99.60, Timestamp: time.Now().Add(-2 * time.Second)}
		}
		atPass.checkHunterV7ConditionalEntries(m.Add(5*time.Minute + 5*time.Second))
		if execCallsPass != 1 {
			t.Fatalf("breakdown_momentum_short U9 fire within band (99.60 >= 99.293) with realistic ATR must pass, execCalls=%d", execCallsPass)
		}
	})
}
