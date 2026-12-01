package store

import (
	"math"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// U28: cell base-rate aggregation over hunter_v7_signal_records.
func TestU28HunterV7CellOutcomeStats(t *testing.T) {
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

	now := time.Now().UTC()
	r := func(v float64) *float64 { return &v }
	mk := func(ts time.Time, setup, dir, codes string, feeNetR *float64) HunterV7SignalRecord {
		return HunterV7SignalRecord{
			Timestamp:   ts,
			Symbol:      "TESTUSDT",
			Direction:   dir,
			SetupType:   setup,
			Status:      "candidate",
			ReasonCodes: codes,
			FeeNetR:     feeNetR,
		}
	}
	midCodes := `["alt_ladder_momentum_long","alt_ladder_stage_mid"]`
	var recs []HunterV7SignalRecord
	// 12 in-cell records: 5 winners at +1R, 7 losers at -0.5R.
	for i := 0; i < 5; i++ {
		recs = append(recs, mk(now.Add(-time.Hour), "alt_ladder_momentum_long", "LONG", midCodes, r(1)))
	}
	for i := 0; i < 7; i++ {
		recs = append(recs, mk(now.Add(-time.Hour), "alt_ladder_momentum_long", "LONG", midCodes, r(-0.5)))
	}
	// Noise: other stage, other direction, unscored, stale.
	recs = append(recs, mk(now.Add(-time.Hour), "alt_ladder_momentum_long", "LONG", `["alt_ladder_stage_early"]`, r(3)))
	recs = append(recs, mk(now.Add(-time.Hour), "alt_ladder_momentum_long", "SHORT", midCodes, r(3)))
	recs = append(recs, mk(now.Add(-time.Hour), "alt_ladder_momentum_long", "LONG", midCodes, nil))
	recs = append(recs, mk(now.AddDate(0, 0, -120), "alt_ladder_momentum_long", "LONG", midCodes, r(3)))
	if err := gdb.Create(&recs).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	stats, ok := st.HunterV7CellOutcomeStats("alt_ladder_momentum_long", "LONG", "alt_ladder_stage_mid", now)
	if !ok {
		t.Fatalf("expected stats for the mid-stage cell")
	}
	if stats.N != 12 {
		t.Fatalf("N = %d, want 12", stats.N)
	}
	if math.Abs(stats.WinRatePct-41.6667) > 0.01 {
		t.Fatalf("WinRatePct = %v, want ~41.67", stats.WinRatePct)
	}
	if math.Abs(stats.AvgFeeNetR-0.125) > 1e-9 {
		t.Fatalf("AvgFeeNetR = %v, want 0.125", stats.AvgFeeNetR)
	}

	// Without the stage refinement the early-stage record joins: n=13.
	stats, ok = st.HunterV7CellOutcomeStats("alt_ladder_momentum_long", "LONG", "", now)
	if !ok || stats.N != 13 {
		t.Fatalf("unstaged: ok=%v N=%d, want ok with N=13", ok, stats.N)
	}

	// Below the minimum sample the cell is unproven.
	if _, ok := st.HunterV7CellOutcomeStats("alt_ladder_momentum_long", "SHORT", "alt_ladder_stage_mid", now); ok {
		t.Fatalf("single-record cell must not report stats")
	}
	// Unknown cell.
	if _, ok := st.HunterV7CellOutcomeStats("no_such_setup", "LONG", "", now); ok {
		t.Fatalf("unknown cell must not report stats")
	}
}
