package trader

import (
	"strings"
	"testing"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/market"
	"github.com/Aixxww/AiT/store"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// U48: the v2 ladder replaces the legacy 8% cap when tighter.
func TestU48RiskV2CapLadder(t *testing.T) {
	if got := riskV2CapPct(&kernel.Decision{SelectedHunterV7Tier: "EXECUTABLE", SelectedHunterV7Setup: "alt_ladder_momentum_long"}); got != 1.25 {
		t.Fatalf("A-grade EXEC cap = %v, want 1.25", got)
	}
	if got := riskV2CapPct(&kernel.Decision{SelectedHunterV7Tier: "EXECUTABLE", SelectedHunterV7Setup: "ignition_early_long"}); got != 1.0 {
		t.Fatalf("standard EXEC cap = %v, want 1.0", got)
	}
	if got := riskV2CapPct(&kernel.Decision{SelectedHunterV7Tier: "REVIEWABLE", SelectedHunterV7Setup: "alt_ladder_momentum_long"}); got != 0.75 {
		t.Fatalf("REV base cap = %v, want 0.75", got)
	}

	at := testRiskAutoTrader()
	at.config.StrategyConfig.CoinSource.SourceType = "hunter_v7"
	at.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 8
	at.config.StrategyConfig.RiskControl.RiskV2CapsEnabled = true
	decision := &kernel.Decision{
		Symbol: "TAUSDT", PositionSizeUSD: 1000, StopLoss: 96,
		SelectedHunterV7Tier: "EXECUTABLE", SelectedHunterV7Setup: "ignition_early_long",
	}
	adjusted, capped, err := at.enforceSingleTradeLossLimit(decision, 100, 1000, "long")
	if err != nil || !capped {
		t.Fatalf("err=%v capped=%v, want clamp", err, capped)
	}
	// 1.0% of 1000 = 10 USDT max loss; 4% stop distance -> 250.
	if adjusted != 250 {
		t.Fatalf("adjusted = %v, want 250", adjusted)
	}

	// Flag off: legacy 8% governs (max loss 80 -> size 2000, no clamp).
	at.config.StrategyConfig.RiskControl.RiskV2CapsEnabled = false
	decision.PositionSizeUSD = 1000
	if _, capped, err := at.enforceSingleTradeLossLimit(decision, 100, 1000, "long"); err != nil || capped {
		t.Fatalf("legacy path changed: capped=%v err=%v", capped, err)
	}
}

// U48: the plan's worked example — $170 equity, 4.5% stop: the
// A-grade cap implies $47.22 notional, below the $60 minimum, so
// the open is rejected instead of upsized.
func TestU48MinNotionalExceedsRiskCap(t *testing.T) {
	at := testRiskAutoTrader()
	at.config.StrategyConfig.CoinSource.SourceType = "hunter_v7"
	at.config.StrategyConfig.RiskControl.MaxSingleTradeLossPct = 8
	at.config.StrategyConfig.RiskControl.RiskV2CapsEnabled = true
	decision := &kernel.Decision{
		Symbol: "TAUSDT", PositionSizeUSD: 500, StopLoss: 95.5,
		SelectedHunterV7Tier: "EXECUTABLE", SelectedHunterV7Setup: "alt_ladder_momentum_long",
	}
	_, _, err := at.enforceSingleTradeLossLimit(decision, 100, 170, "long")
	if err == nil || !strings.Contains(err.Error(), "min_notional_exceeds_risk_cap") {
		t.Fatalf("err = %v, want min_notional_exceeds_risk_cap", err)
	}
}

// U48: the REVIEWABLE 0.5x tier multiplier is the inversion — gone
// under v2, intact under legacy.
func TestU48ReviewableInversionRemoved(t *testing.T) {
	cand := &kernel.CandidateCoin{V7ExecutionTier: "REVIEWABLE"}
	d := &kernel.Decision{Symbol: "XUSDT", PositionSizeUSD: 100}
	applyHunterV7RiskSizingPolicy(cand, d, false)
	if d.PositionSizeUSD != 50 {
		t.Fatalf("legacy REV size = %v, want 50", d.PositionSizeUSD)
	}
	d.PositionSizeUSD = 100
	d.HunterV7RiskSizingMultiplier = 0
	applyHunterV7RiskSizingPolicy(cand, d, true)
	if d.PositionSizeUSD != 100 {
		t.Fatalf("v2 REV size = %v, want 100 (no tier half-size)", d.PositionSizeUSD)
	}
}

// U48: adapter gates — margin soft gate, portfolio cap, cooldown.
func TestU48OpenGates(t *testing.T) {
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := gdb.AutoMigrate(&store.TraderPosition{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st, err := store.NewFromGorm(gdb)
	if err != nil {
		t.Fatalf("store from gorm: %v", err)
	}
	now := time.Now()
	closed := store.TraderPosition{
		TraderID: "t1", Symbol: "TAUSDT", Side: "long", Status: "CLOSED",
		EntryPrice: 100, ExitPrice: 96, ExitTime: now.Add(-time.Hour).UnixMilli(),
		CloseReason: "stop_loss", Quantity: 1, EntryQuantity: 1,
	}
	if err := gdb.Create(&closed).Error; err != nil {
		t.Fatalf("seed position: %v", err)
	}

	at := testRiskAutoTrader()
	at.id = "t1"
	at.store = st
	at.config.StrategyConfig.RiskControl.RiskV2CapsEnabled = true
	decision := &kernel.Decision{Symbol: "TAUSDT", Action: "open_long", PositionSizeUSD: 100, StopLoss: 96}

	// Stop-out 1h ago: inside the 4h cooldown.
	ctx := &kernel.Context{Account: kernel.AccountInfo{TotalEquity: 1000}}
	if err := at.enforceRiskV2OpenGates(ctx, decision); err == nil || !strings.Contains(err.Error(), "risk_v2_cooldown") {
		t.Fatalf("cooldown err = %v", err)
	}
	// Different symbol: no cooldown; margin gate fires instead.
	decision.Symbol = "OTHERUSDT"
	ctx.Account.MarginUsedPct = 70
	if err := at.enforceRiskV2OpenGates(ctx, decision); err == nil || !strings.Contains(err.Error(), "risk_v2_margin_gate") {
		t.Fatalf("margin err = %v", err)
	}
	// Portfolio cap: existing position carries 2.5% planned risk,
	// the new trade adds ~1% -> over the 3% cap.
	ctx.Account.MarginUsedPct = 10
	ctx.Positions = []kernel.PositionInfo{{Symbol: "XUSDT", Side: "long", EntryPrice: 100, StopLoss: 97.5, Quantity: 10}}
	ctx.MarketDataMap = map[string]*market.Data{"OTHERUSDT": {Symbol: "OTHERUSDT", CurrentPrice: 100}}
	decision.PositionSizeUSD = 250 // 250 * 4% = 10 USDT = 1% of 1000
	if err := at.enforceRiskV2OpenGates(ctx, decision); err == nil || !strings.Contains(err.Error(), "risk_v2_portfolio_cap") {
		t.Fatalf("portfolio err = %v", err)
	}
}
