package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestU13_RegimeVetoVerdictStoreRoundTripAndMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "regime_veto_verdicts.db")
	st, err := New(path)
	if err != nil {
		t.Fatalf("New store: %v", err)
	}
	defer st.Close()

	var tableCount int
	if err := st.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'hunter_v7_regime_veto_verdicts'`).Scan(&tableCount); err != nil || tableCount != 1 {
		t.Fatalf("hunter_v7_regime_veto_verdicts table missing (count=%d, err=%v)", tableCount, err)
	}

	ts := time.Date(2026, 11, 29, 4, 25, 0, 0, time.UTC)
	rec := HunterV7RegimeVetoRecord{
		CycleNumber:             58,
		Timestamp:               ts,
		Stage:                   V7RegimeVetoStageExecutionGuard,
		Symbol:                  "CVCUSDT",
		Direction:               "LONG",
		SetupType:               "range_expansion_event",
		SignalID:                "58|CVCUSDT|LONG|range_expansion_event",
		Stack:                   V7StackNative,
		SignalClass:             V7ClassImpulse,
		ExecutionTier:           "EXECUTABLE",
		TierReason:              "range_expansion_ready_confirmed_continuation",
		MarketRegime:            "trend_down",
		MarkerTag:               V7RiskTagRegimeAgainstDirection,
		ConditionalEntryEnabled: false,
		ConditionalCandidate:    false,
		Action:                  "open_long",
		Reason:                  V7BlockedReasonCounterTrendMarketOpenForbidden,
	}
	if err := st.HunterV7Signal().CreateRegimeVetoVerdict(&rec); err != nil {
		t.Fatalf("CreateRegimeVetoVerdict: %v", err)
	}
	if rec.ID <= 0 {
		t.Fatalf("expected auto-increment ID, got %d", rec.ID)
	}

	batch := []HunterV7RegimeVetoRecord{
		{
			CycleNumber:             58,
			Timestamp:               ts.Add(-time.Second),
			Stage:                   V7RegimeVetoStageAssembly,
			Symbol:                  "CVCUSDT",
			Direction:               "LONG",
			SetupType:               "range_expansion_event",
			ExecutionTier:           "EXECUTABLE",
			MarketRegime:            "trend_down",
			MarkerTag:               V7RiskTagRegimeAgainstDirection,
			ConditionalEntryEnabled: false,
			Reason:                  V7BlockedReasonCounterTrendMarketOpenForbidden,
		},
		{
			CycleNumber:             58,
			Timestamp:               ts,
			Stage:                   V7RegimeVetoStagePromptFinal,
			Symbol:                  "CVCUSDT",
			Direction:               "LONG",
			SetupType:               "range_expansion_event",
			ExecutionTier:           "EXECUTABLE",
			MarketRegime:            "trend_down",
			MarkerTag:               V7RiskTagRegimeAgainstDirection,
			ConditionalEntryEnabled: false,
			Reason:                  V7BlockedReasonCounterTrendMarketOpenForbidden,
		},
	}
	if err := st.HunterV7Signal().CreateRegimeVetoVerdictBatch(batch); err != nil {
		t.Fatalf("CreateRegimeVetoVerdictBatch: %v", err)
	}

	byCycle, err := st.HunterV7Signal().QueryRegimeVetoVerdictsByCycle(58)
	if err != nil {
		t.Fatalf("QueryRegimeVetoVerdictsByCycle: %v", err)
	}
	if len(byCycle) != 3 {
		t.Fatalf("len(byCycle) = %d, want 3", len(byCycle))
	}
	got := byCycle[0]
	if got.Symbol != rec.Symbol || got.Stage != V7RegimeVetoStageExecutionGuard ||
		got.Reason != V7BlockedReasonCounterTrendMarketOpenForbidden ||
		got.MarkerTag != V7RiskTagRegimeAgainstDirection ||
		got.ExecutionTier != "EXECUTABLE" || got.Action != "open_long" ||
		got.MarketRegime != "trend_down" {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got, rec)
	}

	recent, err := st.HunterV7Signal().QueryRegimeVetoVerdicts(10)
	if err != nil {
		t.Fatalf("QueryRegimeVetoVerdicts: %v", err)
	}
	if len(recent) != 3 {
		t.Fatalf("len(recent) = %d, want 3", len(recent))
	}

	// Nil / uninitialized store safety.
	var nilStore *HunterV7SignalStore
	if err := nilStore.CreateRegimeVetoVerdict(&rec); err != nil {
		t.Fatalf("nil store CreateRegimeVetoVerdict: %v", err)
	}
	emptyStore := NewHunterV7SignalStore(nil)
	if err := emptyStore.CreateRegimeVetoVerdict(&rec); err != nil {
		t.Fatalf("empty store CreateRegimeVetoVerdict: %v", err)
	}
	if rows, err := emptyStore.QueryRegimeVetoVerdictsByCycle(58); err != nil || len(rows) != 0 {
		t.Fatalf("empty store QueryRegimeVetoVerdictsByCycle: rows=%d err=%v", len(rows), err)
	}
}
