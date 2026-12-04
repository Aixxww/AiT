package trader

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/store"
	"github.com/Aixxww/AiT/wallet"
	"strings"
	"time"
)

const maxDegradedContextCacheAge = 30 * time.Minute

// v7RecordCycleNumber is the cycle number this pass's V7 signal
// records are persisted under (U30): saveDecision increments
// at.cycleNumber at the end of the pass, so records scored during
// the pass belong to at.cycleNumber+1. The engine's recorder
// provider and every post-decision write keyed by cycle (the U51
// prompt-final stamp) must agree on this number — U57: the stamp
// pass used at.cycleNumber and silently stamped the previous
// cycle's records.
func (at *AutoTrader) v7RecordCycleNumber() int { return at.cycleNumber + 1 }

// runCycle runs one trading cycle (using AI full decision-making)
func (at *AutoTrader) runCycle() error {
	// U47 per-cycle checkpoint: a STOPPED scope aborts the cycle
	// before any market or LLM work happens.
	if err := at.checkRuntimeScopeForCycle(); err != nil {
		at.logWarnf("⛔ [U47] %v", err)
		return nil
	}
	resolvedCfg := at.refreshResolved() // #95: resolve the trading config once per cycle
	// U30: stamp persisted V7 records with the trader's persistent
	// decision-cycle number (DB-seeded at startup; saveDecision assigns
	// this pass at.cycleNumber+1), not the engine's per-process counter,
	// which reset on every restart and broke cycle joins after redeploys.
	at.strategyEngine.SetV7CycleNumberProvider(func() int { return at.v7RecordCycleNumber() })
	at.callCount++
	cycleNumber := at.callCount
	startedAt := time.Now()
	defer func() {
		at.logInfof("✅ runCycle #%d returned after %s", cycleNumber, time.Since(startedAt).Round(time.Millisecond))
	}()

	logger.Info("\n" + strings.Repeat("=", 70) + "\n")
	logger.Infof("⏰ %s - AI decision cycle #%d", time.Now().Format("2006-01-02 15:04:05"), at.callCount)
	logger.Info(strings.Repeat("=", 70))

	// 0. Check if trader is stopped (early exit to prevent trades after Stop() is called)
	at.isRunningMutex.RLock()
	running := at.isRunning
	at.isRunningMutex.RUnlock()
	if !running {
		at.logInfof("⏹ Trader is stopped, aborting cycle #%d", at.callCount)
		return nil
	}

	// Check USDC balance periodically for claw402 users (every 10 cycles)
	if at.callCount%10 == 0 && store.IsClaw402Config(at.config.AIModel) {
		at.checkClaw402Balance()
	}

	// Create decision record
	record := &store.DecisionRecord{
		ExecutionLog: []string{},
		Success:      true,
		// #95 §5.4.6: the effective config (value and source) of this cycle.
		EffectiveConfig: resolvedCfg.Values,
	}

	// 1. Check if trading needs to be stopped
	if time.Now().Before(at.stopUntil) {
		remaining := at.stopUntil.Sub(time.Now())
		at.logWarnf("⏸ Risk control: Trading paused, remaining %.0f minutes", remaining.Minutes())
		record.Success = false
		record.ErrorMessage = fmt.Sprintf("Risk control paused, remaining %.0f minutes", remaining.Minutes())
		at.saveDecision(record)
		return nil
	}

	// 2. Reset daily P&L (reset every day)
	if time.Since(at.lastResetTime) > 24*time.Hour {
		at.dailyPnL = 0
		at.lastResetTime = time.Now()
		logger.Info("📅 Daily P&L reset")
	}

	// 4. Collect trading context
	ctx, err := at.buildTradingContext()
	if err != nil {
		at.logErrorf("failed to build trading context: %v", err)
		record.Success = false
		record.ErrorMessage = fmt.Sprintf("Failed to build trading context: %v", err)
		at.saveDecision(record)
		return fmt.Errorf("failed to build trading context: %w", err)
	}
	if ctx.IsDegraded {
		reason := strings.Join(ctx.DegradationReasons, "; ")
		at.logWarnf("⚠️ Trading context degraded: %s", reason)
		record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("⚠️ Trading context degraded: %s", reason))
	}

	// U44: taint this cycle's signal tracks whose decision data fell
	// back to CoinAnk (U42 provenance stamps), so the strict
	// scoreboard's learning reads exclude them.
	if at.v7OutcomeTracker != nil {
		fallback := map[string]bool{}
		for sym, md := range ctx.MarketDataMap {
			if md != nil && md.HasFallbackTimeframe() {
				fallback[sym] = true
			}
		}
		if len(fallback) > 0 {
			at.v7OutcomeTracker.MarkTainted(fallback, startedAt)
		}
	}

	// Save equity snapshot independently (decoupled from AI decision, used for drawing profit curve)
	// NOTE: Must be called BEFORE candidate coins check to ensure equity is always recorded
	at.saveEquitySnapshot(ctx)
	// F08: daily-loss breaker on this cycle's equity (trips, near-trips and
	// new day baselines go to the execution log).
	at.recordDailyLossEvaluation(ctx.Account.TotalEquity, ctx.AccountDataStale, record)

	// If no candidate coins available, log but do not error
	if len(ctx.CandidateCoins) == 0 {
		at.logInfof("ℹ️ No candidate coins available, skipping this cycle")
		record.Success = true // Not an error, just no candidate coins
		record.CandidateCoins = []string{}
		record.DecisionJSON = `[
  {
    "symbol": "ALL",
    "action": "wait",
    "reasoning": "no_candidate_coins"
  }
]`
		record.Decisions = []store.DecisionAction{
			{
				Action:    "wait",
				Symbol:    "ALL",
				Reasoning: "no_candidate_coins",
				Timestamp: time.Now(),
				Success:   true,
			},
		}
		record.ExecutionLog = append(record.ExecutionLog, "No candidate coins available, cycle skipped")
		record.AccountState = store.AccountSnapshot{
			TotalBalance:          ctx.Account.TotalEquity,
			AvailableBalance:      ctx.Account.AvailableBalance,
			TotalUnrealizedProfit: ctx.Account.UnrealizedPnL,
			PositionCount:         ctx.Account.PositionCount,
			InitialBalance:        at.initialBalance,
		}
		at.saveDecision(record)
		return nil
	}

	logger.Info(strings.Repeat("=", 70))
	for _, coin := range ctx.CandidateCoins {
		record.CandidateCoins = append(record.CandidateCoins, coin.Symbol)
	}

	// #86 (AUD-B7): finalize the Hunter v7 tiers once for this round before
	// anything acts on them. The AI-skip check below, the prompt the LLM
	// sees, the decision validator and the execution gate then all read the
	// same prompt-final ctx.CandidateCoins[].V7ExecutionTier.
	if at.isHunterV7Strategy() {
		if err := kernel.PrepareHunterV7Tiers(ctx, at.strategyEngine); err != nil {
			at.logErrorf("failed to finalize Hunter v7 tiers: %v", err)
			record.Success = false
			record.ErrorMessage = fmt.Sprintf("Failed to finalize Hunter v7 tiers: %v", err)
			at.saveDecision(record)
			return fmt.Errorf("failed to finalize Hunter v7 tiers: %w", err)
		}
	}

	if at.shouldSkipHunterV7NoExecutable(ctx, record) {
		at.saveDecision(record)
		return nil
	}

	at.logInfof("📊 Account equity: %.2f USDT | Available: %.2f USDT | Positions: %d",
		ctx.Account.TotalEquity, ctx.Account.AvailableBalance, ctx.Account.PositionCount)

	// 5. Use strategy engine to call AI for decision
	at.logInfof("🤖 Requesting AI analysis and decision... [Strategy Engine]")
	aiDecision, err := kernel.GetFullDecisionWithStrategy(ctx, at.mcpClient, at.strategyEngine, "balanced")

	if aiDecision != nil && aiDecision.AIRequestDurationMs > 0 {
		record.AIRequestDurationMs = aiDecision.AIRequestDurationMs
		record.PromptTokens = aiDecision.PromptTokens
		record.CompletionTokens = aiDecision.CompletionTokens
		record.TotalTokens = aiDecision.TotalTokens
		at.logInfof("⏱️ AI call duration: %.2f seconds | tokens: in=%d out=%d total=%d",
			float64(record.AIRequestDurationMs)/1000,
			record.PromptTokens, record.CompletionTokens, record.TotalTokens)
		record.ExecutionLog = append(record.ExecutionLog,
			fmt.Sprintf("AI call duration: %d ms | prompt: %d tokens, output: %d tokens, total: %d",
				record.AIRequestDurationMs, record.PromptTokens, record.CompletionTokens, record.TotalTokens))
	}

	// U51: persist the prompt-final tiers (the tiers the LLM
	// actually saw) onto this cycle's signal records — the live
	// recorder callback fires before the prompt exists, so the
	// stamp lands here, after the decision call. Gated on the
	// contract v3 flag like the rest of U51.
	if at.config.StrategyConfig != nil &&
		at.config.StrategyConfig.RiskControl.EffectiveLLMContractV3Mode() != store.DefaultLLMContractV3Mode &&
		len(ctx.HunterV7PromptFinal) > 0 && at.store != nil {
		stamps := make([]store.PromptFinalTierStamp, 0, len(ctx.HunterV7PromptFinal))
		for _, f := range ctx.HunterV7PromptFinal {
			stamps = append(stamps, store.PromptFinalTierStamp{Symbol: f.Symbol, SetupType: f.SetupType, Tier: f.Tier, Reason: f.TierReason})
		}
		if n, missed, err := at.store.HunterV7Signal().ApplyPromptFinalTiers(at.v7RecordCycleNumber(), stamps); err != nil {
			at.logInfof("  ⚠ [U51] prompt-final tier stamp failed: %v", err)
		} else {
			if n > 0 {
				at.logInfof("  📝 [U51] prompt-final tiers stamped on %d signal record(s)", n)
			}
			if len(missed) > 0 {
				// U57: a stamp that matches no record row means the
				// prompt-final set and the persisted records diverged
				// for that candidate; surface it instead of losing
				// the tier the LLM actually saw.
				shown := missed
				if len(shown) > 8 {
					shown = shown[:8]
				}
				parts := make([]string, 0, len(shown))
				for _, m := range shown {
					parts = append(parts, m.Symbol+"/"+m.SetupType)
				}
				at.logInfof("  ⚠ [U57] prompt-final tier stamp missed %d candidate(s) with no matching signal record: %s", len(missed), strings.Join(parts, ", "))
			}
		}
	}

	// Save chain of thought, decisions, and input prompt even if there's an error (for debugging)
	applyAIDecisionToRecord(record, aiDecision)

	at.recordAICharge(aiDecision)

	if err != nil {
		// #94 / AUD-B1, B3: a reply without a structured decision, or with
		// more than one decision block, is an AI failure like a failed call.
		at.consecutiveAIFailures++
		record.Success = false
		record.AIFailureReason = kernel.AIFailureReason(err)
		record.ErrorMessage = fmt.Sprintf("Failed to get AI decision: %v", err)
		if record.AIFailureReason != "" {
			record.ErrorMessage = fmt.Sprintf("Failed to get AI decision (%s): %v", record.AIFailureReason, err)
		}

		// Activate safe mode after 3 consecutive failures
		if at.consecutiveAIFailures >= 3 && !at.safeMode {
			at.safeMode = true
			at.safeModeReason = fmt.Sprintf("AI failed %d consecutive times: %v", at.consecutiveAIFailures, err)
			at.logErrorf("🛡️ SAFE MODE ACTIVATED — AI failed %d times in a row. No new positions will be opened. Existing positions are protected with current stop-loss settings.", at.consecutiveAIFailures)
			at.logErrorf("🛡️ Reason: %v", err)
			at.logErrorf("🛡️ Action: Will keep trying AI each cycle. Safe mode auto-deactivates when AI recovers.")
		}

		// Print system prompt and AI chain of thought (output even with errors for debugging)
		if aiDecision != nil {
			logger.Info("\n" + strings.Repeat("=", 70) + "\n")
			logger.Infof("📋 System prompt (error case)")
			logger.Info(strings.Repeat("=", 70))
			logger.Info(aiDecision.SystemPrompt)
			logger.Info(strings.Repeat("=", 70))

			if aiDecision.CoTTrace != "" {
				logger.Info("\n" + strings.Repeat("-", 70) + "\n")
				logger.Info("💭 AI chain of thought analysis (error case):")
				logger.Info(strings.Repeat("-", 70))
				logger.Info(aiDecision.CoTTrace)
				logger.Info(strings.Repeat("-", 70))
			}
		}

		at.saveDecision(record)

		// In safe mode, don't return error — keep the loop running to retry next cycle
		if at.safeMode {
			at.logWarnf("🛡️ Safe mode: skipping this cycle, will retry in %v", at.config.ScanInterval)
			return nil
		}

		return fmt.Errorf("failed to get AI decision: %w", err)
	}

	at.noteAISuccess(aiDecision)

	// // 5. Print system prompt
	// logger.Infof("\n" + strings.Repeat("=", 70))
	// logger.Infof("📋 System prompt [template: %s]", at.systemPromptTemplate)
	// logger.Info(strings.Repeat("=", 70))
	// logger.Info(decision.SystemPrompt)
	// logger.Infof(strings.Repeat("=", 70) + "\n")

	// 6. Print AI chain of thought
	// logger.Infof("\n" + strings.Repeat("-", 70))
	// logger.Info("💭 AI chain of thought analysis:")
	// logger.Info(strings.Repeat("-", 70))
	// logger.Info(decision.CoTTrace)
	// logger.Infof(strings.Repeat("-", 70) + "\n")

	// 7. Print AI decisions
	// logger.Infof("📋 AI decision list (%d items):\n", len(kernel.Decisions))
	// for i, d := range kernel.Decisions {
	//     logger.Infof("  [%d] %s: %s - %s", i+1, d.Symbol, d.Action, d.Reasoning)
	//     if d.Action == "open_long" || d.Action == "open_short" {
	//        logger.Infof("      Leverage: %dx | Position: %.2f USDT | Stop loss: %.4f | Take profit: %.4f",
	//           d.Leverage, d.PositionSizeUSD, d.StopLoss, d.TakeProfit)
	//     }
	// }
	logger.Info()
	logger.Info(strings.Repeat("-", 70))
	// 8. Sort decisions: ensure close positions first, then open positions (prevent position stacking overflow)
	logger.Info(strings.Repeat("-", 70))

	// 8. Sort decisions: ensure close positions first, then open positions (prevent position stacking overflow)
	sortedDecisions := sortDecisionsByPriority(aiDecision.Decisions)

	logger.Info("🔄 Execution order (optimized): Close positions first → Open positions later")
	for i, d := range sortedDecisions {
		logger.Infof("  [%d] %s %s", i+1, d.Symbol, d.Action)
	}
	logger.Info()

	// Check if trader is stopped before executing any decisions (prevent trades after Stop())
	at.isRunningMutex.RLock()
	running = at.isRunning
	at.isRunningMutex.RUnlock()
	if !running {
		at.logInfof("⏹ Trader stopped before decision execution, aborting cycle #%d", at.callCount)
		return nil
	}

	// Safe mode: filter out open positions, only allow close/hold
	if at.safeMode {
		filtered := make([]kernel.Decision, 0)
		for _, d := range sortedDecisions {
			if d.Action == "open_long" || d.Action == "open_short" {
				at.logWarnf("🛡️ Safe mode: BLOCKED %s %s (no new positions allowed)", d.Action, d.Symbol)
				continue
			}
			filtered = append(filtered, d)
		}
		sortedDecisions = filtered
		if len(sortedDecisions) == 0 {
			at.logInfof("🛡️ Safe mode: all decisions were open positions, nothing to execute")
		}
	}

	if ctx.DisableOpenOrders {
		filtered := make([]kernel.Decision, 0, len(sortedDecisions))
		for _, d := range sortedDecisions {
			if d.Action == "open_long" || d.Action == "open_short" {
				at.logWarnf("⚠️ Degraded context: BLOCKED %s %s (open orders disabled)", d.Action, d.Symbol)
				record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("⚠️ Degraded context blocked %s %s", d.Symbol, d.Action))
				record.Decisions = append(record.Decisions, store.DecisionAction{
					Action:            d.Action,
					Symbol:            d.Symbol,
					Leverage:          d.Leverage,
					StopLoss:          d.StopLoss,
					TakeProfit:        d.TakeProfit,
					Confidence:        d.Confidence,
					Reasoning:         d.Reasoning,
					BlockedReasonCode: d.BlockedReasonCode,
					Trigger:           decisionTriggerForStore(d.Trigger),
					WhyThisCouldFail:  string(d.WhyThisCouldFail), // #111 S3
					Timestamp:         time.Now().UTC(),
					Success:           false,
					Error:             "degraded trading context: open orders disabled",
				})
				continue
			}
			filtered = append(filtered, d)
		}
		sortedDecisions = filtered
	}

	// Execute decisions and record results. U9: serialized with conditional
	// entry executions (opens and the decision record's cycle number).
	at.conditional.entryMu.Lock()
	// AUD-C3: cap this response's opens at the free position slots, and count
	// the opens submitted while it executes.
	sortedDecisions = at.capResponseOpens(ctx, sortedDecisions, record)
	at.beginCycleOpenGate(len(ctx.Positions))
	for _, d := range sortedDecisions {
		// Check if trader is stopped before each decision (allow immediate stop during execution)
		at.isRunningMutex.RLock()
		running = at.isRunning
		at.isRunningMutex.RUnlock()
		if !running {
			at.logInfof("⏹ Trader stopped during decision execution, aborting remaining decisions")
			break
		}

		actionRecord := store.DecisionAction{
			Action:            d.Action,
			Symbol:            d.Symbol,
			Quantity:          0,
			Leverage:          d.Leverage,
			Price:             0,
			StopLoss:          d.StopLoss,
			TakeProfit:        d.TakeProfit,
			HunterV7TP0Price:  d.HunterV7TP0Price,
			HunterV7TP1Price:  d.HunterV7TP1Price,
			HunterV7TP2Price:  d.HunterV7TP2Price,
			Confidence:        d.Confidence,
			Reasoning:         d.Reasoning,
			BlockedReasonCode: d.BlockedReasonCode,
			Trigger:           decisionTriggerForStore(d.Trigger),
			ChosenRank:        d.HunterV7ChosenRank,       // #94 / AUD-B8
			WhyThisCouldFail:  string(d.WhyThisCouldFail), // #111 S3
			Timestamp:         time.Now().UTC(),
			Success:           false,
		}

		if d.ValidatorRejection != "" {
			// F06: kept visible in the decision record so validator
			// rejections can be counted separately from AI failures.
			actionRecord.Error = fmt.Sprintf("validator_rejected(%s): %s", d.RejectedAction, d.ValidatorRejection)
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("⚠️ %s %s demoted to wait by validator: %s", d.Symbol, d.RejectedAction, d.ValidatorRejection))
		}
		if at.runGuardedDecision(ctx, &d, &actionRecord, record, time.Now()) {
			// Brief delay after successful execution
			time.Sleep(1 * time.Second)
		}

		record.Decisions = append(record.Decisions, actionRecord)
	}

	// 9. Save decision record
	at.endCycleOpenGate()
	if err := at.saveDecision(record); err != nil {
		at.logWarnf("⚠ Failed to save decision record: %v", err)
	}
	at.conditional.entryMu.Unlock()

	return nil
}

