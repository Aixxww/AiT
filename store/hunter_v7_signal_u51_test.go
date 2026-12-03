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
	n, err := h.ApplyPromptFinalTiers(42, []PromptFinalTierStamp{{Symbol: "TESTUSDT", SetupType: "ignition", Tier: "REVIEWABLE", Reason: "prompt_recheck"}})
	if err != nil || n != 1 {
		t.Fatalf("stamp = %d, %v; want 1, nil", n, err)
	}
	var got HunterV7SignalRecord
	if err := gdb.First(&got, rec.ID).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.PromptFinalTier != "REVIEWABLE" || got.PromptFinalTierReason != "prompt_recheck" || got.ExecutionTier != "EXECUTABLE" {
		t.Fatalf("record = %+v", got)
	}
	// Wrong cycle: no rows.
	n, err = h.ApplyPromptFinalTiers(43, []PromptFinalTierStamp{{Symbol: "TESTUSDT", SetupType: "ignition", Tier: "WATCH"}})
	if err != nil || n != 0 {
		t.Fatalf("wrong-cycle stamp = %d, %v; want 0, nil", n, err)
	}
}
