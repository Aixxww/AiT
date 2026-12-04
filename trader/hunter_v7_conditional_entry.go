package trader

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Aixxww/AiT/datafetch"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

var errConditionalEntryDisabled = errors.New("conditional_entry_disabled")

// U9: TRIGGER-class conditional entry, option A (owner decision): a backend
// check on every completed 1-minute candle. See store.V7ConditionalEntryConfig.
//
// Lifecycle of a pending entry:
//   - registered when an approved open targets a conditional candidate
//     (kernel V7ConditionalEntry, hydrated as Decision.HunterV7ConditionalEntry).
//     It is validated against the trigger price as the entry (price drift,
//     stop/take-profit sides, stop distance, RR) and never sent to the
//     exchange at that point;
//   - on each completed 1m candle that closed after registration, a touch of
//     the invalidation price cancels it (checked first, stop-first
//     convention), else a close through the trigger fires it;
//   - it expires after MaxPendingMinutes.
//
// Firing removes the entry before anything is sent, so it executes at most
// once. The open goes through the normal open path (executeOpen*WithRecord:
// all risk checks, the live preflight, F04, the mandatory stop of F03) with
// the intent key of the approving cycle, so the F04 client order id is the
// same for any retry of that intent. #92 / AUD-C6: pending entries are
// persisted in the position lifecycle record; a restart re-arms them or
// cancels them visibly, and the execution guard is re-run at fire time on
// the latest snapshot.

type hunterV7PendingEntry struct {
	Decision     kernel.Decision
	Candidate    kernel.CandidateCoin
	Side         string
	Trigger      float64
	Invalidation float64
	CreatedAt    time.Time
	ExpiresAt    time.Time
	LastBarClose int64 // close time (ms) of the last candle processed
	// #92 / AUD-C6
	LifecycleID uint      // persisted pending_entry row (0 = not persisted)
	ArmedAt     time.Time // re-arm time after a restart: earlier candles can cancel, never fire
	// U9 P0-2: provenance when registered via confirmation-only guard-veto reroute.
	ReroutedFromGuard bool
	ReroutedBlockCode string
	// U11 P1-1 / U12 P1-3: provenance & closed-bar pullback state for ladder
	// rebound pullback and LLM-trigger conditional entries.
	ConditionalSource string // e.g. store.LifecycleEntrySourceLadderReboundPullback or store.LifecycleEntrySourceLLMTriggerConditional
	LLMTriggerCode    string // U12 P1-3: awaited confirmation/zone code from decision.Trigger.RequiredClose
	TriggerMode       string // "" = 1m close-through; store.V7ConditionalModePullbackRejection = re-entry + closed-bar rejection
	ReentryObserved   bool   // true once a post-registration closed bar re-entered [Lower, Upper]
	Last5mBarClose    int64  // close time (ms) of the last 5m candle processed
	Last15mBarClose   int64  // close time (ms) of the last 15m candle processed
	// Fire-time closed bar evidence (in-memory only, populated when triggered).
	FiredBarClose     float64
	FiredBarCloseTime int64
	FiredBarTF        string
	FiredBarEvidence  *local.V7ConfirmBarEvidence
}

func pendingEntryKey(symbol, side string) string { return strings.ToUpper(symbol) + "|" + side }

type hunterV7ConditionalState struct {
	mu      sync.Mutex
	pending map[string]*hunterV7PendingEntry
	// entryMu serializes conditional executions with the main loop's
	// execution phase (opens, the decision record and its cycle number).
	entryMu sync.Mutex
	// test hooks
	bars     func(symbol string) []datafetch.Kline
	barsByTF func(symbol, tf string) []datafetch.Kline     // optional multi-TF bars hook (U11 pullback rejection)
	latest   func(symbol string) *datafetch.SymbolSnapshot // fire-time snapshot (AUD-C6)
	execute  func(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction) error
	pinHook  func(owner string, symbols []string) // optional test hook for F9 detail pinning
}

func (at *AutoTrader) pendingSymbolListLocked() []string {
	if len(at.conditional.pending) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(at.conditional.pending))
	syms := make([]string, 0, len(at.conditional.pending))
	for _, p := range at.conditional.pending {
		if p == nil {
			continue
		}
		sym := strings.ToUpper(strings.TrimSpace(p.Decision.Symbol))
		if sym == "" {
			continue
		}
		if _, dup := seen[sym]; dup {
			continue
		}
		seen[sym] = struct{}{}
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	return syms
}

// syncPendingDetailPins pins all currently pending conditional-entry symbols
// into the SnapshotEngine detail set so 5m/15m klines keep flowing for the
// full pending window regardless of TopNForDetail ranking (U11 F9).
func (at *AutoTrader) syncPendingDetailPins(symbols []string) {
	owner := "conditional:" + at.id
	if at.conditional.pinHook != nil {
		at.conditional.pinHook(owner, symbols)
		return
	}
	if se := at.GetSnapshotEngine(); se != nil {
		se.SetPinnedDetailSymbols(owner, symbols)
	}
}

// syncPendingDetailPinsLocked atomically snapshots at.conditional.pending and
// updates this trader's owner-scoped detail-set pins while holding
// at.conditional.mu so concurrent registrations and monitor expiries cannot
// overwrite pins out of order (U11c N2).
func (at *AutoTrader) syncPendingDetailPinsLocked() {
	at.syncPendingDetailPins(at.pendingSymbolListLocked())
}

// clearPendingDetailPins unpins this trader's owner-scoped detail symbols on
// the shared DataCollector under at.conditional.mu (U11c N2).
func (at *AutoTrader) clearPendingDetailPins() {
	at.conditional.mu.Lock()
	defer at.conditional.mu.Unlock()
	at.syncPendingDetailPins(nil)
}

func (at *AutoTrader) conditionalEntryConfig() store.V7ConditionalEntryConfig {
	if at == nil || at.config.StrategyConfig == nil || at.config.StrategyConfig.CoinSource.Hunter == nil {
		return store.EffectiveV7ConditionalEntry(nil)
	}
	return store.EffectiveV7ConditionalEntry(at.config.StrategyConfig.CoinSource.Hunter.V7ConditionalEntry)
}

func (at *AutoTrader) conditionalEntryEnabled() bool {
	return at.isHunterV7Strategy() && at.conditionalEntryConfig().Enabled
}