// runGuardedDecision validates a decision through the Hunter v7 execution
// guard, reroutes eligible confirmation-only guard vetoes to U9 conditional
// entry (P0-2), and otherwise executes or records the decision unchanged.
// Returns true iff the decision succeeded (market/conditional open or wait/close).
func (at *AutoTrader) runGuardedDecision(ctx *kernel.Context, d *kernel.Decision, actionRecord *store.DecisionAction, record *store.DecisionRecord, now time.Time) bool {
	// U12 / P1-3 + U12b F6: an open decision on a non-stamped Hunter v7
	// candidate that carries a trigger object is evaluated exclusively on the
	// conditional registration path (never ignored into a market open). Open
	// without a trigger and #162/U11 stamped candidates (including unhydrated
	// decisions targeting a stamped candidate.V7ConditionalEntry == true) flow
	// through unchanged below so U11's F1 signal_contract_mismatch guard runs.
	if at.isHunterV7Strategy() &&
		d.ValidatorRejection == "" &&
		!d.HunterV7ConditionalEntry &&
		(d.Action == "open_long" || d.Action == "open_short") &&
		d.Trigger != nil {
		cand := hunterV7CandidateForDecision(ctx, d)
		if cand == nil || !cand.V7ConditionalEntry {
			return at.handleHunterV7LLMTriggerDecision(ctx, d, actionRecord, record, now)
		}
	}
	guardOutcome := at.evaluateHunterV7ExecutionGuard(ctx, d)
	if guardOutcome.Err != nil {
		if d.ValidatorRejection == "" &&
			!d.HunterV7ConditionalEntry &&
			guardOutcome.SoleClosedBarConfirmCode != "" &&
			(d.Action == "open_long" || d.Action == "open_short") {
			side := "long"
			if d.Action == "open_short" {
				side = "short"
			}
			if trigger, inval, ok := hunterV7RerouteGeometry(guardOutcome.Candidate, d, side); ok {
				code := guardOutcome.SoleClosedBarConfirmCode
				if regErr := at.rerouteHunterV7ConfirmationVeto(ctx, d, side, code, trigger, inval, actionRecord, now); regErr != nil {
					if errors.Is(regErr, errConditionalEntryDisabled) {
						if guardOutcome.Candidate != nil {
							if isCT, _ := kernel.HunterV7CandidateCounterTrend(*guardOutcome.Candidate); isCT {
								actionRecord.BlockedReasonCode = store.V7BlockedReasonCounterTrendMarketOpenForbidden
								at.recordV7RegimeVeto(ctx, guardOutcome.Candidate, d, store.V7RegimeVetoStageExecutionGuard, now)
							} else {
								actionRecord.BlockedReasonCode = store.V7BlockedReasonConditionalRerouteDisabled
							}
						} else {
							actionRecord.BlockedReasonCode = store.V7BlockedReasonConditionalRerouteDisabled
						}
					} else if actionRecord.BlockedReasonCode != store.V7BlockedReasonLivePriceTimingInvalidated {
						actionRecord.BlockedReasonCode = store.V7BlockedReasonConditionalRerouteFailed
					}
					actionRecord.ConditionalRerouteSource = code
					actionRecord.Error = fmt.Sprintf("%s; %s: %v", guardOutcome.Err.Error(), actionRecord.BlockedReasonCode, regErr)
					at.logErrorf("❌ Hunter v7 confirmation-only veto reroute fail-closed (%s %s, blocker=%s, status=%s): %v",
						d.Symbol, d.Action, code, actionRecord.BlockedReasonCode, regErr)
					if record != nil {
						record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s %s (sole_blocker=%s): %v",
							d.Symbol, d.Action, actionRecord.BlockedReasonCode, code, regErr))
					}
					return false
				}
				actionRecord.Success = true
				actionRecord.BlockedReasonCode = store.V7BlockedReasonReroutedConditionalEntry
				actionRecord.ConditionalRerouteSource = code
				at.logInfof("⏳ Hunter v7 confirmation-only guard veto rerouted to conditional entry (%s %s, sole_blocker=%s, trigger=%.8f, invalidation=%.8f)",
					d.Symbol, d.Action, code, trigger, inval)
				if record != nil {
					record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("⏳ %s %s %s (sole_blocker=%s trigger=%.8f invalidation=%.8f)",
						d.Symbol, d.Action, store.V7BlockedReasonReroutedConditionalEntry, code, trigger, inval))
				}
				return true
			}
		}
		at.logErrorf("❌ Hunter v7 execution guard blocked (%s %s): %v", d.Symbol, d.Action, guardOutcome.Err)
		if guardOutcome.BlockedReasonCode != "" {
			actionRecord.BlockedReasonCode = guardOutcome.BlockedReasonCode
		}
		if guardOutcome.BlockedReasonCode == store.V7BlockedReasonCounterTrendMarketOpenForbidden {
			at.recordV7RegimeVeto(ctx, guardOutcome.Candidate, d, store.V7RegimeVetoStageExecutionGuard, now)
		}
		actionRecord.Error = guardOutcome.Err.Error()
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s blocked: %v", d.Symbol, d.Action, guardOutcome.Err))
		}
		return false
	}

	// U15 Spec #1: decision-time live-price timing re-verification after LLM
	// approval and before execution/registration. Verifies live market price
	// (fail-closed if unavailable for market opens; never falls back to
	// closed-bar price or LLM-reported decision.Price) has not invalidated the
	// shape and still satisfies U10 effective band, 0.5% drift cap, and
	// live-price RR floor (for market opens). Conditional registrations also
	// verify live price has not breached tighter invalidation.
	if at.isHunterV7Strategy() && d.ValidatorRejection == "" && (d.Action == "open_long" || d.Action == "open_short") {
		side := "long"
		if d.Action == "open_short" {
			side = "short"
		}
		// U57: a contract-v3 verdict decision declares its own
		// conditional entry even when the candidate never received
		// the assembly-time conditional stamp; the timing check
		// must treat it as conditional too.
		isCond := d.HunterV7ConditionalEntry && guardOutcome.Candidate != nil && (guardOutcome.Candidate.V7ConditionalEntry || d.HunterV7Verdict != "")
		if code, liveErr := at.validateHunterV7DecisionLivePriceTiming(ctx, guardOutcome.Candidate, d, side, isCond); liveErr != nil {
			at.logErrorf("❌ Hunter v7 live-price timing blocked (%s %s, code=%s): %v", d.Symbol, d.Action, code, liveErr)
			if code != "" {
				actionRecord.BlockedReasonCode = code
			}
			actionRecord.Error = liveErr.Error()
			if record != nil {
				record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s %s: %v", d.Symbol, d.Action, code, liveErr))
			}
			return false
		}
	}

	if err := at.executeDecisionWithRecord(ctx, d, actionRecord); err != nil {
		at.logErrorf("❌ Failed to execute decision (%s %s): %v", d.Symbol, d.Action, err)
		actionRecord.Error = err.Error()
		if record != nil {
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s failed: %v", d.Symbol, d.Action, err))
		}
		return false
	}
	actionRecord.Success = true
	if record != nil {
		record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("✓ %s %s succeeded", d.Symbol, d.Action))
		if logLine := effectiveOpenContractLog(*actionRecord); logLine != "" {
			record.ExecutionLog = append(record.ExecutionLog, logLine)
		}
	}
	return true
}

