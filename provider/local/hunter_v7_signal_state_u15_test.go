package local

import "testing"

// TestU15_WatchStateManagerTriggerMemoryRequiresClosedBarWhenConfirmTimeframesPresent
// verifies U5 review Medium 2 (closed in U15): when ConfirmTimeframes is
// attached (all production V7Router signals), WatchStateManager trigger-memory
// requires a closed 5m or 15m bar through entry.TriggerPrice rather than
// confirming on an intrabar live tick alone.
func TestU15_WatchStateManagerTriggerMemoryRequiresClosedBarWhenConfirmTimeframesPresent(t *testing.T) {
	t.Run("long_intrabar_tick_blocked_closed_5m_bar_promotes", func(t *testing.T) {
		m := NewV7SignalStateManager()
		first := V7SignalOutput{
			Symbol:            "SUIUSDT",
			Direction:         V7DirLong,
			SetupType:         V7SetupTrendBreakoutLong,
			Status:            V7StatusWaitConfirm,
			ExecutionQuality:  V7ExecWatchOnly,
			EntrySignal:       V7EntrySignalTriggerNear,
			ReasonCodes:       []string{"entry_trigger_near"},
			RiskScore:         20,
			LiquidityScore:    90,
			EntryZone:         V7PriceZone{Lower: 0.758, Upper: 0.763},
			Invalidation:      V7InvalidationRule{Price: 0.755},
			PriceCtx:          &V7PriceContext{Last: 0.761},
			ConfirmTimeframes: map[string]V7ExecutionTimeframeSummary{"5m": {LastClose: 0.761}, "15m": {LastClose: 0.760}},
		}
		if got := m.Process([]V7SignalOutput{first}, 1); len(got) != 0 {
			t.Fatalf("cycle 1 upgraded = %d, want 0", len(got))
		}

		// Intrabar live tick > trigger (0.763), but closed 5m/15m bars still below trigger.
		intrabar := first
		intrabar.PriceCtx = &V7PriceContext{Last: 0.765}
		intrabar.ConfirmTimeframes = map[string]V7ExecutionTimeframeSummary{"5m": {LastClose: 0.762}, "15m": {LastClose: 0.761}}
		if got := m.Process([]V7SignalOutput{intrabar}, 2); len(got) != 0 {
			t.Fatalf("intrabar live tick without closed bar must NOT promote trigger_memory, got %d", len(got))
		}

		// Non-nil empty ConfirmTimeframes must fail closed.
		emptyTF := first
		emptyTF.PriceCtx = &V7PriceContext{Last: 0.765}
		emptyTF.ConfirmTimeframes = map[string]V7ExecutionTimeframeSummary{}
		if got := m.Process([]V7SignalOutput{emptyTF}, 2); len(got) != 0 {
			t.Fatalf("empty ConfirmTimeframes must fail closed, got %d", len(got))
		}

		// Closed 5m bar crosses trigger + live price holds above trigger -> promotes.
		closedCross := first
		closedCross.PriceCtx = &V7PriceContext{Last: 0.765}
		closedCross.ConfirmTimeframes = map[string]V7ExecutionTimeframeSummary{"5m": {LastClose: 0.764}, "15m": {LastClose: 0.761}}
		got := m.Process([]V7SignalOutput{closedCross}, 3)
		if len(got) != 1 || !containsString(got[0].ReasonCodes, "trigger_memory_confirmed") {
			t.Fatalf("closed 5m bar crossing trigger must promote trigger_memory_confirmed, got %+v", got)
		}
	})

	t.Run("short_intrabar_dip_blocked_closed_15m_bar_promotes", func(t *testing.T) {
		m := NewV7SignalStateManager()
		first := V7SignalOutput{
			Symbol:            "OPUSDT",
			Direction:         V7DirShort,
			SetupType:         V7SetupFundingReversal,
			Status:            V7StatusWaitConfirm,
			ExecutionQuality:  V7ExecWatchOnly,
			EntrySignal:       V7EntrySignalTriggerNear,
			ReasonCodes:       []string{"entry_trigger_near"},
			RiskScore:         20,
			LiquidityScore:    90,
			EntryZone:         V7PriceZone{Lower: 1.00, Upper: 1.02},
			Invalidation:      V7InvalidationRule{Price: 1.05},
			PriceCtx:          &V7PriceContext{Last: 1.01},
			ConfirmTimeframes: map[string]V7ExecutionTimeframeSummary{"5m": {LastClose: 1.01}, "15m": {LastClose: 1.01}},
		}
		if got := m.Process([]V7SignalOutput{first}, 1); len(got) != 0 {
			t.Fatalf("cycle 1 upgraded = %d, want 0", len(got))
		}

		// Intrabar dip below trigger (1.00), closed bars still above 1.00 -> blocked.
		intrabar := first
		intrabar.PriceCtx = &V7PriceContext{Last: 0.995}
		intrabar.ConfirmTimeframes = map[string]V7ExecutionTimeframeSummary{"5m": {LastClose: 1.005}, "15m": {LastClose: 1.008}}
		if got := m.Process([]V7SignalOutput{intrabar}, 2); len(got) != 0 {
			t.Fatalf("intrabar short dip without closed bar must NOT promote trigger_memory, got %d", len(got))
		}

		// Closed 15m bar <= trigger -> promotes.
		closedCross := first
		closedCross.PriceCtx = &V7PriceContext{Last: 0.995}
		closedCross.ConfirmTimeframes = map[string]V7ExecutionTimeframeSummary{"5m": {LastClose: 1.002}, "15m": {LastClose: 0.998}}
		got := m.Process([]V7SignalOutput{closedCross}, 3)
		if len(got) != 1 || !containsString(got[0].ReasonCodes, "trigger_memory_confirmed") {
			t.Fatalf("closed 15m bar crossing short trigger must promote trigger_memory_confirmed, got %+v", got)
		}
	})
}
