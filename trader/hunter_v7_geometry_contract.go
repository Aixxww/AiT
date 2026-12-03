package trader

import (
	"fmt"
	"math"
	"time"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/logger"
	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// U50 GeometryContract compiler + PlanningSnapshot freeze.
//
// The LLM proposes geometry; code owns it. At the execution seam
// (after the U48 gates, before the order) the compiler re-runs
// the M3b geometry evaluation on the decision's entry/stop/TP1
// and binds the result: the stop is snapped to the structural
// band, phi (fee share of the bound stop distance) must stay
// under the frozen cap, and the A3 room check — TradableRoomR'
// >= 1.15R, computed ONLY on the bound geometry, never as a
// standalone screen — must pass. TP1 is never moved (U39: it is
// already the nearest structure); TP0/TP2 derive from the bound
// stop distance at the U43 ladder fractions.
//
// Modes (risk_control.geometry_contract_mode): off (default,
// nothing runs), shadow (compile + log + freeze the snapshot;
// the decision's own geometry governs), enforce (bound geometry
// written into the decision; unbindable geometry blocks the
// open with store.V7BlockedReasonGeometryContract). Ŝ rides
// along as snapshot metadata only — it never rejects anything.
//
// The 1.15R and phi constants are FROZEN by the final plan (A3):
// they are not tuned from shadow data.

const (
	geometryContractModeShadow  = "shadow"
	geometryContractModeEnforce = "enforce"

	// geometryContractPhiMax caps the fee's share of the bound
	// stop distance: phi = fee / d <= 0.125, i.e. d >= 8x fee —
	// the same 8x floor inside M3b's dMin.
	geometryContractPhiMax = 0.125
	// geometryContractRoomMinR is the frozen A3 floor for
	// TradableRoomR' on the bound geometry.
	geometryContractRoomMinR = 1.15
	// TP0/TP2 fractions of the bound stop distance (U43 ladder).
	geometryContractTP0R = 0.75
	geometryContractTP2R = 2.0
)

// geometryContractResult is one compile.
type geometryContractResult struct {
	Compiled     bool // false: insufficient inputs (no ATR / no prices) — never binds, never rejects
	Disposition  string
	Entry        float64
	BoundStop    float64
	BoundTP1     float64
	TP0          float64
	TP2          float64
	Room         float64
	HasRoom      bool
	Phi          float64
	Reject       bool
	RejectReason string // disposition / "phi_above_cap" / "room_below_floor" / "no_structural_tp1"
}

// compileGeometryContract is the pure compiler core.
func compileGeometryContract(entry, stop, tp1 float64, long bool, feePct float64, bars15, bars1h, bars4h []local.GeometryShadowBar) geometryContractResult {
	v := local.EvaluateGeometryShadow(entry, stop, tp1, long, bars15, bars1h, bars4h)
	r := geometryContractResult{Disposition: v.Disposition, Entry: entry, BoundTP1: tp1}
	if v.Disposition == "no_atr" || entry <= 0 || stop <= 0 {
		return r
	}
	r.Compiled = true
	r.BoundStop = v.SnappedStop
	r.Room, r.HasRoom = v.TradableRoomR, v.HasRoom
	if v.StopDistPct > 0 {
		r.Phi = feePct / v.StopDistPct
	}
	boundR := math.Abs(entry - r.BoundStop)
	if long {
		r.TP0 = entry + geometryContractTP0R*boundR
		r.TP2 = entry + geometryContractTP2R*boundR
	} else {
		r.TP0 = entry - geometryContractTP0R*boundR
		r.TP2 = entry - geometryContractTP2R*boundR
	}
	switch {
	case v.Disposition == "reject_wide" || v.Disposition == "reject_snapwide" || v.Disposition == "reject_noswing":
		r.Reject, r.RejectReason = true, v.Disposition
	case r.Phi > geometryContractPhiMax:
		r.Reject, r.RejectReason = true, "phi_above_cap"
	case !r.HasRoom:
		r.Reject, r.RejectReason = true, "no_structural_tp1"
	case r.Room < geometryContractRoomMinR:
		r.Reject, r.RejectReason = true, "room_below_floor"
	}
	return r
}

// geometryContractMode resolves the U50 mode for this trader.
func (at *AutoTrader) geometryContractMode() string {
	if at == nil || at.config.StrategyConfig == nil {
		return store.DefaultGeometryContractMode
	}
	return at.config.StrategyConfig.RiskControl.EffectiveGeometryContractMode()
}

// geometryContractBars returns the closed-bar series for the
// compiler: the cycle's market data when the seam has it
// (provenance = what the LLM saw), else the trader's snapshot
// engine via the conditional-entry bar source (fire path).
func (at *AutoTrader) geometryContractBars(ctx *kernel.Context, symbol, tf string) []local.GeometryShadowBar {
	if ctx != nil && ctx.MarketDataMap != nil {
		if data := ctx.MarketDataMap[symbol]; data != nil {
			if bars := geometryShadowBars(data, tf); len(bars) > 0 {
				return bars
			}
		}
	}
	klines := at.conditionalBarsTF(symbol, tf)
	if len(klines) <= 1 {
		return nil
	}
	klines = klines[:len(klines)-1] // drop the forming bar
	bars := make([]local.GeometryShadowBar, 0, len(klines))
	for _, k := range klines {
		bars = append(bars, local.GeometryShadowBar{High: k.High, Low: k.Low, Close: k.Close})
	}
	return bars
}

// applyGeometryContract compiles the contract for one hunter v7
// open at the execution seam. It returns true when the open must
// be blocked (enforce + reject). Under enforce without a reject
// the decision's geometry is rewritten to the bound geometry.
// Shadow freezes the PlanningSnapshot and logs; off is a no-op.
func (at *AutoTrader) applyGeometryContract(ctx *kernel.Context, decision *kernel.Decision, cand *kernel.CandidateCoin, record *store.DecisionAction) bool {
	mode := at.geometryContractMode()
	if mode == store.DefaultGeometryContractMode || decision == nil || cand == nil {
		return false
	}
	entry := decision.Price
	stop := decision.StopLoss
	tp1 := decision.TakeProfit
	if cand.V7Invalidation.Price > 0 {
		stop = cand.V7Invalidation.Price
	}
	if cand.V7TP1Price > 0 {
		tp1 = cand.V7TP1Price
	}
	long := decision.Action == "open_long"
	feePct := at.hunterV7FeeNetCostPct()
	res := compileGeometryContract(entry, stop, tp1, long, feePct,
		at.geometryContractBars(ctx, decision.Symbol, "15m"),
		at.geometryContractBars(ctx, decision.Symbol, "1h"),
		at.geometryContractBars(ctx, decision.Symbol, "4h"))
	if !res.Compiled {
		logger.Infof("  🧪 [U50] %s %s not compiled (disposition=%s): insufficient bars/prices, legacy geometry governs", decision.Symbol, decision.Action, res.Disposition)
		return false
	}
	// Freeze the PlanningSnapshot (best-effort bookkeeping; Ŝ is
	// metadata only).
	at.freezeGeometryContractSnapshot(cand, res)
	roomTxt := "n/a"
	if res.HasRoom {
		roomTxt = fmt.Sprintf("%.2f", res.Room)
	}
	if mode == geometryContractModeShadow {
		logger.Infof("  🧪 [U50-SHADOW] %s %s disp=%s stop %.6f->%.6f phi=%.3f room=%s reject=%v(%s)",
			decision.Symbol, decision.Action, res.Disposition, stop, res.BoundStop, res.Phi, roomTxt, res.Reject, res.RejectReason)
		return false
	}
	// enforce
	if res.Reject {
		logger.Infof("  ⛔ [U50] %s %s blocked by geometry contract: %s (disp=%s phi=%.3f room=%s)",
			decision.Symbol, decision.Action, res.RejectReason, res.Disposition, res.Phi, roomTxt)
		if record != nil {
			record.BlockedReasonCode = store.V7BlockedReasonGeometryContract
		}
		return true
	}
	if res.BoundStop > 0 && res.BoundStop != decision.StopLoss {
		logger.Infof("  📐 [U50] %s %s stop bound %.6f -> %.6f (disp=%s)", decision.Symbol, decision.Action, decision.StopLoss, res.BoundStop, res.Disposition)
		decision.StopLoss = res.BoundStop
	}
	if res.BoundTP1 > 0 {
		decision.TakeProfit = res.BoundTP1
	}
	decision.HunterV7TP0Price = res.TP0
	decision.HunterV7TP1Price = res.BoundTP1
	decision.HunterV7TP2Price = res.TP2
	return false
}

// freezeGeometryContractSnapshot persists the PlanningSnapshot
// (write-once at the store) with Ŝ as metadata.
func (at *AutoTrader) freezeGeometryContractSnapshot(cand *kernel.CandidateCoin, res geometryContractResult) {
	st := at.store
	if st == nil || cand == nil {
		return
	}
	snap := store.GeometryContractSnapshot{
		Disposition: res.Disposition,
		Entry:       res.Entry,
		Stop:        res.BoundStop,
		TP0:         res.TP0,
		TP1:         res.BoundTP1,
		TP2:         res.TP2,
	}
	if res.HasRoom {
		room := res.Room
		snap.Room = &room
	}
	if res.Compiled {
		phi := res.Phi
		snap.Phi = &phi
	}
	if shat, _, ok := st.HunterV7CellSHat(cand.V7SetupType, cand.Direction, time.Now()); ok {
		snap.SHat = &shat
	}
	frozen, err := st.HunterV7Signal().FreezeGeometryContract(cand.Symbol, cand.V7SetupType, time.Now(), snap)
	if err != nil {
		logger.Infof("  ⚠ [U50] %s snapshot freeze failed: %v", cand.Symbol, err)
	} else if !frozen {
		logger.Infof("  ⚠ [U50] %s snapshot not frozen (no un-frozen signal record matched)", cand.Symbol)
	}
}
