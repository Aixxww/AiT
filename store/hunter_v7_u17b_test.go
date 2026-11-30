package store

import (
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// --- U17b: dashboard attribution cleanup -----------------------------------

func u17bTestDB(t *testing.T) *HunterV7SignalStore {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&HunterV7SignalRecord{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewHunterV7SignalStore(db)
}

// TestU17b_LatestCycleSummarySeparatesRouterDrops: router-dropped rows are
// counted separately by exact reason instead of being conflated with
// module-rejected rows, while still counting under TierCounts["REJECTED"].
func TestU17b_LatestCycleSummarySeparatesRouterDrops(t *testing.T) {
	s := u17bTestDB(t)
	ts := time.Now().UTC().Truncate(time.Second)
	records := []HunterV7SignalRecord{
		{CycleNumber: 7, Timestamp: ts, Symbol: "A", Direction: "LONG", SetupType: "a", Status: "candidate", ExecutionTier: "EXECUTABLE", DataQuality: "GOOD"},
		{CycleNumber: 7, Timestamp: ts, Symbol: "B", Direction: "SHORT", SetupType: "b", Status: "candidate", ExecutionTier: "REJECTED", TierReason: "router_min_priority", BlockedGate: "router_min_priority", DataQuality: "GOOD"},
		{CycleNumber: 7, Timestamp: ts, Symbol: "C", Direction: "LONG", SetupType: "c", Status: "candidate", ExecutionTier: "REJECTED", TierReason: "router_correlation_cap", BlockedGate: "router_correlation_cap", DataQuality: "GOOD"},
		{CycleNumber: 7, Timestamp: ts, Symbol: "D", Direction: "LONG", SetupType: "d", Status: "filtered", ExecutionTier: "REJECTED", TierReason: "module_no_match", BlockedGate: "module_no_match", DataQuality: "GOOD"},
		// Legacy BLANK row (pre-U17b): still counts as router-dropped.
		{CycleNumber: 7, Timestamp: ts, Symbol: "E", Direction: "SHORT", SetupType: "e", Status: "candidate", ExecutionTier: "", BlockedGate: "router_priority_filtered", DataQuality: "GOOD"},
	}
	if err := s.CreateBatch(records); err != nil {
		t.Fatalf("create: %v", err)
	}
	summary, err := s.LatestCycleSummary()
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if summary.Records != 5 {
		t.Fatalf("records = %d, want 5", summary.Records)
	}
	if summary.TierCounts["EXECUTABLE"] != 1 || summary.TierCounts["REJECTED"] != 4 {
		t.Fatalf("tier counts = %v, want EXECUTABLE=1 REJECTED=4", summary.TierCounts)
	}
	if summary.RouterDroppedTotal != 3 {
		t.Fatalf("router dropped total = %d, want 3 (2 new + 1 legacy BLANK)", summary.RouterDroppedTotal)
	}
	if summary.RouterDroppedCounts["router_min_priority"] != 1 || summary.RouterDroppedCounts["router_correlation_cap"] != 1 || summary.RouterDroppedCounts["router_priority_filtered"] != 1 {
		t.Fatalf("router dropped counts = %v", summary.RouterDroppedCounts)
	}
	if _, ok := summary.RouterDroppedCounts["module_no_match"]; ok {
		t.Fatalf("module_no_match must not be counted as router-dropped: %v", summary.RouterDroppedCounts)
	}
}

// TestU17b_RecentSignalsLegacyBlankRanksAsRejected: a legacy "" row (same
// timestamp, highest priority) must not sort below REJECTED rows.
func TestU17b_RecentSignalsLegacyBlankRanksAsRejected(t *testing.T) {
	s := u17bTestDB(t)
	ts := time.Now().UTC().Truncate(time.Second)
	records := []HunterV7SignalRecord{
		{CycleNumber: 7, Timestamp: ts, Symbol: "LOW", Direction: "LONG", SetupType: "a", Status: "candidate", ExecutionTier: "REJECTED", TierReason: "late_chase", AIPriority: 10},
		{CycleNumber: 7, Timestamp: ts, Symbol: "BLANK", Direction: "LONG", SetupType: "b", Status: "candidate", ExecutionTier: "", BlockedGate: "router_priority_filtered", AIPriority: 90},
		{CycleNumber: 7, Timestamp: ts, Symbol: "MID", Direction: "LONG", SetupType: "c", Status: "candidate", ExecutionTier: "REJECTED", TierReason: "late_chase", AIPriority: 50},
	}
	if err := s.CreateBatch(records); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := s.RecentSignals(10)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("recent = %d rows, want 3", len(got))
	}
	// "" ranks as REJECTED (4), so within the same rank priority decides:
	// BLANK(90) first, MID(50), LOW(10).
	if got[0].Symbol != "BLANK" || got[1].Symbol != "MID" || got[2].Symbol != "LOW" {
		t.Fatalf("order = %s, %s, %s; want BLANK, MID, LOW", got[0].Symbol, got[1].Symbol, got[2].Symbol)
	}
}
