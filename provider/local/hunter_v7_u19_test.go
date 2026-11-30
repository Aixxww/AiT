package local

import (
	"encoding/json"
	"math"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/datafetch"
)

// --- U19: zero-kline short-circuit ------------------------------------------

// TestU19_ZeroKlineShortCircuit proves the mechanism on production
// functions: a zero-kline symbol admitted by the Step-1 bulk-field escape
// hatches (amplitude >= 12) is excluded from the evaluated universe in
// Step 3 and produces NO router output at all (ABSENT semantics), while
// the same symbol with klines is evaluated normally.
func TestU19_ZeroKlineShortCircuit(t *testing.T) {
	flat15m := make([]datafetch.Kline, 0, 40)
	for i := 0; i < 40; i++ {
		flat15m = append(flat15m, testKline(100, 100))
	}
	snap := &datafetch.Snapshot{Symbols: map[string]*datafetch.SymbolSnapshot{
		// High amplitude, no OI detail, ZERO klines: pre-U19 this entered
		// the universe and collected a fake module_no_match record.
		"ZOMBIEUSDT": {
			Symbol: "ZOMBIEUSDT", Price: 1.25, QuoteVolume24h: 5_000_000,
			HighPrice24h: 1.50, LowPrice24h: 1.00, PriceChange24h: 25, OI: 0,
		},
		// Same bulk fields, but with klines: evaluated.
		"LIVINGUSDT": {
			Symbol: "LIVINGUSDT", Price: 1.25, QuoteVolume24h: 5_000_000,
			HighPrice24h: 1.50, LowPrice24h: 1.00, PriceChange24h: 25, OI: 0,
			Klines: map[string][]datafetch.Kline{"15m": flat15m},
		},
		// Ordinary detail symbol (OI + klines): evaluated.
		"DETAILUSDT": {
			Symbol: "DETAILUSDT", Price: 100, QuoteVolume24h: 9_000_000,
			HighPrice24h: 101, LowPrice24h: 99, OI: 400_000,
			Klines: map[string][]datafetch.Kline{"15m": flat15m},
		},
	}}

	universe := BuildV7Universe(snap)
	if hasUniverseSymbol(universe, "ZOMBIEUSDT") {
		t.Fatalf("zero-kline symbol in evaluated universe: %+v", universe)
	}
	if !hasUniverseSymbol(universe, "LIVINGUSDT") {
		t.Fatal("high-amplitude symbol WITH klines must stay in the universe")
	}
	if !hasUniverseSymbol(universe, "DETAILUSDT") {
		t.Fatal("detail symbol must stay in the universe")
	}
	if !symbolHasKlines(snap.Symbols["LIVINGUSDT"]) || symbolHasKlines(snap.Symbols["ZOMBIEUSDT"]) {
		t.Fatal("symbolHasKlines disagrees with the fixtures")
	}

	// Router level: the zombie produces no raw signal of any kind — in
	// particular no synthetic module_no_match record.
	result := NewV7Router().RouteDetailed(universe, V7RegimeTrendUp, DefaultV7Config())
	for _, sig := range result.RawSignals {
		if sig.Symbol == "ZOMBIEUSDT" {
			t.Fatalf("zero-kline symbol produced router output: %+v", sig)
		}
	}
}

// --- U19: run-2 offline replay ----------------------------------------------
//
// What this replay can and cannot measure — read before the numbers.
//
// The persisted run-2 records (sig2b.json) are exact for the BEFORE side:
// total rows, module_no_match rows, and the zero-kline subset (module
// outcomes carrying a *_missing code — the audit's identification, which
// recounts to exactly 2,516 here) are counted, not estimated.
//
// The AFTER side is a STATIC APPROXIMATION for two distinct mechanisms:
//   - Zero-kline module_no_match: after = 0 BY CONSTRUCTION. The Step-3
//     short-circuit removes zero-kline symbols from the evaluated
//     universe, so the router cannot emit a module_no_match record for
//     them (proven on production functions by
//     TestU19_ZeroKlineShortCircuit above). The 2,516 rows do not move
//     to another bucket; the symbols simply leave no record (ABSENT).
//   - ABSENT recovery via the mover tracker is a runtime mechanism; the
//     replay simulates the PRODUCTION MoverTracker governance over the
//     run-2 cycle sequence with these labeled approximations:
//     (a) feed cadence is the LLM cycle (~10m), not the production 30s —
//         the cold-start ramp is therefore far slower than production
//         (coverage is UNDERSTATED);
//     (b) prices fed are 15m closes (killtrace census), not 30s ticks —
//         trailing amplitude is computed from closes only, missing
//         intrabar extremes (amp UNDERSTATED);
//     (c) quote_volume_24h per symbol is proxied by the median of its
//         persisted sig2b values (no per-cycle ticker tape survives);
//     (d) the "already detailed" exclusion set is proxied by symbols
//         whose records that cycle show real data (any row that is not
//         a zero-kline module_no_match);
//     (e) a pin computed at cycle c is credited from cycle c+1 (the
//         production one-round lag), and "covered" means the symbol
//         would have had detail data that cycle — an upper bound on
//         "would have produced a record", since universe pool selection
//         still applies downstream.