func effectiveOpenContractLog(action store.DecisionAction) string {
	if action.Action != "open_long" && action.Action != "open_short" {
		return ""
	}
	if action.EffectivePositionSizeUSD <= 0 && action.EffectiveStopLoss <= 0 && action.EffectiveTakeProfit <= 0 {
		return ""
	}
	finalRR := action.FinalRR
	if finalRR <= 0 {
		finalRR = action.RRAfterBackendRepair
	}
	return fmt.Sprintf("effective_contract %s %s notional=%.2f qty=%.8f entry=%.8f sl=%.8f tp=%.8f tp_capped=%t position_reduced=%t risk_at_sl=%.2f final_rr=%.2f",
		action.Symbol,
		action.Action,
		action.EffectivePositionSizeUSD,
		action.Quantity,
		action.Price,
		action.EffectiveStopLoss,
		action.EffectiveTakeProfit,
		action.TPWasCapped,
		action.PositionWasReduced,
		action.RiskAtStopUSD,
		finalRR,
	)
}

func (at *AutoTrader) shouldSkipHunterV7NoExecutable(ctx *kernel.Context, record *store.DecisionRecord) bool {
	if ctx == nil || record == nil || !at.isHunterV7Strategy() || len(ctx.Positions) > 0 || len(ctx.CandidateCoins) == 0 {
		return false
	}

	execCount, reviewableCount, watchCount, rejectedCount, notShown := hunterV7SkipTierCounts(ctx)
	if execCount+reviewableCount > 0 {
		return false
	}

	topSummary := hunterV7TopCandidateSummary(ctx.CandidateCoins)
	reason := fmt.Sprintf("no_open_review_candidates watch=%d rejected=%d", watchCount, rejectedCount)
	if notShown > 0 {
		reason += fmt.Sprintf(" not_shown=%d", notShown)
	}
	if topSummary != "" {
		reason += " top=" + topSummary
	}
	at.logInfof("ℹ️ Hunter v7 has no EXECUTABLE/REVIEWABLE candidates (%s), skipping AI this cycle", reason)
	record.Success = true
	record.DecisionJSON = fmt.Sprintf(`[
  {
    "symbol": "ALL",
    "action": "wait",
    "blocked_reason_code": "no_reviewable_candidate",
    "reasoning": "%s"
  }
]`, reason)
	// #104 / AUD-B2: the AI is skipped, so no validator runs; this record is
	// the only place the round's wait code is written.
	record.Decisions = []store.DecisionAction{
		{
			Action:            "wait",
			Symbol:            "ALL",
			BlockedReasonCode: "no_reviewable_candidate",
			Reasoning:         reason,
			Timestamp:         time.Now(),
			Success:           true,
		},
	}
	record.ExecutionLog = append(record.ExecutionLog, "Hunter v7 no EXECUTABLE/REVIEWABLE candidates; AI skipped")
	if topSummary != "" {
		record.ExecutionLog = append(record.ExecutionLog, "Hunter v7 top blocked candidate: "+topSummary)
	}
	record.AccountState = store.AccountSnapshot{
		TotalBalance:          ctx.Account.TotalEquity,
		AvailableBalance:      ctx.Account.AvailableBalance,
		TotalUnrealizedProfit: ctx.Account.UnrealizedPnL,
		PositionCount:         ctx.Account.PositionCount,
		MarginUsedPct:         ctx.Account.MarginUsedPct,
		InitialBalance:        at.initialBalance,
	}
	return true
}

