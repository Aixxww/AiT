package local

import (
	"math"

	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// Hunter v7 — Risk Scorer
// ============================================================================
// Computes a composite risk score [0, 100] for each signal.
// Higher = more dangerous. Used to filter and tag signals.

// V7RegimeAgainstDirection reports whether direction opposes regime under
// Hunter v7's canonical counter-trend rule: LONG in trend_down or SHORT in
// trend_up. Empty/unknown regimes and non-directional regimes (e.g. range,
// mixed, panic_dump, market_pullback) return false.
func V7RegimeAgainstDirection(direction V7Direction, regime V7MarketRegime) bool {
	return (direction == V7DirLong && regime == V7RegimeTrendDown) ||
		(direction == V7DirShort && regime == V7RegimeTrendUp)
}

// StampV7RegimeAgainstDirection appends store.V7RiskTagRegimeAgainstDirection
// ("regime_against_direction") to sig.RiskTags (idempotently, without
// duplicates) when sig opposes sig.MarketRegime under V7RegimeAgainstDirection.
// Returns true iff the counter-trend condition matches. Shared single source of
// truth for both native (AssessV7Risk) and Task-2 (V7T2Signal.ToV7SignalOutput).
func StampV7RegimeAgainstDirection(sig *V7SignalOutput) bool {
	if sig == nil || !V7RegimeAgainstDirection(sig.Direction, sig.MarketRegime) {
		return false
	}
	sig.RiskTags = appendIfMissing(sig.RiskTags, store.V7RiskTagRegimeAgainstDirection)
	return true
}

// StampV7HTFStructureConflict appends store.V7RiskTagHTFStructureConflict
// ("htf_structure_conflict") to sig.RiskTags (idempotently) when the
// signal's direction opposes higher-timeframe structure: price on the
// wrong side of the 15m VWAP, or the 1h EMA20/EMA60 pair sloped against
// the direction. Returns true iff the tag was applied. U34: the tag is
// evidence only — callers must not price or gate on it yet.
func StampV7HTFStructureConflict(sig *V7SignalOutput, ctx *V7SymbolContext) bool {
	if sig == nil || ctx == nil {
		return false
	}
	conflict := false
	switch sig.Direction {
	case V7DirLong:
		if ctx.VWAP15m > 0 && ctx.CurrentPrice > 0 && ctx.CurrentPrice < ctx.VWAP15m {
			conflict = true
		}
		if ctx.EMA20_1h > 0 && ctx.EMA60_1h > 0 && ctx.EMA20_1h < ctx.EMA60_1h {
			conflict = true
		}
	case V7DirShort:
		if ctx.VWAP15m > 0 && ctx.CurrentPrice > 0 && ctx.CurrentPrice > ctx.VWAP15m {
			conflict = true
		}
		if ctx.EMA20_1h > 0 && ctx.EMA60_1h > 0 && ctx.EMA20_1h > ctx.EMA60_1h {
			conflict = true
		}
	}
	if !conflict {
		return false
	}
	sig.RiskTags = appendIfMissing(sig.RiskTags, store.V7RiskTagHTFStructureConflict)
	return true
}

// U27 directional-extension risk tags. Unlike do_not_market_chase (which
// hard-blocks in several guards), these only price the extension into the
// risk score and surface in the payload; the kernel's extension stamp uses
// them to route late-stage EXECUTABLE candidates to conditional entry.
const (
	V7RiskTagExtensionMove24h    = "extension_move_24h"
	V7RiskTagExtensionEMAStretch = "extension_ema_stretch"
)

// AssessV7Risk computes the risk score for a signal output.
func AssessV7Risk(sig *V7SignalOutput, ctx *V7SymbolContext) float64 {
	var risk float64

	// 1. Volatility risk
	if ctx.Change24h != 0 {
		absChange := math.Abs(ctx.Change24h)
		if absChange > 50 {
			risk += 30
			sig.RiskTags = append(sig.RiskTags, "extreme_volatility")
		} else if absChange > 25 {
			risk += 15
			sig.RiskTags = append(sig.RiskTags, "high_volatility")
		}
		if ctx.Change24h > 60 {
			risk += 20
			sig.RiskTags = append(sig.RiskTags, "extended_24h_gain")
			sig.RiskTags = append(sig.RiskTags, "do_not_market_chase")
		}
	}

	// 2. Funding rate risk
	snap := ctx.Snapshot
	if snap != nil {
		absFund := math.Abs(snap.FundingRate)
		if absFund > 0.001 { // >0.10%
			risk += 30
			sig.RiskTags = append(sig.RiskTags, "funding_extreme")
		} else if absFund > 0.0005 { // >0.05%
			risk += 15
			sig.RiskTags = append(sig.RiskTags, "funding_elevated")
		}

		// 3. Crowding risk (LSR extreme)
		if snap.LSR > 2.5 || snap.LSR < 0.4 {
			risk += 15
			sig.RiskTags = append(sig.RiskTags, "crowding_extreme")
		} else if snap.LSR > 2.0 || snap.LSR < 0.6 {
			risk += 8
			sig.RiskTags = append(sig.RiskTags, "crowding_elevated")
		}
	}

	// 4. Wash trade risk
	if snap != nil && snap.TradeCount24h > 1_000_000 && snap.QuoteVolume24h > 0 {
		avgTradeSize := snap.QuoteVolume24h / float64(snap.TradeCount24h)
		if avgTradeSize < 5 {
			risk += 25
			sig.RiskTags = append(sig.RiskTags, "wash_volume_high")
		}
	}

	// 5. Liquidity risk
	if snap != nil && snap.QuoteVolume24h < 5_000_000 { // < $5M daily volume
		risk += 15
		sig.RiskTags = append(sig.RiskTags, "low_liquidity")
	} else if snap != nil && snap.QuoteVolume24h < 10_000_000 {
		risk += 8
		sig.RiskTags = append(sig.RiskTags, "moderate_liquidity")
	}

	// 6. Regime vs direction risk
	if StampV7RegimeAgainstDirection(sig) {
		risk += 15
	}

	// 6b. Higher-timeframe structure conflict (U34): deterministic tag,
	// instrumentation only — no risk points, no gating. (The AGT loss of
	// 2026-12-02 was visible in the payload only as LLM prose — "15m
	// below VWAP" — with no code-computed marker and no consequence;
	// this tag makes the condition measurable first.)
	StampV7HTFStructureConflict(sig, ctx)

	// 7. OI anomaly risk
	if snap != nil {
		oiDelta := math.Abs(snap.OIDelta1h)
		if oiDelta > 30 {
			risk += 15
			sig.RiskTags = append(sig.RiskTags, "oi_anomaly")
		}
	}

	// 8. Directional extension risk (U27). Section 1 only starts pricing
	// |Change24h| above 25, so a +20..25% day scored zero extension risk
	// (USELESSUSDT 2026-12-01: +22.9% 24h, price +13% above the 15m EMA99,
	// risk score 0, market-chased at the local top and stopped within
	// 21 minutes). Price the run-up in the signal's own direction and the
	// stretch beyond the slow 15m trend line; the tags also feed the
	// kernel's extension conditional-entry stamp and TP level cap.
	switch sig.Direction {
	case V7DirLong:
		if ctx.Change24h >= 20 {
			risk += 10
			sig.RiskTags = append(sig.RiskTags, V7RiskTagExtensionMove24h)
		}
		if ctx.EMA99_15m > 0 && ctx.CurrentPrice > 0 {
			stretch := (ctx.CurrentPrice - ctx.EMA99_15m) / ctx.EMA99_15m * 100
			if stretch >= 12 {
				risk += 20
				sig.RiskTags = append(sig.RiskTags, V7RiskTagExtensionEMAStretch)
			} else if stretch >= 8 {
				risk += 10
				sig.RiskTags = append(sig.RiskTags, V7RiskTagExtensionEMAStretch)
			}
		}
	case V7DirShort:
		if ctx.Change24h <= -20 {
			risk += 10
			sig.RiskTags = append(sig.RiskTags, V7RiskTagExtensionMove24h)
		}
		if ctx.EMA99_15m > 0 && ctx.CurrentPrice > 0 {
			stretch := (ctx.EMA99_15m - ctx.CurrentPrice) / ctx.EMA99_15m * 100
			if stretch >= 12 {
				risk += 20
				sig.RiskTags = append(sig.RiskTags, V7RiskTagExtensionEMAStretch)
			} else if stretch >= 8 {
				risk += 10
				sig.RiskTags = append(sig.RiskTags, V7RiskTagExtensionEMAStretch)
			}
		}
	}

	return clampFloat(risk, 0, 100)
}

// ClassifyV7RiskLevel returns the risk level string.
func ClassifyV7RiskLevel(riskScore float64) V7RiskLevel {
	switch {
	case riskScore <= 30:
		return V7RiskLow
	case riskScore <= 55:
		return V7RiskMedium
	case riskScore <= 75:
		return V7RiskHigh
	default:
		return V7RiskExtreme
	}
}

// AssessLiquidityScore computes a liquidity quality score [0, 100].
// Higher = better liquidity.
func AssessLiquidityScore(ctx *V7SymbolContext) float64 {
	snap := ctx.Snapshot
	if snap == nil {
		return 30 // Conservative default
	}

	var score float64

	// 24h quote volume (max score at > $50M)
	if snap.QuoteVolume24h > 50_000_000 {
		score += 35
	} else if snap.QuoteVolume24h > 20_000_000 {
		score += 25
	} else if snap.QuoteVolume24h > 10_000_000 {
		score += 15
	} else {
		score += 5
	}

	// OI value (max score at > $5M)
	if snap.OI > 5_000_000 {
		score += 30
	} else if snap.OI > 1_000_000 {
		score += 20
	} else if snap.OI > 500_000 {
		score += 10
	}

	// Trade count (normal activity indicator)
	if snap.TradeCount24h > 100_000 {
		score += 15
	} else if snap.TradeCount24h > 10_000 {
		score += 10
	} else {
		score += 5
	}

	// OI/Volume ratio sanity (not wash traded)
	if snap.QuoteVolume24h > 0 && snap.OI > 0 {
		ratio := snap.OI / snap.QuoteVolume24h
		if ratio > 0.01 && ratio < 0.5 {
			score += 20 // Healthy ratio
		} else {
			score += 5 // Suspicious
		}
	}

	return clampFloat(score, 0, 100)
}
