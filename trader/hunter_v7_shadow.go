package trader

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/store"
)

// U52 — Live-Shadow simulator.
//
// Under the U47 LIVE_SHADOW scope, opens flow through the full
// gate chain (U42 guard, breakers, U48 caps, U50 contract,
// sizing) and land in placeOpenOrderWithLifecycle, where the
// dispatch is replaced by a shadow fill in the store ledger.
// A background walker then replays each open shadow trade over
// native 1m bars with the U43 R-ladder walk (detailed variant)
// and closes it with the fee-net realized R. The Q5 evaluator
// (store.EvaluateQ5) grades a whole run. No exchange call is
// reachable from this file.

// shadowHorizon is the OD-2 outcome horizon.
const shadowHorizon = 8 * time.Hour

// recordShadowFill persists one shadow fill. Called only from
// the LIVE_SHADOW dispatch seam.
func (at *AutoTrader) recordShadowFill(decision *kernel.Decision, side string, executionPrice float64) error {
	if at.store == nil {
		return fmt.Errorf("[U52] shadow fill for %s dropped: no store", decision.Symbol)
	}
	entry := executionPrice
	if entry <= 0 {
		entry = decision.Price
	}
	stop := decision.StopLoss
	if entry <= 0 || stop <= 0 {
		return fmt.Errorf("[U52] shadow fill for %s lacks entry/stop (entry=%v stop=%v)", decision.Symbol, entry, stop)
	}
	now := time.Now().UTC()
	sh := at.store.HunterV7Shadow()
	run, err := sh.CurrentRun(now)
	if err != nil {
		return fmt.Errorf("[U52] shadow run lookup failed: %w", err)
	}
	direction := "LONG"
	if side == "short" {
		direction = "SHORT"
	}
	entryMode := "immediate"
	if decision.HunterV7ConditionalEntry {
		entryMode = "conditional"
	}
	trade := &store.HunterV7ShadowTrade{
		RunID:       run.ID,
		Symbol:      decision.Symbol,
		Direction:   direction,
		SetupType:   decision.SelectedHunterV7Setup,
		EntryMode:   entryMode,
		EntryPrice:  entry,
		EntryAt:     now,
		StopPrice:   stop,
		TP1Price:    decision.TakeProfit,
		StopDistPct: math.Abs(entry-stop) / entry,
		Status:      "open",
	}
	if err := sh.CreateTrade(trade); err != nil {
		return fmt.Errorf("[U52] shadow fill persist failed: %w", err)
	}
	logger.Infof("  🌑 [U52-SHADOW] fill %s %s entry=%.6f stop=%.6f tp1=%.6f mode=%s run=%d (no live order)", trade.Symbol, direction, entry, stop, trade.TP1Price, entryMode, run.ID)
	return nil
}

// hunterV7ShadowWalker steps open shadow trades over native
// bars until the ladder walk terminates or the horizon passes.
type hunterV7ShadowWalker struct {
	store  *store.Store
	bars   func(symbol string, from, to time.Time) []TrackedCandle
	feePct func() float64
}

func (w *hunterV7ShadowWalker) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.step(time.Now().UTC())
			}
		}
	}()
}

func (w *hunterV7ShadowWalker) step(now time.Time) {
	if w.store == nil || w.bars == nil {
		return
	}
	sh := w.store.HunterV7Shadow()
	run, err := sh.CurrentRun(now)
	if err != nil {
		return
	}
	open, err := sh.OpenTrades(run.ID)
	if err != nil || len(open) == 0 {
		return
	}
	fee := 0.0015
	if w.feePct != nil {
		fee = w.feePct()
	}
	for _, trade := range open {
		w.stepTrade(sh, trade, now, fee)
	}
}

func (w *hunterV7ShadowWalker) stepTrade(sh *store.HunterV7ShadowStore, trade store.HunterV7ShadowTrade, now time.Time, fee float64) {
	horizon := trade.EntryAt.Add(shadowHorizon)
	to := now
	if to.After(horizon.Add(time.Minute)) {
		to = horizon.Add(time.Minute)
	}
	raw := w.bars(trade.Symbol, trade.EntryAt, to)
	anchor := trade.EntryAt.Truncate(time.Minute)
	bars := make([]rLadderBar, 0, len(raw))
	var times []time.Time
	for _, c := range raw {
		if !c.T.After(anchor) {
			continue // the anchor bar itself is not a walk bar (OD-2)
		}
		bars = append(bars, rLadderBar{Open: c.Open, High: c.High, Low: c.Low, Close: c.Close})
		times = append(times, c.T)
	}
	if len(bars) == 0 {
		return
	}
	long := trade.Direction == "LONG"
	d := trade.StopDistPct
	if d <= 0 {
		return
	}
	tp1StructR := 0.0
	if trade.TP1Price > 0 {
		tp1StructR = math.Abs(trade.TP1Price-trade.EntryPrice) / (trade.EntryPrice * d)
	}
	res := simulateRLadderWalkDetailed(bars, trade.EntryPrice, d, long, tp1StructR)
	net := rLadderToNet(res.GrossR, d, fee)
	if res.Terminated && res.ExitBar >= 0 && res.ExitBar < len(bars) {
		exitPrice := trade.EntryPrice * (1 + res.ExitR*d)
		if !long {
			exitPrice = trade.EntryPrice * (1 - res.ExitR*d)
		}
		exitAt := times[res.ExitBar].Add(time.Minute)
		if err := sh.CloseTrade(trade.ID, exitPrice, exitAt, net, res.Events.TP0, res.Events.TP1, res.Events.FullStop); err != nil {
			logger.Warnf("  ⚠ [U52] shadow close failed for %s: %v", trade.Symbol, err)
			return
		}
		logger.Infof("  🌑 [U52-SHADOW] closed %s %s net=%.3fR tp0=%v tp1=%v stop=%v", trade.Symbol, trade.Direction, net, res.Events.TP0, res.Events.TP1, res.Events.FullStop)
		return
	}
	if !now.Before(horizon) {
		last := bars[len(bars)-1]
		exitAt := times[len(times)-1].Add(time.Minute)
		if err := sh.CloseTrade(trade.ID, last.Close, exitAt, net, res.Events.TP0, res.Events.TP1, res.Events.FullStop); err != nil {
			logger.Warnf("  ⚠ [U52] shadow horizon close failed for %s: %v", trade.Symbol, err)
			return
		}
		logger.Infof("  🌑 [U52-SHADOW] horizon-closed %s %s net=%.3fR", trade.Symbol, trade.Direction, net)
	}
}
