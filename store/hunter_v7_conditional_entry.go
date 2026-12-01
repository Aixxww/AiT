package store

// U9: TRIGGER-class conditional entry (plan §3.3, §6.2 "Execution: trigger
// entry"; owner decision 2026-11-18: option A, backend trigger check on
// every completed 1-minute candle, default off).
//
// When enabled, a Task-2 candidate of a conditional class that is still
// WATCH or ARMED (its price has not reached the trigger) is reviewable with
// entry permission "conditional_on_trigger". An approved open is not sent
// to the exchange: the trader keeps it as a pending entry and opens it,
// through the normal open path, on the first completed 1m candle that
// closes through the trigger. A candle that touches the invalidation first
// cancels it, and it expires after MaxPendingMinutes. Pending entries live
// in memory only, so a restart drops them (they are never re-executed).

// V7ConditionalEntryConfig is HunterConfig.V7ConditionalEntry.
type V7ConditionalEntryConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// Classes are the signal classes that may enter conditionally.
	Classes []string `json:"classes,omitempty"`
	// MaxPendingMinutes is a pending entry's lifetime.
	MaxPendingMinutes float64 `json:"max_pending_minutes,omitempty"`
	// CheckIntervalSeconds is how often the trader looks for newly
	// completed 1m candles (the entry delay after a candle closes).
	CheckIntervalSeconds float64 `json:"check_interval_seconds,omitempty"`
}

// Defaults.
var DefaultV7ConditionalEntryClasses = []string{V7ClassTrigger}

const (
	// DefaultV7ConditionalEntryMaxPendingMinutes equals the T2 WATCH event
	// lifetime (scanner spec 5.2: 2 h), the longest a not-yet-triggered
	// event stays live.
	DefaultV7ConditionalEntryMaxPendingMinutes = 120
	// DefaultV7ConditionalEntryCheckIntervalSeconds keeps the delay after a
	// candle closes well inside one candle.
	DefaultV7ConditionalEntryCheckIntervalSeconds = 10

	// V7BlockedReasonReroutedConditionalEntry marks a decision action whose
	// confirmation-only guard veto was rerouted into a U9 pending conditional
	// entry (P0-2).
	V7BlockedReasonReroutedConditionalEntry = "rerouted_conditional_entry"
	// V7BlockedReasonConditionalRerouteDisabled marks an eligible guard-veto
	// reroute attempt that stayed fail-closed because v7_conditional_entry is
	// disabled in the strategy config.
	V7BlockedReasonConditionalRerouteDisabled = "reroute_conditional_entry_disabled"
	// V7BlockedReasonConditionalRerouteFailed marks an eligible guard-veto
	// reroute attempt that failed conditional registration (e.g., armed
	// daily-loss breaker, max positions, drift/RR at trigger, duplicate).
	V7BlockedReasonConditionalRerouteFailed = "reroute_conditional_entry_failed"
	// LifecycleEntrySourceGuardConfirmReroute identifies a persisted
	// PositionLifecycle pending_entry row registered via P0-2 guard-veto reroute.
	LifecycleEntrySourceGuardConfirmReroute = "rerouted_conditional_entry"

	// V7BlockedReasonLadderReboundConditional marks a decision action
	// registered as a U9 pullback conditional entry from a native ladder
	// rebound_pending candidate (U11 / P1-1).
	V7BlockedReasonLadderReboundConditional = "ladder_rebound_pullback_conditional"
	// LifecycleEntrySourceLadderReboundPullback identifies a persisted
	// PositionLifecycle pending_entry row registered via the U11/P1-1 ladder
	// rebound pullback conditional path.
	LifecycleEntrySourceLadderReboundPullback = "ladder_rebound_pullback"
	// V7ConditionalModePullbackRejection identifies a pending conditional entry
	// that fires only when BOTH zone re-entry and a closed-bar rejection
	// confirmation occur on 5m/15m closed bars (U11 / P1-1).
	V7ConditionalModePullbackRejection = "pullback_zone_reentry_rejection"

	// U12 / P1-3: shadow accounting markers for LLM-chosen conditional entries
	// (open_* carrying a valid trigger object on a non-stamped candidate when
	// the sole blocker is unconfirmed closed bar or temporary out-of-zone).
	// Distinct from #162 stamps (""), U9 P0-2 reroutes ("rerouted_conditional_entry"),
	// and U11 ladder rebound pullbacks ("ladder_rebound_pullback").
	V7BlockedReasonLLMTriggerConditional         = "llm_trigger_conditional"
	V7BlockedReasonLLMTriggerConditionalDisabled = "llm_trigger_conditional_disabled"
	V7BlockedReasonLLMTriggerInvalid             = "llm_trigger_invalid"
	V7BlockedReasonLLMTriggerConditionalFailed   = "llm_trigger_conditional_failed"
	LifecycleEntrySourceLLMTriggerConditional    = "llm_trigger_conditional"

	// U27: extension late-stage conditional entries. A native candidate that
	// is EXECUTABLE but carries directional-extension risk tags with a
	// sub-70 timing score is stamped at assembly; an approved open registers
	// as a pending entry that fills only on a closed bar beyond the entry
	// zone's continuation edge (a fresh leg), never as a mid-zone market
	// chase.
	LifecycleEntrySourceExtensionLateStage = "extension_late_stage"
	// V7ConditionalModeExtensionFreshLeg identifies a pending conditional
	// entry stamped by the U27 extension rule.
	V7ConditionalModeExtensionFreshLeg = "extension_fresh_leg_cross"
)

// EffectiveV7ConditionalEntry returns the config with defaults filled in
// (Enabled stays false unless set).
func EffectiveV7ConditionalEntry(c *V7ConditionalEntryConfig) V7ConditionalEntryConfig {
	out := V7ConditionalEntryConfig{}
	if c != nil {
		out = *c
	}
	if len(out.Classes) == 0 {
		out.Classes = append([]string(nil), DefaultV7ConditionalEntryClasses...)
	}
	if out.MaxPendingMinutes <= 0 {
		out.MaxPendingMinutes = DefaultV7ConditionalEntryMaxPendingMinutes
	}
	if out.CheckIntervalSeconds <= 0 {
		out.CheckIntervalSeconds = DefaultV7ConditionalEntryCheckIntervalSeconds
	}
	return out
}

// ClassSet returns the enabled classes as a set (empty when disabled).
func (c V7ConditionalEntryConfig) ClassSet() map[string]bool {
	out := map[string]bool{}
	if !c.Enabled {
		return out
	}
	for _, cl := range c.Classes {
		out[cl] = true
	}
	return out
}
