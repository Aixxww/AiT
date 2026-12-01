package kernel

import (
	"strings"

	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// ============================================================================
// U27 — directional-extension risk routing
// ============================================================================
// Postmortem (USELESSUSDT, 2026-12-01): a native alt_ladder_momentum_long
// candidate up +22.9% in 24h and +13% above its 15m EMA99 scored risk 0
// (the risk scorer's first volatility band starts at |change24h| > 25 and
// it had no EMA-stretch term), reached EXECUTABLE at priority 87.8, and
// was market-chased mid-zone; it stopped at -1R in 21 minutes. U27 prices
// the extension (provider/local AssessV7Risk section 8), and this file
// routes the narrow affected slice:
//
//   - an EXECUTABLE native candidate carrying an extension risk tag with
//     timing < 70 is stamped as a conditional entry whose trigger is the
//     entry zone's continuation edge (V7DeriveContinuationTriggerPrice):
//     an approved open registers as a pending entry that fills only on a
//     closed bar beyond the zone — a fresh leg — instead of a market
//     order at the local top. Mirrors the U11 ladder-rebound stamp.
//   - for extension-tagged candidates, the recent swing extreme that
//     price has already tested and failed (still unreclaimed at prompt
//     time) becomes a take-profit level cap: TP may not be priced through
//     a level the market already rejected once.

// hunterV7ExtensionTimingCeiling is the timing score below which an
// extension-tagged EXECUTABLE candidate is considered late-stage.
const hunterV7ExtensionTimingCeiling = 70.0

// hunterV7FailedSwingMinGapPct is the minimum distance (%) between the
// live price and the swing extreme for the extreme to count as tested
// and failed rather than being retested right now.
const hunterV7FailedSwingMinGapPct = 0.5

// HunterV7HasExtensionRiskTag reports whether the candidate carries a
// U27 directional-extension risk tag.
func HunterV7HasExtensionRiskTag(coin CandidateCoin) bool {
	return containsStringValue(coin.V7RiskTags, local.V7RiskTagExtensionMove24h) ||
		containsStringValue(coin.V7RiskTags, local.V7RiskTagExtensionEMAStretch)
}

// hunterV7ExtensionConditionalTrigger derives the fresh-leg conditional
// trigger for an extension-stamped candidate: the entry zone's
// continuation edge via the shared U10 derivation (LONG = zone upper,
// SHORT = zone lower). Continuation-class setups only.
func hunterV7ExtensionConditionalTrigger(coin CandidateCoin) (float64, bool) {
	return local.V7DeriveContinuationTriggerPrice(
		coin.V7EntryZone,
		local.V7Direction(strings.ToUpper(strings.TrimSpace(coin.Direction))),
		local.V7SetupType(coin.V7SetupType),
		HunterV7CandidateATR15m(coin),
	)
}

// hunterV7ExtensionStampQualifies reports whether the candidate may carry
// the U27 extension conditional stamp in its current state.
func hunterV7ExtensionStampQualifies(cc *CandidateCoin, geometry HunterV7ExecutionGeometry) bool {
	if cc == nil || !geometry.ConditionalEntryEnabled || cc.V7Stack == local.V7StackT2 {
		return false
	}
	if cc.V7ExecutionTier != "EXECUTABLE" {
		return false
	}
	if cc.V7TimingScore <= 0 || cc.V7TimingScore >= hunterV7ExtensionTimingCeiling {
		return false
	}
	if !HunterV7HasExtensionRiskTag(*cc) {
		return false
	}
	_, ok := hunterV7ExtensionConditionalTrigger(*cc)
	return ok
}

// hunterV7StampExtensionConditionalAtAssembly stamps the U27 conditional
// entry at scan-time assembly. It never overrides an existing U9/U11
// stamp: a candidate already routed to a conditional path keeps it.
func hunterV7StampExtensionConditionalAtAssembly(cc *CandidateCoin, geometry HunterV7ExecutionGeometry) {
	if cc == nil || cc.V7ConditionalEntry {
		return
	}
	if !hunterV7ExtensionStampQualifies(cc, geometry) {
		return
	}
	trig, ok := hunterV7ExtensionConditionalTrigger(*cc)
	if !ok {
		return
	}
	cc.V7ConditionalEntry = true
	cc.V7ConditionalSource = store.LifecycleEntrySourceExtensionLateStage
	cc.V7TriggerPrice = trig
	cc.V7RRReferencePrice = trig
}

// hunterV7SyncExtensionConditionalStamp re-validates the U27 stamp at
// prompt build (after live re-pricing and re-tiering): it clears the
// stamp when the candidate no longer qualifies (demoted tier, timing
// recovered, conditional entries disabled) and restores the trigger /
// RR reference while it does. Scoped strictly to the U27 source; U9 and
// U11 stamps are never touched.
func hunterV7SyncExtensionConditionalStamp(cc *CandidateCoin, geometry HunterV7ExecutionGeometry) {
	if cc == nil || cc.V7Stack == local.V7StackT2 {
		return
	}
	if cc.V7ConditionalSource != store.LifecycleEntrySourceExtensionLateStage {
		return
	}
	if !hunterV7ExtensionStampQualifies(cc, geometry) {
		cc.V7ConditionalEntry = false
		cc.V7ConditionalSource = ""
		cc.V7TriggerPrice = 0
		cc.V7RRReferencePrice = 0
		return
	}
	if trig, ok := hunterV7ExtensionConditionalTrigger(*cc); ok {
		cc.V7TriggerPrice = trig
		cc.V7RRReferencePrice = trig
	}
}

// hunterV7ApplyExtensionLevels computes the candidate's recent swing
// extremes and, for extension-tagged candidates, the failed-swing TP
// level cap. Runs at prompt build, where the confirmation timeframe
// summaries exist. The swing is the max RecentHigh3 / min RecentLow3
// across the 5m/15m/1h summaries. A cap is set only when the live price
// sits at least hunterV7FailedSwingMinGapPct beyond the extreme in the
// adverse direction — i.e. the level was tested and rejected, and has
// not been reclaimed since.
func hunterV7ApplyExtensionLevels(cc *CandidateCoin) {
	if cc == nil {
		return
	}
	cc.V7SwingHigh, cc.V7SwingLow = 0, 0
	cc.V7TPLevelCap = 0
	for _, name := range []string{"5m", "15m", "1h"} {
		tf, ok := cc.V7ConfirmTimeframes[name]
		if !ok {
			continue
		}
		if tf.RecentHigh3 > 0 && tf.RecentHigh3 > cc.V7SwingHigh {
			cc.V7SwingHigh = tf.RecentHigh3
		}
		if tf.RecentLow3 > 0 && (cc.V7SwingLow == 0 || tf.RecentLow3 < cc.V7SwingLow) {
			cc.V7SwingLow = tf.RecentLow3
		}
	}
	if !HunterV7HasExtensionRiskTag(*cc) || cc.V7PriceContext == nil {
		return
	}
	last := cc.V7PriceContext.Last
	if last <= 0 {
		return
	}
	switch strings.ToUpper(strings.TrimSpace(cc.Direction)) {
	case "LONG":
		if cc.V7SwingHigh > 0 && last < cc.V7SwingHigh*(1-hunterV7FailedSwingMinGapPct/100) {
			cc.V7TPLevelCap = cc.V7SwingHigh
		}
	case "SHORT":
		if cc.V7SwingLow > 0 && last > cc.V7SwingLow*(1+hunterV7FailedSwingMinGapPct/100) {
			cc.V7TPLevelCap = cc.V7SwingLow
		}
	}
}
