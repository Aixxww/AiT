package kernel

import (
	"strings"
	"testing"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// --- U17b: router-drop persistence -----------------------------------------

// u17bSignal builds a minimal native signal row.
func u17bSignal(symbol string, setup local.V7SetupType, dir local.V7Direction, priority float64) local.V7SignalOutput {
	return local.V7SignalOutput{
		Symbol: symbol, SetupType: setup, Direction: dir,
		Status: local.V7StatusCandidate, AIPriority: priority,
		MarketRegime: local.V7RegimeTrendUp,
	}
}

// u17bCandidate builds the tiered candidate for a survivor row.
func u17bCandidate(sig local.V7SignalOutput, tier string) CandidateCoin {
	return CandidateCoin{
		Symbol: sig.Symbol, Direction: string(sig.Direction),
		V7SetupType: string(sig.SetupType), V7ExecutionTier: tier,
		V7TierReason: "tier_" + tier, V7Status: string(sig.Status),
	}
}

// TestU17b_PersistenceReasons stamps each of the five router drop reasons
// through BuildHunterV7SignalRecordsTagged and asserts Tier=REJECTED with
// the exact TierReason/BlockedGate.
func TestU17b_PersistenceReasons(t *testing.T) {
	// One survivor (in the candidate map) plus one dropped row per reason.
	survivor := u17bSignal("KEEPUSDT", local.V7SetupLeaderMomentumLong, local.V7DirLong, 90)
	rows := []local.V7SignalOutput{survivor}
	drops := []local.V7DroppedSignal{}
	for _, tc := range []struct {
		symbol string
		setup  local.V7SetupType
		dir    local.V7Direction
		reason local.V7RouterDropReason
	}{
		{"MINUSDT", local.V7SetupLeaderMomentumLong, local.V7DirLong, local.V7RouterDropMinPriority},
		{"CORUSDT", local.V7SetupTrendBreakoutLong, local.V7DirLong, local.V7RouterDropCorrelationCap},
		{"MAXUSDT", local.V7SetupPullbackLong, local.V7DirLong, local.V7RouterDropMaxOutputCap},
		{"CONUSDT", local.V7SetupAltLadderShort, local.V7DirShort, local.V7RouterDropFinalConflict},
	} {
		sig := u17bSignal(tc.symbol, tc.setup, tc.dir, 80)
		rows = append(rows, sig)
		drops = append(drops, local.V7DroppedSignal{Signal: sig, Reason: tc.reason})
	}
	// Direction-filtered row: survives the router (no drop entry) but its
	// direction mismatches the configured assembly direction.
	dirSig := u17bSignal("DIRUSDT", local.V7SetupLeaderMomentumLong, local.V7DirShort, 85)
	rows = append(rows, dirSig)

	opts := DefaultHunterV7RecordTagOptions()
	opts.RouterDropReasons = hunterV7RouterDropReasonMap(drops)
	opts.HunterDirection = "LONG"
	recs := BuildHunterV7SignalRecordsTagged(rows, []CandidateCoin{u17bCandidate(survivor, "REVIEWABLE")}, opts)
	if len(recs) != len(rows) {
		t.Fatalf("records = %d, want %d", len(recs), len(rows))
	}
	bySymbol := map[string]local.V7SignalRecord{}
	for _, r := range recs {
		bySymbol[r.Signal.Symbol] = r
	}
	if got := bySymbol["KEEPUSDT"]; got.Tier != "REVIEWABLE" {
		t.Fatalf("survivor tier = %s, want REVIEWABLE", got.Tier)
	}
	for _, tc := range []struct {
		symbol, reason string
	}{
		{"MINUSDT", "router_min_priority"},
		{"CORUSDT", "router_correlation_cap"},
		{"MAXUSDT", "router_max_output_cap"},
		{"CONUSDT", "router_final_conflict"},
		{"DIRUSDT", "router_direction_filtered"},
	} {
		rec := bySymbol[tc.symbol]
		if rec.Tier != "REJECTED" || rec.TierReason != tc.reason || rec.BlockedGate != tc.reason {
			t.Fatalf("%s: tier=%q reason=%q gate=%q, want REJECTED/%s/%s",
				tc.symbol, rec.Tier, rec.TierReason, rec.BlockedGate, tc.reason, tc.reason)
		}
	}
}

// TestU17b_PersistenceNoBlank covers every else-branch path and asserts
// ExecutionTier is never "" (BLANK elimination), including the legacy
// fallback when no drop attribution is available (old callers).
func TestU17b_PersistenceNoBlank(t *testing.T) {
	sigs := []local.V7SignalOutput{
		{Symbol: "NOMATCH", SetupType: local.V7SetupModuleNoMatch, Direction: local.V7DirLong, Status: local.V7StatusFiltered},
		u17bSignal("CAND", local.V7SetupLeaderMomentumLong, local.V7DirLong, 90),
		{Symbol: "FILT", SetupType: local.V7SetupLeaderMomentumLong, Direction: local.V7DirLong, Status: local.V7StatusFiltered, AIPriority: 95},
		u17bSignal("NODROP", local.V7SetupLeaderMomentumLong, local.V7DirLong, 80),
	}
	cands := []CandidateCoin{u17bCandidate(sigs[1], "WATCH")}
	// No drop map, no direction: the legacy fallback must still stamp
	// REJECTED, never "".
	recs := BuildHunterV7SignalRecordsTagged(sigs, cands, DefaultHunterV7RecordTagOptions())
	for _, r := range recs {
		if r.Tier == "" {
			t.Fatalf("BLANK tier remains for %s (setup %s)", r.Signal.Symbol, r.Signal.SetupType)
		}
	}
	bySymbol := map[string]local.V7SignalRecord{}
	for _, r := range recs {
		bySymbol[r.Signal.Symbol] = r
	}
	if got := bySymbol["NOMATCH"]; got.Tier != "REJECTED" || got.TierReason != "module_no_match" {
		t.Fatalf("NOMATCH: tier=%q reason=%q", got.Tier, got.TierReason)
	}
	if got := bySymbol["FILT"]; got.Tier != "REJECTED" || got.TierReason != "router_filtered" {
		t.Fatalf("FILT: tier=%q reason=%q", got.Tier, got.TierReason)
	}
	if got := bySymbol["NODROP"]; got.Tier != "REJECTED" || got.TierReason != "router_priority_filtered" {
		t.Fatalf("NODROP fallback: tier=%q reason=%q", got.Tier, got.TierReason)
	}
	// Direction "BOTH" (and "") means no direction filtering: the same
	// row keeps the legacy fallback instead of router_direction_filtered.
	for _, dir := range []string{"BOTH", ""} {
		opts := DefaultHunterV7RecordTagOptions()
		opts.HunterDirection = dir
		recs := BuildHunterV7SignalRecordsTagged(sigs[3:], nil, opts)
		if recs[0].TierReason != "router_priority_filtered" {
			t.Fatalf("direction %q: reason = %q, want legacy fallback", dir, recs[0].TierReason)
		}
	}
}

// TestU17b_PersistencePnLSafety: router-dropped rows keep outcome_source
// watch_audit but are never tracked (Tier REJECTED, not WATCH), so the
// PnL win-rate denominators stay clean.
func TestU17b_PersistencePnLSafety(t *testing.T) {
	sig := u17bSignal("DROPUSDT", local.V7SetupLeaderMomentumLong, local.V7DirLong, 80)
	opts := DefaultHunterV7RecordTagOptions()
	opts.RouterDropReasons = hunterV7RouterDropReasonMap([]local.V7DroppedSignal{
		{Signal: sig, Reason: local.V7RouterDropCorrelationCap},
	})
	recs := BuildHunterV7SignalRecordsTagged([]local.V7SignalOutput{sig}, nil, opts)
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	rec := recs[0]
	if rec.Tags.OutcomeSource != store.V7OutcomeSourceWatchAudit {
		t.Fatalf("outcome_source = %q, want watch_audit", rec.Tags.OutcomeSource)
	}
	if HunterV7ShouldTrackRecord(rec, true) || HunterV7ShouldTrackSignal(rec) {
		t.Fatalf("router-dropped row must never be tracked")
	}
}

// TestU17b_StateCodeNeverDash: a persisted router-dropped row renders its
// real tier (REJECTED) in the state code, never "-".
func TestU17b_StateCodeNeverDash(t *testing.T) {
	sig := u17bSignal("DROPUSDT", local.V7SetupLeaderMomentumLong, local.V7DirLong, 80)
	code := hunterV7SignalStateCode(sig, "")
	if !strings.Contains(code, "|REJECTED|") {
		t.Fatalf("state code with empty tier = %q, want |REJECTED|", code)
	}
	if strings.Contains(code, "|-|") {
		t.Fatalf("state code must not contain a '-' tier: %q", code)
	}
	// The generic empty-fields rendering is untouched (S4 golden).
	if got := hunterV7StateCode(hunterV7StateCodeFields{}); got != "V7|-|-|-|-|P0|S0/T0/F0/L0/R0|-|-" {
		t.Fatalf("empty state code changed: %q", got)
	}
}

// TestU17b_ReasonSetsAgree is the cross-layer sentinel: the store-side
// router-drop predicate (string set, store cannot import local) must agree
// with the local reason constants on every reason, on the legacy BLANK
// case, and on non-drop reasons.
func TestU17b_ReasonSetsAgree(t *testing.T) {
	for _, reason := range local.V7RouterDropReasons() {
		localRec := local.V7SignalRecord{Tier: "REJECTED", TierReason: string(reason), BlockedGate: string(reason)}
		if !localRec.IsRouterDropped() {
			t.Fatalf("local: reason %s not router-dropped", reason)
		}
		storeRec := store.HunterV7SignalRecord{ExecutionTier: "REJECTED", TierReason: string(reason), BlockedGate: string(reason)}
		if !storeRec.IsRouterDropped() {
			t.Fatalf("store: reason %s not router-dropped", reason)
		}
	}
	// Legacy BLANK agrees on both layers.
	if !(&local.V7SignalRecord{Tier: ""}).IsRouterDropped() {
		t.Fatalf("local: legacy BLANK not router-dropped")
	}
	if !(&store.HunterV7SignalRecord{ExecutionTier: ""}).IsRouterDropped() {
		t.Fatalf("store: legacy BLANK not router-dropped")
	}
	// Non-drops agree on both layers.
	for _, tc := range []struct{ tier, reason string }{
		{"REJECTED", "module_no_match"},
		{"REJECTED", "router_filtered"},
		{"REJECTED", "kernel_tier_rejected:rr_below_floor"},
		{"REVIEWABLE", ""},
		{"WATCH", ""},
	} {
		if (&local.V7SignalRecord{Tier: tc.tier, TierReason: tc.reason}).IsRouterDropped() {
			t.Fatalf("local: %+v should not be router-dropped", tc)
		}
		if (&store.HunterV7SignalRecord{ExecutionTier: tc.tier, TierReason: tc.reason}).IsRouterDropped() {
			t.Fatalf("store: %+v should not be router-dropped", tc)
		}
	}
}
