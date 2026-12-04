package kernel

import (
	"strings"
	"testing"

	"github.com/Aixxww/AiT/store"
)

// U56: with contract v3 active, the system prompt must not carry
// the legacy <decision> open-entry spec (its worked example
// teaches the exact fields the contract forbids); with v3 off,
// the legacy spec stays byte-identical in presence.
func TestU56OutputFormatSectionSwitchesWithV3(t *testing.T) {
	cfg := &store.StrategyConfig{}
	cfg.CoinSource.SourceType = "hunter_v7"
	e := NewStrategyEngine(cfg)

	off := e.BuildSystemPrompt(170, "")
	if !strings.Contains(off, "Step 2: JSON decision array") {
		t.Fatal("v3 off: legacy output format missing")
	}
	if strings.Contains(off, "ADJUDICATION CONTRACT v3") {
		t.Fatal("v3 off: contract block must not appear")
	}

	cfg.RiskControl.LLMContractV3Mode = "enforce"
	on := e.BuildSystemPrompt(170, "")
	if strings.Contains(on, "Step 2: JSON decision array") {
		t.Fatal("v3 enforce: legacy decision-array spec still present")
	}
	if strings.Contains(on, "\"action\": \"open_short\", \"leverage\"") {
		t.Fatal("v3 enforce: legacy worked example still present")
	}
	if !strings.Contains(on, "ADJUDICATION CONTRACT v3") {
		t.Fatal("v3 enforce: contract block missing")
	}
	if !strings.Contains(on, "Do NOT emit open_long / open_short inside <decision>") {
		t.Fatal("v3 enforce: section-7 deferral note missing")
	}
}
