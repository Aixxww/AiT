package local

import (
	"fmt"
	"log"
	"time"

	"github.com/Aixxww/AiT/datafetch"
)

// ============================================================================
// Hunter v7 — Main Entry Point
// ============================================================================
// ScoreHunterV7 is the top-level function that runs the entire v7 pipeline:
//   1. Build multi-source candidate universe from snapshot
//   2. Detect market regime from BTC/ETH
//   3. Route all symbols through all signal modules
//   4. Return structured, sorted signals ready for AI decision

// ScoreHunterV7 runs the complete Hunter v7 pipeline on a snapshot.
// Returns a sorted slice of V7SignalOutput, highest AI priority first.
func ScoreHunterV7(snap *datafetch.Snapshot, cfg V7Config) []V7SignalOutput {
	return ScoreHunterV7Detailed(snap, cfg).Signals
}

// ScoreHunterV7Detailed runs the complete Hunter v7 pipeline and returns raw
// router output alongside the final LLM-facing signals.
func ScoreHunterV7Detailed(snap *datafetch.Snapshot, cfg V7Config) V7ScoreResult {
	start := time.Now()
	result := V7ScoreResult{}
	if snap == nil || len(snap.Symbols) == 0 {
		log.Printf("🔴 Hunter v7: empty snapshot, skipping")
		return result
	}

	// U10: closed-bar features, both stacks (opt-in).
	if cfg.ClosedBarFeatures {
		snap = V7ClosedBarSnapshot(snap, time.Now())
	}

	// Step 1: Build universe
	universe := BuildV7Universe(snap)
	if len(universe) == 0 {
		log.Printf("⚠️ Hunter v7: 0 symbols in universe")
		return result
	}
	result.Universe = universe

	// Step 2: Detect regime
	regime := DetectV7MarketRegime(snap)
	result.Regime = regime

	// Step 3: Route through all modules
	router := NewV7Router()
	route := router.RouteDetailed(universe, regime, cfg)
	signals := route.OutputSignals
	rawSignals := route.RawSignals
	potentialPool := route.PotentialPool
	signals = ensureV7SignalIDs(signals, cfg.CycleNumber)
	rawSignals = ensureV7SignalIDs(rawSignals, cfg.CycleNumber)

	// Step 3b: Task-2 transplanted setup module (M3). Opt-in via
	// cfg.T2.Enabled; when disabled (the default everywhere) this block
	// is skipped and pipeline output is unchanged.
	if cfg.T2 != nil && cfg.T2.Enabled {
		t2Out := RunV7T2Module(snap, cfg.T2, cfg.T2Store, cfg.T2Regime, regime, time.Now())
		if len(t2Out) > 0 {
			t2Out = ensureV7SignalIDs(t2Out, cfg.CycleNumber)
			signals = append(signals, t2Out...)
			rawSignals = append(rawSignals, t2Out...)
			log.Printf("🧲 Hunter v7: Task-2 module emitted %d signals", len(t2Out))
		}
	}

	// Step 4: Cross-cycle watch state upgrade (if state manager is configured)
	if cfg.WatchStateManager != nil {
		upgraded := cfg.WatchStateManager.Process(signals, cfg.CycleNumber)
		if len(upgraded) > 0 {
			signals = mergeV7SignalUpgrades(signals, upgraded)
			rawSignals = mergeV7SignalUpgrades(rawSignals, upgraded)
			signals = ensureV7SignalIDs(signals, cfg.CycleNumber)
			rawSignals = ensureV7SignalIDs(rawSignals, cfg.CycleNumber)
			log.Printf("🔼 Hunter v7: %d watch signals upgraded by state manager", len(upgraded))
		}
	}

	// Step 5 (U3/P3): one direction per symbol per cycle across native and
	// Task-2 signals. Runs only with the T2 module, on T2-carrying symbols.
	if cfg.FinalConflict.Enabled {
		var resolved []V7ConflictResolution
		signals, resolved = ResolveV7FinalDirectionConflicts(signals, cfg.FinalConflict)
		if len(resolved) > 0 {
			signals = ensureV7SignalIDs(signals, cfg.CycleNumber)
			result.ConflictResolutions = resolved
			log.Printf("⚖ Hunter v7: final direction pass resolved %d symbol(s)", len(resolved))
		}
	}

	elapsed := time.Since(start)
	log.Printf("🎯 Hunter v7: %d symbols → %d signals (regime=%s, elapsed=%v)",
		len(universe), len(signals), regime, elapsed)

	// Log top signals for debugging
	for i, sig := range signals {
		if i >= 5 {
			break
		}
		log.Printf("  #%d %s %s [%s] setup=%.1f risk=%.1f timing=%.1f liquidity=%.1f priority=%.1f status=%s",
			i+1, sig.Symbol, sig.Direction, sig.SetupType,
			sig.SetupScore, sig.RiskScore, sig.TimingScore,
			sig.LiquidityScore, sig.AIPriority, sig.Status)
	}

	result.RawSignals = rawSignals
	result.Signals = signals
	result.PotentialPool = potentialPool
	result.DroppedSignals = route.DroppedSignals
	result.Attribution = buildV7AttributionSummary(universe, rawSignals, signals)
	log.Printf("📊 Hunter v7 attribution: universe=%d pools=%v setups=%v status=%v quality=%v output=%v",
		result.Attribution.UniverseTotal,
		result.Attribution.PoolCounts,
		result.Attribution.SetupCounts,
		result.Attribution.StatusCounts,
		result.Attribution.QualityCounts,
		result.Attribution.OutputCounts)
	return result
}

