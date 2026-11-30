package local

import "sort"

// ============================================================================
// Hunter v8 — Correlation / Thematic De-dup Filter (v8-SPEC P2-2)
// ============================================================================
// Prevents flooding the LLM prompt with too many similar signals from the same
// thematic bucket.  After the router ranks all signals, this filter keeps at
// most maxPerTheme per theme (sorted by AIPriority descending).

// SignalTheme groups similar setups into broad thematic buckets.
type SignalTheme string

const (
	ThemeLongMomentum  SignalTheme = "long_momentum"
	ThemeLongReversal  SignalTheme = "long_reversal"
	ThemeShortReversal SignalTheme = "short_reversal"
	// ThemeShortMomentum groups short-side momentum/breakdown setups (U17a):
	// previously these fell into ThemeUnknown and competed with long setups
	// for the same 3 slots.
	ThemeShortMomentum SignalTheme = "short_momentum"
	// ThemeEventLong / ThemeEventShort group the direction-aware
	// range_expansion_event setup (U17a): the same event setup can fire long
	// or short, so each direction gets its own bucket.
	ThemeEventLong    SignalTheme = "event_long"
	ThemeEventShort   SignalTheme = "event_short"
	ThemeRangeBound   SignalTheme = "range_bound"
	ThemeSqueeze      SignalTheme = "squeeze"
	ThemeAccumulation SignalTheme = "accumulation"
	ThemeFunding      SignalTheme = "funding"
	ThemeScalp        SignalTheme = "scalp"
	ThemeUnknown      SignalTheme = "unknown"
	// ThemeGenericFallback (U18b): the generic fallback classifier's own
	// correlation bucket, so the per-theme cap applies to fallback rows
	// as one family without diluting dedicated themes.
	ThemeGenericFallback SignalTheme = "generic_fallback"
)

// CorrelationFilter limits the number of signals per thematic bucket.
type CorrelationFilter struct {
	maxPerTheme int
}

// NewCorrelationFilter creates a filter with the given per-theme cap.
func NewCorrelationFilter(maxPerTheme int) *CorrelationFilter {
	if maxPerTheme <= 0 {
		maxPerTheme = 3
	}
	return &CorrelationFilter{maxPerTheme: maxPerTheme}
}

// DefaultCorrelationFilter returns a filter allowing 3 signals per theme.
func DefaultCorrelationFilter() *CorrelationFilter {
	return NewCorrelationFilter(3)
}

// ClassifyTheme assigns a thematic bucket to a signal.
//
// U17a: every registered router module maps to a directional theme; only
// genuinely unclassifiable input (nil signal, unknown setup, or a
// direction-less range_expansion_event) returns ThemeUnknown. The
// regression sentinel TestU17a_AllRegisteredModulesMapToKnownTheme fails
// if a future module is added without a mapping here.
func (cf *CorrelationFilter) ClassifyTheme(sig *V7SignalOutput) SignalTheme {
	if sig == nil {
		return ThemeUnknown
	}
	switch sig.SetupType {
	case V7SetupLeaderMomentumLong, V7SetupTrendBreakoutLong, V7SetupDisplacementLong,
		V7SetupAltLadderLong, V7SetupMMSTrendRideLong, V7SetupMMSSqueezeLong:
		return ThemeLongMomentum
	case V7SetupPullbackLong, V7SetupPanicReversalLong, V7SetupShortSqueezeLong,
		V7SetupMMSBottomWakeLong:
		return ThemeLongReversal
	case V7SetupDistributionShort, V7SetupLongSqueezeShort:
		return ThemeShortReversal
	case V7SetupAltLadderShort, V7SetupBreakdownShort, V7SetupRelativeWeaknessShort:
		return ThemeShortMomentum
	case V7SetupRangeExpansion:
		// Direction-aware: the same event setup fires both directions, and
		// a long event must never evict (or be evicted by) a short one.
		if sig.Direction == V7DirShort {
			return ThemeEventShort
		}
		if sig.Direction == V7DirLong {
			return ThemeEventLong
		}
		return ThemeUnknown
	case V7SetupRangeReversion:
		return ThemeRangeBound
	case V7SetupAccumulationLong, V7SetupAccumulationWatch, V7SetupWhaleFlow:
		return ThemeAccumulation
	case V7SetupFundingReversal:
		return ThemeFunding
	case V7SetupVolatilitySqueeze, V7SetupPreSqueezeWatch:
		return ThemeSqueeze
	case V7SetupIntradayScalp:
		return ThemeScalp
	case V7SetupGenericMomentumLong, V7SetupGenericBreakdownShort:
		return ThemeGenericFallback
	default:
		return ThemeUnknown
	}
}

// lessV7SignalPriority orders signals for LLM-facing selection: highest
// AIPriority first, ties broken by symbol ascending so selection is fully
// deterministic (U17a: FilterByCorrelation previously sorted on priority
// alone while iterating a map of theme buckets, so equal-priority ties
// resolved non-deterministically run to run).
func lessV7SignalPriority(a, b V7SignalOutput) bool {
	if a.AIPriority != b.AIPriority {
		return a.AIPriority > b.AIPriority
	}
	return a.Symbol < b.Symbol
}

// FilterByCorrelation keeps at most maxPerTheme signals per theme, selected
// by highest AIPriority.  The returned slice is sorted by AIPriority desc.
func (cf *CorrelationFilter) FilterByCorrelation(signals []V7SignalOutput) []V7SignalOutput {
	if cf == nil || len(signals) == 0 {
		return signals
	}

	// Group by theme
	type themed struct {
		theme   SignalTheme
		signals []V7SignalOutput
	}
	themeBuckets := make(map[SignalTheme]*themed)

	for _, sig := range signals {
		theme := cf.ClassifyTheme(&sig)
		b, ok := themeBuckets[theme]
		if !ok {
			b = &themed{theme: theme}
			themeBuckets[theme] = b
		}
		b.signals = append(b.signals, sig)
	}

	// Sort each bucket by AIPriority desc (symbol tie-break), keep top maxPerTheme
	var result []V7SignalOutput
	for _, b := range themeBuckets {
		sort.Slice(b.signals, func(i, j int) bool {
			return lessV7SignalPriority(b.signals[i], b.signals[j])
		})
		limit := cf.maxPerTheme
		if limit > len(b.signals) {
			limit = len(b.signals)
		}
		result = append(result, b.signals[:limit]...)
	}

	// Sort result by AIPriority desc (symbol tie-break)
	sort.Slice(result, func(i, j int) bool {
		return lessV7SignalPriority(result[i], result[j])
	})

	return result
}
