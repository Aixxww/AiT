package datafetch

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FetcherConfig holds configuration for the DataFetcher.
type FetcherConfig struct {
	BinanceURL              string        // default "https://fapi.binance.com"
	MaxWorkers              int           // default 50
	TopNForDetail           int           // default 100 (only top N get OI/LSR/Klines)
	Timeout                 time.Duration // default 10s
	KlineIntervals          []KlineInterval
	IncludeNonCryptoFutures bool // include Binance futures stock/commodity/ETF/RWA perps; default false
	// IncludeT2Inputs also fetches the two extra per-symbol feeds the
	// Hunter v7 task-2 module consumes — order-book depth (weight 10 per
	// call at limit=100) and the 5m openInterestHist series — on the
	// slow-derivative cadence for detail symbols only. Default false:
	// zero extra requests, snapshots carry neither series.
	IncludeT2Inputs bool

	// FetchBudget (fix 03), optional: the detail-phase deadline, measured
	// from the start of each fetch call (not from the caller's round
	// start). Detail symbols whose worker has not started when it expires
	// are skipped and counted in SnapshotMeta.DetailSkippedDeadline;
	// requests already in flight finish. 0 (default) = only the caller's
	// context applies, as before.
	FetchBudget time.Duration

	// WeightLimitPerMin (fix 05), optional: limit by Binance request weight
	// per minute (binanceRequestWeight) instead of the legacy 1,200
	// requests/min. 0 (default) = legacy limiter, unchanged.
	WeightLimitPerMin float64
	// FuturesDataLimitPer5Min (fix 05), optional: separate per-IP limit for
	// /futures/data endpoints (no IP weight). 0 (default) = none.
	FuturesDataLimitPer5Min int

	// EndpointSubBudgets (#87): with WeightLimitPerMin, also cap each
	// endpoint family at its share of the weight (rate_discipline.go).
	EndpointSubBudgets bool

	// Tiered (fix 05), optional: two-tier fetch over every symbol. Nil
	// (default) = the single-tier TopNForDetail fetch, unchanged.
	Tiered *TieredFetchConfig

	// ErrorSink (TA-6), optional: called once for every REST request that
	// failed after its retries, with the request path including its query
	// string and the final error. Public market-data endpoints only; no
	// keys or signatures are ever in the path. Must be safe for concurrent
	// use. Nil (default) = no sink.
	ErrorSink func(path string, err error)
}

// DataFetcher performs one complete REST data fetch cycle.
type DataFetcher struct {
	cfg     FetcherConfig
	client  *HTTPClient
	symbols []string // cached symbol list, refreshed on each Fetch

	// Fix 05: carried slow-tier data of the two-tier fetch (cfg.Tiered).
	tieredMu sync.Mutex
	tiered   *tieredState

	// U11 F9: owner-scoped pinned symbols (e.g. active pending conditional
	// entries) guaranteed to stay in the detail set so 5m/15m klines keep
	// flowing regardless of TopNForDetail ranking.
	pinnedMu      sync.RWMutex
	pinnedByOwner map[string][]string

	// U19: the detail symbol set of the most recent single-tier fetch
	// (post pin merge). The mover tracker excludes these from pinning —
	// they already receive detail data.
	detailMu   sync.RWMutex
	lastDetail []string
}

// lastDetailSymbols returns the detail set used by the most recent
// single-tier fetch (nil before the first fetch or in tiered mode).
func (f *DataFetcher) lastDetailSymbols() []string {
	if f == nil {
		return nil
	}
	f.detailMu.RLock()
	defer f.detailMu.RUnlock()
	out := make([]string, len(f.lastDetail))
	copy(out, f.lastDetail)
	return out
}

func (f *DataFetcher) recordDetailSymbols(symbols []string) {
	f.detailMu.Lock()
	defer f.detailMu.Unlock()
	f.lastDetail = append(f.lastDetail[:0], symbols...)
}

