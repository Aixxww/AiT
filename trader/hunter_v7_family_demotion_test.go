package trader

import (
	"testing"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// U34: family impairment provider — verdict resolution, kill switch and
// last-known-good fallback on store failure.
func TestU34V7FamilyImpairmentProvider(t *testing.T) {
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
	var rows []store.HunterV7SignalRecord
	for i := 0; i < 28; i++ {
		rows = append(rows, store.HunterV7SignalRecord{
			CycleNumber: 200 + i, Timestamp: time.Now().UTC(), Symbol: "TESTUSDT",
			Direction: "LONG", SetupType: "alt_ladder_momentum_long", Status: "candidate",
			ExecutionTier: "EXECUTABLE", FeeNetOutcome: store.V7FeeNetStop, FeeNetR: r(-1.0),
		})
	}
	for i := 0; i < 2; i++ {
		rows = append(rows, store.HunterV7SignalRecord{
			CycleNumber: 300 + i, Timestamp: time.Now().UTC(), Symbol: "TESTUSDT",
			Direction: "LONG", SetupType: "alt_ladder_momentum_long", Status: "candidate",
			ExecutionTier: "EXECUTABLE", FeeNetOutcome: store.V7FeeNetTP1, FeeNetR: r(0.9),
		})
	}
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	enabled := true
	resolve := newV7FamilyImpairmentProvider(st, func() bool { return enabled })
	verdict, ok := resolve("alt_ladder_momentum_long", "LONG")
	if !ok || !verdict.Impaired {
		t.Fatalf("verdict = %+v ok=%v, want impaired", verdict, ok)
	}
	if verdict.N != 30 {
		t.Fatalf("verdict N = %d, want 30", verdict.N)
	}

	// Kill switch off: no verdict at all.
	enabled = false
	if _, ok := resolve("alt_ladder_momentum_long", "LONG"); ok {
		t.Fatal("disabled provider must return no verdict")
	}
	enabled = true

	// Last-known-good: break the store, age the cache beyond the fresh
	// TTL but within the stale bound — the impaired verdict must be
	// served, not silently cleared.
	p := &v7FamilyImpairmentProvider{
		st:      st,
		enabled: func() bool { return true },
		cache: map[string]v7FamilyImpairmentCacheEntry{
			"alt_ladder_momentum_long|LONG": {
				verdict:   kernel.HunterV7FamilyImpairment{Impaired: true, N: 30, AvgFeeNetR: -0.87},
				ok:        true,
				fetchedAt: time.Now().Add(-(v7FamilyImpairmentCacheTTL + time.Minute)),
			},
		},
	}
	if err := gdb.Migrator().DropTable(&store.HunterV7SignalRecord{}); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	verdict, ok = p.resolve("alt_ladder_momentum_long", "LONG")
	if !ok || !verdict.Impaired {
		t.Fatalf("stale fallback verdict = %+v ok=%v, want last known impaired", verdict, ok)
	}

	// Beyond the stale bound the fallback expires.
	p.cache["alt_ladder_momentum_long|LONG"] = v7FamilyImpairmentCacheEntry{
		verdict:   kernel.HunterV7FamilyImpairment{Impaired: true, N: 30, AvgFeeNetR: -0.87},
		ok:        true,
		fetchedAt: time.Now().Add(-(v7FamilyImpairmentStaleTTL + time.Minute)),
	}
	if _, ok := p.resolve("alt_ladder_momentum_long", "LONG"); ok {
		t.Fatal("fallback beyond the stale bound must expire")
	}
}
