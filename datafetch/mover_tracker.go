package datafetch

import (
	"math"
	"sort"
	"sync"
	"time"
)

// ============================================================================
// U19 — Zero-cost intraday mover detection & dynamic detail-set supplement
// ============================================================================
// The detail set is chosen by selectDetailSymbols from 24h quotas
// (TopNForDetail=100), so a symbol that starts moving intraday but has no
// 24h rank gets no klines/OI detail: in the hunter v7 funnel it shows up
// as ABSENT (never admitted to the universe) or as a zero-kline zombie
// (admitted on bulk 24h fields, then evaluated by all 22 modules with no
// data — 2,516 fake module_no_match rows in run 2).
//
// MoverTracker closes that gap with data the collector already fetches:
// the 30s bulk ticker/24hr response carries lastPrice and quoteVolume for
// every symbol. The tracker keeps a per-symbol rolling 60m price ring
// buffer fed exclusively from those snapshots — zero new exchange
// requests — and pins qualifying movers into the detail set through the
// existing owner-scoped SetPinnedDetailSymbols hook (U11 F9) under the
// owner U19MoverPinOwner.
//
// Governance (audit U19 values):
//   - identification: trailing_60m_amp >= 3% AND quote_volume_24h >= $3M,
//     ranked by |ret_60m|, at most u19MaxPins symbols;
//   - sticky TTL 30m: a pinned symbol is never evicted before 30m, even
//     if its rank drops out; after the TTL it stays only while it still
//     qualifies, re-evaluated every tick;
//   - eviction cooldown 30m: an evicted symbol cannot re-enter for 30m
//     (anti-thrash);
//   - cold-start ramp: at most 5 new pins per tick;
//   - global ceiling: the collector caps this tracker's allowance at
//     U19MaxDetailSetSize - TopNForDetail - otherOwnersPins, so the total
//     detail set (TopN + all owners' pins) stays <= 120 in steady state.

// U19MoverPinOwner is the SetPinnedDetailSymbols owner for U19 pins.
const U19MoverPinOwner = "u19_intraday_movers"

// U19MaxDetailSetSize is the global detail-set ceiling the collector
// enforces when sizing this tracker's allowance (audit U19: <= 120).
const U19MaxDetailSetSize = 120

const (
	u19TrailingWindow    = 60 * time.Minute // rolling window for amp / ret
	u19MinCoverage       = 50 * time.Minute // min price history before a symbol is evaluable
	u19MinAmplitudePct   = 3.0              // trailing_60m_amp threshold, percent
	u19MinQuoteVolume24h = 3_000_000.0      // quote_volume_24h threshold, USD
	u19MaxPins           = 15               // top-K cap for this tracker
	u19StickyTTL         = 30 * time.Minute
	u19EvictionCooldown  = 30 * time.Minute
	u19MaxNewPinsPerTick = 5
)

type moverPriceSample struct {
	at    time.Time
	price float64
}

type moverSymbolSeries struct {
	samples        []moverPriceSample // ascending by time
	quoteVolume24h float64
}

// MoverTracker is the in-memory intraday mover detector. Safe for
// concurrent use; the collector drives it from its REST loop.
type MoverTracker struct {
	mu       sync.Mutex
	series   map[string]*moverSymbolSeries
	pinnedAt map[string]time.Time
	cooldown map[string]time.Time // symbol -> cooldown end
}

func NewMoverTracker() *MoverTracker {
	return &MoverTracker{
		series:   make(map[string]*moverSymbolSeries),
		pinnedAt: make(map[string]time.Time),
		cooldown: make(map[string]time.Time),
	}
}

// Observe records one bulk-ticker observation for a symbol. Non-positive
// prices are ignored (no usable price evidence). Samples older than the
// trailing window are pruned lazily here and in Update.
func (mt *MoverTracker) Observe(symbol string, price, quoteVolume24h float64, at time.Time) {
	if mt == nil || symbol == "" || price <= 0 {
		return
	}
	mt.mu.Lock()
	defer mt.mu.Unlock()
	s, ok := mt.series[symbol]
	if !ok {
		s = &moverSymbolSeries{}
		mt.series[symbol] = s
	}
	s.quoteVolume24h = quoteVolume24h
	if n := len(s.samples); n > 0 {
		last := s.samples[n-1]
		if at.Equal(last.at) {
			s.samples[n-1].price = price
			return
		}
		if at.Before(last.at) {
			return // out-of-order observation; the ring stays time-ordered
		}
	}
	s.samples = append(s.samples, moverPriceSample{at: at, price: price})
	s.samples = pruneMoverSamples(s.samples, at)
}

// pruneMoverSamples drops samples older than the trailing window relative
// to now, keeping one boundary sample at or before the window start so the
// return base and the coverage span stay anchored at the window edge.
func pruneMoverSamples(samples []moverPriceSample, now time.Time) []moverPriceSample {
	cutoff := now.Add(-u19TrailingWindow)
	i := 0
	for i < len(samples) && !samples[i].at.After(cutoff) {
		i++
	}
	// samples[:i] are at or before the cutoff; keep only the newest of them.
	if i > 0 {
		out := make([]moverPriceSample, 0, len(samples)-i+1)
		out = append(out, samples[i-1])
		out = append(out, samples[i:]...)
		return out
	}
	return samples
}

