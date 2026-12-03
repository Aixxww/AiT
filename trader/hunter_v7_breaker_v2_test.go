package trader

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// U45: the breaker-v2 wrapper must leave the inner U34 verdict
// untouched in shadow and off modes, and only add impairment in
// enforce mode.
func TestU45BreakerV2ProviderModes(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := gdb.AutoMigrate(&store.HunterV7SignalRecord{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	st := store.NewFromDB(sqlDB)
	r := func(v float64) *float64 { return &v }
	base := time.Now().UTC().Add(-48 * time.Hour)
	var rows []store.HunterV7SignalRecord
	for i := 0; i < 8; i++ {
		at := base.Add(time.Duration(i/4) * 24 * time.Hour).Add(time.Duration(i%4) * 10 * time.Minute)
		rows = append(rows, store.HunterV7SignalRecord{
			CycleNumber: 200 + i, Timestamp: at, Symbol: "TESTUSDT",
			Direction: "LONG", SetupType: "ignition_early_long", Status: "candidate",
			ExecutionTier: "EXECUTABLE", EntryMode: "immediate",
			StrictFeeNetOutcome: store.V7FeeNetStop, StrictFeeNetR: r(-1),
		})
	}
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	inner := func(string, string) (kernel.HunterV7FamilyImpairment, bool) {
		return kernel.HunterV7FamilyImpairment{Impaired: false, N: 7}, true
	}
	mode := "shadow"
	resolve := newV7BreakerV2Provider(st, func() string { return mode }, inner)

	verdict, ok := resolve("ignition_early_long", "LONG")
	if !ok || verdict.Impaired {
		t.Fatalf("shadow: verdict = %+v ok=%v, want inner verdict untouched", verdict, ok)
	}
	mode = "off"
	verdict, ok = resolve("ignition_early_long", "LONG")
	if !ok || verdict.Impaired {
		t.Fatalf("off: verdict = %+v ok=%v, want inner verdict untouched", verdict, ok)
	}
	mode = "enforce"
	verdict, ok = resolve("ignition_early_long", "LONG")
	if !ok || !verdict.Impaired {
		t.Fatalf("enforce: verdict = %+v ok=%v, want impaired via tripped cell", verdict, ok)
	}
}