// hunterV7SkipTierCounts counts the tiers the AI-skip decision reads
// (#138 M3). Once the round's tiers are finalized, the count comes from the
// prompt-final set (ctx.HunterV7PromptFinal): exactly the candidates the LLM
// would be shown. A candidate missing from it (no market data this round, so
// not shown) still carries its assembly tier on ctx.CandidateCoins and must
// not trigger a paid AI call on an E+R=0 prompt; it is reported as
// notShown. Before finalization the assembly tiers are all there is.
func hunterV7SkipTierCounts(ctx *kernel.Context) (exec, reviewable, watch, rejected, notShown int) {
	count := func(tier string) {
		switch tier {
		case "EXECUTABLE":
			exec++
		case "REVIEWABLE":
			reviewable++
		case "REJECTED":
			rejected++
		default:
			watch++
		}
	}
	if ctx.HunterV7TiersFinalized() {
		for _, f := range ctx.HunterV7PromptFinal {
			count(f.Tier)
		}
		shown := len(ctx.HunterV7PromptFinal)
		for _, c := range ctx.CandidateCoins {
			if c.V7SetupType != "" {
				shown--
			}
		}
		if shown < 0 {
			notShown = -shown
		}
		return
	}
	for _, coin := range ctx.CandidateCoins {
		count(coin.V7ExecutionTier)
	}
	return
}