// pendingConditionalEntries returns a snapshot of the pending entries.
func (at *AutoTrader) pendingConditionalEntries() []hunterV7PendingEntry {
	at.conditional.mu.Lock()
	defer at.conditional.mu.Unlock()
	out := make([]hunterV7PendingEntry, 0, len(at.conditional.pending))
	for _, p := range at.conditional.pending {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

type hunterV7ConditionalRegisterOptions struct {
	ReroutedFromGuard     bool
	ReroutedBlockCode     string
	LLMTriggerConditional bool
	LLMTriggerCode        string
	TriggerModeOverride   string
	TriggerOverride       float64
	InvalidationOverride  float64
	ExpiresInBars         int
}

// hunterV7RerouteTriggerPrice resolves the trigger price for a P0-2 guard-veto
// reroute. It anchors strictly to the closed-bar confirmation predicate's own
// edge (EntryZone.Lower for SHORT, EntryZone.Upper for LONG), requiring a valid
// V7EntryZone. If an explicit trigger disagrees on the loose/inverted side
// (SHORT: trig > edge; LONG: trig < edge — e.g. trend_pullback_*), the setup is
// ineligible and returns 0 so a pending entry can never settle a predicate at a
// threshold the predicate itself does not evaluate. When an explicit trigger
// equals or is stricter than the edge, registration still anchors to the edge
// itself so firing settles the exact predicate that blocked.
func hunterV7RerouteTriggerPrice(candidate *kernel.CandidateCoin, decision *kernel.Decision, side string) float64 {
	if candidate == nil {
		return 0
	}
	z := candidate.V7EntryZone
	if !(z.Lower > 0 && z.Upper >= z.Lower) {
		return 0
	}
	var edge float64
	switch side {
	case "short":
		edge = z.Lower
	case "long":
		edge = z.Upper
	default:
		return 0
	}
	explicitAllowed := func(trig float64) bool {
		if trig <= 0 {
			return true
		}
		if side == "short" {
			return trig <= edge
		}
		return trig >= edge
	}
	if decision != nil && !explicitAllowed(decision.HunterV7TriggerPrice) {
		return 0
	}
	if !explicitAllowed(candidate.V7TriggerPrice) {
		return 0
	}
	return edge
}

// hunterV7TighterInvalidation applies the U9b rule: invalidation is the tighter
// of candidate geometry invalidation and LLM decision.StopLoss relative to
// trigger (SHORT: min; LONG: max), failing closed if either lies on the wrong
// side of trigger or both are unset.
func hunterV7TighterInvalidation(side string, trigger, geomInval, decisionSL float64) (float64, bool) {
	if !(trigger > 0) {
		return 0, false
	}
	inval := geomInval
	hasSL := decisionSL > 0
	if inval <= 0 {
		if hasSL {
			inval = decisionSL
		} else {
			return 0, false
		}
	}
	switch side {
	case "long":
		if !(inval < trigger) {
			return 0, false
		}
		if hasSL {
			if !(decisionSL < trigger) {
				return 0, false
			}
			if decisionSL > inval {
				inval = decisionSL
			}
		}
	case "short":
		if !(inval > trigger) {
			return 0, false
		}
		if hasSL {
			if !(decisionSL > trigger) {
				return 0, false
			}
			if decisionSL < inval {
				inval = decisionSL
			}
		}
	default:
		return 0, false
	}
	return inval, true
}

// hunterV7RerouteGeometry validates that the candidate/decision carries both a
// valid predicate-edge trigger price and valid directional invalidation/stop
// geometry relative to that trigger before attempting a P0-2 reroute. When
// decision.StopLoss > 0 is tighter than the candidate/decision invalidation,
// the tighter stop is used as the pending invalidation (SHORT: min; LONG: max).
func hunterV7RerouteGeometry(candidate *kernel.CandidateCoin, decision *kernel.Decision, side string) (trigger, inval float64, ok bool) {
	trigger = hunterV7RerouteTriggerPrice(candidate, decision, side)
	if !(trigger > 0) {
		return 0, 0, false
	}
	var geomInval, decisionSL float64
	if decision != nil && decision.HunterV7InvalidationPrice > 0 {
		geomInval = decision.HunterV7InvalidationPrice
	} else if candidate != nil && candidate.V7Invalidation.Price > 0 {
		geomInval = candidate.V7Invalidation.Price
	}
	if decision != nil && decision.StopLoss > 0 {
		decisionSL = decision.StopLoss
	}
	inval, ok = hunterV7TighterInvalidation(side, trigger, geomInval, decisionSL)
	if !ok {
		return 0, 0, false
	}
	return trigger, inval, true
}

// rerouteHunterV7ConfirmationVeto (U9 P0-2) routes an eligible approval whose
// SOLE execution-guard blocker is a closed-bar trigger confirmation through the
// daily-loss breaker check and into U9 conditional entry registration.
// Class-agnostic (keyed on block reason, not on strategy classes); remains
// fail-closed when v7_conditional_entry.enabled is false or breaker is armed.
func (at *AutoTrader) rerouteHunterV7ConfirmationVeto(ctx *kernel.Context, decision *kernel.Decision, side, blockCode string, trigger, inval float64, record *store.DecisionAction, now time.Time) error {
	// F08 / U3: breaker semantics cover rerouted registration identically to
	// direct opens and scan-time conditional registrations.
	if err := at.enforceDailyLossBreaker(decision.Symbol, decision.Action); err != nil {
		return err
	}
	return at.registerHunterV7ConditionalEntryWithOptions(ctx, decision, side, record, now, hunterV7ConditionalRegisterOptions{
		ReroutedFromGuard:    true,
		ReroutedBlockCode:    blockCode,
		TriggerOverride:      trigger,
		InvalidationOverride: inval,
	})
}

// registerHunterV7ConditionalEntry keeps an approved open as a pending
// entry instead of sending it (see the file comment).
func (at *AutoTrader) registerHunterV7ConditionalEntry(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction, now time.Time) error {
	return at.registerHunterV7ConditionalEntryWithOptions(ctx, decision, side, record, now, hunterV7ConditionalRegisterOptions{})
}

func (at *AutoTrader) registerHunterV7ConditionalEntryWithOptions(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction, now time.Time, opts hunterV7ConditionalRegisterOptions) error {
	if !opts.ReroutedFromGuard && !at.conditionalEntryEnabled() {
		// Fail closed: a conditional candidate must never be entered at market.
		// U13: when the candidate is marked counter-trend, surface the distinct
		// counter_trend_market_open_forbidden veto reason and verdict record.
		if cand := hunterV7CandidateForDecision(ctx, decision); cand != nil {
			if isCT, _ := kernel.HunterV7CandidateCounterTrend(*cand); isCT {
				if record != nil {
					record.BlockedReasonCode = store.V7BlockedReasonCounterTrendMarketOpenForbidden
				}
				at.recordV7RegimeVeto(ctx, cand, decision, store.V7RegimeVetoStageExecutionGuard, now)
				return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked (%s): counter-trend candidate (%s) cannot open at market and conditional entry is disabled (%w)",
					decision.Symbol, decision.Action, store.V7BlockedReasonCounterTrendMarketOpenForbidden, store.V7RiskTagRegimeAgainstDirection, errConditionalEntryDisabled)
			}
		}
		return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: candidate is conditional on its trigger but conditional entry is disabled (%w)",
			decision.Symbol, decision.Action, errConditionalEntryDisabled)
	}
	candidate := hunterV7CandidateForDecision(ctx, decision)
	// U57: a contract-v3 synthesized decision declares its own
	// conditional entry (decision.HunterV7ConditionalEntry, set from
	// the verdict's entry_mode) and carries the trigger computed
	// from the finalized candidate. The candidate's
	// V7ConditionalEntry stamp is an assembly-time T2 marker that
	// verdict candidates never receive, so keying admittance on it
	// alone dead-locked every v3 conditional open with
	// conditional_contract_mismatch (first seen: SPACEUSDT, cycle
	// 315 of shadow window-1 — the window's only open attempt).
	// A verdict-carrying decision is admitted on LLM-trigger terms.
	llmDeclared := opts.LLMTriggerConditional || (decision.HunterV7Verdict != "" && decision.HunterV7ConditionalEntry)
	trigger := decision.HunterV7TriggerPrice
	if (opts.ReroutedFromGuard || llmDeclared) && opts.TriggerOverride > 0 {
		trigger = opts.TriggerOverride
	}
	if candidate == nil || (!opts.ReroutedFromGuard && !llmDeclared && !candidate.V7ConditionalEntry) || trigger <= 0 {
		return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: no conditional candidate with a trigger price (conditional_contract_mismatch)",
			decision.Symbol, decision.Action)
	}
	// U15 Spec #1: re-verify live market price against tighter invalidation
	// before registering any conditional entry (#162, U9 reroute, U11 pullback,
	// U12 LLM-trigger). If live price has already invalidated the shape, refuse
	// registration fail-closed with live_price_timing_invalidated.
	if code, liveErr := at.validateHunterV7DecisionLivePriceTiming(ctx, candidate, decision, side, true); liveErr != nil {
		if record != nil && code != "" {
			record.BlockedReasonCode = code
		}
		return liveErr
	}
	storedDecision := *decision
	storedDecision.HunterV7TriggerPrice = trigger
	if err := at.validateOpenDecision(&storedDecision, trigger, side); err != nil {
		return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s rejected at the trigger %.8f: %w", decision.Symbol, decision.Action, trigger, err)
	}
	if opts.ReroutedFromGuard && !at.conditionalEntryEnabled() {
		// Fail closed on the reroute path after validating the open contract at
		// trigger so infeasible approvals record reroute_conditional_entry_failed
		// rather than inflating reroute_conditional_entry_disabled telemetry.
		return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: candidate is conditional on its trigger but conditional entry is disabled (%w)",
			decision.Symbol, decision.Action, errConditionalEntryDisabled)
	}
	if at.trader == nil {
		return fmt.Errorf("failed to get positions: trader unavailable")
	}
	positions, err := at.trader.GetPositions()
	if err != nil {
		return fmt.Errorf("failed to get positions: %w", err)
	}
	for _, pos := range positions {
		if pos["symbol"] == decision.Symbol && pos["side"] == side {
			return fmt.Errorf("❌ %s already has %s position, close it first", decision.Symbol, side)
		}
	}
	// U11 F10 / U11c N1: fetch account balance and apply the exact same Stage-C
	// reductions and exchange leverage cap that the market open path applies
	// before enforceMaxMarginUsage, before acquiring conditional.mu. Fail closed
	// when MaxMarginUsage > 0 and balance cannot be fetched.
	var balance map[string]interface{}
	marginGateEnabled := at.config.StrategyConfig != nil && at.resolved().MaxMarginUsage > 0
	if marginGateEnabled {
		balance, err = at.trader.GetBalance()
		if err != nil {
			return fmt.Errorf("❌ [RISK CONTROL] %s: failed to fetch account balance for pending margin check: %w",
				marginUsageDataUnavailableCode, err)
		}
	} else if b, bErr := at.trader.GetBalance(); bErr == nil {
		balance = b
	}
	if err := at.applyConditionalRegistrationEffectiveSizing(candidate, &storedDecision, balance, trigger, side); err != nil {
		return err
	}
	key := pendingEntryKey(decision.Symbol, side)
	at.conditional.mu.Lock()
	defer at.conditional.mu.Unlock()
	if at.conditional.pending == nil {
		at.conditional.pending = map[string]*hunterV7PendingEntry{}
	}
	if _, ok := at.conditional.pending[key]; ok {
		return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: a pending entry already exists (conditional_pending_exists)", decision.Symbol, side)
	}
	if err := at.enforceMaxPositions(at.effectivePositionCount(len(positions)) + len(at.conditional.pending)); err != nil {
		return err
	}
	if err := at.enforceConditionalRegistrationMarginUsage(balance, at.pendingConditionalInitialMarginLocked(), storedDecision.PositionSizeUSD, storedDecision.Leverage); err != nil {
		return err
	}
	isLadderPullback := !opts.ReroutedFromGuard && !llmDeclared &&
		(candidate.V7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback ||
			decision.HunterV7ConditionalSource == store.LifecycleEntrySourceLadderReboundPullback)

	inval := decision.HunterV7InvalidationPrice
	if (opts.ReroutedFromGuard || llmDeclared) && opts.InvalidationOverride > 0 {
		inval = opts.InvalidationOverride
	} else if isLadderPullback {
		geomInval := inval
		if geomInval <= 0 && candidate.V7Invalidation.Price > 0 {
			geomInval = candidate.V7Invalidation.Price
		}
		tighter, ok := hunterV7TighterInvalidation(side, trigger, geomInval, decision.StopLoss)
		if !ok {
			return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: invalid pullback invalidation/stop geometry relative to trigger %.8f (conditional_contract_mismatch)",
				decision.Symbol, decision.Action, trigger)
		}
		inval = tighter
	} else if inval <= 0 && opts.InvalidationOverride > 0 {
		inval = opts.InvalidationOverride
	}
	if inval <= 0 {
		inval = decision.StopLoss
	}
	if opts.ReroutedFromGuard || llmDeclared || isLadderPullback || storedDecision.HunterV7InvalidationPrice <= 0 {
		storedDecision.HunterV7InvalidationPrice = inval
	}
	storedDecision.HunterV7IntentKey = at.openIntentKey(decision, side) + "|conditional"
	maxPendingDur := time.Duration(at.conditionalEntryConfig().MaxPendingMinutes * float64(time.Minute))
	// U49: class windows cap the pending lifetime (IMPULSE 75m /
	// TRIGGER 30m). Shadow logs the would-be cap; enforce applies.
	if w := local.RouterV2ClassWindowMinutes(local.V7SetupType(candidate.V7SetupType)); w > 0 {
		switch at.routerV2Mode() {
		case local.RouterV2ModeEnforce:
			if d := time.Duration(w) * time.Minute; d < maxPendingDur {
				maxPendingDur = d
			}
		case local.RouterV2ModeShadow:
			logger.Infof("  🧪 [U49-SHADOW] %s %s conditional window would cap at %dm (config %.0fm)",
				decision.Symbol, side, w, maxPendingDur.Minutes())
		}
	}
	if opts.LLMTriggerConditional && opts.ExpiresInBars > 0 {
		// U12b F8c: reject absurd / int64-overflowing expires_in_bars fail-closed
		// before multiplying by bar duration.
		maxBarsBeforeOverflow := int(math.MaxInt64 / int64(llmTriggerBaseBarDuration))
		if opts.ExpiresInBars > maxLLMTriggerExpiresInBars || opts.ExpiresInBars > maxBarsBeforeOverflow {
			return fmt.Errorf("❌ [HUNTER V7 CONDITIONAL] %s %s blocked: trigger.expires_in_bars %d exceeds maximum allowed %d",
				decision.Symbol, decision.Action, opts.ExpiresInBars, maxLLMTriggerExpiresInBars)
		}
		if barDur := time.Duration(opts.ExpiresInBars) * llmTriggerBaseBarDuration; barDur > 0 && barDur < maxPendingDur {
			maxPendingDur = barDur
		}
	}
	p := &hunterV7PendingEntry{
		Decision:          storedDecision,
		Candidate:         *candidate,
		Side:              side,
		Trigger:           trigger,
		Invalidation:      inval,
		CreatedAt:         now,
		ExpiresAt:         now.Add(maxPendingDur),
		ReroutedFromGuard: opts.ReroutedFromGuard,
		ReroutedBlockCode: opts.ReroutedBlockCode,
	}
	if isLadderPullback {
		p.ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
		p.TriggerMode = store.V7ConditionalModePullbackRejection
		p.ArmedAt = now
	} else if opts.LLMTriggerConditional {
		p.ConditionalSource = store.LifecycleEntrySourceLLMTriggerConditional
		p.LLMTriggerCode = opts.LLMTriggerCode
		p.TriggerMode = opts.TriggerModeOverride
		if p.TriggerMode == store.V7ConditionalModePullbackRejection {
			p.ArmedAt = now
		}
	}
	at.persistPendingEntry(p) // AUD-C6
	at.conditional.pending[key] = p
	at.syncPendingDetailPinsLocked()
	if record != nil {
		record.ConditionalPending = true
		record.Price = trigger
		if storedDecision.Leverage > 0 {
			record.Leverage = storedDecision.Leverage
		}
		if isLadderPullback {
			record.BlockedReasonCode = store.V7BlockedReasonLadderReboundConditional
			record.ConditionalRerouteSource = store.LifecycleEntrySourceLadderReboundPullback
		} else if opts.LLMTriggerConditional {
			record.BlockedReasonCode = store.V7BlockedReasonLLMTriggerConditional
			record.ConditionalRerouteSource = store.LifecycleEntrySourceLLMTriggerConditional
		}
	}
	if opts.ReroutedFromGuard {
		if ctf, ok := hunterV7ConfirmTF(opts.ReroutedBlockCode); ok {
			logger.Infof("  ⏳ [HUNTER V7 CONDITIONAL] %s %s pending (rerouted_conditional_entry blocker=%s): enters on a closed %s close through %.8f, cancelled at %.8f, expires %s",
				decision.Symbol, side, opts.ReroutedBlockCode, ctf, trigger, inval, p.ExpiresAt.Format(time.RFC3339))
		} else {
			logger.Infof("  ⏳ [HUNTER V7 CONDITIONAL] %s %s pending (rerouted_conditional_entry blocker=%s): enters on a 1m close through %.8f, cancelled at %.8f, expires %s",
				decision.Symbol, side, opts.ReroutedBlockCode, trigger, inval, p.ExpiresAt.Format(time.RFC3339))
		}
	} else if isLadderPullback {
		logger.Infof("  ⏳ [HUNTER V7 CONDITIONAL] %s %s pending (%s): enters after zone re-entry through %.8f + closed 5m/15m rejection, cancelled at %.8f, expires %s",
			decision.Symbol, side, store.LifecycleEntrySourceLadderReboundPullback, trigger, inval, p.ExpiresAt.Format(time.RFC3339))
	} else if opts.LLMTriggerConditional {
		logger.Infof("  ⏳ [HUNTER V7 CONDITIONAL] %s %s pending (%s required_close=%s mode=%s): trigger %.8f, cancelled at %.8f, expires %s",
			decision.Symbol, side, store.LifecycleEntrySourceLLMTriggerConditional, opts.LLMTriggerCode, p.TriggerMode, trigger, inval, p.ExpiresAt.Format(time.RFC3339))
	} else {
		logger.Infof("  ⏳ [HUNTER V7 CONDITIONAL] %s %s pending: enters on a 1m close through %.8f, cancelled at %.8f, expires %s",
			decision.Symbol, side, trigger, inval, p.ExpiresAt.Format(time.RFC3339))
	}
	return nil
}

