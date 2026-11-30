package kernel

import (
	"strings"
	"time"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// HunterV7RegimeVetoRecorder receives one structured diagnostic record whenever
// a Hunter v7 candidate marked counter-trend (regime_against_direction) has its
// direct MARKET open route closed at assembly or prompt_final (U13).
// Mirrors HunterV7RRVerdictRecorder (U1).
type HunterV7RegimeVetoRecorder func(record store.HunterV7RegimeVetoRecord)

// HunterV7CandidateCounterTrend reads the existing regime_against_direction
// marker computed by provider/local/hunter_v7_risk.go (AssessV7Risk:72-77) and
// carried on CandidateCoin.V7RiskTags (kernel/engine.go:781).
//
// It does NOT recompute or alter regime detection. Returns (isCounterTrend, markerKnown):
//   - (true, true):  V7RiskTags carries "regime_against_direction".
//   - (false, false): marker is absent AND regime risk evaluation is absent or
//     did not run (empty V7MarketRegime or T2 stack, which bypasses AssessV7Risk).
//     Callers MUST treat absent/unknown as NOT counter-trend and log at debug.
//   - (false, true): regime risk evaluation ran on native stack with non-empty
//     V7MarketRegime and did not emit regime_against_direction (trend-aligned or
//     regime-neutral).
func HunterV7CandidateCounterTrend(coin CandidateCoin) (isCounterTrend bool, markerKnown bool) {
	if containsStringValue(coin.V7RiskTags, store.V7RiskTagRegimeAgainstDirection) {
		return true, true
	}
	if strings.TrimSpace(coin.V7MarketRegime) == "" || coin.V7Stack == local.V7StackT2 {
		return false, false
	}
	return false, true
}

// HunterV7CandidateHasMarketOpenRegimeVeto reports whether an open-reviewable
// candidate (EXECUTABLE or REVIEWABLE, not already stamped as conditional) is
// marked counter-trend by regime_against_direction and therefore barred from
// direct MARKET opens under U13.
func HunterV7CandidateHasMarketOpenRegimeVeto(coin CandidateCoin) bool {
	if coin.V7ConditionalEntry {
		return false
	}
	if !strings.EqualFold(coin.V7ExecutionTier, "EXECUTABLE") && !strings.EqualFold(coin.V7ExecutionTier, "REVIEWABLE") {
		return false
	}
	isCT, _ := HunterV7CandidateCounterTrend(coin)
	return isCT
}

// BuildHunterV7RegimeVetoRecord constructs a structured U13 verdict record
// (stage + reason, same pattern as U1 HunterV7RRVerdictRecord) for post-hoc
// scoring and auditability.
func BuildHunterV7RegimeVetoRecord(coin CandidateCoin, conditionalEntryEnabled bool, stage, action string, cycleNum int, ts time.Time) store.HunterV7RegimeVetoRecord {
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return store.HunterV7RegimeVetoRecord{
		CycleNumber:             cycleNum,
		Timestamp:               ts,
		Stage:                   stage,
		Symbol:                  coin.Symbol,
		Direction:               coin.Direction,
		SetupType:               coin.V7SetupType,
		SignalID:                coin.V7SignalID,
		Stack:                   coin.V7Stack,
		SignalClass:             coin.V7SignalClass,
		ExecutionTier:           coin.V7ExecutionTier,
		TierReason:              coin.V7TierReason,
		MarketRegime:            coin.V7MarketRegime,
		MarkerTag:               store.V7RiskTagRegimeAgainstDirection,
		ConditionalEntryEnabled: conditionalEntryEnabled,
		ConditionalCandidate:    coin.V7ConditionalEntry,
		Action:                  action,
		Reason:                  store.V7BlockedReasonCounterTrendMarketOpenForbidden,
	}
}

func buildHunterV7RegimeVetoRecord(coin CandidateCoin, geometry HunterV7ExecutionGeometry, stage string, cycleNum int, ts time.Time) store.HunterV7RegimeVetoRecord {
	return BuildHunterV7RegimeVetoRecord(coin, geometry.ConditionalEntryEnabled, stage, "", cycleNum, ts)
}

// SetV7RegimeVetoRecorder installs the optional callback that persists
// structured U13 counter-trend market-open veto verdicts at assembly and
// prompt_final stages.
func (e *StrategyEngine) SetV7RegimeVetoRecorder(recorder HunterV7RegimeVetoRecorder) {
	if e != nil {
		e.v7RegimeVetoRecorder = recorder
	}
}

func (e *StrategyEngine) recordV7RegimeVetoVerdicts(candidates []CandidateCoin, stage string, cycleNum int, ts time.Time) {
	if len(candidates) == 0 {
		return
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	for i := range candidates {
		if candidates[i].V7RegimeVetoVerdict == nil {
			continue
		}
		rec := *candidates[i].V7RegimeVetoVerdict
		rec.Stage = stage
		rec.CycleNumber = cycleNum
		rec.Timestamp = ts
		candidates[i].V7RegimeVetoVerdict = &rec
		if e != nil && e.v7RegimeVetoRecorder != nil {
			e.v7RegimeVetoRecorder(rec)
		}
	}
}

func cloneHunterV7RegimeVetoVerdict(in *store.HunterV7RegimeVetoRecord) *store.HunterV7RegimeVetoRecord {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}
