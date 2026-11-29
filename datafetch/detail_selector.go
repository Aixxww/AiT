package datafetch

import (
	"math"
	"sort"
	"strings"
)

// selectDetailSymbols picks up to limit detail symbols by quota (volume,
// amplitude, gainers, losers, funding, then volume fill) and returns them
// in LAUNCH order (fix 03): round-robin by rank within each quota, so the
// strongest name of every signal dimension is fetched first and a round
// truncated by its deadline loses the weakest tail of every quota instead
// of whole quotas (before, the deadline cut the losers/funding quotas,
// which were selected last). The selected set is unchanged.
func selectDetailSymbols(
	symbols []string,
	tickers map[string]*ticker24hrRaw,
	premiums map[string]*premiumIndexRaw,
	limit int,
) []string {
	if limit <= 0 || limit >= len(symbols) {
		out := make([]string, len(symbols))
		copy(out, symbols)
		return out
	}

	selected := make([]string, 0, limit)
	seen := make(map[string]bool, limit)
	rankOf := make(map[string]int, limit)   // rank within its quota (0 = best)
	bucketOf := make(map[string]int, limit) // quota index, in selection order
	bucket := -1
	add := func(sym string, rank int) {
		if len(selected) >= limit || seen[sym] {
			return
		}
		seen[sym] = true
		rankOf[sym], bucketOf[sym] = rank, bucket
		selected = append(selected, sym)
	}
	addRanked := func(quota int, metric func(string) float64) {
		bucket++
		if quota <= 0 || len(selected) >= limit {
			return
		}
		ranked := make([]string, len(symbols))
		copy(ranked, symbols)
		sort.SliceStable(ranked, func(i, j int) bool {
			return metric(ranked[i]) > metric(ranked[j])
		})
		added := 0
		for _, sym := range ranked {
			if added >= quota || len(selected) >= limit {
				break
			}
			if seen[sym] {
				continue
			}
			add(sym, added)
			added++
		}
	}

	volumeQuota := maxInt(1, int(float64(limit)*0.40))
	amplitudeQuota := maxInt(1, int(float64(limit)*0.15))
	gainerQuota := maxInt(1, int(float64(limit)*0.18))
	loserQuota := maxInt(1, int(float64(limit)*0.15))
	fundingQuota := maxInt(1, int(float64(limit)*0.10))

	addRanked(volumeQuota, func(sym string) float64 {
		return quoteVolume(tickers[sym])
	})
	addRanked(amplitudeQuota, func(sym string) float64 {
		return amplitude24h(tickers[sym])
	})
	addRanked(gainerQuota, func(sym string) float64 {
		return priceChange24h(tickers[sym])
	})
	addRanked(loserQuota, func(sym string) float64 {
		return -priceChange24h(tickers[sym])
	})
	addRanked(fundingQuota, func(sym string) float64 {
		return math.Abs(fundingRate(premiums[sym]))
	})
	addRanked(limit-len(selected), func(sym string) float64 {
		return quoteVolume(tickers[sym])
	})

	sort.SliceStable(selected, func(i, j int) bool {
		a, b := selected[i], selected[j]
		if rankOf[a] != rankOf[b] {
			return rankOf[a] < rankOf[b]
		}
		return bucketOf[a] < bucketOf[b]
	})
	return selected
}

// mergePinnedDetailSymbols (U11 F9) ensures every pinned symbol present in
// allSymbols is included at the front of the detail launch list so 5m/15m
// klines keep flowing for active pending conditional entries regardless of
// TopNForDetail ranking or deadline truncation. When pinned is empty, selected
// is returned unchanged.
func mergePinnedDetailSymbols(selected, allSymbols, pinned []string) []string {
	if len(pinned) == 0 {
		return selected
	}
	canonical := make(map[string]string, len(allSymbols))
	for _, s := range allSymbols {
		canonical[strings.ToUpper(strings.TrimSpace(s))] = s
	}
	out := make([]string, 0, len(selected)+len(pinned))
	seen := make(map[string]bool, len(selected)+len(pinned))
	for _, p := range pinned {
		key := strings.ToUpper(strings.TrimSpace(p))
		sym, ok := canonical[key]
		if !ok || seen[sym] {
			continue
		}
		seen[sym] = true
		out = append(out, sym)
	}
	if len(out) == 0 {
		return selected
	}
	for _, s := range selected {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func priceChange24h(t *ticker24hrRaw) float64 {
	if t == nil {
		return 0
	}
	return parseFloat(t.PriceChangePercent)
}

func amplitude24h(t *ticker24hrRaw) float64 {
	if t == nil {
		return 0
	}
	high := parseFloat(t.HighPrice)
	low := parseFloat(t.LowPrice)
	if high <= 0 || low <= 0 {
		return 0
	}
	return (high - low) / low * 100
}

func fundingRate(p *premiumIndexRaw) float64 {
	if p == nil {
		return 0
	}
	return parseFloat(p.LastFundingRate)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