func (at *AutoTrader) conditionalBars(symbol string) []datafetch.Kline {
	return at.conditionalBarsTF(symbol, "1m")
}

func (at *AutoTrader) conditionalBarsTF(symbol, tf string) []datafetch.Kline {
	if at.conditional.barsByTF != nil {
		return at.conditional.barsByTF(symbol, tf)
	}
	if tf == "1m" && at.conditional.bars != nil {
		return at.conditional.bars(symbol)
	}
	se := at.snapshotEngine
	if se == nil && at.strategyEngine != nil {
		se = at.strategyEngine.GetSnapshotEngine()
	}
	if se == nil {
		return nil
	}
	snap := se.GetSnapshot()
	if snap == nil || snap.Symbols == nil || snap.Symbols[symbol] == nil {
		return nil
	}
	return snap.Symbols[symbol].Klines[tf]
}

// checkHunterV7ConditionalEntries processes completed candles of every pending
// entry and fires, cancels or expires it. Standard entries check 1m close
// through trigger; U11 pullback entries require BOTH zone re-entry and closed
// 5m/15m rejection confirmation evaluated via U5 shared helpers.
func (at *AutoTrader) checkHunterV7ConditionalEntries(now time.Time) {
	nowMs := now.UnixMilli()
	var fire []hunterV7PendingEntry
	pinsDirty := false
	at.conditional.mu.Lock()
	keys := make([]string, 0, len(at.conditional.pending))
	for k := range at.conditional.pending {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := at.conditional.pending[k]
		if !now.Before(p.ExpiresAt) {
			delete(at.conditional.pending, k)
			pinsDirty = true
			logger.Infof("  ⌛ [HUNTER V7 CONDITIONAL] %s %s expired without a trigger close", p.Decision.Symbol, p.Side)
			note := "expired without a trigger close"
			// U49: an expired-unfilled confirmation is a negative
			// feature on its cell (feeds the U45/U46 statistics via
			// the lifecycle record). Recorded in shadow and
			// enforce alike — it is bookkeeping, not behavior.
			if at.routerV2Mode() != local.RouterV2ModeOff {
				note += " [router_v2 neg-feature: confirm_expired_unfilled]"
				logger.Infof("  🧪 [U49] %s %s confirm_expired_unfilled (%s %s)", p.Decision.Symbol, p.Side, p.Candidate.V7SetupType, p.Candidate.Direction)
			}
			at.closePendingEntryRecord(p, store.LifecycleStatusEntryCancelled, note)
			continue
		}
		if p.TriggerMode == store.V7ConditionalModePullbackRejection {
			prevReentry := p.ReentryObserved
			prev1m, prev5m, prev15m := p.LastBarClose, p.Last5mBarClose, p.Last15mBarClose
			if firedCopy, cancelled, cancelNote := at.evaluatePullbackPendingEntry(p, nowMs); cancelled {
				delete(at.conditional.pending, k)
				pinsDirty = true
				logger.Infof("  ✖ [HUNTER V7 CONDITIONAL] %s %s cancelled: %s", p.Decision.Symbol, p.Side, cancelNote)
				at.closePendingEntryRecord(p, store.LifecycleStatusEntryCancelled, cancelNote)
			} else if firedCopy != nil {
				delete(at.conditional.pending, k)
				pinsDirty = true
				fire = append(fire, *firedCopy)
			} else if p.ReentryObserved != prevReentry || p.LastBarClose != prev1m || p.Last5mBarClose != prev5m || p.Last15mBarClose != prev15m {
				at.updatePersistedPendingEntry(p)
			}
			continue
		}
		bars := append([]datafetch.Kline(nil), at.conditionalBars(p.Decision.Symbol)...)
		sort.Slice(bars, func(i, j int) bool { return bars[i].OpenTime < bars[j].OpenTime })
		long := p.Side == "long"
		// U35 C5a: an entry registered with a 5m_or_15m closed-bar confirmation
		// code fires only on a CLOSED bar of that timeframe closing through the
		// trigger — never on the legacy 1m close-through, which silently
		// downgraded the registered confirmation standard (ICNT case).
		confirmCode := p.LLMTriggerCode
		if confirmCode == "" {
			confirmCode = p.ReroutedBlockCode // guard-rerouted entries carry the code here
		}
		confirmTF, needsConfirm := hunterV7ConfirmTF(confirmCode)
		var confirmBar *datafetch.Kline
		var confirmCloseMs, confirmLatestMs int64
		if needsConfirm {
			confirmBar, confirmCloseMs, confirmLatestMs = at.hunterV7ConfirmBar(p, confirmTF, long, nowMs)
		}
		resolved := false
		for _, b := range bars {
			// completed, unseen, and closed after registration
			if b.CloseTime <= 0 || b.CloseTime >= nowMs || b.CloseTime <= p.LastBarClose || b.CloseTime <= p.CreatedAt.UnixMilli() {
				continue
			}
			if needsConfirm && confirmBar != nil && b.CloseTime > confirmCloseMs {
				break // invalidation is only checked up to the confirmation close
			}
			p.LastBarClose = b.CloseTime
			if (long && b.Low <= p.Invalidation) || (!long && b.High >= p.Invalidation) {
				delete(at.conditional.pending, k)
				pinsDirty = true
				logger.Infof("  ✖ [HUNTER V7 CONDITIONAL] %s %s cancelled: invalidation %.8f touched before the trigger", p.Decision.Symbol, p.Side, p.Invalidation)
				at.closePendingEntryRecord(p, store.LifecycleStatusEntryCancelled, "invalidation touched before the trigger")
				resolved = true
				break
			}
			if !p.ArmedAt.IsZero() && b.CloseTime <= p.ArmedAt.UnixMilli() {
				continue // AUD-C6: a candle from before the re-arm can cancel, never fire
			}
			if needsConfirm {
				if confirmBar != nil && b.CloseTime >= confirmCloseMs {
					if at.resolveHunterV7ConfirmFire(p, k, confirmTF, confirmBar, confirmCloseMs, nowMs, &fire) {
						pinsDirty = true
					}
					resolved = true
					break
				}
				continue // a 1m cross never fires a confirm-type entry
			}
			if (long && b.Close >= p.Trigger) || (!long && b.Close <= p.Trigger) {
				delete(at.conditional.pending, k) // removed before sending: executes at most once
				pinsDirty = true
				firedCopy := *p
				firedCopy.FiredBarClose = b.Close
				firedCopy.FiredBarCloseTime = b.CloseTime
				firedCopy.FiredBarTF = "1m"
				fire = append(fire, firedCopy)
				resolved = true
				break
			}
		}
		if needsConfirm && !resolved {
			if confirmBar != nil && p.LastBarClose >= confirmCloseMs {
				// The 1m series has a gap at the confirmation close: the scan
				// above could not run past it, but the watermark proves 1m
				// processing already reached the confirmation close in an
				// earlier pass without an invalidation touch.
				if at.resolveHunterV7ConfirmFire(p, k, confirmTF, confirmBar, confirmCloseMs, nowMs, &fire) {
					pinsDirty = true
				}
			} else if confirmBar == nil && confirmLatestMs > p.Last5mBarClose {
				p.Last5mBarClose = confirmLatestMs
			}
		}
	}
	if pinsDirty {
		at.syncPendingDetailPinsLocked()
	}
	at.conditional.mu.Unlock()
	for i := range fire {
		at.executeHunterV7PendingEntry(&fire[i])
	}
}

