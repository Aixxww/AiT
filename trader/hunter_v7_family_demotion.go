package trader

import (
	"sync"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// U34 — family impairment provider wiring
// ============================================================================
// Resolves the setup-family impairment verdict from the signal-record
// store and hands it to the strategy engine, which demotes impaired
// families' EXECUTABLE candidates at prompt-final tier time.
//
// Failure semantics (adversarial-review requirement): a failed stats
// query must not silently clear an impairment. Verdicts are cached for
// v7FamilyImpairmentCacheTTL; on query failure the last known verdict
// is served for up to v7FamilyImpairmentStaleTTL and the fallback is
// logged. A successful query always replaces the cached verdict, so a
// family recovers as soon as its rolling window improves.
//
// The v7_family_demotion kill switch is read live from the trader's
// strategy config on every cache refresh: disabling it stops demotion
// (and the payload family fields) without a deploy.
//
// U45 note: this provider is now wrapped by the breaker-v2 provider
// (trader/hunter_v7_breaker_v2.go). In breaker_v2_mode=enforce the
// Wilson verdict here is telemetry — v2's CUSUM trips land at
// episode 2-4 where this rule needs 14-26 — but the verdict is
// still computed, logged, and merged underneath v2's.

const v7FamilyImpairmentCacheTTL = 10 * time.Minute
const v7FamilyImpairmentStaleTTL = 30 * time.Minute

type v7FamilyImpairmentCacheEntry struct {
	verdict   kernel.HunterV7FamilyImpairment
	ok        bool
	fetchedAt time.Time
}

type v7FamilyImpairmentProvider struct {
	st      *store.Store
	enabled func() bool
	mu      sync.Mutex
	cache   map[string]v7FamilyImpairmentCacheEntry
}

// newV7FamilyImpairmentProvider builds the kernel provider the engine
// calls at prompt build. enabled reports the live kill-switch state.
func newV7FamilyImpairmentProvider(st *store.Store, enabled func() bool) kernel.HunterV7FamilyImpairmentProvider {
	p := &v7FamilyImpairmentProvider{st: st, enabled: enabled, cache: map[string]v7FamilyImpairmentCacheEntry{}}
	return p.resolve
}

func (p *v7FamilyImpairmentProvider) resolve(setupType, direction string) (kernel.HunterV7FamilyImpairment, bool) {
	if p == nil || p.st == nil {
		return kernel.HunterV7FamilyImpairment{}, false
	}
	if p.enabled != nil && !p.enabled() {
		return kernel.HunterV7FamilyImpairment{}, false
	}
	key := setupType + "|" + direction
	now := time.Now()
	p.mu.Lock()
	if entry, hit := p.cache[key]; hit && now.Sub(entry.fetchedAt) < v7FamilyImpairmentCacheTTL {
		p.mu.Unlock()
		return entry.verdict, entry.ok
	}
	p.mu.Unlock()

	stats, ok := p.st.HunterV7FamilyOutcomeStats(setupType, direction)
	if !ok {
		// Query failure: serve the last known verdict while it is
		// still within the stale bound instead of failing open.
		p.mu.Lock()
		entry, hit := p.cache[key]
		p.mu.Unlock()
		if hit && entry.ok && now.Sub(entry.fetchedAt) < v7FamilyImpairmentStaleTTL {
			logger.Warnf("⚠️ [U34] family stats query failed for %s %s; serving last known verdict (impaired=%v, age %s)",
				setupType, direction, entry.verdict.Impaired, now.Sub(entry.fetchedAt).Round(time.Second))
			return entry.verdict, true
		}
		logger.Warnf("⚠️ [U34] family stats query failed for %s %s and no fresh cached verdict exists; demotion inactive for this family",
			setupType, direction)
		return kernel.HunterV7FamilyImpairment{}, false
	}

	verdict := kernel.HunterV7FamilyImpairment{
		Impaired:   store.V7FamilyImpaired(stats),
		N:          stats.N,
		AvgFeeNetR: stats.AvgFeeNetR,
	}
	if stats.N > 0 {
		verdict.WinRatePct = float64(stats.Wins) * 100 / float64(stats.N)
	}
	p.mu.Lock()
	p.cache[key] = v7FamilyImpairmentCacheEntry{verdict: verdict, ok: true, fetchedAt: now}
	p.mu.Unlock()
	return verdict, true
}
