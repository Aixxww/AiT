package store

import (
	"math"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// U34: family impairment statistics + verdict criterion.
func TestU34HunterV7FamilyOutcomeStats(t *testing.T) {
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
	mk := func(cycle int, setup, dir, tier, outcome string, feeNetR *float64) HunterV7SignalRecord {
		return HunterV7SignalRecord{
			CycleNumber:   cycle,
			Timestamp:     now,
			Symbol:        "TESTUSDT",
			Direction:     dir,
			SetupType:     setup,
			Status:        "candidate",
			ExecutionTier: tier,
			FeeNetOutcome: outcome,
			FeeNetR:       feeNetR,
		}
	}
	var rows []HunterV7SignalRecord
	// Impaired family: alt_ladder_momentum_long LONG — 30 scored in the
	// window, 2 wins at +0.9R, 28 stops at -1.0R (avg ≈ -0.873R).
	for i := 0; i < 28; i++ {
		rows = append(rows, mk(200+i, "alt_ladder_momentum_long", "LONG", "EXECUTABLE", V7FeeNetStop, r(-1.0)))
	}
	rows = append(rows, mk(300, "alt_ladder_momentum_long", "LONG", "REVIEWABLE", V7FeeNetTP1, r(0.9)))
	rows = append(rows, mk(301, "alt_ladder_momentum_long", "LONG", "EXECUTABLE", V7FeeNetTP1, r(0.9)))
	// Noise that must be excluded: pre-epoch cycle, WATCH tier, unscored.
	rows = append(rows, mk(100, "alt_ladder_momentum_long", "LONG", "EXECUTABLE", V7FeeNetStop, r(-1.0)))
	rows = append(rows, mk(302, "alt_ladder_momentum_long", "LONG", "WATCH", V7FeeNetStop, r(-1.0)))
	rows = append(rows, mk(303, "alt_ladder_momentum_long", "LONG", "EXECUTABLE", "", nil))
	// Healthy family: breakdown short, 9 scored, 7 wins.
	for i := 0; i < 7; i++ {
		rows = append(rows, mk(200+i, "breakdown_momentum_short", "SHORT", "REVIEWABLE", V7FeeNetTP1, r(1.87)))
	}
	for i := 0; i < 2; i++ {
		rows = append(rows, mk(210+i, "breakdown_momentum_short", "SHORT", "EXECUTABLE", V7FeeNetStop, r(-1.0)))
	}
	// Small-sample loser: 5 scored, all stops — must NOT be impaired.
	for i := 0; i < 5; i++ {
		rows = append(rows, mk(200+i, "mms_trend_ride_long", "LONG", "EXECUTABLE", V7FeeNetStop, r(-1.0)))
	}
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	stats, ok := st.HunterV7FamilyOutcomeStats("alt_ladder_momentum_long", "LONG")
	if !ok {
		t.Fatal("expected ok for seeded family")
	}
	if stats.N != 30 || stats.Wins != 2 {
		t.Fatalf("window/wins = %d/%d, want 30/2", stats.N, stats.Wins)
	}
	if math.Abs(stats.AvgFeeNetR-(-0.8733)) > 0.01 {
		t.Fatalf("avgR = %.4f, want ≈ -0.8733", stats.AvgFeeNetR)
	}
	if !V7FamilyImpaired(stats) {
		t.Fatal("alt_ladder_momentum_long LONG should be impaired")
	}

	healthy, ok := st.HunterV7FamilyOutcomeStats("breakdown_momentum_short", "SHORT")
	if !ok || healthy.N != 9 {
		t.Fatalf("healthy family stats = %+v ok=%v", healthy, ok)
	}
	if V7FamilyImpaired(healthy) {
		t.Fatal("breakdown_momentum_short SHORT must not be impaired")
	}

	small, _ := st.HunterV7FamilyOutcomeStats("mms_trend_ride_long", "LONG")
	if V7FamilyImpaired(small) {
		t.Fatal("n=5 all-stop family must not be impaired (min sample)")
	}

	none, ok := st.HunterV7FamilyOutcomeStats("no_such_family", "LONG")
	if !ok || none.N != 0 {
		t.Fatalf("unknown family = %+v ok=%v, want N=0 ok=true", none, ok)
	}
}

// U34: Wilson bound sanity — the criterion must spare a genuinely
// 40%-win family even after a bad run, and catch a 10% family.
func TestU34WilsonUpperBound(t *testing.T) {
	if got := WilsonUpperBound(12, 30, V7FamilyImpairWilsonZ); got < V7FamilyImpairMaxWilsonUpper {
		t.Fatalf("12/30 wins: upper bound %.3f fell below the impairment cap", got)
	}
	if got := WilsonUpperBound(3, 30, V7FamilyImpairWilsonZ); got >= V7FamilyImpairMaxWilsonUpper {
		t.Fatalf("3/30 wins: upper bound %.3f should be below the impairment cap", got)
	}
	if got := WilsonUpperBound(0, 0, V7FamilyImpairWilsonZ); got != 1 {
		t.Fatalf("empty sample upper bound = %v, want 1", got)
	}
	// Verdict boundary: n=15 exactly at min sample, 1 win, avgR -0.9.
	if !V7FamilyImpaired(V7FamilyOutcomeStats{N: 15, Wins: 1, AvgFeeNetR: -0.9}) {
		t.Fatal("n=15, 1 win, -0.9R should be impaired")
	}
	// Same shape but shallow losses: avgR above the cap spares it.
	if V7FamilyImpaired(V7FamilyOutcomeStats{N: 15, Wins: 1, AvgFeeNetR: -0.4}) {
		t.Fatal("avgR -0.4 must not be impaired")
	}
}