// hunterV7ChaseCollarStopFraction caps how far past the trigger a
// confirmation close may land, as a fraction of the planned stop distance,
// before the fire is cancelled instead of chased (U35 C5a hardening).
const hunterV7ChaseCollarStopFraction = 0.35

// hunterV7ConfirmTF maps a registered closed-bar confirmation code to the
// single timeframe the backend must honor. The LLM-facing vocabulary is a
// "5m_or_15m" disjunction, but a 5m close always precedes a 15m close, so
// the binding semantics is 5m; keeping the disjunction at execution time
// would be dead code (U35 C5a). Codes outside the closed-bar family —
// including an empty code — keep the legacy 1m close-through semantics.
func hunterV7ConfirmTF(code string) (string, bool) {
	switch code {
	case "5m_or_15m_close_above_trigger", "5m_or_15m_close_below_trigger",
		"5m_or_15m_close_through_breakout_level", "5m_or_15m_close_above_entry_zone":
		return "5m", true
	}
	return "", false
}

// hunterV7ConfirmBar returns the earliest post-registration CLOSED bar of
// the confirmation timeframe that closes through the trigger, its close
// time, and the close time of the latest closed bar of that timeframe seen
// (for watermark advancement when nothing crossed yet).
func (at *AutoTrader) hunterV7ConfirmBar(p *hunterV7PendingEntry, tf string, long bool, nowMs int64) (*datafetch.Kline, int64, int64) {
	raw := append([]datafetch.Kline(nil), at.conditionalBarsTF(p.Decision.Symbol, tf)...)
	sort.Slice(raw, func(i, j int) bool { return raw[i].OpenTime < raw[j].OpenTime })
	closed := local.V7ClosedKlinesForTF(raw, tf, nowMs)
	var found *datafetch.Kline
	var foundMs, latestMs int64
	createdMs := p.CreatedAt.UnixMilli()
	for i := range closed {
		ct := pullbackBarCloseMs(closed[i], tf)
		if ct <= 0 || ct >= nowMs || ct <= p.Last5mBarClose || ct <= createdMs {
			continue
		}
		if ct > latestMs {
			latestMs = ct
		}
		if !p.ArmedAt.IsZero() && ct <= p.ArmedAt.UnixMilli() {
			continue // AUD-C6: a candle from before the re-arm can never fire
		}
		if found == nil && ((long && closed[i].Close >= p.Trigger) || (!long && closed[i].Close <= p.Trigger)) {
			b := closed[i]
			found, foundMs = &b, ct
		}
	}
	return found, foundMs, latestMs
}