// trailingStats computes the rolling-window amplitude and return for one
// series at time now. ok=false until the observed history spans at least
// u19MinCoverage (a shorter span would understate the 60m amplitude).
func (mt *MoverTracker) trailingStats(s *moverSymbolSeries, now time.Time) (ampPct, retPct float64, ok bool) {
	if s == nil || len(s.samples) < 2 {
		return 0, 0, false
	}
	first, last := s.samples[0], s.samples[len(s.samples)-1]
	if last.at.Sub(first.at) < u19MinCoverage {
		return 0, 0, false
	}
	lo, hi := first.price, first.price
	for _, smp := range s.samples {
		if smp.price < lo {
			lo = smp.price
		}
		if smp.price > hi {
			hi = smp.price
		}
	}
	if lo <= 0 || first.price <= 0 {
		return 0, 0, false
	}
	ampPct = (hi - lo) / lo * 100
	retPct = (last.price - first.price) / first.price * 100
	return ampPct, retPct, true
}

// TrailingStats exposes the current rolling 60m amplitude / return of one
// symbol (observability and tests).
func (mt *MoverTracker) TrailingStats(symbol string, now time.Time) (ampPct, retPct float64, ok bool) {
	if mt == nil {
		return 0, 0, false
	}
	mt.mu.Lock()
	defer mt.mu.Unlock()
	return mt.trailingStats(mt.series[symbol], now)
}

// Pins returns the current pin set, sorted.
func (mt *MoverTracker) Pins() []string {
	if mt == nil {
		return nil
	}
	mt.mu.Lock()
	defer mt.mu.Unlock()
	return mt.pinsLocked()
}

func (mt *MoverTracker) pinsLocked() []string {
	out := make([]string, 0, len(mt.pinnedAt))
	for sym := range mt.pinnedAt {
		out = append(out, sym)
	}
	sort.Strings(out)
	return out
}

// Update runs one governance tick at time now and returns the full pin
// set (sorted) to publish via SetPinnedDetailSymbols.
//
// exclude lists symbols that must not be newly pinned (the collector
// passes the current detail set: pinning an already-detailed symbol would
// waste a slot). Already-pinned symbols are governed by the TTL rules
// regardless of exclude. allowance caps the total pin count for this
// tracker this tick (already clamped by the collector to the global
// detail-set ceiling; u19MaxPins applies on top).
func (mt *MoverTracker) Update(now time.Time, exclude map[string]bool, allowance int) []string {
	if mt == nil {
		return nil
	}
	if allowance > u19MaxPins {
		allowance = u19MaxPins
	}
	if allowance < 0 {
		allowance = 0
	}
	mt.mu.Lock()
	defer mt.mu.Unlock()

	// Drop series with no observation inside the trailing window (delisted
	// or feed-silent symbols); their pins expire through the TTL rule
	// below because a missing series never qualifies.
	for sym, s := range mt.series {
		s.samples = pruneMoverSamples(s.samples, now)
		if len(s.samples) == 0 || now.Sub(s.samples[len(s.samples)-1].at) > u19TrailingWindow {
			delete(mt.series, sym)
		}
	}
	for sym, until := range mt.cooldown {
		if !now.Before(until) {
			delete(mt.cooldown, sym)
		}
	}

	qualifies := func(sym string) bool {
		s, ok := mt.series[sym]
		if !ok || s.quoteVolume24h < u19MinQuoteVolume24h {
			return false
		}
		amp, _, ok := mt.trailingStats(s, now)
		return ok && amp >= u19MinAmplitudePct
	}

	// Evictions: past the sticky TTL and no longer qualifying. Evicted
	// symbols enter the anti-thrash cooldown.
	for sym, at := range mt.pinnedAt {
		if now.Sub(at) >= u19StickyTTL && !qualifies(sym) {
			delete(mt.pinnedAt, sym)
			mt.cooldown[sym] = now.Add(u19EvictionCooldown)
		}
	}

	// Additions: top-K by |ret_60m|, cold-start ramp of at most
	// u19MaxNewPinsPerTick new pins per tick, never above allowance.
	if slots := allowance - len(mt.pinnedAt); slots > 0 {
		type cand struct {
			sym string
			ret float64
		}
		var cands []cand
		for sym, s := range mt.series {
			if _, pinned := mt.pinnedAt[sym]; pinned {
				continue
			}
			if exclude[sym] {
				continue
			}
			if until, ok := mt.cooldown[sym]; ok && now.Before(until) {
				continue
			}
			if s.quoteVolume24h < u19MinQuoteVolume24h {
				continue
			}
			amp, ret, ok := mt.trailingStats(s, now)
			if !ok || amp < u19MinAmplitudePct {
				continue
			}
			cands = append(cands, cand{sym: sym, ret: ret})
		}
		sort.Slice(cands, func(i, j int) bool {
			ai, aj := math.Abs(cands[i].ret), math.Abs(cands[j].ret)
			if ai != aj {
				return ai > aj
			}
			return cands[i].sym < cands[j].sym
		})
		added := 0
		for _, c := range cands {
			if added >= u19MaxNewPinsPerTick || len(mt.pinnedAt) >= allowance {
				break
			}
			mt.pinnedAt[c.sym] = now
			added++
		}
	}

	return mt.pinsLocked()
}
