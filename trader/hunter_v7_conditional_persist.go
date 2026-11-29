package trader

// #92 / AUD-C6: persistence of pending conditional entries in the position
// lifecycle record, the fire-time candidate, and the restart path.

import (
	"bytes"
	"encoding/base64"
	"encoding/gob"
	"fmt"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// persistedPendingEntry is the stored form of a pending entry. gob keeps the
// decision's hydrated (json:"-") contract fields, which JSON would drop.
type persistedPendingEntry struct {
	Decision          kernel.Decision
	Candidate         kernel.CandidateCoin
	Side              string
	Trigger           float64
	Invalidation      float64
	CreatedAt         time.Time
	ExpiresAt         time.Time
	ReroutedFromGuard bool
	ReroutedBlockCode string
	ConditionalSource string
	LLMTriggerCode    string
	TriggerMode       string
	ReentryObserved   bool
	LastBarClose      int64
	Last5mBarClose    int64
	Last15mBarClose   int64
	ArmedAt           time.Time
}

func encodePendingEntry(p *hunterV7PendingEntry) (string, error) {
	var buf bytes.Buffer
	err := gob.NewEncoder(&buf).Encode(persistedPendingEntry{
		Decision: p.Decision, Candidate: p.Candidate, Side: p.Side, Trigger: p.Trigger,
		Invalidation: p.Invalidation, CreatedAt: p.CreatedAt, ExpiresAt: p.ExpiresAt,
		ReroutedFromGuard: p.ReroutedFromGuard, ReroutedBlockCode: p.ReroutedBlockCode,
		ConditionalSource: p.ConditionalSource, LLMTriggerCode: p.LLMTriggerCode, TriggerMode: p.TriggerMode,
		ReentryObserved: p.ReentryObserved, LastBarClose: p.LastBarClose,
		Last5mBarClose: p.Last5mBarClose, Last15mBarClose: p.Last15mBarClose,
		ArmedAt: p.ArmedAt,
	})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func decodePendingEntry(payload string) (*hunterV7PendingEntry, error) {
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, err
	}
	var pe persistedPendingEntry
	if err := gob.NewDecoder(bytes.NewReader(raw)).Decode(&pe); err != nil {
		return nil, err
	}
	return &hunterV7PendingEntry{
		Decision: pe.Decision, Candidate: pe.Candidate, Side: pe.Side, Trigger: pe.Trigger,
		Invalidation: pe.Invalidation, CreatedAt: pe.CreatedAt, ExpiresAt: pe.ExpiresAt,
		ReroutedFromGuard: pe.ReroutedFromGuard, ReroutedBlockCode: pe.ReroutedBlockCode,
		ConditionalSource: pe.ConditionalSource, LLMTriggerCode: pe.LLMTriggerCode, TriggerMode: pe.TriggerMode,
		ReentryObserved: pe.ReentryObserved, LastBarClose: pe.LastBarClose,
		Last5mBarClose: pe.Last5mBarClose, Last15mBarClose: pe.Last15mBarClose,
		ArmedAt: pe.ArmedAt,
	}, nil
}

// persistPendingEntry writes the pending_entry row. A store failure is
// logged; the entry stays armed in memory (previous behaviour).
func (at *AutoTrader) persistPendingEntry(p *hunterV7PendingEntry) {
	ds := at.lifecycleStore()
	if ds == nil || p == nil {
		return
	}
	payload, err := encodePendingEntry(p)
	if err != nil {
		logger.Errorf("  ⚠ [HUNTER V7 CONDITIONAL] %s %s pending entry not persisted (encode): %v", p.Decision.Symbol, p.Side, err)
		return
	}
	rec := &store.PositionLifecycle{
		TraderID: at.id, Symbol: p.Decision.Symbol, Side: p.Side, Status: store.LifecycleStatusPendingEntry,
		SignalID: p.Decision.SelectedHunterV7SignalID, IntentKey: p.Decision.HunterV7IntentKey,
		PlanEntryPrice: p.Trigger, PlanStopLoss: p.Decision.StopLoss, PlanTakeProfit: p.Decision.TakeProfit,
		PlanSizeUSD: p.Decision.PositionSizeUSD, Leverage: p.Decision.Leverage,
		PendingPayload: payload, ExpiresAt: p.ExpiresAt.UnixMilli(), CreatedAt: p.CreatedAt.UnixMilli(),
	}
	if p.ReroutedFromGuard {
		rec.EntrySource = store.LifecycleEntrySourceGuardConfirmReroute
		rec.Note = fmt.Sprintf("%s: %s", store.LifecycleEntrySourceGuardConfirmReroute, p.ReroutedBlockCode)
	} else if p.ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional {
		rec.EntrySource = p.ConditionalSource
		rec.Note = fmt.Sprintf("%s: %s", p.ConditionalSource, p.LLMTriggerCode)
	} else if p.ConditionalSource != "" {
		rec.EntrySource = p.ConditionalSource
		rec.Note = fmt.Sprintf("%s: %s", p.ConditionalSource, local.V7ConfirmPullbackRejection)
	}
	if err := ds.CreateLifecycle(rec); err != nil {
		logger.Errorf("  ⚠ [HUNTER V7 CONDITIONAL] %s %s pending entry not persisted: %v", p.Decision.Symbol, p.Side, err)
		return
	}
	p.LifecycleID = rec.ID
}

// updatePersistedPendingEntry writes back mutated in-flight pullback state
// (ReentryObserved, bar cursors, ArmedAt) to SQLite in the same cycle (F7).
func (at *AutoTrader) updatePersistedPendingEntry(p *hunterV7PendingEntry) {
	ds := at.lifecycleStore()
	if ds == nil || p == nil || p.LifecycleID == 0 {
		return
	}
	payload, err := encodePendingEntry(p)
	if err != nil {
		logger.Errorf("  ⚠ [HUNTER V7 CONDITIONAL] %s %s pending entry state not persisted (encode): %v", p.Decision.Symbol, p.Side, err)
		return
	}
	if err := ds.UpdateLifecycle(p.LifecycleID, map[string]interface{}{"pending_payload": payload}); err != nil {
		logger.Errorf("  ⚠ [HUNTER V7 CONDITIONAL] %s %s pending row %d payload not updated: %v", p.Decision.Symbol, p.Side, p.LifecycleID, err)
	}
}

// closePendingEntryRecord moves the pending_entry row to fired or cancelled.
func (at *AutoTrader) closePendingEntryRecord(p *hunterV7PendingEntry, status, note string) {
	ds := at.lifecycleStore()
	if ds == nil || p == nil || p.LifecycleID == 0 {
		return
	}
	if err := ds.UpdateLifecycle(p.LifecycleID, map[string]interface{}{"status": status, "note": note}); err != nil {
		logger.Errorf("  ⚠ [HUNTER V7 CONDITIONAL] %s %s pending row %d not updated: %v", p.Decision.Symbol, p.Side, p.LifecycleID, err)
	}
}

// fireTimeCandidate is the stored candidate refreshed from the latest
// snapshot: t0 refresh stamps are stripped so fire-time guards re-verify live
// freshness/confirmations instead of trusting registration-time evidence, and
// last price plus price/snapshot age are updated from the latest snapshot.
func (at *AutoTrader) fireTimeCandidate(p *hunterV7PendingEntry, now time.Time) kernel.CandidateCoin {
	c, _ := at.fireTimeCandidateWithPrice(p, now)
	return c
}

func (at *AutoTrader) fireTimeCandidateWithPrice(p *hunterV7PendingEntry, now time.Time) (kernel.CandidateCoin, float64) {
	c := p.Candidate
	if c.V7PriceContext != nil {
		pc := *c.V7PriceContext
		c.V7PriceContext = &pc
	}
	// U9b Finding 1: strip t0 refresh-confirmation stamps so the fire-time
	// execution guard re-runs collectHunterV7RefreshEvidence when required and
	// enforces signal freshness (>45s) / stale_data_risk at fire time.
	if len(c.V7ReasonCodes) > 0 {
		filtered := make([]string, 0, len(c.V7ReasonCodes))
		for _, code := range c.V7ReasonCodes {
			if code == "fresh_micro_confirmed" || code == "fresh_rest_confirmed" {
				continue
			}
			filtered = append(filtered, code)
		}
		c.V7ReasonCodes = filtered
	}
	// U9 P0-2 / U12 P1-3: for a close-through conditional entry awaiting a
	// single closed-bar trigger confirmation, the firing closed 1m bar through
	// p.Trigger satisfies ONLY that single closed-bar trigger code. Every other
	// guard check (freshness, snapshot budget, risk tags, HTF, breaker, drift,
	// RR, entry zone) still runs in full at fire time.
	settledCloseThroughCode := ""
	if p.ReroutedFromGuard && p.ReroutedBlockCode != "" {
		settledCloseThroughCode = p.ReroutedBlockCode
	} else if p.ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional &&
		p.TriggerMode == "" &&
		local.V7ConfirmIsClosedBarTrigger(p.LLMTriggerCode) {
		settledCloseThroughCode = p.LLMTriggerCode
	}
	if settledCloseThroughCode != "" && c.V7ConfirmSummary != nil {
		barClose := p.FiredBarClose
		if barClose <= 0 {
			barClose = p.Trigger
		}
		// U12b F1: settling a 5m_or_15m_close_* code requires verifying that
		// the firing bar close actually crossed the predicate's directional
		// zone edge (SHORT: barClose <= EntryZone.Lower; LONG: barClose >=
		// EntryZone.Upper). An interior trigger_price must never fabricate
		// closed-bar confirmation settlement.
		rawLower, rawUpper := c.V7EntryZone.Lower, c.V7EntryZone.Upper
		if rawLower > rawUpper {
			rawLower, rawUpper = rawUpper, rawLower
		}
		crossedEdge := false
		if rawLower > 0 && rawUpper > 0 && barClose > 0 {
			if p.Side == "short" {
				crossedEdge = barClose <= rawLower
			} else if p.Side == "long" {
				crossedEdge = barClose >= rawUpper
			}
		}
		if crossedEdge {
			s := c.V7ConfirmSummary.Clone()
			var closeUnix int64
			if p.FiredBarCloseTime > 0 {
				closeUnix = p.FiredBarCloseTime / 1000
			}
			ev := local.V7ConfirmBarEvidence{
				Code:             settledCloseThroughCode,
				Passed:           true,
				Timeframe:        "1m",
				DecidingTF:       "1m",
				BarCloseTimeUnix: closeUnix,
				BarClose:         barClose,
				ReferenceEdge:    p.Trigger,
				ClosedOnly:       true,
			}
			remaining := make([]local.V7ConfirmationCheck, 0, len(s.MissingReview))
			for _, chk := range s.MissingReview {
				if chk.Code != settledCloseThroughCode {
					remaining = append(remaining, chk)
				}
			}
			s.MissingReview = remaining
			for i := range s.ContextChecks {
				if s.ContextChecks[i].Code == settledCloseThroughCode {
					evCopy := ev
					s.ContextChecks[i].Passed = true
					s.ContextChecks[i].Actual = barClose
					s.ContextChecks[i].Threshold = p.Trigger
					s.ContextChecks[i].Evidence = &evCopy
				}
			}
			s.PassedReview = s.PassedHard && len(s.MissingHard) == 0 && len(s.MissingReview) == 0
			s.UpsertBarEvidence(ev)
			c.V7ConfirmSummary = s
		}
	}
	sym := at.latestSymbolSnapshot(p.Decision.Symbol)
	firePrice := 0.0
	if sym == nil {
		at.applyMissingFireSnapshotAge(&c, p, now)
		if p.FiredBarClose > 0 {
			firePrice = p.FiredBarClose
		}
	} else {
		firePrice = sym.Price
		if sym.Price > 0 {
			if c.V7PriceContext == nil {
				c.V7PriceContext = &local.V7PriceContext{}
			}
			c.V7PriceContext.Last = sym.Price
		} else if p.FiredBarClose > 0 {
			firePrice = p.FiredBarClose
		}
		if !sym.Timestamp.IsZero() {
			age := now.Sub(sym.Timestamp).Milliseconds()
			if age < 0 {
				age = 0
			}
			c.V7DataFreshness.PriceAgeMs = age
			c.V7DataFreshness.SnapshotAgeMs = age
		} else {
			at.applyMissingFireSnapshotAge(&c, p, now)
		}
	}

	// U12 P1-3: for a close-through LLM-trigger entry awaiting entry-zone
	// entry (live_price_in_entry_zone), settle live_price_in_entry_zone ONLY
	// if firePrice is genuinely inside the candidate's effective entry zone.
	if p.ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional &&
		p.TriggerMode == "" &&
		p.LLMTriggerCode == "live_price_in_entry_zone" &&
		c.V7ConfirmSummary != nil &&
		kernel.HunterV7CandidateInsideEntryZone(c, firePrice) {
		s := c.V7ConfirmSummary.Clone()
		remaining := make([]local.V7ConfirmationCheck, 0, len(s.MissingReview))
		for _, chk := range s.MissingReview {
			if chk.Code != "live_price_in_entry_zone" {
				remaining = append(remaining, chk)
			}
		}
		s.MissingReview = remaining
		for i := range s.ContextChecks {
			if s.ContextChecks[i].Code == "live_price_in_entry_zone" {
				s.ContextChecks[i].Passed = true
				s.ContextChecks[i].Actual = firePrice
			}
		}
		s.PassedReview = s.PassedHard && len(s.MissingHard) == 0 && len(s.MissingReview) == 0
		c.V7ConfirmSummary = s
	}

	// U11 / P1-1: for a ladder rebound pullback conditional entry, firing on
	// closed-bar zone re-entry + rejection settles the rebound_pending
	// confirmation gap with the firing bar's evidence while forcing live
	// entry-zone verification (V7ConditionalEntry=false) and full guard checks
	// against firePrice.
	if p.TriggerMode == store.V7ConditionalModePullbackRejection {
		c.V7ConditionalEntry = false
		// U12b F7: propagate U12 pullback source onto the fire-time candidate
		// so validateHunterV7EntryZone enforces the ORIGINAL [Lower, Upper]
		// entry zone on BOTH snapshot firePrice and live orderbook finalPrice
		// inside refreshHunterV7OpenPreflight (matching U11's pullback check).
		if p.ConditionalSource == store.LifecycleEntrySourceLLMTriggerConditional {
			c.V7ConditionalSource = store.LifecycleEntrySourceLLMTriggerConditional
		}
		if c.V7ConfirmSummary != nil {
			s := c.V7ConfirmSummary.Clone()
			barClose := p.FiredBarClose
			if barClose <= 0 {
				barClose = p.Trigger
			}
			var closeUnix int64
			if p.FiredBarCloseTime > 0 {
				closeUnix = p.FiredBarCloseTime / 1000
			}
			decidingTF := p.FiredBarTF
			if decidingTF == "" {
				decidingTF = "5m"
			}
			ev := local.V7ConfirmBarEvidence{
				Code:             local.V7ConfirmPullbackRejection,
				Passed:           true,
				Timeframe:        "5m|15m",
				DecidingTF:       decidingTF,
				BarCloseTimeUnix: closeUnix,
				BarClose:         barClose,
				ReferenceEdge:    p.Trigger,
				ClosedOnly:       true,
			}
			if p.FiredBarEvidence != nil {
				ev = *p.FiredBarEvidence
				ev.Passed = true
			}
			s.UpsertBarEvidence(ev)

			// U12b F4: use the single shared hunterV7PullbackModeConfirmCode
			// helper so registration (llmTriggerDefersConfirm) and fire-time
			// settlement agree identically.
			settledByPullback := func(code string) bool {
				if code == "live_price_in_entry_zone" {
					return hunterV7PriceInsideOriginalEntryZone(c.V7EntryZone, firePrice)
				}
				return hunterV7PullbackModeConfirmCode(p.Side, code)
			}
			remaining := make([]local.V7ConfirmationCheck, 0, len(s.MissingReview))
			for _, chk := range s.MissingReview {
				if settledByPullback(chk.Code) {
					continue
				}
				remaining = append(remaining, chk)
			}
			s.MissingReview = remaining
			for i := range s.ContextChecks {
				if !s.ContextChecks[i].Passed && settledByPullback(s.ContextChecks[i].Code) {
					evCopy := ev
					s.ContextChecks[i].Passed = true
					s.ContextChecks[i].Actual = barClose
					s.ContextChecks[i].Threshold = p.Trigger
					s.ContextChecks[i].Evidence = &evCopy
				}
			}
			s.PassedReview = s.PassedHard && len(s.MissingHard) == 0 && len(s.MissingReview) == 0
			c.V7ConfirmSummary = s
		}
	}
	return c, firePrice
}

// applyMissingFireSnapshotAge ensures that when no fire-time snapshot
// timestamp is available, a t0 PriceAgeMs == 0 (e.g. zeroed by registration-time
// refresh evidence) is never treated as evidence of fire-time freshness. It
// computes t0's stored age plus elapsed time since registration and floors it
// above the guard's freshness limits so high-velocity / budgeted guards fail
// closed unless live fire-time evidence is obtained.
func (at *AutoTrader) applyMissingFireSnapshotAge(c *kernel.CandidateCoin, p *hunterV7PendingEntry, now time.Time) {
	baseAge := c.V7DataFreshness.PriceAgeMs
	if c.V7DataFreshness.SnapshotAgeMs > baseAge {
		baseAge = c.V7DataFreshness.SnapshotAgeMs
	}
	var elapsed int64
	if !p.CreatedAt.IsZero() && now.After(p.CreatedAt) {
		elapsed = now.Sub(p.CreatedAt).Milliseconds()
	}
	age := baseAge + elapsed
	const signalFreshnessLimitMs int64 = 45_000
	minStale := signalFreshnessLimitMs + 1
	if c.V7DataFreshness.StaleThresholdMs >= minStale {
		minStale = c.V7DataFreshness.StaleThresholdMs + 1
	}
	if budget := at.dataTimingConfig().FreshnessBudgetSeconds[c.V7SignalClass]; budget > 0 {
		if budgetMs := int64(budget*1000) + 1; budgetMs > minStale {
			minStale = budgetMs
		}
	}
	if age < minStale {
		age = minStale
	}
	c.V7DataFreshness.PriceAgeMs = age
	c.V7DataFreshness.SnapshotAgeMs = age
}

func (at *AutoTrader) latestSymbolSnapshot(symbol string) *datafetch.SymbolSnapshot {
	if at.conditional.latest != nil {
		return at.conditional.latest(symbol)
	}
	se := at.snapshotEngine
	if se == nil && at.strategyEngine != nil {
		se = at.strategyEngine.GetSnapshotEngine()
	}
	if se == nil {
		return nil
	}
	snap := se.GetSnapshot()
	if snap == nil || snap.Symbols == nil {
		return nil
	}
	return snap.Symbols[symbol]
}

// restorePendingConditionalEntries re-arms the persisted pending entries
// after a restart, or cancels them visibly (log, row status and a decision
// record): expired, conditional entry disabled, unreadable payload, or a
// position already open on the side.
func (at *AutoTrader) restorePendingConditionalEntries(now time.Time) {
	// U11c N2: always sync owner-scoped detail pins to the actually re-armed set
	// on every return path (including len(rows) == 0 and every-row-cancelled),
	// holding at.conditional.mu across snapshot + sync.
	defer func() {
		at.conditional.mu.Lock()
		at.syncPendingDetailPinsLocked()
		at.conditional.mu.Unlock()
	}()
	ds := at.lifecycleStore()
	if ds == nil {
		return
	}
	rows, err := ds.ListLifecycles(at.id, store.LifecycleStatusPendingEntry)
	if err != nil {
		logger.Errorf("  ⚠ [HUNTER V7 CONDITIONAL] restore: cannot list pending entries: %v", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	var positions []map[string]interface{}
	if at.trader != nil {
		positions, _ = at.freshPositions()
	}
	for i := range rows {
		row := rows[i]
		cancel := func(reason string) {
			line := fmt.Sprintf("✖ %s %s pending conditional entry cancelled at restart: %s", row.Symbol, row.Side, reason)
			logger.Warnf("  [HUNTER V7 CONDITIONAL] %s", line)
			_ = ds.UpdateLifecycle(row.ID, map[string]interface{}{"status": store.LifecycleStatusEntryCancelled, "note": "restart: " + reason})
			record := &store.DecisionRecord{ExecutionLog: []string{line}, Success: false}
			if err := at.saveDecision(record); err != nil {
				logger.Warnf("⚠ Failed to save conditional cancel record: %v", err)
			}
		}
		p, err := decodePendingEntry(row.PendingPayload)
		if err != nil {
			cancel("stored entry unreadable: " + err.Error())
			continue
		}
		p.LifecycleID = row.ID
		switch {
		case !now.Before(p.ExpiresAt):
			cancel("expired while the trader was stopped")
			continue
		case !at.conditionalEntryEnabled():
			cancel("conditional entry is disabled")
			continue
		}
		if _, open := findPosition(positions, p.Decision.Symbol, p.Side); open {
			cancel("a position is already open on this side")
			continue
		}
		key := pendingEntryKey(p.Decision.Symbol, p.Side)
		at.conditional.mu.Lock()
		if at.conditional.pending == nil {
			at.conditional.pending = map[string]*hunterV7PendingEntry{}
		}
		if _, dup := at.conditional.pending[key]; dup {
			at.conditional.mu.Unlock()
			cancel("a newer pending entry exists for this side")
			continue
		}
		// F7: restore persisted ArmedAt for pullback entries so pre-restart
		// re-entry evidence survives; legacy entries without persisted ArmedAt
		// keep the AUD-C6 restart re-arm timestamp (now).
		if p.ArmedAt.IsZero() {
			p.ArmedAt = now
		}
		at.conditional.pending[key] = p
		at.conditional.mu.Unlock()
		logger.Infof("  ⏳ [HUNTER V7 CONDITIONAL] %s %s pending entry re-armed after restart (trigger %.8f, invalidation %.8f, expires %s)",
			p.Decision.Symbol, p.Side, p.Trigger, p.Invalidation, p.ExpiresAt.Format(time.RFC3339))
	}
}
