package kernel

import (
	"testing"

	"github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

// U27 extension stamp / levels / payload contract tests. The fixture is
// the USELESSUSDT 2026-12-01 cycle-83 candidate: alt_ladder_momentum_long,
// EXECUTABLE, timing 65, zone [0.09215, 0.09296], live 0.09256, swing
// high 0.09437 already failed.

func u27ExtensionCoin() CandidateCoin {
	return CandidateCoin{
		Symbol:          "USELESSUSDT",
		Direction:       "LONG",
		V7SetupType:     "alt_ladder_momentum_long",
		V7SignalClass:   "IMPULSE",
		V7ExecutionTier: "EXECUTABLE",
		V7TimingScore:   65,
		V7RiskTags:      []string{local.V7RiskTagExtensionMove24h, local.V7RiskTagExtensionEMAStretch},
		V7EntryZone:     local.V7PriceZone{Lower: 0.09215, Upper: 0.09296},
		V7ATR15mPct:     0.9,
		V7PriceContext:  &local.V7PriceContext{Last: 0.09256},
		V7Invalidation:  local.V7InvalidationRule{Price: 0.09066},
	}
}

func u27Geometry() HunterV7ExecutionGeometry {
	return HunterV7ExecutionGeometry{ConditionalEntryEnabled: true}
}

func TestU27ExtensionStampQualifiesAndStamps(t *testing.T) {
	cc := u27ExtensionCoin()
	hunterV7StampExtensionConditionalAtAssembly(&cc, u27Geometry())
	if !cc.V7ConditionalEntry {
		t.Fatal("expected conditional stamp")
	}
	if cc.V7ConditionalSource != store.LifecycleEntrySourceExtensionLateStage {
		t.Fatalf("source = %q", cc.V7ConditionalSource)
	}
	if cc.V7TriggerPrice != 0.09296 {
		t.Fatalf("trigger = %.8f, want zone upper 0.09296", cc.V7TriggerPrice)
	}
	if cc.V7RRReferencePrice != cc.V7TriggerPrice {
		t.Fatalf("rr reference = %.8f, want trigger", cc.V7RRReferencePrice)
	}
}

func TestU27ExtensionStampGuards(t *testing.T) {
	cases := map[string]func(*CandidateCoin){
		"reviewable tier":  func(c *CandidateCoin) { c.V7ExecutionTier = "REVIEWABLE" },
		"timing recovered": func(c *CandidateCoin) { c.V7TimingScore = 75 },
		"no extension tag": func(c *CandidateCoin) { c.V7RiskTags = nil },
		"t2 stack":         func(c *CandidateCoin) { c.V7Stack = local.V7StackT2 },
	}
	for name, mutate := range cases {
		cc := u27ExtensionCoin()
		mutate(&cc)
		hunterV7StampExtensionConditionalAtAssembly(&cc, u27Geometry())
		if cc.V7ConditionalEntry {
			t.Fatalf("%s: stamp must not apply", name)
		}
	}
	// Conditional entries disabled.
	cc := u27ExtensionCoin()
	hunterV7StampExtensionConditionalAtAssembly(&cc, HunterV7ExecutionGeometry{})
	if cc.V7ConditionalEntry {
		t.Fatal("stamp must not apply when conditional entry is disabled")
	}
	// An existing U11 stamp is never overridden.
	cc = u27ExtensionCoin()
	cc.V7ConditionalEntry = true
	cc.V7ConditionalSource = store.LifecycleEntrySourceLadderReboundPullback
	cc.V7TriggerPrice = 0.09100
	hunterV7StampExtensionConditionalAtAssembly(&cc, u27Geometry())
	if cc.V7ConditionalSource != store.LifecycleEntrySourceLadderReboundPullback || cc.V7TriggerPrice != 0.09100 {
		t.Fatal("existing ladder rebound stamp must be preserved")
	}
}

func TestU27ExtensionSyncClearsOnDemotion(t *testing.T) {
	cc := u27ExtensionCoin()
	hunterV7StampExtensionConditionalAtAssembly(&cc, u27Geometry())
	cc.V7ExecutionTier = "REVIEWABLE" // prompt-final demotion
	hunterV7SyncExtensionConditionalStamp(&cc, u27Geometry())
	if cc.V7ConditionalEntry || cc.V7ConditionalSource != "" || cc.V7TriggerPrice != 0 {
		t.Fatalf("stamp must clear on demotion: %+v", cc)
	}
	// A still-qualifying candidate keeps the stamp and trigger.
	cc = u27ExtensionCoin()
	hunterV7StampExtensionConditionalAtAssembly(&cc, u27Geometry())
	hunterV7SyncExtensionConditionalStamp(&cc, u27Geometry())
	if !cc.V7ConditionalEntry || cc.V7TriggerPrice != 0.09296 {
		t.Fatalf("qualifying stamp must survive sync: %+v", cc)
	}
}

func TestU27ExtensionLevels(t *testing.T) {
	cc := u27ExtensionCoin()
	cc.V7ConfirmTimeframes = map[string]local.V7ExecutionTimeframeSummary{
		"15m": {RecentHigh3: 0.09437, RecentLow3: 0.08900},
		"1h":  {RecentHigh3: 0.09437, RecentLow3: 0.08750},
	}
	hunterV7ApplyExtensionLevels(&cc)
	if cc.V7SwingHigh != 0.09437 || cc.V7SwingLow != 0.08750 {
		t.Fatalf("swing = %.8f/%.8f", cc.V7SwingHigh, cc.V7SwingLow)
	}
	// Live 0.09256 is 1.9% below the failed high -> cap at the high.
	if cc.V7TPLevelCap != 0.09437 {
		t.Fatalf("tp level cap = %.8f, want 0.09437", cc.V7TPLevelCap)
	}

	// Reclaimed: live above high*(1-0.5%) -> no cap.
	cc.V7PriceContext.Last = 0.09420
	hunterV7ApplyExtensionLevels(&cc)
	if cc.V7TPLevelCap != 0 {
		t.Fatalf("reclaimed swing must not cap, got %.8f", cc.V7TPLevelCap)
	}

	// No extension tag: swing still computed, cap stays 0.
	cc = u27ExtensionCoin()
	cc.V7RiskTags = nil
	cc.V7ConfirmTimeframes = map[string]local.V7ExecutionTimeframeSummary{
		"15m": {RecentHigh3: 0.09437, RecentLow3: 0.08900},
	}
	hunterV7ApplyExtensionLevels(&cc)
	if cc.V7SwingHigh != 0.09437 || cc.V7TPLevelCap != 0 {
		t.Fatalf("untagged: swing=%.8f cap=%.8f", cc.V7SwingHigh, cc.V7TPLevelCap)
	}
}

func TestU27ExtensionPayloadContract(t *testing.T) {
	cc := u27ExtensionCoin()
	hunterV7StampExtensionConditionalAtAssembly(&cc, u27Geometry())
	contract := buildHunterV7ExecutionContract(cc)
	if contract.EntryPermission != "conditional_on_trigger" {
		t.Fatalf("entry permission = %q", contract.EntryPermission)
	}
	if contract.ConditionalSource != store.LifecycleEntrySourceExtensionLateStage ||
		contract.ConditionalEntryMode != store.V7ConditionalModeExtensionFreshLeg {
		t.Fatalf("contract source/mode = %q/%q", contract.ConditionalSource, contract.ConditionalEntryMode)
	}
	if contract.TriggerPrice != 0.09296 || contract.LLMRole != store.V7LLMRoleDecideBeforeTrigger {
		t.Fatalf("contract trigger/role = %.8f/%q", contract.TriggerPrice, contract.LLMRole)
	}
}