// resolveHunterV7ConfirmFire applies the chase collar and, when it passes,
// stages a confirm-type pending entry for execution on its confirmation
// bar. The caller owns pinsDirty bookkeeping. Returns true when the entry
// left the pending map (fired or collar-cancelled).
func (at *AutoTrader) resolveHunterV7ConfirmFire(p *hunterV7PendingEntry, key, tf string, bar *datafetch.Kline, closeMs int64, nowMs int64, fire *[]hunterV7PendingEntry) bool {
	// U49: a TRIGGER-class confirmation is a market entry only
	// inside a short post-close window (90s); a stale confirmation
	// cancels instead of chasing. Enforce mode only.
	if at.routerV2Mode() == local.RouterV2ModeEnforce &&
		local.RouterV2SetupClass(local.V7SetupType(p.Candidate.V7SetupType)) == "TRIGGER" &&
		nowMs-closeMs > routerV2TriggerMarketWindowMs {
		delete(at.conditional.pending, key)
		logger.Infof("  ✖ [HUNTER V7 CONDITIONAL] %s %s cancelled: router v2 trigger window — confirmation closed %dms ago (> %dms)",
			p.Decision.Symbol, p.Side, nowMs-closeMs, routerV2TriggerMarketWindowMs)
		at.closePendingEntryRecord(p, store.LifecycleStatusEntryCancelled, "router v2: trigger confirmation stale (>90s after close)")
		return true
	}
	stopDist := math.Abs(p.Trigger - p.Invalidation)
	if stopDist > 0 {
		// U41: the chase collar and the micro-refresh entry-drift gate
		// share one limit — the tighter of the 0.35-of-stop collar and
		// the drift cap (hunterV7MaxEntryDriftPct, as a price distance
		// from the trigger). Pre-U41 the two disagreed and closes in
		// the dead zone between them (AKE 0.497%, H 0.55%, LIGHT
		// 0.583% past trigger vs a 0.70% collar and a 0.45% cap) fired
		// here and then died at the drift gate.
		limit := hunterV7ChaseCollarStopFraction * stopDist
		binding := "chase collar"
		if driftPct := at.hunterV7MaxEntryDriftPct(&p.Decision); driftPct > 0 && p.Trigger > 0 {
			if d := driftPct / 100 * p.Trigger; d < limit {
				limit = d
				binding = "entry-drift cap"
			}
		}
		// U49: TRIGGER-class fires are capped at trigger + 0.25R.
		if at.routerV2Mode() == local.RouterV2ModeEnforce &&
			local.RouterV2SetupClass(local.V7SetupType(p.Candidate.V7SetupType)) == "TRIGGER" {
			if d := routerV2TriggerMaxOverR * stopDist; d < limit {
				limit = d
				binding = "router v2 trigger +0.25R"
			}
		}
		if math.Abs(bar.Close-p.Trigger) > limit {
			delete(at.conditional.pending, key)
			logger.Infof("  ✖ [HUNTER V7 CONDITIONAL] %s %s cancelled: chase collar — closed %s confirmation at %.8f ran %.0f%% of the stop distance past trigger %.8f (unified limit %.8f, binding: %s)",
				p.Decision.Symbol, p.Side, tf, bar.Close, math.Abs(bar.Close-p.Trigger)/stopDist*100, p.Trigger, limit, binding)
			at.closePendingEntryRecord(p, store.LifecycleStatusEntryCancelled, "chase collar: confirmation close too far past the trigger (unified U41 limit, binding: "+binding+")")
			return true
		}
	}
	delete(at.conditional.pending, key) // removed before sending: executes at most once
	firedCopy := *p
	firedCopy.FiredBarClose = bar.Close
	firedCopy.FiredBarCloseTime = closeMs
	firedCopy.FiredBarTF = tf
	*fire = append(*fire, firedCopy)
	return true
}

