package store

import (
	"testing"
	"time"
)

// U51: prompt-final tiers stamp onto the cycle's records.
func TestU51ApplyPromptFinalTiers(t *testing.T) {
	_, gdb := u44Store(t)
	rec := HunterV7SignalRecord{Timestamp: time.Now().UTC(), CycleNumber: 42, Symbol: "TESTUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate", ExecutionTier: "EXECUTABLE"}
	if err := gdb.Create(&rec).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	h := NewHunterV7SignalStore(gdb)
	n, missed, err := h.ApplyPromptFinalTiers(42, []PromptFinalTierStamp{{Symbol: "TESTUSDT", SetupType: "ignition", Tier: "REVIEWABLE", Reason: "prompt_recheck"}})
	if err != nil || n != 1 || len(missed) != 0 {
		t.Fatalf("stamp = %d, missed=%v, %v; want 1, none, nil", n, missed, err)
	}
	var got HunterV7SignalRecord
	if err := gdb.First(&got, rec.ID).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.PromptFinalTier != "REVIEWABLE" || got.PromptFinalTierReason != "prompt_recheck" || got.ExecutionTier != "EXECUTABLE" {
		t.Fatalf("record = %+v", got)
	}
	// Wrong cycle: no rows, and the stamp is reported missed (U57).
	n, missed, err = h.ApplyPromptFinalTiers(43, []PromptFinalTierStamp{{Symbol: "TESTUSDT", SetupType: "ignition", Tier: "WATCH"}})
	if err != nil || n != 0 || len(missed) != 1 {
		t.Fatalf("wrong-cycle stamp = %d, missed=%v, %v; want 0, 1 missed, nil", n, missed, err)
	}
}

// U57 evidence test for the "contract_disposition never persisted"
// audit finding: the freeze matcher accepts both '' and NULL
// dispositions and is write-once. (Production had zero frozen rows
// simply because no open had reached the execution seam since the
// U50 contract went enforce — the matcher itself is sound.)
func TestU57FreezeGeometryContractMatchesEmptyAndNull(t *testing.T) {
	_, gdb := u44Store(t)
	h := NewHunterV7SignalStore(gdb)
	now := time.Now().UTC()
	empty := HunterV7SignalRecord{Timestamp: now.Add(-time.Minute), CycleNumber: 7, Symbol: "EMPTYUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate", ExecutionTier: "EXECUTABLE"}
	if err := gdb.Create(&empty).Error; err != nil {
		t.Fatalf("create empty: %v", err)
	}
	nullRec := HunterV7SignalRecord{Timestamp: now.Add(-time.Minute), CycleNumber: 7, Symbol: "NULLUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate", ExecutionTier: "EXECUTABLE"}
	if err := gdb.Create(&nullRec).Error; err != nil {
		t.Fatalf("create null: %v", err)
	}
	if err := gdb.Exec("UPDATE hunter_v7_signal_records SET contract_disposition = NULL WHERE id = ?", nullRec.ID).Error; err != nil {
		t.Fatalf("null out: %v", err)
	}
	snap := GeometryContractSnapshot{Disposition: "keep", Entry: 100, Stop: 99, TP1: 101.8}
	for _, sym := range []string{"EMPTYUSDT", "NULLUSDT"} {
		frozen, err := h.FreezeGeometryContract(sym, "ignition", now, snap)
		if err != nil || !frozen {
			t.Fatalf("freeze %s = %v, %v; want true, nil", sym, frozen, err)
		}
		again, err := h.FreezeGeometryContract(sym, "ignition", now, snap)
		if err != nil || again {
			t.Fatalf("second freeze %s = %v, %v; want false, nil (write-once)", sym, again, err)
		}
	}
	var got HunterV7SignalRecord
	if err := gdb.Where("symbol = ?", "NULLUSDT").First(&got).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.ContractDisposition != "keep" || got.ContractEntry != 100 || got.ContractTP1 != 101.8 {
		t.Fatalf("frozen record = %+v", got)
	}
}
