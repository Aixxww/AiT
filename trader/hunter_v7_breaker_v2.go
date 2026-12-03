package trader

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/store"
)

// U45 — breaker v2 provider: wraps the U34 family impairment
// provider at the kernel seam. Per resolve it evaluates the
// family's breaker-v2 cells (setup x direction x entry_mode) on
// the strict scoreboard:
//
//   - mode "shadow" (default): would-trip / would-freeze cells are
//     logged (`🧪 [U45-SHADOW]`) on state transitions only; the
//     inner U34 verdict is returned untouched.
//   - mode "enforce": a tripped or frozen cell additionally marks
//     the family impaired (merged over the inner verdict).
//   - mode "off": v2 is not evaluated at all.
//
// U34's Wilson demotion stays as-is underneath; once v2 runs in
// enforce, U34's contribution is telemetry (its verdict still
// shows in logs via the kernel's demotion path, but v2 trips are
// the faster signal by construction — episode 2-4 vs 14-26).

type v7BreakerV2CacheEntry struct {
	cells     []store.BreakerV2CellVerdict
	ok        bool
	fetchedAt time.Time
}

type v7BreakerV2Provider struct {
	st      *store.Store
	mode    func() string
	inner   kernel.HunterV7FamilyImpairmentProvider
	mu      sync.Mutex
	cache   map[string]v7BreakerV2CacheEntry
	lastLog map[string]string
}

func newV7BreakerV2Provider(st *store.Store, mode func() string, inner kernel.HunterV7FamilyImpairmentProvider) kernel.HunterV7FamilyImpairmentProvider {
	p := &v7BreakerV2Provider{st: st, mode: mode, inner: inner, cache: map[string]v7BreakerV2CacheEntry{}, lastLog: map[string]string{}}
	return p.resolve
}

func (p *v7BreakerV2Provider) resolve(setupType, direction string) (kernel.HunterV7FamilyImpairment, bool) {
	var verdict kernel.HunterV7FamilyImpairment
	var ok bool
	if p.inner != nil {
		verdict, ok = p.inner(setupType, direction)
	}
	if p == nil || p.st == nil || p.mode == nil {
		return verdict, ok
	}
	mode := p.mode()
	if mode == "off" {
		return verdict, ok
	}
	cells, cellsOK := p.cells(setupType, direction)
	if !cellsOK {
		return verdict, ok
	}
	for _, cell := range cells {
		state := fmt.Sprintf("trip=%v/%s rec=%s frozen=%v eps=%d cusum=%.2f eb=%.2f",
			cell.Tripped, cell.TripReason, cell.RecoveryStage, cell.Frozen, cell.Episodes, cell.CUSUM, cell.EBWinProb)
		key := setupType + "|" + direction + "|" + cell.EntryMode
		p.mu.Lock()
		changed := p.lastLog[key] != state
		if changed {
			p.lastLog[key] = state
		}
		p.mu.Unlock()
		if mode == "shadow" {
			if changed && (cell.Tripped || cell.Frozen) {
				logger.Infof("🧪 [U45-SHADOW] would-trip cell=%s %s mode=%s: %s", setupType, direction, breakerV2ModeLabel(cell.EntryMode), state)
			}
			continue
		}
		// enforce
		if cell.Tripped || cell.Frozen {
			if changed {
				logger.Warnf("⛔ [U45] breaker v2 impaired family via cell=%s %s mode=%s: %s", setupType, direction, breakerV2ModeLabel(cell.EntryMode), state)
			}
			verdict.Impaired = true
			if verdict.N == 0 {
				verdict.N = cell.Episodes
			}
			ok = true
		}
	}
	return verdict, ok
}

func (p *v7BreakerV2Provider) cells(setupType, direction string) ([]store.BreakerV2CellVerdict, bool) {
	key := setupType + "|" + direction
	now := time.Now()
	p.mu.Lock()
	if entry, hit := p.cache[key]; hit && now.Sub(entry.fetchedAt) < v7FamilyImpairmentCacheTTL {
		p.mu.Unlock()
		return entry.cells, entry.ok
	}
	p.mu.Unlock()
	cells, ok := p.st.HunterV7BreakerV2CellVerdicts(setupType, direction, now)
	if !ok {
		p.mu.Lock()
		entry, hit := p.cache[key]
		p.mu.Unlock()
		if hit && entry.ok && now.Sub(entry.fetchedAt) < v7FamilyImpairmentStaleTTL {
			return entry.cells, true
		}
		return nil, false
	}
	p.mu.Lock()
	p.cache[key] = v7BreakerV2CacheEntry{cells: cells, ok: true, fetchedAt: now}
	p.mu.Unlock()
	return cells, true
}

func breakerV2ModeLabel(mode string) string {
	if strings.TrimSpace(mode) == "" {
		return "(legacy)"
	}
	return mode
}