// U35 C5b' — vertical-extension size cap at conditional fire time. The
// original hard-void design was rejected on the ICNT evidence (a single
// winning trade proves nothing, but voiding would censor the very sample
// needed to judge the guard, and +8%/60m is a routine squeeze ignition on
// volatile alts — roughly 2.5-3 hourly ATRs, not a blow-off signature).
// Instead: fill at half size via the sizing-policy tag, and log the full
// shadow telemetry a void would have produced. Promotion to a hard void
// requires >= 75 raw post-C5a extended fires across >= 30 UTC days with
// mean realized net R < 0 at one-sided p < 0.05.
const (
	hunterV7C5BTag                  = "c5b_vertical_extension"
	hunterV7C5BBaseThresholdPct     = 8.0
	hunterV7C5BATRMultiple          = 3.0
	hunterV7C5BFallbackThresholdPct = 10.0
)

// applyHunterV7VerticalExtensionCap tags the fire-time candidate when the
// trailing-60m move in the trade direction exceeds the volatility-
// normalized extension threshold; applyHunterV7RiskSizingPolicy turns the
// tag into a 0.50x size multiplier. It never blocks the fire.
func (at *AutoTrader) applyHunterV7VerticalExtensionCap(p *hunterV7PendingEntry, cand *kernel.CandidateCoin) {
	if p == nil || cand == nil || cand.V7PriceContext == nil {
		return
	}
	pc := cand.V7PriceContext
	ret := pc.Change1h
	if p.Side == "short" {
		ret = -ret
	}
	threshold := hunterV7C5BFallbackThresholdPct
	atrPct := 0.0
	if pc.ATR1h > 0 && pc.Last > 0 {
		atrPct = pc.ATR1h / pc.Last * 100
		threshold = math.Max(hunterV7C5BBaseThresholdPct, hunterV7C5BATRMultiple*atrPct)
	}
	if ret < threshold {
		return
	}
	if !containsStringValue(cand.V7RiskTags, hunterV7C5BTag) {
		cand.V7RiskTags = append(cand.V7RiskTags, hunterV7C5BTag)
	}
	logger.Infof("  🐢 [HUNTER V7 CONDITIONAL] %s %s c5b_would_void=true ret_60m=%.2f%% atr_1h_pct=%.2f threshold=%.2f%% -> size x0.50 via tag %s (softened guard: fill at half size, do not void)",
		p.Decision.Symbol, p.Side, ret, atrPct, threshold, hunterV7C5BTag)
}

