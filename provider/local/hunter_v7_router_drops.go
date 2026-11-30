package local

// ============================================================================
// Hunter v7 — Router drop attribution (U17b)
// ============================================================================
// Every signal the router removes on the way to the LLM-facing output gets
// an exact first-failing-stage reason. The reasons travel out of the router
// on V7RouteResult.DroppedSignals (and V7ScoreResult.DroppedSignals) so the
// kernel persistence layer can stamp ExecutionTier="REJECTED" with the
// precise TierReason/BlockedGate instead of leaving ExecutionTier blank
// (the pre-U17b BLANK state). The four-tier enum is unchanged: router
// drops are REJECTED with a distinct reason, never a new tier.

// V7RouterDropReason is one router stage that removed a signal.
type V7RouterDropReason string

const (
	// V7RouterDropMinPriority: filterV7SignalsForLLMPriority dropped the
	// row for AIPriority < MinAIPriority (conflict_watch rows are exempt
	// and never carry this reason).
	V7RouterDropMinPriority V7RouterDropReason = "router_min_priority"
	// V7RouterDropCorrelationCap: applyV7CorrelationFilter dropped the
	// row for exceeding the per-theme cap (CorrelationMaxPerTheme).
	V7RouterDropCorrelationCap V7RouterDropReason = "router_correlation_cap"
	// V7RouterDropMaxOutputCap: capV7SignalsForLLM (diversify to
	// MaxOutput) dropped the row.
	V7RouterDropMaxOutputCap V7RouterDropReason = "router_max_output_cap"
	// V7RouterDropFinalConflict: ResolveV7Conflicts dropped the row (same
	// symbol, opposite direction, or a lower-priority same-direction
	// duplicate). Conflict losers never reach RawSignals, so this reason
	// is visible on V7RouteResult.DroppedSignals only, never as a
	// persisted record.
	V7RouterDropFinalConflict V7RouterDropReason = "router_final_conflict"
	// V7RouterDropDirectionFiltered: the kernel assembly
	// (AssembleHunterV7CandidateCoins) dropped the row because its
	// direction does not match the configured HunterDirection. This
	// stage lives in the kernel, not the router; the router never emits
	// this reason, the kernel stamps it in BuildHunterV7SignalRecordsTagged.
	V7RouterDropDirectionFiltered V7RouterDropReason = "router_direction_filtered"
)

// V7RouterDropReasons returns every router drop reason. The U17b sentinel
// test asserts this set is exactly the five audit reasons: a future router
// drop stage with no reason mapping must extend this list and the test.
func V7RouterDropReasons() []V7RouterDropReason {
	return []V7RouterDropReason{
		V7RouterDropMinPriority,
		V7RouterDropCorrelationCap,
		V7RouterDropMaxOutputCap,
		V7RouterDropFinalConflict,
		V7RouterDropDirectionFiltered,
	}
}

// V7DroppedSignal is one router-removed signal with its exact reason.
type V7DroppedSignal struct {
	Signal V7SignalOutput
	Reason V7RouterDropReason
}

// V7RouterDropKey identifies a signal for drop attribution. Direction is
// part of the key: the same setup can fire LONG and SHORT on one symbol
// (range_expansion_event) and the two directions are different rows.
func V7RouterDropKey(sig V7SignalOutput) string {
	return sig.Symbol + "|" + string(sig.SetupType) + "|" + string(sig.Direction)
}

// IsRouterDropped reports whether a persisted record is a router-dropped
// row: Tier REJECTED with one of the five U17b reasons, or a legacy BLANK
// row (pre-U17b: Tier "" — the audit proved 100% of BLANK rows are router
// drops). Module-rejected and post-tier REJECTED rows are not router drops.
func (r V7SignalRecord) IsRouterDropped() bool {
	if r.Tier == "" {
		return true
	}
	for _, reason := range V7RouterDropReasons() {
		if r.TierReason == string(reason) || r.BlockedGate == string(reason) {
			return true
		}
	}
	return false
}

// v7RouterDroppedSignals returns the rows in before that are missing from
// after, each stamped with reason (first-failing-stage attribution: the
// caller diffs one stage at a time). Rows with Status==Filtered are
// skipped: they were already dead by the risk/liquidity passes and the
// persistence layer stamps them router_filtered, not a stage reason.
func v7RouterDroppedSignals(before, after []V7SignalOutput, reason V7RouterDropReason) []V7DroppedSignal {
	remaining := make(map[string]int, len(after))
	for _, sig := range after {
		remaining[V7RouterDropKey(sig)]++
	}
	var dropped []V7DroppedSignal
	for _, sig := range before {
		if sig.Status == V7StatusFiltered {
			continue
		}
		key := V7RouterDropKey(sig)
		if remaining[key] > 0 {
			remaining[key]--
			continue
		}
		dropped = append(dropped, V7DroppedSignal{Signal: sig, Reason: reason})
	}
	return dropped
}

// RouteV7SignalsForLLM runs the U17a-ordered LLM-facing filter chain
// (priority -> correlation -> MaxOutput diversify) and returns the
// survivors plus first-failing-stage drop reasons for every row the chain
// removes. RouteDetailed uses this so the chain is implemented once; tests
// (including the Run-2 replay) call it directly on stored signals.
func RouteV7SignalsForLLM(allSignals []V7SignalOutput, cfg V7Config) ([]V7SignalOutput, []V7DroppedSignal) {
	prio := filterV7SignalsForLLMPriority(allSignals, cfg)
	dropped := v7RouterDroppedSignals(allSignals, prio, V7RouterDropMinPriority)
	corr := applyV7CorrelationFilter(prio, cfg)
	dropped = append(dropped, v7RouterDroppedSignals(prio, corr, V7RouterDropCorrelationCap)...)
	confirmed := capV7SignalsForLLM(corr, cfg)
	dropped = append(dropped, v7RouterDroppedSignals(corr, confirmed, V7RouterDropMaxOutputCap)...)
	return confirmed, dropped
}

// v7RouterDropCounts summarizes dropped rows per reason for diagnostics.
func v7RouterDropCounts(dropped []V7DroppedSignal) map[V7RouterDropReason]int {
	counts := make(map[V7RouterDropReason]int, len(dropped))
	for _, d := range dropped {
		counts[d.Reason]++
	}
	return counts
}
