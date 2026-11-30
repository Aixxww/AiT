package api

import (
	"math"
	"strings"
	"testing"

	local "github.com/Aixxww/AiT/provider/local"
)

// --- U17b: matrix attribution cleanup ---------------------------------------

func u17bMatrixRec(symbol string, setup local.V7SetupType, regime local.V7MarketRegime, tier, reason string, priority float64) local.V7SignalRecord {
	return local.V7SignalRecord{
		Signal: local.V7SignalOutput{
			Symbol: symbol, SetupType: setup, MarketRegime: regime,
			AIPriority: priority, SetupScore: 80, TimingScore: 70,
		},
		Tier: tier, TierReason: reason, BlockedGate: reason,
	}
}

// TestU17b_MatrixExcludesRouterDrops: router-dropped rows (new reasons and
// legacy BLANK) leave every rate denominator and land only in the
// dedicated column; a dropped-only cell has OpenRate 0, never NaN.
func TestU17b_MatrixExcludesRouterDrops(t *testing.T) {
	regime := local.V7RegimeTrendUp
	rows := []local.V7SignalRecord{
		u17bMatrixRec("AUSDT", local.V7SetupLeaderMomentumLong, regime, "EXECUTABLE", "", 90),
		u17bMatrixRec("BUSDT", local.V7SetupLeaderMomentumLong, regime, "REVIEWABLE", "", 80),
		u17bMatrixRec("CUSDT", local.V7SetupLeaderMomentumLong, regime, "REJECTED", "router_min_priority", 70),
		u17bMatrixRec("DUSDT", local.V7SetupLeaderMomentumLong, regime, "REJECTED", "router_correlation_cap", 60),
		// Legacy BLANK row: excluded from denominators too.
		u17bMatrixRec("EUSDT", local.V7SetupLeaderMomentumLong, regime, "", "router_priority_filtered", 50),
		// Dropped-only cell: no tiered rows at all.
		u17bMatrixRec("FUSDT", local.V7SetupPullbackLong, regime, "REJECTED", "router_max_output_cap", 40),
		// Module-rejected row stays in the denominator (it was tiered).
		u17bMatrixRec("GUSDT", local.V7SetupLeaderMomentumLong, regime, "REJECTED", "module_no_match", 30),
	}
	report := GenerateMatrixReport(rows, "")
	if report.RouterDroppedTotal != 4 {
		t.Fatalf("router dropped total = %d, want 4", report.RouterDroppedTotal)
	}
	if report.TradeSignalCount != 3 {
		t.Fatalf("trade signal count = %d, want 3 (2 open + 1 module-rejected)", report.TradeSignalCount)
	}
	if report.TradeOpenCount != 2 {
		t.Fatalf("trade open count = %d, want 2", report.TradeOpenCount)
	}
	if math.Abs(report.TradeOpenRate-200.0/3) > 0.01 {
		t.Fatalf("trade open rate = %f, want 66.67", report.TradeOpenRate)
	}
	bySetup := map[local.V7SetupType]MatrixCell{}
	for _, c := range report.Cells {
		bySetup[c.SetupType] = c
	}
	lead := bySetup[local.V7SetupLeaderMomentumLong]
	if lead.SignalCount != 3 || lead.RouterDroppedCount != 3 {
		t.Fatalf("leader cell: signals=%d dropped=%d, want 3/3", lead.SignalCount, lead.RouterDroppedCount)
	}
	if math.Abs(lead.OpenRate-200.0/3) > 0.01 {
		t.Fatalf("leader open rate = %f, want 66.67 (denominator excludes drops)", lead.OpenRate)
	}
	pull := bySetup[local.V7SetupPullbackLong]
	if pull.SignalCount != 0 || pull.RouterDroppedCount != 1 {
		t.Fatalf("pullback cell: signals=%d dropped=%d, want 0/1", pull.SignalCount, pull.RouterDroppedCount)
	}
	if pull.OpenRate != 0 || math.IsNaN(pull.OpenRate) {
		t.Fatalf("dropped-only cell open rate = %f, want 0 (never NaN)", pull.OpenRate)
	}
	// The ASCII table stays rectangular: every box-drawn line the same
	// width (the footer summary line is free text, not a table row).
	for i, line := range strings.Split(report.String(), "\n") {
		if line == "" || strings.HasPrefix(line, "Trade setup") || strings.HasPrefix(line, "MatrixReport") {
			continue
		}
		if len([]rune(line)) != 107 {
			t.Fatalf("table line %d width = %d runes, want 107: %q", i, len([]rune(line)), line)
		}
	}
	if !strings.Contains(report.String(), "router-dropped rows: 4") {
		t.Fatalf("table footer must report the router-dropped total")
	}
}
