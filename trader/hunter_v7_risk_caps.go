package trader

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/store"
)

// U48 — risk caps v2. The pre-U48 single-trade loss cap was the
// strategy's MaxSingleTradeLossPct (hunter_v7 default 8% of
// equity) — the sizing regime under which the audited book lost
// money. V2 lowers the ladder and adds the missing portfolio and
// pacing limits:
//
//	per-trade planned-loss cap (of equity):
//	  0.75% base (REVIEWABLE / ungraded)
//	  1.00% standard (EXECUTABLE)
//	  1.25% hard top (A-grade family at EXECUTABLE; nothing above)
//	portfolio open risk <= 3% of equity (planned stop risk summed
//	  over open positions + the new trade)
//	margin usage > 65% -> management-only (no new opens)
//	within 4pp of the daily-loss limit -> A-grade setups only
//	min-notional reconciliation: if the cap implies a position
//	  below the $60 exchange minimum, reject with
//	  min_notional_exceeds_risk_cap instead of upsizing to fit
//	cooldowns: same (symbol, direction) re-entry blocked 4h after
//	  a stop-out close, 90m after any other close
//
// The A-grade family set below is the seed of U49's graded family
// table (alt_ladder double family — the only cells with hard
// positive replay evidence); U49 adopts and extends it.
//
// Activation: RiskControl.RiskV2CapsEnabled, or forced on while
// the U47 runtime scope is LIVE_SHADOW / CANARY_LOCKED with the
// scope gate armed. While off, every legacy behavior is exact —
// including the REVIEWABLE 0.5x sizing multiplier, which v2
// removes (the EXEC>REV inversion: the audited healthy pocket sat
// in REVIEWABLE while EXECUTABLE, with worse evidence, sized
// double).

const (
	riskV2BasePct           = 0.75
	riskV2StandardPct       = 1.00
	riskV2HardTopPct        = 1.25
	riskV2PortfolioCapPct   = 3.00
	riskV2MarginSoftGatePct = 65.0
	riskV2NearLimitBandPP   = 4.0
	riskV2MinNotionalUSD    = 60.0
	riskV2StopOutCooldown   = 4 * time.Hour
	riskV2CloseCooldown     = 90 * time.Minute
)

// riskV2AGradeSetups is the A-grade family set (see header).
var riskV2AGradeSetups = map[string]bool{
	"alt_ladder_momentum_long":   true,
	"alt_ladder_breakdown_short": true,
}

func riskV2IsAGrade(setup string) bool { return riskV2AGradeSetups[setup] }

// riskV2CapsActive reports whether the v2 caps govern this trader.
func (at *AutoTrader) riskV2CapsActive() bool {
	if at == nil || at.config.StrategyConfig == nil {
		return false
	}
	if at.config.StrategyConfig.RiskControl.RiskV2CapsEnabled {
		return true
	}
	if at.runtimeScopeEnabled() {
		switch at.currentRuntimeScope().Mode {
		case RuntimeScopeLiveShadow, RuntimeScopeCanaryLocked:
			return true
		}
	}
	return false
}

// riskV2CapPct is the per-trade planned-loss cap (percent of
// equity) for one decision under v2.
func riskV2CapPct(decision *kernel.Decision) float64 {
	if decision == nil {
		return riskV2BasePct
	}
	if strings.EqualFold(decision.SelectedHunterV7Tier, "EXECUTABLE") {
		if riskV2IsAGrade(decision.SelectedHunterV7Setup) {
			return riskV2HardTopPct
		}
		return riskV2StandardPct
	}
	return riskV2BasePct
}

// riskV2DailyLossProximity returns (limitPct, lossPct, armed) for
// the near-limit gate: the day loss is recomputed from the
// breaker's day-start equity snapshot and the cycle's current
// equity, exactly as the breaker's own evaluation computes it.
func (at *AutoTrader) riskV2DailyLossProximity(equity float64) (float64, float64, bool) {
	cfg := at.dailyLossConfig()
	if cfg.Mode == store.DailyLossBreakerOff || cfg.MaxDailyLossPct <= 0 {
		return 0, 0, false
	}
	at.dailyLoss.mu.Lock()
	at.dailyLossLoadLocked()
	st := at.dailyLoss.state
	at.dailyLoss.mu.Unlock()
	if st.Day != store.DailyLossDay(at.dailyLossNow()) || st.DayStartEquity <= 0 || equity <= 0 {
		return cfg.MaxDailyLossPct, 0, true
	}
	loss := (st.DayStartEquity - equity) / st.DayStartEquity * 100
	if loss < 0 {
		loss = 0
	}
	return cfg.MaxDailyLossPct, loss, true
}

