package kernel

// U25: per-candidate first-exit disclosure + early-loss disable doctrine.

import (
	"strings"
	"testing"

	local "github.com/Aixxww/AiT/provider/local"
	"github.com/Aixxww/AiT/store"
)

func TestU25FirstExitComputation(t *testing.T) {
	eff := store.EffectiveProtector(nil)
	// CVC geometry: entry 0.01768, stop 0.01730872 (2.1% away, 21% ROE
	// at the 10x reference leverage). Early line -8% ROE = 0.38R.
	fe, ok := hunterV7FirstExitFor(0.01768, 0.01730872, eff)
	if !ok || fe.Rule != firstExitRuleEarlyLoss || fe.R != 0.38 || fe.WindowMin != 15 {
		t.Fatalf("CVC geometry = %+v ok=%v, want early_loss 0.38 window 15", fe, ok)
	}
	// Disabled: the first exit is the planned stop itself.
	effOff := store.EffectiveProtector(&store.ProtectorConfig{EarlyLossDisabled: true})
	fe, ok = hunterV7FirstExitFor(0.01768, 0.01730872, effOff)
	if !ok || fe.Rule != firstExitRuleStructuralStop || fe.R != 1 || fe.WindowMin != 0 {
		t.Fatalf("disabled = %+v ok=%v, want structural_stop 1.0", fe, ok)
	}
	// Tight stop (0.5% at 10x = 5% ROE): the -8% early line sits beyond
	// the stop, so the stop still binds first even when enabled.
	fe, ok = hunterV7FirstExitFor(100, 99.5, eff)
	if !ok || fe.Rule != firstExitRuleStructuralStop || fe.R != 1 {
		t.Fatalf("tight stop = %+v ok=%v, want structural_stop 1.0", fe, ok)
	}
	// No planned stop: rule only, no R. Enabled: the -8% early line
	// binds before the -12% backstop; disabled: the backstop.
	fe, ok = hunterV7FirstExitFor(100, 0, eff)
	if !ok || fe.Rule != firstExitRuleEarlyLoss || fe.R != 0 || fe.WindowMin != 15 {
		t.Fatalf("no stop, enabled = %+v ok=%v, want early_loss R0 window 15", fe, ok)
	}
	fe, ok = hunterV7FirstExitFor(100, 0, effOff)
	if !ok || fe.Rule != firstExitRuleHardLossBackstop || fe.R != 0 {
		t.Fatalf("no stop, disabled = %+v ok=%v, want hard_loss_backstop R0", fe, ok)
	}
	// No reference price: nothing can be characterised.
	if _, ok = hunterV7FirstExitFor(0, 0, eff); ok {
		t.Fatal("zero entry reference must not produce a first exit")
	}
}

func u25EngineWithProtector(p *store.ProtectorConfig) *StrategyEngine {
	cfg := store.GetDefaultStrategyConfig("zh")
	cfg.CoinSource.SourceType = "hunter_v7"
	cfg.RiskControl.Protector = p
	return NewStrategyEngine(&cfg)
}

func TestU25FirstExitPayloadAndDoctrine(t *testing.T) {
	coin := CandidateCoin{
		Symbol:             "CVCUSDT",
		Direction:          "LONG",
		V7RRReferencePrice: 0.01768,
		V7Invalidation:     local.V7InvalidationRule{Price: 0.01730872},
	}

	off := u25EngineWithProtector(&store.ProtectorConfig{EarlyLossDisabled: true})
	p := off.hunterV7Payload(coin)
	if p.FirstExitRule != firstExitRuleStructuralStop || p.FirstExitR != 1 {
		t.Fatalf("disabled payload first exit = {%v %s}, want {1 structural_stop}", p.FirstExitR, p.FirstExitRule)
	}
	doctrine := hunterV7DoctrinePrompt(LangChinese, hunterV7DoctrineInputs{Protector: off.hunterV7EffectiveProtector()})
	if !strings.Contains(doctrine, "早损线已停用") {
		t.Fatal("disabled doctrine must state the early-loss line is off")
	}

	on := u25EngineWithProtector(nil)
	p = on.hunterV7Payload(coin)
	if p.FirstExitRule != firstExitRuleEarlyLoss || p.FirstExitR != 0.38 || p.FirstExitWindowMin != 15 {
		t.Fatalf("enabled payload first exit = {%v %s %v}, want {0.38 early_loss 15}", p.FirstExitR, p.FirstExitRule, p.FirstExitWindowMin)
	}
	doctrine = hunterV7DoctrinePrompt(LangChinese, hunterV7DoctrineInputs{Protector: on.hunterV7EffectiveProtector()})
	if !strings.Contains(doctrine, "first_exit_r") {
		t.Fatal("enabled doctrine must point at first_exit_r")
	}
}