// SetPinnedDetailSymbols replaces the pinned detail symbol set for owner.
// Passing an empty slice clears owner's pins. Safe for concurrent use.
func (f *DataFetcher) SetPinnedDetailSymbols(owner string, symbols []string) {
	if f == nil {
		return
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = "default"
	}
	norm := make([]string, 0, len(symbols))
	seen := make(map[string]struct{}, len(symbols))
	for _, s := range symbols {
		u := strings.ToUpper(strings.TrimSpace(s))
		if u == "" {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		norm = append(norm, u)
	}
	sort.Strings(norm)
	f.pinnedMu.Lock()
	if f.pinnedByOwner == nil {
		f.pinnedByOwner = make(map[string][]string)
	}
	if len(norm) == 0 {
		delete(f.pinnedByOwner, owner)
	} else {
		f.pinnedByOwner[owner] = norm
	}
	f.pinnedMu.Unlock()
}

func (f *DataFetcher) pinnedDetailSymbols() []string {
	if f == nil {
		return nil
	}
	f.pinnedMu.RLock()
	defer f.pinnedMu.RUnlock()
	if len(f.pinnedByOwner) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, list := range f.pinnedByOwner {
		for _, s := range list {
			if _, dup := seen[s]; dup {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// SetErrorSink replaces the ErrorSink (TA-6) for later requests, so one
// fetcher (and its carried two-tier state) can be reused across harness
// rounds that each log to their own sink (fix 05). Not safe to call while a
// fetch is running.
func (f *DataFetcher) SetErrorSink(sink func(path string, err error)) {
	f.cfg.ErrorSink = sink
	f.client.errorSink = sink
}

type FetchOptions struct {
	KlineIntervals         []KlineInterval
	RefreshSlowDerivatives bool

	// #87 L3 rolling slow refresh. When SlowDue is set it replaces
	// RefreshSlowDerivatives per symbol: a detail symbol for which it
	// returns true fetches its slow derivatives and SlowKlineIntervals this
	// round; the others fetch only KlineIntervals and keep carried values.
	SlowDue            func(symbol string) bool
	SlowKlineIntervals []KlineInterval

	// NoBudget skips FetcherConfig.FetchBudget for this fetch (the
	// collector's start-up full fetch is larger than one round).
	NoBudget bool
}

// NewDataFetcher creates a new DataFetcher.
func NewDataFetcher(cfg FetcherConfig) *DataFetcher {
	if cfg.BinanceURL == "" {
		cfg.BinanceURL = "https://fapi.binance.com"
	}
	if cfg.MaxWorkers <= 0 {
		cfg.MaxWorkers = 50
	}
	if cfg.TopNForDetail <= 0 {
		cfg.TopNForDetail = 100
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if len(cfg.KlineIntervals) == 0 {
		cfg.KlineIntervals = DefaultKlineIntervals
	}
	return &DataFetcher{
		cfg:    cfg,
		client: newFetcherHTTPClient(cfg),
	}
}

// Fetch does one complete data fetch cycle and returns a Snapshot.
//
// Phase 1: 3 concurrent bulk APIs (tickers, premiumIndex, exchangeInfo)
// Phase 2: 50-worker per-symbol data for top N
func (f *DataFetcher) Fetch(ctx context.Context) (*Snapshot, error) {
	return f.FetchWithOptions(ctx, FetchOptions{
		KlineIntervals:         f.cfg.KlineIntervals,
		RefreshSlowDerivatives: true,
	})
}

// FetchWithKlineIntervals does one complete data fetch cycle with the supplied
// kline set. It is used by DataCollector to refresh fast execution timeframes
// more often than slow structural timeframes.
func (f *DataFetcher) FetchWithKlineIntervals(ctx context.Context, klineIntervals []KlineInterval) (*Snapshot, error) {
	return f.FetchWithOptions(ctx, FetchOptions{
		KlineIntervals:         klineIntervals,
		RefreshSlowDerivatives: true,
	})
}

func (f *DataFetcher) FetchWithOptions(ctx context.Context, opts FetchOptions) (*Snapshot, error) {
	start := time.Now()
	if f.cfg.FetchBudget > 0 && !opts.NoBudget {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, f.cfg.FetchBudget)
		defer cancel()
	}
	stats := &fetchStats{}
	ctx = withFetchStats(ctx, stats)
	klineIntervals := opts.KlineIntervals
	if len(klineIntervals) == 0 {
		klineIntervals = f.cfg.KlineIntervals
	}

	// Phase 1: Bulk fetches (concurrent)
	type bulkResult struct {
		tickers   map[string]*ticker24hrRaw
		premiums  map[string]*premiumIndexRaw
		symbols   []string
		tickerErr error
		premErr   error
		symErr    error
	}

	ch := make(chan bulkResult, 1)
	// L0 bulk is the round's priority-1 data (every symbol's price, volume,
	// funding): it is never truncated by the round deadline. The deadline
	// only cuts the detail phase, weakest symbols first (launch order).
	bulkCtx := context.WithoutCancel(ctx)
	go func() {
		ctx := bulkCtx
		var r bulkResult

		// Fetch sequentially to avoid Binance CDN connection resets on concurrent requests.
		// The provider/local package also fetches sequentially and works reliably.
		r.tickers, r.tickerErr = f.fetchAllTickers(ctx)
		r.premiums, r.premErr = f.fetchAllPremiumIndex(ctx)
		r.symbols, r.symErr = f.fetchExchangeInfo(ctx)

		ch <- r
	}()

	bulk := <-ch

	restErrors := 0
	if bulk.tickerErr != nil {
		restErrors++
		log.Printf("datafetch: ticker fetch error: %v", bulk.tickerErr)
	}
	if bulk.premErr != nil {
		restErrors++
		log.Printf("datafetch: premiumIndex fetch error: %v", bulk.premErr)
	}
	if bulk.symErr != nil {
		return nil, fmt.Errorf("datafetch: exchangeInfo fetch failed: %w", bulk.symErr)
	}

	if bulk.tickers == nil {
		bulk.tickers = make(map[string]*ticker24hrRaw)
	}
	if bulk.premiums == nil {
		bulk.premiums = make(map[string]*premiumIndexRaw)
	}

	f.symbols = bulk.symbols

	// Sort symbols by quote volume descending so top N = highest volume
	sort.Slice(f.symbols, func(i, j int) bool {
		vi := quoteVolume(bulk.tickers[f.symbols[i]])
		vj := quoteVolume(bulk.tickers[f.symbols[j]])
		return vi > vj
	})

	// Phase 2: Per-symbol data. Fix 05: with cfg.Tiered, every symbol
	// (fast tier + rolling slow tier; opts.KlineIntervals and
	// RefreshSlowDerivatives are replaced by the tier config); otherwise the
	// top N, unchanged.
	var (
		snapshots map[string]*SymbolSnapshot
		detail    detailCounts
		tm        tieredMeta
	)
	if f.cfg.Tiered != nil {
		snapshots, detail, tm = f.fetchTieredData(ctx, bulk.tickers, bulk.premiums)
	} else {
		detailSymbols := selectDetailSymbols(f.symbols, bulk.tickers, bulk.premiums, f.cfg.TopNForDetail)
		detailSymbols = mergePinnedDetailSymbols(detailSymbols, f.symbols, f.pinnedDetailSymbols())
		f.recordDetailSymbols(detailSymbols)
		snapshots, detail = f.fetchPerSymbolData(ctx, f.symbols, detailSymbols, bulk.tickers, bulk.premiums, perSymbolPlan{
			klines:     klineIntervals,
			slowKlines: opts.SlowKlineIntervals,
			slowDue:    slowDueFunc(opts),
		})
	}
	restErrors += detail.symbolErrors

	snap := &Snapshot{
		Symbols:   snapshots,
		CreatedAt: time.Now(),
		Meta: SnapshotMeta{
			SymbolCount:   len(f.symbols),
			FetchDuration: time.Since(start),
			RestErrors:    restErrors,

			DetailRequested:       detail.requested,
			DetailCompleted:       detail.completed,
			DetailSkippedDeadline: detail.skipped,
			FailedRequests:        stats.failed(),
			EndpointLatency:       stats.endpointLatency(),

			Tiered:        f.cfg.Tiered != nil,
			SlowEvery:     tm.slowEvery,
			FetchIndex:    tm.fetchIndex,
			T2InputsTopN:  tm.topN,
			SlowRefreshed: tm.slowRefreshed,
			SlowCarried:   tm.slowCarried,
			SlowMissing:   tm.slowMissing,
			SlowMaxAge:    tm.slowMaxAge,
		},
	}
	snap.Meta.Requests, snap.Meta.Weight, snap.Meta.RateLimited, snap.Meta.MaxServerWeight = stats.budget()
	snap.Meta.SlowDue = detail.slowDue

	return snap, nil
}

// quoteVolume extracts quoteVolume as float64 from a ticker, for sorting.
func quoteVolume(t *ticker24hrRaw) float64 {
	if t == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(t.QuoteVolume, 64)
	return f
}

// Symbols returns the cached symbol list from the last Fetch.
func (f *DataFetcher) Symbols() []string {
	return f.symbols
}
