package trader

import (
	"sync"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// U28 — cell base-rate provider wiring
// ============================================================================
// Resolves the recorded fee-net track record of a Hunter v7 signal cell
// from the signal-record store and hands it to the strategy engine, which
// stamps it into the LLM payload as base-rate context. Results (including
// misses) are cached briefly: the stats move slowly and the prompt builder
// asks once per candidate per cycle.

const v7CellStatsCacheTTL = 10 * time.Minute

type v7CellStatsCacheEntry struct {
	stats     kernel.HunterV7CellStats
	ok        bool
	fetchedAt time.Time
}

type v7CellStatsProvider struct {
	st    *store.Store
	mu    sync.Mutex
	cache map[string]v7CellStatsCacheEntry
}

// newV7CellStatsProvider builds the kernel.HunterV7CellStatsProvider the
// engine calls at prompt build.
func newV7CellStatsProvider(st *store.Store) kernel.HunterV7CellStatsProvider {
	p := &v7CellStatsProvider{st: st, cache: map[string]v7CellStatsCacheEntry{}}
	return p.resolve
}

func (p *v7CellStatsProvider) resolve(setupType, direction, stageCode string) (kernel.HunterV7CellStats, bool) {
	if p == nil || p.st == nil {
		return kernel.HunterV7CellStats{}, false
	}
	key := setupType + "|" + direction + "|" + stageCode
	now := time.Now()
	p.mu.Lock()
	if entry, hit := p.cache[key]; hit && now.Sub(entry.fetchedAt) < v7CellStatsCacheTTL {
		p.mu.Unlock()
		return entry.stats, entry.ok
	}
	p.mu.Unlock()

	stats, ok := p.st.HunterV7CellOutcomeStats(setupType, direction, stageCode, now)
	out := kernel.HunterV7CellStats{N: stats.N, WinRatePct: stats.WinRatePct, AvgFeeNetR: stats.AvgFeeNetR}

	p.mu.Lock()
	p.cache[key] = v7CellStatsCacheEntry{stats: out, ok: ok, fetchedAt: now}
	p.mu.Unlock()
	return out, ok
}
