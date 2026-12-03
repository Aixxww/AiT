package store

import (
	"math"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// U46: Ŝ shrinkage — the global pool includes the cell itself:
// 21 wins / 110 rows before `at`, so m = 21/110 and the cell
// (1 win in 10) shrinks to (1 + 5*21/110) / (10 + 5) = 215/1650.
// Rows after `at` and tainted rows must not count.
func TestU46CellSHatShrinkage(t *testing.T) {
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
	st := NewFromDB(sqlDB)
	r := func(v float64) *float64 { return &v }
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var rows []HunterV7SignalRecord
	add := func(i int, setup string, at time.Time, outcome string, tainted bool) {
		rows = append(rows, HunterV7SignalRecord{
			CycleNumber: 200 + i, Timestamp: at, Symbol: "TESTUSDT",
			Direction: "LONG", SetupType: setup, Status: "candidate",
			ExecutionTier: "EXECUTABLE", FeeNetOutcome: outcome, FeeNetR: r(1),
			TaintedForLearning: tainted,
		})
	}
	// Global: 100 rows in other cells, 20 wins.
	for i := 0; i < 100; i++ {
		outcome := V7FeeNetStop
		if i < 20 {
			outcome = V7FeeNetTP1
		}
		add(i, "other_setup", base, outcome, false)
	}
	// Cell: 10 rows, 1 win.
	for i := 0; i < 10; i++ {
		outcome := V7FeeNetStop
		if i == 0 {
			outcome = V7FeeNetTP1
		}
		add(100+i, "ignition_early_long", base, outcome, false)
	}
	// Decoys: one cell win after `at`, one tainted cell win before.
	add(200, "ignition_early_long", base.Add(48*time.Hour), V7FeeNetTP1, false)
	add(201, "ignition_early_long", base, V7FeeNetTP1, true)
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	sHat, n, ok := st.HunterV7CellSHat("ignition_early_long", "LONG", base.Add(24*time.Hour))
	if !ok || n != 10 {
		t.Fatalf("sHat query: ok=%v n=%d, want ok with n=10", ok, n)
	}
	if want := 215.0 / 1650.0; math.Abs(sHat-want) > 1e-9 {
		t.Fatalf("sHat = %v, want %v", sHat, want)
	}
}
