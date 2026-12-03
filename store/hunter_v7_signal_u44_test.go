package store

import (
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// U44: strict columns persist through UpdateTrackOutcome, and the
// cell scoreboard prefers strict R and excludes tainted rows.

func u44Store(t *testing.T) (*Store, *gorm.DB) {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := gdb.AutoMigrate(&HunterV7SignalRecord{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	return NewFromDB(sqlDB), gdb
}

func TestU44TrackUpdatePersistsStrictAndTaint(t *testing.T) {
	st, gdb := u44Store(t)
	rec := HunterV7SignalRecord{Timestamp: time.Now().UTC(), Symbol: "TESTUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate"}
	if err := gdb.Create(&rec).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	r := -1.0
	h := NewHunterV7SignalStore(gdb)
	if err := h.UpdateTrackOutcome(rec.ID, HunterV7SignalTrackUpdate{
		Status:              "STOP",
		StrictFeeNetOutcome: V7FeeNetStop,
		StrictFeeNetR:       &r,
		TaintedForLearning:  true,
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	var got HunterV7SignalRecord
	if err := gdb.First(&got, rec.ID).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.StrictFeeNetOutcome != V7FeeNetStop || got.StrictFeeNetR == nil || *got.StrictFeeNetR != -1.0 {
		t.Fatalf("strict columns = %q/%v", got.StrictFeeNetOutcome, got.StrictFeeNetR)
	}
	if !got.TaintedForLearning {
		t.Fatal("taint flag not persisted")
	}
	_ = st
}

func TestU44CellStatsPreferStrictAndExcludeTainted(t *testing.T) {
	st, gdb := u44Store(t)
	now := time.Now().UTC()
	r := func(v float64) *float64 { return &v }
	rows := []HunterV7SignalRecord{
		// Clean row: legacy says +2.0, strict says -1.0 -> strict wins.
		{Timestamp: now, Symbol: "AAAUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate", FeeNetR: r(2.0), StrictFeeNetR: r(-1.0)},
		// Tainted row: must not count at all.
		{Timestamp: now, Symbol: "BBBUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate", FeeNetR: r(5.0), TaintedForLearning: true},
		// Legacy-only row: still counts (strict has no verdict yet).
		{Timestamp: now, Symbol: "CCCUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate", FeeNetR: r(1.0)},
	}
	// Pad past the minimum-sample gate with clean zero rows.
	for i := 0; i < 20; i++ {
		rows = append(rows, HunterV7SignalRecord{Timestamp: now, Symbol: "PADUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate", FeeNetR: r(0.0)})
	}
	for i := range rows {
		if err := gdb.Create(&rows[i]).Error; err != nil {
			t.Fatalf("create row %d: %v", i, err)
		}
	}
	stats, ok := st.HunterV7CellOutcomeStats("ignition", "LONG", "", now)
	if !ok {
		t.Fatal("cell stats not ok (sample gate?)")
	}
	// 22 countable rows: strict -1, legacy +1, 20 zeros -> avg 0, win rate 1/22.
	if stats.N != 22 {
		t.Fatalf("N = %d, want 22 (tainted excluded)", stats.N)
	}
	if stats.AvgFeeNetR != 0 {
		t.Fatalf("avg = %v, want 0 (strict -1 + legacy +1 + zeros)", stats.AvgFeeNetR)
	}
}
