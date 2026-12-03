package store

import (
	"testing"
	"time"
)

// U50: the PlanningSnapshot freeze is write-once and matches the
// newest un-frozen record for (symbol, setup).
func TestU50FreezeGeometryContractWriteOnce(t *testing.T) {
	st, gdb := u44Store(t)
	now := time.Now().UTC()
	rec := HunterV7SignalRecord{Timestamp: now, Symbol: "TESTUSDT", Direction: "LONG", SetupType: "ignition", Status: "candidate"}
	if err := gdb.Create(&rec).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	h := NewHunterV7SignalStore(gdb)
	room, phi := 2.72, 0.075
	snap := GeometryContractSnapshot{Disposition: "keep", Entry: 100, Stop: 98, TP0: 101.5, TP1: 106, TP2: 104, Room: &room, Phi: &phi}
	frozen, err := h.FreezeGeometryContract("TESTUSDT", "ignition", now, snap)
	if err != nil || !frozen {
		t.Fatalf("freeze = %v, %v; want true, nil", frozen, err)
	}
	var got HunterV7SignalRecord
	if err := gdb.First(&got, rec.ID).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.ContractDisposition != "keep" || got.ContractStop != 98 || got.ContractTP1 != 106 || got.ContractRoom == nil || *got.ContractRoom != 2.72 {
		t.Fatalf("snapshot = %+v", got)
	}
	// Second freeze attempt: no rewrite.
	snap.Disposition = "reject_wide"
	frozen, err = h.FreezeGeometryContract("TESTUSDT", "ignition", now, snap)
	if err != nil || frozen {
		t.Fatalf("second freeze = %v, %v; want false, nil", frozen, err)
	}
	if err := gdb.First(&got, rec.ID).Error; err != nil {
		t.Fatalf("read back 2: %v", err)
	}
	if got.ContractDisposition != "keep" {
		t.Fatalf("snapshot rewritten: %q", got.ContractDisposition)
	}
	// Unknown symbol: no match, no error.
	frozen, err = h.FreezeGeometryContract("NOPEUSDT", "ignition", now, snap)
	if err != nil || frozen {
		t.Fatalf("unknown freeze = %v, %v; want false, nil", frozen, err)
	}
	_ = st
}
