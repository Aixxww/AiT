package local

import (
	"encoding/json"
	"math"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/store"
)

// u18bGateCtx returns a context that passes the U18b fallback gate as a
// LONG (clean 60m up-mover, deep liquidity).
func u18bGateCtx() *V7SymbolContext {
	return &V7SymbolContext{
		Symbol:         "GATEUSDT",
		CurrentPrice:   100,
		Change1h:       3.1,
		Change24h:      6,
		Amplitude60m:   4.2,
		Efficiency60m:  0.75,
		Velocity15m:    1.5,
		VolumeBurst15m: 2.0,
		TakerBuy15m:    0.56,
		ATR15m:         1.5,
		VWAP15m:        99,
		Snapshot: &SymbolSnapshotData{
			Price:          100,
			QuoteVolume24h: 60_000_000,
			OI:             6_000_000,
			TradeCount24h:  120_000,
		},
	}
}

func TestU18b_GateConditions(t *testing.T) {
	if dir, ok := v7GenericFallbackDirection(u18bGateCtx()); !ok || dir != V7DirLong {
		t.Fatalf("base ctx: got (%q, %v), want (LONG, true)", dir, ok)
	}
	down := u18bGateCtx()
	down.Change1h = -3.1
	if dir, ok := v7GenericFallbackDirection(down); !ok || dir != V7DirShort {
		t.Fatalf("down ctx: got (%q, %v), want (SHORT, true)", dir, ok)
	}

	blockers := map[string]func(*V7SymbolContext){
		"no ATR (incomplete klines)": func(c *V7SymbolContext) { c.ATR15m = 0 },
		"illiquid": func(c *V7SymbolContext) {
			c.Snapshot = &SymbolSnapshotData{Price: 100, QuoteVolume24h: 1_000_000}
		},
		"amplitude below 3%":  func(c *V7SymbolContext) { c.Amplitude60m = 2.99 },
		"efficiency below .6": func(c *V7SymbolContext) { c.Efficiency60m = 0.59 },
		"flat 60m move":       func(c *V7SymbolContext) { c.Change1h = 0 },
		"no snapshot":         func(c *V7SymbolContext) { c.Snapshot = nil },
		"no price":            func(c *V7SymbolContext) { c.CurrentPrice = 0 },
	}
	for name, mutate := range blockers {
		ctx := u18bGateCtx()
		mutate(ctx)
		if dir, ok := v7GenericFallbackDirection(ctx); ok {
			t.Errorf("%s: gate passed (%q), want blocked", name, dir)
		}
	}
	// Liquidity boundary: a ctx scoring 65 must pass the >= 50 gate.
	edge := u18bGateCtx()
	edge.Snapshot = &SymbolSnapshotData{Price: 100, QuoteVolume24h: 15_000_000, OI: 2_000_000, TradeCount24h: 50_000}
	// 15 (vol) + 20 (OI) + 10 (trades) + 20 (OI/vol ratio in range) = 65
	if got := AssessLiquidityScore(edge); got != 65 {
		t.Fatalf("edge liquidity = %v, want 65 (test premise)", got)
	}
	if _, ok := v7GenericFallbackDirection(edge); !ok {
		t.Fatal("liquidity 65 must pass the >= 50 gate")
	}
}

func TestU18b_Trailing60mAmplitudeEfficiency(t *testing.T) {
	mk := func(closes []float64, his, los []float64) []klineBar {
		bars := make([]klineBar, len(closes))
		for i := range closes {
			bars[i] = klineBar{High: his[i], Low: los[i], Close: closes[i]}
		}
		return bars
	}
	// Anchor close 100; window bars hi/lo span [99.5, 104]; last close 103.4.
	bars := mk(
		[]float64{100, 101, 102, 103, 103.4},
		[]float64{100.5, 102, 103, 104, 103.8},
		[]float64{99.8, 100.5, 101.5, 102.5, 99.5},
	)
	amp, eff, ok := v7Trailing60mAmplitudeEfficiency(bars)
	if !ok {
		t.Fatal("expected ok")
	}
	if want := 4.5 / 99.5 * 100; math.Abs(amp-want) > 1e-9 {
		t.Errorf("amp = %v, want %v", amp, want)
	}
	if want := 3.4 / 4.5; math.Abs(eff-want) > 1e-9 {
		t.Errorf("eff = %v, want %v", eff, want)
	}
	if _, _, ok := v7Trailing60mAmplitudeEfficiency(bars[:4]); ok {
		t.Error("4 bars must be not-ok")
	}
	flat := mk([]float64{100, 100, 100, 100, 100}, []float64{100, 100, 100, 100, 100}, []float64{100, 100, 100, 100, 100})
	if _, _, ok := v7Trailing60mAmplitudeEfficiency(flat); ok {
		t.Error("zero range must be not-ok")
	}
}

