package market

import "testing"

// U42: the fallback stamp drives the trader's reduce-action guard,
// so its semantics are pinned here: only a "coinank" series counts
// as fallback-sourced.
func TestU42HasFallbackTimeframe(t *testing.T) {
	if (*Data)(nil).HasFallbackTimeframe() {
		t.Fatal("nil data must not report fallback")
	}
	if (&Data{}).HasFallbackTimeframe() {
		t.Fatal("empty data must not report fallback")
	}
	primary := &Data{TimeframeData: map[string]*TimeframeSeriesData{
		"5m": {Source: "binance"},
		"1h": {Source: "prefetched"},
	}}
	if primary.HasFallbackTimeframe() {
		t.Fatal("binance/prefetched series must not report fallback")
	}
	mixed := &Data{TimeframeData: map[string]*TimeframeSeriesData{
		"5m": {Source: "binance"},
		"1h": {Source: "coinank"},
	}}
	if !mixed.HasFallbackTimeframe() {
		t.Fatal("one coinank series must report fallback")
	}
}
