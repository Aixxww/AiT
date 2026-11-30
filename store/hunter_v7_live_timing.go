package store

// Unit U15 — Decision-time live-price timing re-verification reason codes.
//
// Shadow-bookkeeping invariant: these codes are distinct from all existing
// blocked reasons (counter_trend_market_open_forbidden, rerouted_conditional_entry,
// llm_trigger_invalid, etc.) and are never mixed with or reused for unrelated
// guard rejections.
const (
	// V7BlockedReasonLivePriceTimingInvalidated records an open approval
	// (market or conditional) rejected because the live market price has
	// already breached the tighter invalidation/stop level (or blown past the
	// target on a market open), invalidating the closed-bar setup geometry.
	V7BlockedReasonLivePriceTimingInvalidated = "live_price_timing_invalidated"

	// V7BlockedReasonLivePriceTimingStale records a direct market open approval
	// rejected because live entry timing no longer holds at the live market
	// price: live market price unavailable (fail-closed), live price outside
	// the U10 effective entry band, live drift above the configured drift cap,
	// or live-price RR below the strategy/candidate floor.
	V7BlockedReasonLivePriceTimingStale = "live_price_timing_stale"
)