type pullbackBarEvent struct {
	tf      string
	tfRank  int // 0=1m, 1=5m, 2=15m tie-break
	closeMs int64
	idx     int // index inside closedByTF[tf]
	bar     datafetch.Kline
}

func pullbackBarCloseMs(b datafetch.Kline, tf string) int64 {
	if b.CloseTime > 0 {
		return b.CloseTime
	}
	if b.OpenTime <= 0 {
		return 0
	}
	switch tf {
	case "1m":
		return b.OpenTime + 60_000 - 1
	case "5m":
		return b.OpenTime + 300_000 - 1
	case "15m":
		return b.OpenTime + 900_000 - 1
	default:
		return 0
	}
}

func klineToV7Bar(b datafetch.Kline) local.V7Bar {
	return local.V7Bar{
		OpenTime:  b.OpenTime,
		CloseTime: b.CloseTime,
		Open:      b.Open,
		High:      b.High,
		Low:       b.Low,
		Close:     b.Close,
		Volume:    b.Volume,
	}
}

// evaluatePullbackPendingEntry evaluates a U11/P1-1 pullback conditional entry
// over strictly closed 1m/5m/15m bars in chronological order. Stop-first
// invalidation runs on every unseen closed bar; firing requires BOTH (a) zone
// re-entry into [Lower, Upper] AND (b) closed 5m/15m rejection confirmation via
// local.V7EvaluateSharedConfirmation(local.V7ConfirmPullbackRejection, ...).
func (at *AutoTrader) evaluatePullbackPendingEntry(p *hunterV7PendingEntry, nowMs int64) (fired *hunterV7PendingEntry, cancelled bool, cancelNote string) {
	createdMs := p.CreatedAt.UnixMilli()
	long := p.Side == "long"
	dir := local.V7DirShort
	if long {
		dir = local.V7DirLong
	}

	tfs := []struct {
		name string
		rank int
		last int64
	}{
		{"1m", 0, p.LastBarClose},
		{"5m", 1, p.Last5mBarClose},
		{"15m", 2, p.Last15mBarClose},
	}

	closedByTF := make(map[string][]local.V7Bar, 3)
	var events []pullbackBarEvent
	for _, tfSpec := range tfs {
		raw := append([]datafetch.Kline(nil), at.conditionalBarsTF(p.Decision.Symbol, tfSpec.name)...)
		if len(raw) == 0 {
			continue
		}
		sort.Slice(raw, func(i, j int) bool { return raw[i].OpenTime < raw[j].OpenTime })
		// U5 shared closed-bar filter: strips any trailing forming bar at nowMs.
		closed := local.V7ClosedKlinesForTF(raw, tfSpec.name, nowMs)
		if len(closed) == 0 {
			continue
		}
		v7bars := make([]local.V7Bar, len(closed))
		for i, b := range closed {
			v7bars[i] = klineToV7Bar(b)
			closeMs := pullbackBarCloseMs(b, tfSpec.name)
			if closeMs <= 0 || closeMs >= nowMs || closeMs <= tfSpec.last || closeMs <= createdMs {
				continue
			}
			events = append(events, pullbackBarEvent{
				tf:      tfSpec.name,
				tfRank:  tfSpec.rank,
				closeMs: closeMs,
				idx:     i,
				bar:     b,
			})
		}
		closedByTF[tfSpec.name] = v7bars
	}

	sort.Slice(events, func(i, j int) bool {
		if events[i].closeMs != events[j].closeMs {
			return events[i].closeMs < events[j].closeMs
		}
		return events[i].tfRank < events[j].tfRank
	})

	for _, ev := range events {
		switch ev.tf {
		case "1m":
			if ev.closeMs > p.LastBarClose {
				p.LastBarClose = ev.closeMs
			}
		case "5m":
			if ev.closeMs > p.Last5mBarClose {
				p.Last5mBarClose = ev.closeMs
			}
		case "15m":
			if ev.closeMs > p.Last15mBarClose {
				p.Last15mBarClose = ev.closeMs
			}
		}

		// Stop-first invalidation check on every closed bar.
		if (long && ev.bar.Low <= p.Invalidation) || (!long && ev.bar.High >= p.Invalidation) {
			return nil, true, fmt.Sprintf("invalidation %.8f touched before pullback rejection trigger", p.Invalidation)
		}
		// AUD-C6 restart rule: pre-re-arm candles can cancel, never advance or fire.
		if !p.ArmedAt.IsZero() && ev.closeMs <= p.ArmedAt.UnixMilli() {
			continue
		}

		// Condition (a) (F2): closed bar genuinely re-enters original [Lower, Upper]
		// (Close inside [Lower, Upper]; a wick-only touch is NOT re-entry).
		barReentered := local.V7ClosedBarReenteredEntryZone(klineToV7Bar(ev.bar), p.Candidate.V7EntryZone, dir)
		if barReentered {
			p.ReentryObserved = true
		}

		// Condition (b) (F2): closed 5m or 15m rejection confirmation via U5 shared
		// helper. Re-entry is verified directly on the confirming bar itself so a
		// sticky flag from an earlier bar can never authorize an out-of-zone fire.
		if (ev.tf != "5m" && ev.tf != "15m") || !barReentered {
			continue
		}
		tfSummary, ok := local.V7TimeframeFactsFromBars(ev.tf, closedByTF[ev.tf][:ev.idx+1], 0)
		if !ok {
			continue
		}
		facts := local.V7ConfirmFacts{
			Direction:  dir,
			SetupType:  local.V7SetupType(p.Candidate.V7SetupType),
			EntryZone:  p.Candidate.V7EntryZone,
			ATR15m:     kernel.HunterV7CandidateATR15m(p.Candidate),
			Timeframes: map[string]local.V7ExecutionTimeframeSummary{ev.tf: tfSummary},
		}
		check, known, predOK := local.V7EvaluateSharedConfirmation(local.V7ConfirmPullbackRejection, facts)
		if predOK && known && check.Passed {
			firedCopy := *p
			firedCopy.FiredBarClose = ev.bar.Close
			firedCopy.FiredBarCloseTime = ev.closeMs
			firedCopy.FiredBarTF = ev.tf
			if check.Evidence != nil {
				evCopy := *check.Evidence
				firedCopy.FiredBarEvidence = &evCopy
			}
			return &firedCopy, false, ""
		}
	}
	return nil, false, ""
}