const (
	u19Sig2bPath   = "/home/hatch/workspace/ait-live-postmortem-20261128/run2/sig2b.json"
	u19KlinesPath  = "/home/hatch/workspace/ait-live-postmortem-20261128/u16/killtrace_klines.json"
	u19AuditZombie = 2516
)

type u19SigRow struct {
	CycleNumber int     `json:"cycle_number"`
	Symbol      string  `json:"symbol"`
	Timestamp   string  `json:"timestamp"`
	SetupType   string  `json:"setup_type"`
	Change1h    float64 `json:"change_1h"`
	RawJSON     string  `json:"raw_json"`
}

type u19RawSignal struct {
	ModuleOutcomes []struct {
		Code string `json:"c"`
	} `json:"module_outcomes"`
	QuoteVolume24h float64 `json:"quote_volume_24h"`
}

func u19IsMissingCode(code string) bool {
	return code == "price_data_missing" || strings.HasSuffix(code, "_missing")
}

func TestU19_Run2Replay(t *testing.T) {
	raw, err := os.ReadFile(u19Sig2bPath)
	if err != nil {
		t.Fatalf("read sig2b: %v", err)
	}
	var rows []u19SigRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse sig2b: %v", err)
	}
	if len(rows) != 6406 {
		t.Fatalf("sig2b rows = %d, want 6406", len(rows))
	}

	// BEFORE: exact counts from the persisted records.
	var noMatchRows, zombieRows, zombieWithChg0 int
	recorded := make(map[int]map[string]bool) // cycle -> symbols with any record
	hasData := make(map[int]map[string]bool)  // cycle -> symbols whose records show real data
	cycleTime := make(map[int]time.Time)
	volBySymbol := make(map[string][]float64)
	for _, r := range rows {
		if recorded[r.CycleNumber] == nil {
			recorded[r.CycleNumber] = make(map[string]bool)
			hasData[r.CycleNumber] = make(map[string]bool)
		}
		recorded[r.CycleNumber][r.Symbol] = true
		ts, perr := time.Parse("2006-01-02 15:04:05.999999999Z07:00", r.Timestamp)
		if perr != nil {
			t.Fatalf("parse timestamp %q: %v", r.Timestamp, perr)
		}
		if cur, ok := cycleTime[r.CycleNumber]; !ok || ts.Before(cur) {
			cycleTime[r.CycleNumber] = ts
		}
		var rs u19RawSignal
		if jerr := json.Unmarshal([]byte(r.RawJSON), &rs); jerr != nil {
			t.Fatalf("parse raw_json for %s cycle %d: %v", r.Symbol, r.CycleNumber, jerr)
		}
		if rs.QuoteVolume24h > 0 {
			volBySymbol[r.Symbol] = append(volBySymbol[r.Symbol], rs.QuoteVolume24h)
		}
		zombie := false
		if r.SetupType == "module_no_match" {
			noMatchRows++
			for _, oc := range rs.ModuleOutcomes {
				if u19IsMissingCode(oc.Code) {
					zombie = true
					break
				}
			}
			if zombie {
				zombieRows++
				if r.Change1h == 0 {
					zombieWithChg0++
				}
			}
		}
		if !zombie {
			hasData[r.CycleNumber][r.Symbol] = true
		}
	}
	if noMatchRows != 4686 {
		t.Fatalf("module_no_match rows = %d, want 4686", noMatchRows)
	}
	if zombieRows != u19AuditZombie {
		t.Fatalf("zero-kline module_no_match rows = %d, want the audit's %d", zombieRows, u19AuditZombie)
	}
	t.Logf("BEFORE: rows=6406 module_no_match=%d zero-kline(zombie)=%d (of which change_1h==0: %d)",
		noMatchRows, zombieRows, zombieWithChg0)
	// AFTER (by construction): every zombie row's symbol had zero klines;
	// the short-circuit keeps such symbols out of the evaluated universe,
	// so the router emits nothing for them.
	t.Logf("AFTER:  zero-kline module_no_match = 0 (by construction); module_no_match = %d (all with real data)",
		noMatchRows-zombieRows)

	// Volume proxy: median persisted quote_volume_24h per symbol.
	volProxy := make(map[string]float64, len(volBySymbol))
	for sym, vs := range volBySymbol {
		sorted := append([]float64{}, vs...)
		sort.Float64s(sorted)
		volProxy[sym] = sorted[len(sorted)/2]
	}

	// Kline census (15m bars: [openMs, high, low, close]).
	kraw, err := os.ReadFile(u19KlinesPath)
	if err != nil {
		t.Fatalf("read killtrace klines: %v", err)
	}
	var klines map[string][][4]float64
	if err := json.Unmarshal(kraw, &klines); err != nil {
		t.Fatalf("parse killtrace klines: %v", err)
	}
	closedBars := func(sym string, at time.Time) [][4]float64 {
		all := klines[sym]
		tms := at.UnixMilli()
		n := sort.Search(len(all), func(i int) bool { return int64(all[i][0])+900000 > tms })
		return all[:n]
	}
	moverAt := func(sym string, at time.Time) bool {
		bars := closedBars(sym, at)
		if len(bars) < 4 {
			return false
		}
		w := bars[len(bars)-4:]
		hi, lo := w[0][1], w[0][2]
		for _, b := range w[1:] {
			hi = math.Max(hi, b[1])
			lo = math.Min(lo, b[2])
		}
		return lo > 0 && (hi-lo)/lo*100 >= 3.0
	}

	cycles := make([]int, 0, len(cycleTime))
	for c := range cycleTime {
		cycles = append(cycles, c)
	}
	sort.Ints(cycles)

	// BEFORE: ABSENT mover occurrences (mover with no record that cycle).
	var moverOcc, absentBefore int
	absentByCycle := make(map[int][]string)
	for _, c := range cycles {
		at := cycleTime[c]
		for sym := range klines {
			if !moverAt(sym, at) {
				continue
			}
			moverOcc++
			if !recorded[c][sym] {
				absentBefore++
				absentByCycle[c] = append(absentByCycle[c], sym)
			}
		}
	}
	t.Logf("BEFORE: mover occurrences=%d ABSENT=%d (%.1f%%)", moverOcc, absentBefore, 100*float64(absentBefore)/float64(moverOcc))

	// AFTER (static approximation): simulate the production tracker.
	tracker := datafetch.NewMoverTracker()
	pinsEffective := make(map[int]map[string]bool) // cycle -> pins computed at the previous cycle
	var prevPins []string
	covered := 0
	for _, c := range cycles {
		at := cycleTime[c]
		eff := make(map[string]bool, len(prevPins))
		for _, p := range prevPins {
			eff[p] = true
		}
		pinsEffective[c] = eff
		for _, sym := range absentByCycle[c] {
			if eff[sym] {
				covered++
			}
		}
		// Feed this cycle's closes and run one governance tick.
		for sym := range klines {
			bars := closedBars(sym, at)
			if len(bars) == 0 {
				continue
			}
			tracker.Observe(sym, bars[len(bars)-1][3], volProxy[sym], at)
		}
		exclude := hasData[c]
		prevPins = tracker.Update(at, exclude, 15)
	}
	absentAfter := absentBefore - covered
	t.Logf("AFTER (static approximation, see header): ABSENT=%d (covered %d of %d, %.1f%% of ABSENT occurrences)",
		absentAfter, covered, absentBefore, 100*float64(covered)/float64(absentBefore))
	if covered == 0 {
		t.Fatal("tracker simulation covered zero ABSENT movers; expected the mechanism to recover some")
	}
	if absentAfter >= absentBefore {
		t.Fatalf("ABSENT did not improve: before=%d after=%d", absentBefore, absentAfter)
	}
}
