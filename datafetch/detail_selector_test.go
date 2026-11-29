package datafetch

import "testing"

func TestSelectDetailSymbolsIncludesMoversAndFundingOutliers(t *testing.T) {
	symbols := []string{
		"VOL1USDT", "VOL2USDT", "VOL3USDT", "VOL4USDT", "VOL5USDT",
		"AMPUSDT", "GAINERUSDT", "LOSERUSDT", "FUNDUSDT",
	}
	tickers := map[string]*ticker24hrRaw{
		"VOL1USDT":   {Symbol: "VOL1USDT", QuoteVolume: "100000000", PriceChangePercent: "1"},
		"VOL2USDT":   {Symbol: "VOL2USDT", QuoteVolume: "90000000", PriceChangePercent: "1"},
		"VOL3USDT":   {Symbol: "VOL3USDT", QuoteVolume: "80000000", PriceChangePercent: "1"},
		"VOL4USDT":   {Symbol: "VOL4USDT", QuoteVolume: "70000000", PriceChangePercent: "1"},
		"VOL5USDT":   {Symbol: "VOL5USDT", QuoteVolume: "60000000", PriceChangePercent: "1"},
		"AMPUSDT":    {Symbol: "AMPUSDT", QuoteVolume: "100000", PriceChangePercent: "2", HighPrice: "2.00", LowPrice: "1.00"},
		"GAINERUSDT": {Symbol: "GAINERUSDT", QuoteVolume: "100000", PriceChangePercent: "48"},
		"LOSERUSDT":  {Symbol: "LOSERUSDT", QuoteVolume: "100000", PriceChangePercent: "-42"},
		"FUNDUSDT":   {Symbol: "FUNDUSDT", QuoteVolume: "100000", PriceChangePercent: "0"},
	}
	premiums := map[string]*premiumIndexRaw{
		"FUNDUSDT": {Symbol: "FUNDUSDT", LastFundingRate: "0.0020"},
	}

	got := selectDetailSymbols(symbols, tickers, premiums, 7)

	for _, want := range []string{"AMPUSDT", "GAINERUSDT", "LOSERUSDT", "FUNDUSDT"} {
		if !containsSymbol(got, want) {
			t.Fatalf("expected %s in detail pool, got %+v", want, got)
		}
	}
}

func containsSymbol(symbols []string, want string) bool {
	for _, sym := range symbols {
		if sym == want {
			return true
		}
	}
	return false
}

// TestPinnedDetailSymbolsStayInDetailSetRegardlessOfTopN (U11 F9) verifies that
// pending conditional-entry symbols pinned on DataFetcher are always prepended
// to the detail set even when they sit outside TopNForDetail, and that clearing
// an owner's pins removes only that owner's symbols.
func TestPinnedDetailSymbolsStayInDetailSetRegardlessOfTopN(t *testing.T) {
	symbols := []string{"VOL1USDT", "VOL2USDT", "VOL3USDT", "TAIL1USDT", "TAIL2USDT"}
	tickers := map[string]*ticker24hrRaw{
		"VOL1USDT":  {Symbol: "VOL1USDT", QuoteVolume: "100000000", PriceChangePercent: "1"},
		"VOL2USDT":  {Symbol: "VOL2USDT", QuoteVolume: "90000000", PriceChangePercent: "1"},
		"VOL3USDT":  {Symbol: "VOL3USDT", QuoteVolume: "80000000", PriceChangePercent: "1"},
		"TAIL1USDT": {Symbol: "TAIL1USDT", QuoteVolume: "1000", PriceChangePercent: "0"},
		"TAIL2USDT": {Symbol: "TAIL2USDT", QuoteVolume: "500", PriceChangePercent: "0"},
	}
	base := selectDetailSymbols(symbols, tickers, nil, 2)
	if containsSymbol(base, "TAIL2USDT") {
		t.Fatalf("precondition failed: TAIL2USDT should be outside TopN=2, got %v", base)
	}

	f := NewDataFetcher(FetcherConfig{TopNForDetail: 2})
	f.SetPinnedDetailSymbols("conditional:t1", []string{"tail2usdt"})
	f.SetPinnedDetailSymbols("conditional:t2", []string{"TAIL1USDT", "UNKNOWNUSDT"})

	merged := mergePinnedDetailSymbols(base, symbols, f.pinnedDetailSymbols())
	if !containsSymbol(merged, "TAIL2USDT") || !containsSymbol(merged, "TAIL1USDT") {
		t.Fatalf("expected pinned tail symbols in detail set, got %v", merged)
	}
	if containsSymbol(merged, "UNKNOWNUSDT") {
		t.Fatalf("unknown symbol must not be injected, got %v", merged)
	}
	if merged[0] != "TAIL1USDT" || merged[1] != "TAIL2USDT" {
		t.Fatalf("pinned symbols must launch first ahead of deadline truncation, got %v", merged)
	}

	// Clearing t1 unpins TAIL2USDT while keeping t2's TAIL1USDT.
	f.SetPinnedDetailSymbols("conditional:t1", nil)
	merged2 := mergePinnedDetailSymbols(base, symbols, f.pinnedDetailSymbols())
	if containsSymbol(merged2, "TAIL2USDT") || !containsSymbol(merged2, "TAIL1USDT") {
		t.Fatalf("expected only TAIL1USDT pinned after clearing t1, got %v", merged2)
	}
}
