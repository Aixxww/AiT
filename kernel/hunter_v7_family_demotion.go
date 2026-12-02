package kernel

import (
	"strings"

	local "github.com/Aixxww/AiT/provider/local"
)

// ============================================================================
// U34 — setup-family impairment demotion
// ============================================================================
// When a setup family (setup_type x direction) carries a statistically
// impaired recorded track record (see store.V7FamilyImpaired for the
// criterion), its EXECUTABLE candidates are demoted to REVIEWABLE at
// prompt-final tier time. The demotion is deliberately soft at the funnel
// level — the family keeps its recall and the LLM can still open it —
// but it is mechanically consequential downstream: the LLM adjudicates
// it under the REVIEWABLE standard, and the backend risk-sizing policy
// halves position size for REVIEWABLE opens (reviewable_tier rule).
//
// Persistence hygiene: the signal record keeps the ASSEMBLED tier in
// execution_tier; the demotion shows up only in prompt_final_tier /
// prompt_final_tier_reason, so outcome statistics (which read the
// assembled tier) are never contaminated by the demotion itself.

// HunterV7FamilyImpairment is one family's impairment verdict and the
// track record behind it.
type HunterV7FamilyImpairment struct {
	Impaired   bool
	N          int
	WinRatePct float64
	AvgFeeNetR float64
}

// HunterV7FamilyImpairmentProvider resolves the impairment verdict for
// one setup family. ok=false means "no verdict available" (feature off,
// store unavailable): the candidate is then left untouched.
type HunterV7FamilyImpairmentProvider func(setupType, direction string) (HunterV7FamilyImpairment, bool)

// SetV7FamilyImpairmentProvider installs the optional U34 provider.
func (e *StrategyEngine) SetV7FamilyImpairmentProvider(provider HunterV7FamilyImpairmentProvider) {
	if e != nil {
		e.v7FamilyImpairmentProvider = provider
	}
}

// hunterV7FamilyDemotionReason is the prompt-final tier reason stamped
// on demoted candidates.
const hunterV7FamilyDemotionReason = "family_impaired_demotion"

// applyHunterV7FamilyDemotion resolves each item's family verdict,
// stamps the track record onto the candidate (payload context) and
// demotes impaired EXECUTABLE items to REVIEWABLE. Called once per
// round at the end of hunterV7PromptItems, before finalization records
// the prompt-final tiers.
func (e *StrategyEngine) applyHunterV7FamilyDemotion(items []hunterV7PromptCandidate) {
	if e == nil || e.v7FamilyImpairmentProvider == nil {
		return
	}
	for i := range items {
		coin := &items[i].Coin
		if coin.V7SetupType == "" || coin.Direction == "" {
			continue
		}
		verdict, ok := e.v7FamilyImpairmentProvider(coin.V7SetupType, coin.Direction)
		if !ok {
			continue
		}
		stamp := verdict
		coin.V7FamilyImpairment = &stamp
		if verdict.Impaired && strings.EqualFold(items[i].Tier, "EXECUTABLE") {
			items[i].Tier = "REVIEWABLE"
			items[i].Reason = hunterV7FamilyDemotionReason
		}
	}
}

// Payload accessors (U34): a nil verdict renders as absent fields.
// hunterV7Extension60mATRRatio expresses the trailing-60m price change in
// units of the 1h ATR (percent of price): change_1h_pct / atr_1h_pct. It is
// nil when the ATR or last price is unknown, so the payload omits the field
// instead of publishing a meaningless ratio (U35 C5b').
func hunterV7Extension60mATRRatio(pc *local.V7PriceContext) *float64 {
	if pc == nil || pc.ATR1h <= 0 || pc.Last <= 0 {
		return nil
	}
	atrPct := pc.ATR1h / pc.Last * 100
	if atrPct <= 0 {
		return nil
	}
	r := pc.Change1h / atrPct
	return &r
}

func hunterV7FamilyImpaired(coin CandidateCoin) bool {
	return coin.V7FamilyImpairment != nil && coin.V7FamilyImpairment.Impaired
}

func hunterV7FamilyN(coin CandidateCoin) int {
	if coin.V7FamilyImpairment == nil {
		return 0
	}
	return coin.V7FamilyImpairment.N
}

func hunterV7FamilyWinRatePtr(coin CandidateCoin) *float64 {
	if coin.V7FamilyImpairment == nil {
		return nil
	}
	v := coin.V7FamilyImpairment.WinRatePct
	return &v
}

func hunterV7FamilyAvgFeeNetRPtr(coin CandidateCoin) *float64 {
	if coin.V7FamilyImpairment == nil {
		return nil
	}
	v := coin.V7FamilyImpairment.AvgFeeNetR
	return &v
}
