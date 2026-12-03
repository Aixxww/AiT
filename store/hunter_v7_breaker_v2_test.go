package store

import (
	"math"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func u45Episodes(rs ...float64) []BreakerV2Episode {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	eps := make([]BreakerV2Episode, len(rs))
	for i, r := range rs {
		at := base.Add(time.Duration(i) * 24 * time.Hour)
		eps[i] = BreakerV2Episode{StartAt: at, LastAt: at, R: r, K: 1}
	}
	return eps
}

func TestU45CUSUMTripsFastOnToxicSeries(t *testing.T) {
	now := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	// Two heavy losing episodes (clustered multi-signal losses):
	// CUSUM 1.95 after ep1, 3.90 after ep2 — trips at episode 2,
	// mirroring the M7 toxic-cell trip points (2-4).
	v := EvaluateBreakerV2Cell("ignition_early_long", "LONG", "immediate", u45Episodes(-2, -2), now)
	if !v.Tripped || v.TripReason != "cusum" {
		t.Fatalf("verdict = %+v, want cusum trip", v)
	}
	// Benign mixed series never accumulates to H.
	v = EvaluateBreakerV2Cell("pullback_long", "LONG", "immediate", u45Episodes(0.8, -0.5, 1.2, -1.0, 0.6), now)
	if v.Tripped {
		t.Fatalf("benign series tripped: %+v", v)
	}
	// Three straight near-full stops: EarlyToxic territory.
	v = EvaluateBreakerV2Cell("range_expansion_event", "SHORT", "immediate", u45Episodes(-1, -1, -1), now)
	if !v.Tripped {
		t.Fatalf("early-toxic series did not trip: %+v", v)
	}
}

func TestU45RecoveryTwoStep(t *testing.T) {
	now := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	// Trip, then clean episodes walk shadow_clean -> half_weight
	// -> cleared; the cell stays impaired through both steps.
	v := EvaluateBreakerV2Cell("whale_flow_reversal", "LONG", "immediate", u45Episodes(-2, -2, 1.0), now)
	if !v.Tripped || v.RecoveryStage != "shadow_clean" {
		t.Fatalf("after 1 clean: %+v, want tripped/shadow_clean", v)
	}
	v = EvaluateBreakerV2Cell("whale_flow_reversal", "LONG", "immediate", u45Episodes(-2, -2, 1.0, 1.0), now)
	if !v.Tripped || v.RecoveryStage != "half_weight" {
		t.Fatalf("after 2 clean: %+v, want tripped/half_weight", v)
	}
	v = EvaluateBreakerV2Cell("whale_flow_reversal", "LONG", "immediate", u45Episodes(-2, -2, 1.0, 1.0, 1.0), now)
	if v.Tripped {
		t.Fatalf("after 3 clean: %+v, want recovered", v)
	}
	// A fresh loss re-anchors the trip and restarts recovery.
	v = EvaluateBreakerV2Cell("whale_flow_reversal", "LONG", "immediate", u45Episodes(-2, -2, 1.0, 1.0, -0.5), now)
	if !v.Tripped || v.RecoveryStage != "" {
		t.Fatalf("after relapse: %+v, want tripped with no recovery stage", v)
	}
}

func TestU45EpisodeClusteringWeights(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	eps := ClusterBreakerV2Episodes([]BreakerV2Outcome{
		{At: base, R: -1},
		{At: base.Add(time.Hour), R: -1},
		{At: base.Add(5 * time.Hour), R: 0.5},
	})
	if len(eps) != 2 || eps[0].K != 2 || eps[1].K != 1 {
		t.Fatalf("episodes = %+v, want K=2 then K=1", eps)
	}
	if math.Abs(eps[0].R-(-2/math.Sqrt(2))) > 1e-9 {
		t.Fatalf("episode R = %v, want sum/sqrt(k) = %v", eps[0].R, -2/math.Sqrt(2))
	}
}

func TestU45FreezeWindow(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	eps := []BreakerV2Episode{
		{StartAt: base, LastAt: base, R: -0.8, K: 1},
		{StartAt: base.Add(30 * time.Minute), LastAt: base.Add(30 * time.Minute), R: -0.6, K: 1},
	}
	v := EvaluateBreakerV2Cell("ignition_early_long", "LONG", "immediate", eps, base.Add(60*time.Minute))
	if !v.Frozen {
		t.Fatalf("verdict = %+v, want frozen inside the 90m freeze", v)
	}
	v = EvaluateBreakerV2Cell("ignition_early_long", "LONG", "immediate", eps, base.Add(3*time.Hour))
	if v.Frozen {
		t.Fatalf("verdict = %+v, want freeze expired", v)
	}
}

func TestU45StoreVerdictsStrictAndTaint(t *testing.T) {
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
	base := time.Now().UTC().Add(-48 * time.Hour)
	var rows []HunterV7SignalRecord
	seed := func(i int, at time.Time, strictR float64, tainted bool) {
		rows = append(rows, HunterV7SignalRecord{
			CycleNumber: 200 + i, Timestamp: at, Symbol: "TESTUSDT",
			Direction: "LONG", SetupType: "ignition_early_long", Status: "candidate",
			ExecutionTier: "EXECUTABLE", EntryMode: "immediate",
			StrictFeeNetOutcome: V7FeeNetStop, StrictFeeNetR: r(strictR),
			TaintedForLearning: tainted,
		})
	}
	// Episode 1: four clustered strict stops (episode R = -2).
	for i := 0; i < 4; i++ {
		seed(i, base.Add(time.Duration(i)*10*time.Minute), -1, false)
	}
	// Episode 2 (next day): four more — CUSUM trips.
	for i := 0; i < 4; i++ {
		seed(10+i, base.Add(24*time.Hour+time.Duration(i)*10*time.Minute), -1, false)
	}
	// A tainted win must not dilute the cell.
	seed(99, base.Add(25*time.Hour), 5.0, true)
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	verdicts, ok := st.HunterV7BreakerV2CellVerdicts("ignition_early_long", "LONG", time.Now().UTC())
	if !ok || len(verdicts) != 1 {
		t.Fatalf("verdicts = %+v ok=%v, want one cell", verdicts, ok)
	}
	v := verdicts[0]
	if v.Episodes != 2 || !v.Tripped {
		t.Fatalf("verdict = %+v, want 2 episodes and tripped (tainted row excluded)", v)
	}
}