func (at *AutoTrader) executeHunterV7PendingEntry(p *hunterV7PendingEntry) {
	at.isRunningMutex.RLock()
	running := at.isRunning
	at.isRunningMutex.RUnlock()
	if !running || at.safeMode {
		logger.Infof("  ✖ [HUNTER V7 CONDITIONAL] %s %s dropped at trigger: trader stopped or in safe mode", p.Decision.Symbol, p.Side)
		at.closePendingEntryRecord(p, store.LifecycleStatusEntryCancelled, "dropped at trigger: trader stopped or in safe mode")
		return
	}
	at.conditional.entryMu.Lock()
	defer at.conditional.entryMu.Unlock()

	d := p.Decision
	rec := store.DecisionAction{Action: d.Action, Symbol: d.Symbol, Leverage: d.Leverage, StopLoss: d.StopLoss, TakeProfit: d.TakeProfit,
		HunterV7TP0Price: d.HunterV7TP0Price, HunterV7TP1Price: d.HunterV7TP1Price, HunterV7TP2Price: d.HunterV7TP2Price,
		Confidence: d.Confidence, Reasoning: d.Reasoning, Trigger: decisionTriggerForStore(d.Trigger), Timestamp: time.Now().UTC(),
		WhyThisCouldFail: string(d.WhyThisCouldFail)} // #111 S3
	if p.ReroutedFromGuard {
		rec.ConditionalRerouteSource = p.ReroutedBlockCode
	} else if p.ConditionalSource != "" {
		rec.ConditionalRerouteSource = p.ConditionalSource
	}
	fireCand, firePrice := at.fireTimeCandidateWithPrice(p, time.Now())
	at.applyHunterV7VerticalExtensionCap(p, &fireCand) // U35 C5b'
	ctx := &kernel.Context{CandidateCoins: []kernel.CandidateCoin{fireCand}}
	exec := at.conditional.execute
	if exec == nil {
		exec = func(ctx *kernel.Context, decision *kernel.Decision, side string, record *store.DecisionAction) error {
			if side == "long" {
				return at.executeOpenLongWithRecord(ctx, decision, record)
			}
			return at.executeOpenShortWithRecord(ctx, decision, record)
		}
	}
	// AUD-C6 / U10b Fix 3 / U12b F7 / U15 Spec #4: the execution guard (tier,
	// tags, freshness, confirmations, entry zone — including original
	// [Lower, Upper] for U11 and U12 pullback entries via
	// validateHunterV7EntryZone) runs again at fire time against firePrice, and
	// refreshHunterV7OpenPreflight re-checks validateHunterV7EntryZone +
	// validateHunterV7FireTimeLivePriceTiming on the live orderbook finalPrice.
	// Fail closed if ANY pullback entry (both U11 ladder rebound and U12
	// pullback) fires with no live firePrice (== 0) so post-sizing checks
	// cannot fall back to a stale t0 reference price.
	var err error
	if p.TriggerMode == store.V7ConditionalModePullbackRejection && !(firePrice > 0) {
		err = fmt.Errorf("execution guard at fire time: ❌ [HUNTER V7 GUARD] %s %s blocked: missing live fire price for pullback original entry zone check [%.8f, %.8f] (live_price_in_entry_zone)",
			fireCand.V7SetupType, d.Symbol, fireCand.V7EntryZone.Lower, fireCand.V7EntryZone.Upper)
	} else {
		err = at.validateHunterV7ExecutionGuardAtFirePrice(ctx, &d, firePrice)
		if err == nil {
			err = exec(ctx, &d, p.Side, &rec)
		} else {
			err = fmt.Errorf("execution guard at fire time: %w", err)
		}
	}
	line := fmt.Sprintf("⚡ %s %s conditional entry fired on a 1m close through %.8f", d.Symbol, d.Action, p.Trigger)
	firedNote := fmt.Sprintf("fired on a 1m close through %.8f", p.Trigger)
	if p.FiredBarTF == "5m" || p.FiredBarTF == "15m" {
		line = fmt.Sprintf("⚡ %s %s conditional entry fired on a closed %s close through %.8f (bar close %.8f)", d.Symbol, d.Action, p.FiredBarTF, p.Trigger, p.FiredBarClose)
		firedNote = fmt.Sprintf("fired on a closed %s close through %.8f (bar close %.8f)", p.FiredBarTF, p.Trigger, p.FiredBarClose)
	}
	if p.TriggerMode == store.V7ConditionalModePullbackRejection {
		tf := p.FiredBarTF
		if tf == "" {
			tf = "5m"
		}
		line = fmt.Sprintf("⚡ %s %s pullback conditional entry fired on closed %s rejection at %.8f (trigger %.8f)", d.Symbol, d.Action, tf, p.FiredBarClose, p.Trigger)
		firedNote = fmt.Sprintf("fired on closed %s pullback rejection at %.8f (trigger %.8f)", tf, p.FiredBarClose, p.Trigger)
	}
	if err != nil {
		at.closePendingEntryRecord(p, store.LifecycleStatusEntryCancelled, "failed at trigger: "+err.Error())
	} else {
		at.closePendingEntryRecord(p, store.LifecycleStatusEntryFired, firedNote)
	}
	if err != nil {
		rec.Error = err.Error()
		line = fmt.Sprintf("❌ %s %s conditional entry failed at trigger %.8f: %v", d.Symbol, d.Action, p.Trigger, err)
		logger.Errorf("  %s", line)
	} else {
		rec.Success = true
		logger.Infof("  %s", line)
	}
	record := &store.DecisionRecord{ExecutionLog: []string{line}, Decisions: []store.DecisionAction{rec}, Success: err == nil}
	if err := at.saveDecision(record); err != nil {
		logger.Warnf("⚠ Failed to save conditional entry record: %v", err)
	}
}

// startHunterV7ConditionalEntryMonitor runs the 1m candle check while the
// trader runs (only when conditional entry is enabled).
func (at *AutoTrader) startHunterV7ConditionalEntryMonitor() {
	if !at.conditionalEntryEnabled() {
		return
	}
	interval := time.Duration(at.conditionalEntryConfig().CheckIntervalSeconds * float64(time.Second))
	at.monitorWg.Add(1)
	go func() {
		defer at.monitorWg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-at.stopMonitorCh:
				return
			case <-ticker.C:
				at.checkHunterV7ConditionalEntries(time.Now())
			}
		}
	}()
	at.logInfof("⏳ Hunter v7 conditional entry monitor enabled (1m candle check every %s)", interval)
}