func TestU18b_GeometryAndMarker(t *testing.T) {
	ctx := u18bGateCtx()
	sig := buildV7GenericFallbackSignal(ctx, V7RegimeTrendUp, V7DirLong)
	if sig == nil {
		t.Fatal("nil signal")
	}
	if !sig.GenericFallback {
		t.Error("GenericFallback marker not set")
	}
	if sig.SetupType != V7SetupGenericMomentumLong {
		t.Errorf("setup = %s", sig.SetupType)
	}
	// Stop distance: max(2.2% * 100, 1.1 * 1.5) = 2.2 -> invalidation 97.8.
	if math.Abs(sig.Invalidation.Price-97.8) > 1e-9 {
		t.Errorf("invalidation = %v, want 97.8", sig.Invalidation.Price)
	}
	// ATR-dominant case: ATR 3.0 -> max(2.2, 3.3) = 3.3 -> 96.7.
	ctx2 := u18bGateCtx()
	ctx2.ATR15m = 3.0
	sig2 := buildV7GenericFallbackSignal(ctx2, V7RegimeTrendUp, V7DirLong)
	if math.Abs(sig2.Invalidation.Price-96.7) > 1e-9 {
		t.Errorf("ATR-dominant invalidation = %v, want 96.7", sig2.Invalidation.Price)
	}
	// Short mirror.
	ctx3 := u18bGateCtx()
	ctx3.Change1h = -3.1
	sig3 := buildV7GenericFallbackSignal(ctx3, V7RegimeTrendDown, V7DirShort)
	if sig3.SetupType != V7SetupGenericBreakdownShort {
		t.Errorf("short setup = %s", sig3.SetupType)
	}
	if math.Abs(sig3.Invalidation.Price-102.2) > 1e-9 {
		t.Errorf("short invalidation = %v, want 102.2", sig3.Invalidation.Price)
	}
	if len(sig3.Targets) != 2 || sig3.Targets[0].Price >= ctx3.CurrentPrice || sig3.Targets[1].Price >= sig3.Targets[0].Price {
		t.Errorf("short targets not descending below price: %+v", sig3.Targets)
	}
	// Entry zone brackets the price; T1 RR vs stop >= 1.6 by construction.
	if sig.EntryZone.Lower >= ctx.CurrentPrice || sig.EntryZone.Upper <= ctx.CurrentPrice {
		t.Errorf("entry zone does not bracket price: %+v", sig.EntryZone)
	}
	entry := (sig.EntryZone.Lower + sig.EntryZone.Upper) / 2
	risk := entry - sig.Invalidation.Price
	if rr := (sig.Targets[0].Price - entry) / risk; rr < 1.59 {
		t.Errorf("T1 RR = %v, want >= ~1.6", rr)
	}
	// Serialization: marker present for fallback, absent for dedicated.
	raw, err := json.Marshal(sig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"generic_fallback":true`) {
		t.Errorf("fallback JSON lacks marker: %s", raw)
	}
	ded := *sig
	ded.GenericFallback = false
	rawDed, _ := json.Marshal(&ded)
	if strings.Contains(string(rawDed), `"generic_fallback":true`) {
		t.Errorf("dedicated JSON must omit the marker field (byte-identical serialization): %s", rawDed)
	}
	// Reason vocabulary present.
	for _, want := range []string{"generic_fallback", "clean_60m_directional_mover", "generic_momentum_long"} {
		if !containsV7String(sig.ReasonCodes, want) {
			t.Errorf("missing reason %q in %+v", want, sig.ReasonCodes)
		}
	}
}

func TestU18b_Registries(t *testing.T) {
	// Correlation theme: dedicated bucket, not Unknown.
	for _, setup := range []V7SetupType{V7SetupGenericMomentumLong, V7SetupGenericBreakdownShort} {
		sig := &V7SignalOutput{SetupType: setup, Direction: V7DirLong}
		if got := DefaultCorrelationFilter().ClassifyTheme(sig); got != ThemeGenericFallback {
			t.Errorf("%s theme = %s, want %s", setup, got, ThemeGenericFallback)
		}
	}
	// Regime weights: registered (> 0) and <= 0.8 in every regime.
	regimes := []V7MarketRegime{V7RegimeTrendUp, V7RegimeTrendDown, V7RegimeRange, V7RegimePanicDump, V7RegimePullback, V7RegimeManiaPump, V7RegimeCompression, V7RegimeRotation, V7RegimeMixed, V7RegimeTrendContinuation}
	for _, r := range regimes {
		for _, s := range []V7SetupType{V7SetupGenericMomentumLong, V7SetupGenericBreakdownShort} {
			w := regimeModuleWeight(r, s)
			if w <= 0 || w > 0.8 {
				t.Errorf("weight(%s, %s) = %v, want (0, 0.8]", r, s, w)
			}
		}
	}
	if w := regimeModuleWeight(V7RegimeTrendDown, V7SetupGenericMomentumLong); w != 0.5 {
		t.Errorf("counter-trend long weight in trend_down = %v, want 0.5", w)
	}
	if w := regimeModuleWeight(V7RegimeTrendDown, V7SetupGenericBreakdownShort); w != 0.8 {
		t.Errorf("with-trend short weight in trend_down = %v, want 0.8", w)
	}
	// Signal class: IMPULSE, tradable (not shadow-only).
	reg := store.DefaultV7SignalClassRegistry()
	for _, name := range []string{"generic_momentum_long", "generic_breakdown_short"} {
		e, ok := reg[name]
		if !ok {
			t.Fatalf("%s missing from signal class registry", name)
		}
		if e.Class != store.V7ClassImpulse {
			t.Errorf("%s class = %s, want IMPULSE", name, e.Class)
		}
		if e.ShadowOnly() {
			t.Errorf("%s must be tradable, not shadow_only", name)
		}
		// HTF family: trend.
		if fam := store.V7HTFFamily(name); fam != store.V7HTFFamilyTrend {
			t.Errorf("%s HTF family = %q, want trend", name, fam)
		}
	}
	// No zone-position guards attached to the fallback setups.
	guards := store.BuiltinSetupGuards()
	for _, name := range []string{"generic_momentum_long", "generic_breakdown_short"} {
		if g, ok := guards[name]; ok && (g.MinZonePosShort != 0 || g.MaxZonePosLong != 0) {
			t.Errorf("%s has zone-pos guards %+v, want none", name, g)
		}
	}
	emptyCfg := V7Config{}
	th := emptyCfg.GetSetupThresholds(V7SetupGenericMomentumLong)
	if th.MinZonePosShort != 0 || th.MaxZonePosLong != 100 {
		t.Errorf("generic thresholds = %+v, want unguarded defaults", th)
	}
	// Tag catalog: every code the fallback emits is defined with a real action.
	for _, code := range []string{
		"generic_fallback", "clean_60m_directional_mover", "generic_momentum_long", "generic_breakdown_short",
		"amplitude_60m_strong", "amplitude_60m_major", "amplitude_60m_event",
		"efficiency_60m_strong", "efficiency_60m_solid", "efficiency_60m_clean",
	} {
		def, ok := hunterV7TagCatalog[code]
		if !ok {
			t.Errorf("tag %q missing from catalog", code)
			continue
		}
		if def.LLMAction == V7TagActionUnknown || def.LLMAction == "" {
			t.Errorf("tag %q has unknown/empty action %q", code, def.LLMAction)
		}
	}
}

// TestU18b_RouteDetailedZeroOverlapAndU13Stamp runs the full router: a
// dedicated-matching symbol must get no fallback row, a fallback-only
// symbol must get exactly one generic row (and no module_no_match row),
// and a counter-trend generic long in trend_down must carry the U13
// regime_against_direction stamp after the pass chain.
func TestU18b_RouteDetailedZeroOverlapAndU13Stamp(t *testing.T) {
	cfg := V7Config{MinAIPriority: 50, MaxOutput: 10, MinOutput: 3, CorrelationMaxPerTheme: 3}

	dedicated := V7SymbolContext{
		Symbol:           "EVENTUSDT",
		CurrentPrice:     100,
		Change1h:         3.5,
		Change24h:        28,
		Amplitude24h:     32,
		RangeExpansion1h: 2.6,
		Velocity15m:      1.8,
		Velocity5m:       0.9,
		VolumeBurst15m:   3.0,
		TakerBuy15m:      0.56,
		ATR15m:           1.2,
		ATR1h:            2.5,
		VWAP15m:          98,
		Amplitude60m:     4.0,
		Efficiency60m:    0.8,
		Snapshot:         &SymbolSnapshotData{Price: 100, QuoteVolume24h: 60_000_000, OI: 6_000_000, TradeCount24h: 120_000},
		ExecutionContext: &V7ExecutionContext{DataQuality: "complete_for_execution"},
	}
	// A fresh 60m mover that has not extended on 24h: Change24h 4 keeps
	// it below alt-ladder's >= 5 match leg — the fallback's exact target
	// population (verified: no dedicated module matches this ctx).
	fallbackOnly := *u18bGateCtx()
	fallbackOnly.Symbol = "FALLBACKUSDT"
	fallbackOnly.Change24h = 4
	fallbackOnly.Snapshot = &SymbolSnapshotData{Price: 100, QuoteVolume24h: 60_000_000, OI: 6_000_000, TradeCount24h: 120_000, LSR: 1.0}

	res := NewV7Router().RouteDetailed([]V7SymbolContext{dedicated, fallbackOnly}, V7RegimeMixed, cfg)
	var dedicatedGeneric, dedicatedNative, fallbackGeneric, fallbackNative int
	for _, sig := range res.RawSignals {
		switch sig.Symbol {
		case "EVENTUSDT":
			if sig.GenericFallback {
				dedicatedGeneric++
			} else if sig.SetupType != V7SetupModuleNoMatch {
				dedicatedNative++
			}
		case "FALLBACKUSDT":
			if sig.GenericFallback {
				fallbackGeneric++
			} else if sig.SetupType != V7SetupModuleNoMatch {
				fallbackNative++
			}
			if sig.SetupType == V7SetupModuleNoMatch {
				t.Error("fallback-covered symbol still emitted a module_no_match row")
			}
		}
	}
	if dedicatedNative == 0 {
		t.Error("premise failed: EVENTUSDT produced no dedicated signal")
	}
	if dedicatedGeneric != 0 {
		t.Errorf("zero-overlap violated: dedicated symbol got %d generic rows", dedicatedGeneric)
	}
	if fallbackNative != 0 {
		t.Errorf("premise failed: FALLBACKUSDT produced %d dedicated signals (ctx not fallback-only)", fallbackNative)
	}
	if fallbackGeneric != 1 {
		t.Errorf("fallback rows for FALLBACKUSDT = %d, want exactly 1", fallbackGeneric)
	}

	// U13 stamp: counter-trend generic LONG in trend_down.
	ct := *u18bGateCtx()
	ct.Symbol = "CTUSDT"
	ct.Change24h = 4
	ct.Snapshot = &SymbolSnapshotData{Price: 100, QuoteVolume24h: 60_000_000, OI: 6_000_000, TradeCount24h: 120_000, LSR: 1.0}
	res2 := NewV7Router().RouteDetailed([]V7SymbolContext{ct}, V7RegimeTrendDown, cfg)
	found := false
	for _, sig := range res2.RawSignals {
		if sig.Symbol == "CTUSDT" && sig.GenericFallback {
			found = true
			if !containsV7String(sig.RiskTags, store.V7RiskTagRegimeAgainstDirection) {
				t.Errorf("counter-trend generic long lacks U13 stamp: risk tags %+v", sig.RiskTags)
			}
		}
	}
	if !found {
		t.Fatal("no generic row emitted for CTUSDT in trend_down")
	}
}

// ============================================================================
// U18b run-2 replay (router-layer splice caliber, same as the checkpoint's
// TestCheckpointRouterReplayDump): the fallback is run through the
// production emit path on synthesized contexts for every stored
// module_no_match instance, then spliced into the stored per-cycle router
// inputs and pushed through the production RouteV7SignalsForLLM chain.
//
// Caliber notes (honest limits):
//   - Bar selection follows the checkpoint/U17a caliber: the last 15m bar
//     whose open time is <= the cycle timestamp; amplitude/efficiency are
//     the production v7Trailing60mAmplitudeEfficiency over that window.
//   - Synthesized contexts lack TradeCount24h (not persisted), so the
//     production-path liquidity is understated by up to 10 points; the
//     gate-coverage accounting therefore ALSO uses the persisted
//     liquidity_score (what production actually computed).
//   - REVIEWABLE is an estimate: router survivors whose scores satisfy
//     the kernel tier-spec floors (45/45/45, risk < 55, liquidity >= 50).
//     The kernel classification itself (HTF gate, guards) is covered by
//     the kernel U18b tests, not by this replay.
// ============================================================================

type u18bNoMatchRow struct {
	CycleNumber    int     `json:"cycle_number"`
	Symbol         string  `json:"symbol"`
	Timestamp      string  `json:"timestamp"`
	MarketRegime   string  `json:"market_regime"`
	LiquidityScore float64 `json:"liquidity_score"`
	TakerBuy15m    float64 `json:"taker_buy_15m"`
	FundingRate    float64 `json:"funding_rate"`
	OIValue        float64 `json:"oi_value"`
	SetupType      string  `json:"setup_type"`
	RawJSON        string  `json:"raw_json"`
}

func TestU18b_Run2Replay(t *testing.T) {
	sigPath := "/home/hatch/workspace/ait-live-postmortem-20261128/run2/sig2b.json"
	raw, err := os.ReadFile(sigPath)
	if err != nil {
		t.Skipf("run2 data not available: %v", err)
	}
	var rows []u18bNoMatchRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("unmarshal sig2b: %v", err)
	}
	klPath := "/home/hatch/workspace/ait-live-postmortem-20261128/u16/killtrace_klines.json"
	klRaw, err := os.ReadFile(klPath)
	if err != nil {
		t.Skipf("killtrace klines not available: %v", err)
	}
	var klines map[string][][4]float64
	if err := json.Unmarshal(klRaw, &klines); err != nil {
		t.Fatalf("unmarshal klines: %v", err)
	}
	inputs, _, _, _ := u17aLoadRun2(t)
	cfg := V7Config{MinAIPriority: 50, MaxOutput: 10, MinOutput: 3, CorrelationMaxPerTheme: 3}

	// Per-cycle regime: from the stored matched rows (production regime),
	// falling back to the no_match row's own regime.
	cycleRegime := map[int]V7MarketRegime{}
	for cyc, sigs := range inputs {
		for _, s := range sigs {
			if s.MarketRegime != "" {
				cycleRegime[cyc] = s.MarketRegime
				break
			}
		}
	}

	type instance struct {
		row     u18bNoMatchRow
		ctx     *V7SymbolContext
		amp     float64
		eff     float64
		clean   bool
		covered bool // clean + persisted liquidity >= 50 + ATR > 0
	}
	perCycle := map[int][]*instance{}
	var nNoMatch, nMeasurable, nMover, nClean, nCovered int
	for _, r := range rows {
		if r.SetupType != "module_no_match" {
			continue
		}
		nNoMatch++
		ts, err := time.Parse("2006-01-02 15:04:05.999999999-07:00", r.Timestamp)
		if err != nil {
			continue
		}
		bars := klines[r.Symbol]
		i := sort.Search(len(bars), func(j int) bool { return bars[j][0]/1000 > float64(ts.Unix()) }) - 1
		if i < 15 {
			continue
		}
		kb := make([]klineBar, 0, i+1)
		for _, b := range bars[:i+1] {
			kb = append(kb, klineBar{High: b[1], Low: b[2], Close: b[3]})
		}
		amp, eff, ok := v7Trailing60mAmplitudeEfficiency(kb)
		if !ok {
			continue
		}
		nMeasurable++
		chg, _ := v7RollingChangePct(kb, 4)
		// ATR14 (simple TR average) ending at bar i.
		var trSum float64
		for j := i - 13; j <= i; j++ {
			tr := kb[j].High - kb[j].Low
			if d := math.Abs(kb[j].High - kb[j-1].Close); d > tr {
				tr = d
			}
			if d := math.Abs(kb[j].Low - kb[j-1].Close); d > tr {
				tr = d
			}
			trSum += tr
		}
		atr := trSum / 14
		var qv float64
		var rj struct {
			QuoteVolume24h float64 `json:"quote_volume_24h"`
		}
		_ = json.Unmarshal([]byte(r.RawJSON), &rj)
		qv = rj.QuoteVolume24h
		price := kb[i].Close
		vel := 0.0
		if kb[i-1].Close > 0 {
			vel = (kb[i].Close - kb[i-1].Close) / kb[i-1].Close * 100
		}
		vwap := 0.0
		for _, b := range kb[i-3:] {
			vwap += b.Close
		}
		vwap /= 4
		ctx := &V7SymbolContext{
			Symbol:        r.Symbol,
			CurrentPrice:  price,
			Change1h:      chg,
			Amplitude60m:  amp,
			Efficiency60m: eff,
			ATR15m:        atr,
			Velocity15m:   vel,
			TakerBuy15m:   r.TakerBuy15m,
			VWAP15m:       vwap,
			Snapshot: &SymbolSnapshotData{
				Price:          price,
				QuoteVolume24h: qv,
				OI:             r.OIValue,
				FundingRate:    r.FundingRate,
				LSR:            1.0,
			},
		}
		inst := &instance{row: r, ctx: ctx, amp: amp, eff: eff}
		if amp >= v7GenericFallbackMinAmplitude {
			nMover++
			if eff >= v7GenericFallbackMinEfficiency {
				inst.clean = true
				nClean++
				if r.LiquidityScore >= v7GenericFallbackMinLiquidity && atr > 0 {
					inst.covered = true
					nCovered++
				}
			}
		}
		perCycle[r.CycleNumber] = append(perCycle[r.CycleNumber], inst)
	}

	// Production emit path + router chain per cycle.
	var totalEmitted int
	perCycleVisible := []int{}
	perCycleGenericSurv := []int{}
	runChain := func(cfg V7Config) (survivors, reviewableEst, displaced, visible int) {
		for cyc, insts := range perCycle {
			regime := cycleRegime[cyc]
			if regime == "" && len(insts) > 0 {
				regime = V7MarketRegime(insts[0].row.MarketRegime)
			}
			universe := make([]V7SymbolContext, 0, len(insts))
			for _, in := range insts {
				universe = append(universe, *in.ctx)
			}
			passes := buildV7SignalPasses(universe, regime, cfg)
			generics := emitV7GenericFallbacks(universe, map[string]bool{}, regime, passes)
			if cfg.MinAIPriority == 50 {
				totalEmitted += len(generics)
			}
			base := inputs[cyc]
			baseConfirmed, _ := RouteV7SignalsForLLM(base, cfg)
			baseIDs := map[string]bool{}
			for _, s := range baseConfirmed {
				baseIDs[u17aSigID(cyc, s)] = true
			}
			combined := append(append([]V7SignalOutput{}, base...), generics...)
			confirmed, _ := RouteV7SignalsForLLM(combined, cfg)
			seen := map[string]bool{}
			for _, s := range confirmed {
				if s.GenericFallback {
					survivors++
					if s.AIPriority >= 45 && s.SetupScore >= 45 && s.TimingScore >= 45 && s.RiskScore < 55 && s.LiquidityScore >= 50 {
						reviewableEst++
					}
					continue
				}
				seen[u17aSigID(cyc, s)] = true
			}
			// Displacement at the shared MaxOutput cap is logged, not
			// failed: the cap is priority-ordered for every row by design
			// (the fallback must flow through the existing truncators);
			// the strict no-displacement guarantee lives in U15's prompt
			// sort, where generic REVIEWABLE ranks below dedicated.
			for id := range baseIDs {
				if !seen[id] {
					displaced++
					t.Logf("cycle %d: dedicated survivor %s displaced at MaxOutput cap by higher-priority rows", cyc, id)
				}
			}
			visible += len(confirmed)
		}
		return
	}
	surv50, rev50, disp50, vis50 := runChain(cfg)
	cfg30 := cfg
	cfg30.MinAIPriority = 30
	surv30, rev30, disp30, vis30 := runChain(cfg30)
	sort.Ints(perCycleVisible)
	_ = perCycleVisible
	_ = perCycleGenericSurv
	nCycles := len(perCycle)
	t.Logf("no_match instances=%d measurable=%d movers=%d clean=%d gate-covered(persisted liq)=%d residual-clean=%d",
		nNoMatch, nMeasurable, nMover, nClean, nCovered, nClean-nCovered)
	t.Logf("generic emitted (production path, synthesized ctx)=%d", totalEmitted)
	t.Logf("run-2 cfg (MinAIPriority=50): generic survivors=%d reviewable-est=%d displaced=%d visible-total=%d visible/cycle=%.2f generic/cycle=%.2f",
		surv50, rev50, disp50, vis50, float64(vis50)/float64(max(nCycles, 1)), float64(surv50)/float64(max(nCycles, 1)))
	t.Logf("deploy cfg (MinAIPriority=30): generic survivors=%d reviewable-est=%d displaced=%d visible-total=%d visible/cycle=%.2f generic/cycle=%.2f",
		surv30, rev30, disp30, vis30, float64(vis30)/float64(max(nCycles, 1)), float64(surv30)/float64(max(nCycles, 1)))
	if nCovered == 0 {
		t.Error("fallback covered zero clean no_match instances")
	}
	if totalEmitted == 0 {
		t.Error("fallback emitted zero signals on run-2 data")
	}
}