func hunterV7TopCandidateSummary(coins []kernel.CandidateCoin) string {
	var top *kernel.CandidateCoin
	for i := range coins {
		if top == nil || coins[i].V7AIPriority > top.V7AIPriority {
			top = &coins[i]
		}
	}
	if top == nil || top.Symbol == "" {
		return ""
	}
	rrText := "n/a"
	if top.V7ConfirmSummary != nil && top.V7ConfirmSummary.RR > 0 {
		rrText = fmt.Sprintf("%.2f", top.V7ConfirmSummary.RR)
	}
	return fmt.Sprintf("%s/%s setup=%s shape=%s entry_signal=%s quality=%s priority=%.1f liq=%.0f rr=%s reason=%s",
		top.Symbol, top.Direction, top.V7SetupType, top.V7MarketShape, top.V7EntrySignal,
		top.V7ExecutionQuality, top.V7AIPriority, top.V7LiquidityScore, rrText, top.V7TierReason)
}

func (at *AutoTrader) degradedContextCacheAgeLimit() time.Duration {
	limit := at.config.ScanInterval * 2
	if limit <= 0 {
		limit = 2 * time.Minute
	}
	if limit > maxDegradedContextCacheAge {
		return maxDegradedContextCacheAge
	}
	return limit
}

func cloneInterfaceMap(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}
	dst := make(map[string]interface{}, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func clonePositionMaps(src []map[string]interface{}) []map[string]interface{} {
	if src == nil {
		return nil
	}
	dst := make([]map[string]interface{}, len(src))
	for i, item := range src {
		dst[i] = cloneInterfaceMap(item)
	}
	return dst
}

func (at *AutoTrader) cacheContextBalance(balance map[string]interface{}) {
	at.contextCacheMutex.Lock()
	defer at.contextCacheMutex.Unlock()
	at.lastContextBalance = cloneInterfaceMap(balance)
	at.lastContextBalanceAt = time.Now()
}

func (at *AutoTrader) cacheContextPositions(positions []map[string]interface{}) {
	at.contextCacheMutex.Lock()
	defer at.contextCacheMutex.Unlock()
	at.lastContextPositions = clonePositionMaps(positions)
	at.lastContextPositionsAt = time.Now()
}

func (at *AutoTrader) cachedContextBalance(maxAge time.Duration) (map[string]interface{}, time.Duration, bool) {
	at.contextCacheMutex.RLock()
	defer at.contextCacheMutex.RUnlock()
	if at.lastContextBalance == nil || at.lastContextBalanceAt.IsZero() {
		return nil, 0, false
	}
	age := time.Since(at.lastContextBalanceAt)
	if maxAge > 0 && age > maxAge {
		return nil, age, false
	}
	return cloneInterfaceMap(at.lastContextBalance), age, true
}

func (at *AutoTrader) cachedContextPositions(maxAge time.Duration) ([]map[string]interface{}, time.Duration, bool) {
	at.contextCacheMutex.RLock()
	defer at.contextCacheMutex.RUnlock()
	if at.lastContextPositions == nil || at.lastContextPositionsAt.IsZero() {
		return nil, 0, false
	}
	age := time.Since(at.lastContextPositionsAt)
	if maxAge > 0 && age > maxAge {
		return nil, age, false
	}
	return clonePositionMaps(at.lastContextPositions), age, true
}

func (at *AutoTrader) invalidateTraderPositionCacheForDecision() {
	type positionCacheInvalidator interface {
		InvalidatePositionCache()
	}
	if invalidator, ok := at.trader.(positionCacheInvalidator); ok {
		invalidator.InvalidatePositionCache()
	}
}

// buildTradingContext builds trading context
func (at *AutoTrader) buildTradingContext() (*kernel.Context, error) {
	var degradationReasons []string
	accountDataStale := false
	positionDataStale := false
	cacheAgeLimit := at.degradedContextCacheAgeLimit()

	// 1. Get account information
	balance, err := at.trader.GetBalance()
	if err != nil {
		cached, age, ok := at.cachedContextBalance(cacheAgeLimit)
		if !ok {
			return nil, fmt.Errorf("failed to get account balance: %w", err)
		}
		balance = cached
		accountDataStale = true
		degradationReasons = append(degradationReasons, fmt.Sprintf("account balance API failed (%v), using %.0fs cached balance", err, age.Seconds()))
	} else {
		at.cacheContextBalance(balance)
	}

	// Get account fields
	totalWalletBalance := 0.0
	totalUnrealizedProfit := 0.0
	availableBalance := 0.0
	totalEquity := 0.0

	if wallet, ok := balance["totalWalletBalance"].(float64); ok {
		totalWalletBalance = wallet
	}
	if unrealized, ok := balance["totalUnrealizedProfit"].(float64); ok {
		totalUnrealizedProfit = unrealized
	}
	if avail, ok := balance["availableBalance"].(float64); ok {
		availableBalance = avail
	}

	// Use totalEquity directly if provided by trader (more accurate)
	if eq, ok := balance["totalEquity"].(float64); ok && eq > 0 {
		totalEquity = eq
	} else {
		// Fallback: Total Equity = Wallet balance + Unrealized profit
		totalEquity = totalWalletBalance + totalUnrealizedProfit
	}

	// 2. Get position information
	at.invalidateTraderPositionCacheForDecision()
	positions, err := at.trader.GetPositions()
	if err != nil {
		cached, age, ok := at.cachedContextPositions(cacheAgeLimit)
		if !ok {
			return nil, fmt.Errorf("failed to get positions: %w", err)
		}
		positions = cached
		positionDataStale = true
		degradationReasons = append(degradationReasons, fmt.Sprintf("positions API failed (%v), using %.0fs cached positions", err, age.Seconds()))
	} else {
		at.cacheContextPositions(positions)
	}

	var positionInfos []kernel.PositionInfo
	totalMarginUsed := 0.0
	plannedRiskByPosition := at.latestOpenDecisionRiskByPosition(50)

	// Current position key set (for cleaning up closed position records)
	currentPositionKeys := make(map[string]bool)

	for _, pos := range positions {
		symbol := pos["symbol"].(string)
		side := pos["side"].(string)
		entryPrice := pos["entryPrice"].(float64)
		markPrice := pos["markPrice"].(float64)
		quantity := pos["positionAmt"].(float64)
		if quantity < 0 {
			quantity = -quantity // Short position quantity is negative, convert to positive
		}

		// Skip closed positions (quantity = 0), prevent "ghost positions" from being passed to AI
		if quantity == 0 {
			continue
		}

		unrealizedPnl := pos["unRealizedProfit"].(float64)
		liquidationPrice := pos["liquidationPrice"].(float64)

		// Calculate margin used (estimated)
		leverage := 10 // Default value, should actually be fetched from position info
		if lev, ok := pos["leverage"].(float64); ok {
			leverage = int(lev)
		}
		marginUsed := (quantity * markPrice) / float64(leverage)
		totalMarginUsed += marginUsed

		// Calculate P&L percentage (based on margin, considering leverage)
		pnlPct := calculatePnLPercentage(unrealizedPnl, marginUsed)

		// Get position open time from exchange (preferred) or fallback to local tracking
		posKey := symbol + "_" + side
		currentPositionKeys[posKey] = true

		var updateTime int64
		// Priority 1: Get from database (trader_positions table) - most accurate
		if at.store != nil {
			if dbPos, err := at.store.Position().GetOpenPositionBySymbol(at.id, symbol, side); err == nil && dbPos != nil {
				if dbPos.EntryTime > 0 {
					updateTime = dbPos.EntryTime
				}
			}
		}
		// Priority 2: Get from exchange API (Bybit: createdTime, OKX: createdTime)
		if updateTime == 0 {
			if createdTime, ok := pos["createdTime"].(int64); ok && createdTime > 0 {
				updateTime = createdTime
			}
		}
		// Priority 3: Fallback to local tracking
		if updateTime == 0 {
			if _, exists := at.positionFirstSeenTime[posKey]; !exists {
				at.positionFirstSeenTime[posKey] = time.Now().UnixMilli()
			}
			updateTime = at.positionFirstSeenTime[posKey]
		}

		// Get peak profit rate for this position
		openedAt := time.Time{}
		if updateTime > 0 {
			openedAt = time.UnixMilli(updateTime)
		}
		at.ensurePeakPnLCacheInitialized(symbol, side, pnlPct, openedAt)
		at.peakPnLCacheMutex.RLock()
		peakPnlPct := at.peakPnLCache[posKey]
		at.peakPnLCacheMutex.RUnlock()

		plannedRisk := plannedRiskByPosition[positionRiskKey(symbol, side)]
		positionInfos = append(positionInfos, kernel.PositionInfo{
			Symbol:           symbol,
			Side:             side,
			EntryPrice:       entryPrice,
			MarkPrice:        markPrice,
			Quantity:         quantity,
			Leverage:         leverage,
			UnrealizedPnL:    unrealizedPnl,
			UnrealizedPnLPct: pnlPct,
			PeakPnLPct:       peakPnlPct,
			LiquidationPrice: liquidationPrice,
			MarginUsed:       marginUsed,
			StopLoss:         plannedRisk.stopLoss,
			TakeProfit:       plannedRisk.takeProfit,
			UpdateTime:       updateTime,
		})
	}

	// Clean up closed position records
	for key := range at.positionFirstSeenTime {
		if !currentPositionKeys[key] {
			delete(at.positionFirstSeenTime, key)
			parts := strings.Split(key, "_")
			if len(parts) == 2 {
				at.ClearPeakPnLCache(parts[0], parts[1])
			}
		}
	}

	// 3. Use strategy engine to get candidate coins (must have strategy engine)
	var candidateCoins []kernel.CandidateCoin
	if at.strategyEngine == nil {
		at.logWarnf("⚠️ No strategy engine configured, skipping candidate coins")
	} else {
		// Use new SnapshotEngine if available, otherwise legacy
		coins, err := at.strategyEngine.GetCandidateCoinsWithSnapshot()
		if err != nil {
			at.logWarnf("⚠️ Failed to get candidate coins: %v", err)
			return nil, fmt.Errorf("failed to get candidate coins: %w", err)
		} else {
			candidateCoins = coins
			logger.Infof("📋 [%s] Strategy engine fetched candidate coins: %d", at.name, len(candidateCoins))

			// Anti-repeat filter: remove coins that have been "wait"ed for 3+ consecutive cycles
			if at.store != nil && len(candidateCoins) > 0 {
				staleWaits := at.store.Decision().GetRecentWaitSymbols(at.id, 3, 3)
				if len(staleWaits) > 0 {
					filtered := make([]kernel.CandidateCoin, 0, len(candidateCoins))
					for _, coin := range candidateCoins {
						if count, stale := staleWaits[coin.Symbol]; stale {
							if !shouldSkipCandidateForRepeatedWait(coin, count) {
								filtered = append(filtered, coin)
								continue
							}
							logger.Infof("🔄 [%s] Anti-repeat: skipping %s (waited %d recent cycles)", at.name, coin.Symbol, count)
						} else {
							filtered = append(filtered, coin)
						}
					}
					if len(filtered) > 0 {
						logger.Infof("🔄 [%s] Anti-repeat filtered: %d → %d candidates", at.name, len(candidateCoins), len(filtered))
						candidateCoins = filtered
					} else {
						logger.Infof("🔄 [%s] Anti-repeat: all candidates were stale, keeping originals", at.name)
					}
				}
			}

			// Failed-open cooldown: if an open order was rejected recently, do not
			// immediately retry the same symbol while the signal may still be stale.
			if at.store != nil && len(candidateCoins) > 0 {
				// #95: cycles from the resolver (default 3, 0 = off).
				failedOpens := map[string]string{}
				if cycles := at.resolved().FailedOpenCooldownCycles; cycles > 0 {
					failedOpens = at.store.Decision().GetRecentFailedOpenSymbols(at.id, cycles)
				}
				if len(failedOpens) > 0 {
					filtered := make([]kernel.CandidateCoin, 0, len(candidateCoins))
					for _, coin := range candidateCoins {
						if reason, failed := failedOpens[coin.Symbol]; failed {
							if shouldIgnoreStaleFailedOpenCooldown(reason) {
								filtered = append(filtered, coin)
								continue
							}
							logger.Infof("🧊 [%s] Failed-open cooldown: skipping %s (recent open rejected: %s)", at.name, coin.Symbol, reason)
						} else {
							filtered = append(filtered, coin)
						}
					}
					logger.Infof("🧊 [%s] Failed-open cooldown filtered: %d → %d candidates", at.name, len(candidateCoins), len(filtered))
					candidateCoins = filtered
				}
			}
		}
	}

	// 4. Calculate total P&L
	totalPnL := totalEquity - at.initialBalance
	totalPnLPct := 0.0
	if at.initialBalance > 0 {
		totalPnLPct = (totalPnL / at.initialBalance) * 100
	}

	marginUsedPct := 0.0
	if totalEquity > 0 {
		marginUsedPct = (totalMarginUsed / totalEquity) * 100
	}

	// 5. Get leverage from strategy config
	strategyConfig := at.strategyEngine.GetConfig()
	btcEthLeverage := strategyConfig.RiskControl.BTCETHMaxLeverage
	altcoinLeverage := strategyConfig.RiskControl.AltcoinMaxLeverage
	logger.Infof("📋 [%s] Strategy leverage config: BTC/ETH=%dx, Altcoin=%dx", at.name, btcEthLeverage, altcoinLeverage)

	// 6. Build context
	ctx := &kernel.Context{
		CurrentTime:        time.Now().UTC().Format("2006-01-02 15:04:05 UTC"),
		RuntimeMinutes:     int(time.Since(at.startTime).Minutes()),
		CallCount:          at.callCount,
		IsDegraded:         len(degradationReasons) > 0,
		DegradationReasons: degradationReasons,
		AccountDataStale:   accountDataStale,
		PositionDataStale:  positionDataStale,
		DisableOpenOrders:  len(degradationReasons) > 0,
		BTCETHLeverage:     btcEthLeverage,
		AltcoinLeverage:    altcoinLeverage,
		Account: kernel.AccountInfo{
			TotalEquity:      totalEquity,
			AvailableBalance: availableBalance,
			UnrealizedPnL:    totalUnrealizedProfit,
			TotalPnL:         totalPnL,
			TotalPnLPct:      totalPnLPct,
			MarginUsed:       totalMarginUsed,
			MarginUsedPct:    marginUsedPct,
			PositionCount:    len(positionInfos),
		},
		Positions:      positionInfos,
		CandidateCoins: candidateCoins,
	}

	// 7. Add recent closed trades (if store is available)
	if at.store != nil {
		// Get recent 10 closed trades for AI context
		recentTrades, err := at.store.Position().GetRecentTrades(at.id, 10)
		if err != nil {
			at.logWarnf("⚠️ Failed to get recent trades: %v", err)
		} else {
			logger.Infof("📊 [%s] Found %d recent closed trades for AI context", at.name, len(recentTrades))
			for _, trade := range recentTrades {
				// Convert Unix timestamps to formatted strings for AI readability
				entryTimeStr := ""
				if trade.EntryTime > 0 {
					entryTimeStr = time.Unix(trade.EntryTime, 0).UTC().Format("01-02 15:04 UTC")
				}
				exitTimeStr := ""
				if trade.ExitTime > 0 {
					exitTimeStr = time.Unix(trade.ExitTime, 0).UTC().Format("01-02 15:04 UTC")
				}

				ctx.RecentOrders = append(ctx.RecentOrders, kernel.RecentOrder{
					Symbol:       trade.Symbol,
					Side:         trade.Side,
					EntryPrice:   trade.EntryPrice,
					ExitPrice:    trade.ExitPrice,
					RealizedPnL:  trade.RealizedPnL,
					PnLPct:       trade.PnLPct,
					EntryTime:    entryTimeStr,
					ExitTime:     exitTimeStr,
					HoldDuration: trade.HoldDuration,
				})
			}
			if at.isHunterV7Strategy() && len(ctx.CandidateCoins) > 0 {
				filtered, blocked := at.filterHunterV7RecentLossCooldown(ctx.CandidateCoins, recentTrades)
				if blocked > 0 {
					logger.Infof("🧊 [%s] Hunter v7 recent-loss cooldown filtered: %d → %d candidates", at.name, len(ctx.CandidateCoins), len(filtered))
					ctx.CandidateCoins = filtered
				}
			}
		}
		// Get trading statistics for AI context
		stats, err := at.store.Position().GetFullStats(at.id)
		if err != nil {
			at.logWarnf("⚠️ Failed to get trading stats: %v", err)
		} else if stats == nil {
			at.logWarnf("⚠️ GetFullStats returned nil")
		} else if stats.TotalTrades == 0 {
			at.logWarnf("⚠️ GetFullStats returned 0 trades")
		} else {
			ctx.TradingStats = &kernel.TradingStats{
				TotalTrades:    stats.TotalTrades,
				WinRate:        stats.WinRate,
				ProfitFactor:   stats.ProfitFactor,
				SharpeRatio:    stats.SharpeRatio,
				TotalPnL:       stats.TotalPnL,
				AvgWin:         stats.AvgWin,
				AvgLoss:        stats.AvgLoss,
				MaxDrawdownPct: stats.MaxDrawdownPct,
			}
			logger.Infof("📈 [%s] Trading stats: %d trades, %.1f%% win rate, PF=%.2f, Sharpe=%.2f, DD=%.1f%%",
				at.name, stats.TotalTrades, stats.WinRate, stats.ProfitFactor, stats.SharpeRatio, stats.MaxDrawdownPct)
		}
	} else {
		at.logWarnf("⚠️ Store is nil, cannot get recent trades")
	}

	// 8. Get quantitative data (if enabled in strategy config)
	if strategyConfig.Indicators.EnableQuantData {
		// Collect symbols to query (candidate coins + position coins)
		symbolsToQuery := make(map[string]bool)
		for _, coin := range candidateCoins {
			symbolsToQuery[coin.Symbol] = true
		}
		for _, pos := range positionInfos {
			symbolsToQuery[pos.Symbol] = true
		}

		symbols := make([]string, 0, len(symbolsToQuery))
		for sym := range symbolsToQuery {
			symbols = append(symbols, sym)
		}

		logger.Infof("📊 [%s] Fetching quantitative data for %d symbols...", at.name, len(symbols))
		ctx.QuantDataMap = at.strategyEngine.FetchQuantDataBatch(symbols)
		logger.Infof("📊 [%s] Successfully fetched quantitative data for %d symbols", at.name, len(ctx.QuantDataMap))
	}

	// 9. Get OI ranking data (market-wide position changes)
	if strategyConfig.Indicators.EnableOIRanking {
		logger.Infof("📊 [%s] Fetching OI ranking data...", at.name)
		ctx.OIRankingData = at.strategyEngine.FetchOIRankingData()
		if ctx.OIRankingData != nil {
			logger.Infof("📊 [%s] OI ranking data ready: %d top, %d low positions",
				at.name, len(ctx.OIRankingData.TopPositions), len(ctx.OIRankingData.LowPositions))
		}
	}

	// 10. Get NetFlow ranking data (market-wide fund flow)
	if strategyConfig.Indicators.EnableNetFlowRanking {
		logger.Infof("💰 [%s] Fetching NetFlow ranking data...", at.name)
		ctx.NetFlowRankingData = at.strategyEngine.FetchNetFlowRankingData()
		if ctx.NetFlowRankingData != nil {
			logger.Infof("💰 [%s] NetFlow ranking data ready: inst_in=%d, inst_out=%d",
				at.name, len(ctx.NetFlowRankingData.InstitutionFutureTop), len(ctx.NetFlowRankingData.InstitutionFutureLow))
		}
	}

	// 11. Get Price ranking data (market-wide gainers/losers)
	if strategyConfig.Indicators.EnablePriceRanking {
		logger.Infof("📈 [%s] Fetching Price ranking data...", at.name)
		ctx.PriceRankingData = at.strategyEngine.FetchPriceRankingData()
		if ctx.PriceRankingData != nil {
			logger.Infof("📈 [%s] Price ranking data ready for %d durations",
				at.name, len(ctx.PriceRankingData.Durations))
		}
	}

	return ctx, nil
}

type plannedPositionRisk struct {
	stopLoss   float64
	takeProfit float64
	tp0Price   float64
	tp1Price   float64
	tp2Price   float64
}

func (at *AutoTrader) latestOpenDecisionRiskByPosition(limit int) map[string]plannedPositionRisk {
	risks := make(map[string]plannedPositionRisk)
	if at == nil || at.store == nil {
		return risks
	}
	if limit <= 0 {
		limit = 50
	}

	records, err := at.store.Decision().GetLatestRecords(at.id, limit)
	if err != nil {
		at.logWarnf("⚠️ Failed to load recent open decision SL/TP: %v", err)
		return risks
	}

	for i := len(records) - 1; i >= 0; i-- {
		record := records[i]
		if record == nil || !record.Success {
			continue
		}
		for _, decision := range record.Decisions {
			side, ok := openDecisionSide(decision.Action)
			if !ok || !decision.Success || decision.ConditionalPending || decision.Symbol == "" {
				continue
			}
			if decision.StopLoss <= 0 && decision.TakeProfit <= 0 {
				continue
			}
			key := positionRiskKey(decision.Symbol, side)
			if _, exists := risks[key]; exists {
				continue
			}
			risks[key] = plannedPositionRisk{
				stopLoss:   decision.StopLoss,
				takeProfit: decision.TakeProfit,
				tp0Price:   decision.HunterV7TP0Price,
				tp1Price:   decision.HunterV7TP1Price,
				tp2Price:   decision.HunterV7TP2Price,
			}
		}
	}

	return risks
}

func openDecisionSide(action string) (string, bool) {
	switch strings.ToLower(action) {
	case "open_long":
		return "LONG", true
	case "open_short":
		return "SHORT", true
	default:
		return "", false
	}
}

func positionRiskKey(symbol, side string) string {
	return strings.ToUpper(symbol) + "_" + strings.ToUpper(side)
}

// sortDecisionsByPriority sorts decisions: close positions first, then open positions, finally hold/wait
// This avoids position stacking overflow when changing positions
func sortDecisionsByPriority(decisions []kernel.Decision) []kernel.Decision {
	if len(decisions) <= 1 {
		return decisions
	}

	// Define priority
	getActionPriority := func(action string) int {
		switch action {
		case "close_long", "close_short", "partial_close", "update_stop_loss", "update_take_profit":
			return 1 // Highest priority: act on existing positions first (U26 actions included)
		case "open_long", "open_short":
			return 2 // Second priority: open positions later
		case "hold", "wait":
			return 3 // Lowest priority: wait
		default:
			return 999 // Unknown actions at the end
		}
	}

	// Copy decision list
	sorted := make([]kernel.Decision, len(decisions))
	copy(sorted, decisions)

	// Sort by priority
	for i := 0; i < len(sorted)-1; i++ {
		for j := i + 1; j < len(sorted); j++ {
			if getActionPriority(sorted[i].Action) > getActionPriority(sorted[j].Action) {
				sorted[i], sorted[j] = sorted[j], sorted[i]
			}
		}
	}

	return sorted
}

func shouldSkipCandidateForRepeatedWait(coin kernel.CandidateCoin, waitCount int) bool {
	if waitCount <= 0 {
		return false
	}
	if coin.V7SetupType == "" {
		return true
	}
	// Candidates from the strategy engine always carry the tier verdict
	// classified with the engine-configured geometry; an empty tier means the
	// coin never went through construction and falls through to skip.
	tier := coin.V7ExecutionTier
	if tier == "EXECUTABLE" && coin.V7ExecutionQuality == "ready" && coin.V7AIPriority >= 55 {
		return false
	}
	if tier == "REVIEWABLE" && coin.V7EntrySignal == "entry_trigger_near" && coin.V7AIPriority >= 45 && coin.V7RiskScore < 55 {
		return false
	}
	if tier == "REVIEWABLE" && coin.V7AIPriority >= 58 && coin.V7TimingScore >= 55 {
		return false
	}
	return true
}

func decisionTriggerForStore(trigger *kernel.DecisionTrigger) *store.DecisionTrigger {
	if trigger == nil {
		return nil
	}
	return &store.DecisionTrigger{
		TriggerPrice:      trigger.TriggerPrice,
		RequiredClose:     trigger.RequiredClose,
		ExpiresInBars:     trigger.ExpiresInBars,
		ActionIfTriggered: trigger.ActionIfTriggered,
	}
}

func (at *AutoTrader) filterHunterV7RecentLossCooldown(candidates []kernel.CandidateCoin, recentTrades []store.RecentTrade) ([]kernel.CandidateCoin, int) {
	if len(candidates) == 0 || len(recentTrades) == 0 {
		return candidates, 0
	}
	// #95: parameters from the resolver (defaults 60 min / 2 losses / 5%;
	// window 0 = off).
	rl := at.resolved().RecentLossCooldown
	if !rl.Enabled {
		return candidates, 0
	}
	lossesByKey := make(map[string]int)
	now := time.Now().Unix()
	cooldownWindowSec := int64(rl.WindowMinutes) * 60
	for _, trade := range recentTrades {
		if trade.Symbol == "" || trade.Side == "" || trade.ExitTime <= 0 {
			continue
		}
		if now-trade.ExitTime > cooldownWindowSec {
			continue
		}
		if trade.PnLPct > -rl.LossPct {
			continue
		}
		key := market.Normalize(trade.Symbol) + "|" + strings.ToUpper(trade.Side)
		lossesByKey[key]++
	}
	if len(lossesByKey) == 0 {
		return candidates, 0
	}
	filtered := make([]kernel.CandidateCoin, 0, len(candidates))
	blocked := 0
	for _, coin := range candidates {
		key := market.Normalize(coin.Symbol) + "|" + strings.ToUpper(coin.Direction)
		if lossesByKey[key] >= rl.MinLosses {
			blocked++
			logger.Infof("🧊 [%s] Hunter v7 same-symbol loss cooldown: skipping %s %s after %d recent losses",
				at.name, coin.Symbol, coin.Direction, lossesByKey[key])
			continue
		}
		filtered = append(filtered, coin)
	}
	return filtered, blocked
}

func shouldIgnoreStaleFailedOpenCooldown(reason string) bool {
	reason = strings.ToLower(reason)
	return strings.Contains(reason, "price not near entry-zone upper/retest area")
}

// checkClaw402Balance checks USDC balance and logs warnings if low
func (at *AutoTrader) checkClaw402Balance() {
	scanMinutes := int(at.config.ScanInterval.Minutes())
	if scanMinutes <= 0 {
		scanMinutes = 3
	}
	dailyCost, _ := store.EstimateRunway(1.0, at.config.CustomModelName, scanMinutes)
	logger.Infof("💰 [%s] Estimated daily AI cost: ~$%.2f (model: %s, interval: %dm)",
		at.name, dailyCost, at.config.CustomModelName, scanMinutes)

	if at.claw402WalletAddr != "" {
		balance, err := wallet.QueryUSDCBalance(at.claw402WalletAddr)
		if err != nil {
			at.logWarnf("⚠️ Failed to query USDC balance: %v", err)
			return
		}

		if balance < 1.0 {
			at.logWarnf("⚠️ Low USDC balance: $%.2f — AI may stop soon!", balance)
		}
		if balance <= 0 {
			at.logErrorf("🚨 USDC balance is ZERO — AI calls will fail!")
		}

		runway := float64(0)
		if dailyCost > 0 {
			runway = balance / dailyCost
		}
		logger.Infof("💰 [%s] USDC Balance: $%.2f | Daily AI cost: ~$%.2f | Runway: ~%.1f days",
			at.name, balance, dailyCost, runway)
	}
}

// applyAIDecisionToRecord copies the AI reply into the cycle's decision
// record, also when the reply was rejected (for debugging). #94 / AUD-B8:
// the X2 instrumentation (chosen_rank, E+R count) is recorded here on every
// record.
// recordAICharge books one AI charge for a round that called the AI,
// whatever the decision outcome. A round the backend decided without an AI
// call (kernel.FullDecision.AINotCalled, e.g. a #111 S2 prompt-contract
// stop) books none.
func (at *AutoTrader) recordAICharge(aiDecision *kernel.FullDecision) {
	if aiDecision == nil || aiDecision.AINotCalled || at.store == nil {
		return
	}
	if chargeErr := at.store.AICharge().Record(at.id, at.aiModel, at.config.AIModel); chargeErr != nil {
		at.logWarnf("⚠️ Failed to record AI charge: %v", chargeErr)
	}
}

// noteAISuccess resets the AI failure counter and leaves safe mode after a
// round in which the AI answered. A round decided without an AI call
// (kernel.FullDecision.AINotCalled, #111 S2) is not evidence that the AI
// recovered, so it changes neither.
func (at *AutoTrader) noteAISuccess(aiDecision *kernel.FullDecision) {
	if aiDecision != nil && aiDecision.AINotCalled {
		return
	}
	if at.consecutiveAIFailures > 0 {
		at.logInfof("✅ AI recovered after %d consecutive failures", at.consecutiveAIFailures)
	}
	at.consecutiveAIFailures = 0
	if at.safeMode {
		at.logInfof("🛡️ SAFE MODE DEACTIVATED — AI is working again. Resuming normal trading.")
		at.safeMode = false
		at.safeModeReason = ""
	}
}

// firstOpenWhyThisCouldFail is the decision record's why_this_could_fail
// column value (#111 S3): the first open's non-empty value, counting an open
// the validator demoted (RejectedAction), else nil (NULL).
func firstOpenWhyThisCouldFail(decisions []kernel.Decision) *string {
	for _, d := range decisions {
		open := d.Action == "open_long" || d.Action == "open_short" || d.RejectedAction == "open_long" || d.RejectedAction == "open_short"
		if open && d.WhyThisCouldFail != "" {
			v := string(d.WhyThisCouldFail)
			return &v
		}
	}
	return nil
}

func applyAIDecisionToRecord(record *store.DecisionRecord, aiDecision *kernel.FullDecision) {
	if record == nil || aiDecision == nil {
		return
	}
	record.SystemPrompt = aiDecision.SystemPrompt // Save system prompt
	record.InputPrompt = aiDecision.UserPrompt
	record.CoTTrace = aiDecision.CoTTrace
	record.RawResponse = aiDecision.RawResponse // Save raw AI response for debugging
	record.ERCount = aiDecision.HunterV7ERCount
	record.ChosenRank = aiDecision.HunterV7ChosenRank
	record.WhyThisCouldFail = firstOpenWhyThisCouldFail(aiDecision.Decisions)
	if len(aiDecision.Decisions) > 0 {
		decisionJSON, _ := json.MarshalIndent(aiDecision.Decisions, "", "  ")
		record.DecisionJSON = string(decisionJSON)
	}
}