// enforceRiskV2OpenGates runs the non-sizing v2 gates for one open
// decision at the order adapter (ctx carries the account and the
// open book). The sizing clamp itself lives in
// enforceSingleTradeLossLimit, which every open path funnels
// through (including the post-preflight recheck).
func (at *AutoTrader) enforceRiskV2OpenGates(ctx *kernel.Context, decision *kernel.Decision) error {
	if !at.riskV2CapsActive() || decision == nil {
		return nil
	}
	side := "long"
	if decision.Action == "open_short" {
		side = "short"
	}
	now := time.Now()

	// Cooldowns (pacing, fail-open on store errors: the caps above
	// are the safety boundary, not this lookup).
	if at.store != nil {
		if last, ok, err := at.store.Position().LatestClosedPosition(at.id, decision.Symbol, side); err == nil && ok && last.ExitTime > 0 {
			closedAt := time.UnixMilli(last.ExitTime)
			window := riskV2CloseCooldown
			reason := "close"
			if strings.Contains(strings.ToLower(last.CloseReason), "stop") {
				window = riskV2StopOutCooldown
				reason = "stop_out"
			}
			if until := closedAt.Add(window); now.Before(until) {
				return fmt.Errorf("⛔ [U48] %s %s re-entry blocked: %s cooldown until %s (risk_v2_cooldown)",
					decision.Symbol, decision.Action, reason, until.Format(time.RFC3339))
			}
		} else if err != nil {
			logger.Warnf("  ⚠️ [U48] cooldown lookup failed for %s: %v (continuing)", decision.Symbol, err)
		}
	}

	if ctx == nil {
		return nil
	}
	equity := ctx.Account.TotalEquity

	// Margin soft gate: above 65% usage the book is managed, not
	// grown.
	if ctx.Account.MarginUsedPct > riskV2MarginSoftGatePct {
		return fmt.Errorf("⛔ [U48] %s %s blocked: margin usage %.1f%% above the %.0f%% soft gate; management only (risk_v2_margin_gate)",
			decision.Symbol, decision.Action, ctx.Account.MarginUsedPct, riskV2MarginSoftGatePct)
	}

	// Near the daily-loss limit, only A-grade setups may open.
	if limit, loss, armed := at.riskV2DailyLossProximity(equity); armed && limit-loss <= riskV2NearLimitBandPP {
		if !riskV2IsAGrade(decision.SelectedHunterV7Setup) {
			return fmt.Errorf("⛔ [U48] %s %s blocked: day loss %.2f%% is within %.0fpp of the %.2f%% limit; A-grade setups only (risk_v2_near_limit)",
				decision.Symbol, decision.Action, loss, riskV2NearLimitBandPP, limit)
		}
	}

	// Portfolio open-risk cap.
	if equity > 0 {
		openRisk := 0.0
		for _, pos := range ctx.Positions {
			if pos.StopLoss > 0 && pos.EntryPrice > 0 && pos.Quantity > 0 {
				openRisk += math.Abs(pos.EntryPrice-pos.StopLoss) * pos.Quantity
			}
		}
		newRisk := 0.0
		if data, ok := ctx.MarketDataMap[decision.Symbol]; ok && data != nil && data.CurrentPrice > 0 && decision.StopLoss > 0 {
			newRisk = decision.PositionSizeUSD * math.Abs(data.CurrentPrice-decision.StopLoss) / data.CurrentPrice
		}
		if (openRisk+newRisk)/equity*100 > riskV2PortfolioCapPct {
			return fmt.Errorf("⛔ [U48] %s %s blocked: portfolio open risk %.2f%% + new %.2f%% exceeds the %.2f%% cap (risk_v2_portfolio_cap)",
				decision.Symbol, decision.Action, openRisk/equity*100, newRisk/equity*100, riskV2PortfolioCapPct)
		}
	}
	return nil
}