func ensureV7SignalIDs(signals []V7SignalOutput, cycleNumber int) []V7SignalOutput {
	for i := range signals {
		if signals[i].SignalID == "" {
			signals[i].SignalID = buildV7SignalID(cycleNumber, signals[i])
		}
	}
	return signals
}

func buildV7SignalID(cycleNumber int, sig V7SignalOutput) string {
	return fmt.Sprintf("%d|%s|%s|%s", cycleNumber, sig.Symbol, sig.Direction, sig.SetupType)
}

func buildV7AttributionSummary(universe []V7SymbolContext, rawSignals, outputSignals []V7SignalOutput) V7AttributionSummary {
	summary := V7AttributionSummary{
		UniverseTotal: len(universe),
		PoolCounts:    make(map[string]int),
		SetupCounts:   make(map[string]int),
		StatusCounts:  make(map[string]int),
		QualityCounts: make(map[string]int),
		OutputCounts:  make(map[string]int),
	}
	for _, ctx := range universe {
		pool := string(ctx.PoolType)
		if pool == "" {
			pool = "unknown"
		}
		summary.PoolCounts[pool]++
	}
	for _, sig := range rawSignals {
		setup := string(sig.SetupType)
		if setup == "" {
			setup = "unknown"
		}
		status := string(sig.Status)
		if status == "" {
			status = "unknown"
		}
		quality := string(sig.ExecutionQuality)
		if quality == "" {
			quality = "unknown"
		}
		summary.SetupCounts[setup]++
		summary.StatusCounts[status]++
		summary.QualityCounts[quality]++
	}
	for _, sig := range outputSignals {
		setup := string(sig.SetupType)
		if setup == "" {
			setup = "unknown"
		}
		summary.OutputCounts[setup]++
	}
	return summary
}

func mergeV7SignalUpgrades(signals, upgraded []V7SignalOutput) []V7SignalOutput {
	if len(upgraded) == 0 {
		return signals
	}
	upgradeMap := make(map[string]V7SignalOutput, len(upgraded))
	for _, u := range upgraded {
		upgradeMap[u.Symbol+"|"+string(u.SetupType)] = u
	}
	merged := append([]V7SignalOutput{}, signals...)
	for i, sig := range merged {
		key := sig.Symbol + "|" + string(sig.SetupType)
		if u, ok := upgradeMap[key]; ok {
			merged[i] = u
			delete(upgradeMap, key)
		}
	}
	for _, u := range upgradeMap {
		merged = append(merged, u)
	}
	return merged
}

// V7FilterByDirection filters v7 signals by the requested direction.
// Returns only signals matching the direction filter (or all if direction is empty/"BOTH").
// The CandidateCoin conversion should be done in the kernel layer.
func V7FilterByDirection(signals []V7SignalOutput, direction string) []V7SignalOutput {
	if direction == "" || direction == "BOTH" {
		return signals
	}
	var filtered []V7SignalOutput
	for _, sig := range signals {
		if string(sig.Direction) == direction {
			filtered = append(filtered, sig)
		}
	}
	return filtered
}

// V7ConfidenceToCapitalLevel maps v7 confidence letter to the v6 capital level constants.
func V7ConfidenceToCapitalLevel(conf string) (int, string) {
	switch conf {
	case "A":
		return CapitalLevelStrong, "Tier-S PRIME SIGNAL"
	case "B":
		return CapitalLevelMed, "Tier-A"
	case "C":
		return CapitalLevelWeak, "Tier-B LOW CONFIDENCE"
	default:
		return CapitalLevelNone, "Untiered"
	}
}

// Note: V7SignalOutput → CandidateCoin conversion lives in kernel/engine.go
// since CandidateCoin is defined in the kernel package.
