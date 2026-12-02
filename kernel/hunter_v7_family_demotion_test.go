package kernel

import (
	"testing"
)

// U34: prompt-final demotion of impaired setup families.
func TestU34ApplyHunterV7FamilyDemotion(t *testing.T) {
	engine := &StrategyEngine{}
	engine.SetV7FamilyImpairmentProvider(func(setupType, direction string) (HunterV7FamilyImpairment, bool) {
		switch setupType + "|" + direction {
		case "alt_ladder_momentum_long|LONG":
			return HunterV7FamilyImpairment{Impaired: true, N: 30, WinRatePct: 6.7, AvgFeeNetR: -0.87}, true
		case "breakdown_momentum_short|SHORT":
			return HunterV7FamilyImpairment{Impaired: false, N: 9, WinRatePct: 77.8, AvgFeeNetR: 1.23}, true
		}
		return HunterV7FamilyImpairment{}, false
	})

	items := []hunterV7PromptCandidate{
		{Coin: CandidateCoin{Symbol: "AGTUSDT", Direction: "LONG", V7SetupType: "alt_ladder_momentum_long"}, Tier: "EXECUTABLE", Reason: "assembled_ok"},
		{Coin: CandidateCoin{Symbol: "BTWUSDT", Direction: "LONG", V7SetupType: "alt_ladder_momentum_long"}, Tier: "REVIEWABLE", Reason: "needs_confirm"},
		{Coin: CandidateCoin{Symbol: "XYZUSDT", Direction: "SHORT", V7SetupType: "breakdown_momentum_short"}, Tier: "EXECUTABLE", Reason: "assembled_ok"},
		{Coin: CandidateCoin{Symbol: "QQQUSDT", Direction: "LONG", V7SetupType: "unknown_family"}, Tier: "EXECUTABLE", Reason: "assembled_ok"},
	}
	engine.applyHunterV7FamilyDemotion(items)

	if items[0].Tier != "REVIEWABLE" || items[0].Reason != hunterV7FamilyDemotionReason {
		t.Fatalf("impaired EXECUTABLE = %s/%s, want REVIEWABLE/%s", items[0].Tier, items[0].Reason, hunterV7FamilyDemotionReason)
	}
	if items[0].Coin.V7FamilyImpairment == nil || !items[0].Coin.V7FamilyImpairment.Impaired {
		t.Fatal("demoted candidate must carry the impairment stamp")
	}
	if items[1].Tier != "REVIEWABLE" || items[1].Reason != "needs_confirm" {
		t.Fatalf("already-REVIEWABLE item must keep its own reason, got %s/%s", items[1].Tier, items[1].Reason)
	}
	if items[2].Tier != "EXECUTABLE" {
		t.Fatalf("healthy family must stay EXECUTABLE, got %s", items[2].Tier)
	}
	if items[2].Coin.V7FamilyImpairment == nil || items[2].Coin.V7FamilyImpairment.Impaired {
		t.Fatal("healthy family verdict should be stamped as not impaired")
	}
	if items[3].Tier != "EXECUTABLE" || items[3].Coin.V7FamilyImpairment != nil {
		t.Fatal("no-verdict family must be untouched")
	}
}

// U34: without a provider the demotion is a no-op.
func TestU34ApplyHunterV7FamilyDemotionNoProvider(t *testing.T) {
	engine := &StrategyEngine{}
	items := []hunterV7PromptCandidate{
		{Coin: CandidateCoin{Symbol: "AGTUSDT", Direction: "LONG", V7SetupType: "alt_ladder_momentum_long"}, Tier: "EXECUTABLE", Reason: "assembled_ok"},
	}
	engine.applyHunterV7FamilyDemotion(items)
	if items[0].Tier != "EXECUTABLE" || items[0].Coin.V7FamilyImpairment != nil {
		t.Fatal("demotion must be a no-op without a provider")
	}
}
