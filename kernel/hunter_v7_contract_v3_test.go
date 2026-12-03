package kernel

import (
	"strings"
	"testing"

	"github.com/Aixxww/AiT/provider/local"
)

func TestU51VerdictParser(t *testing.T) {
	good := `reasoning... <verdicts>[{"signal_id":"s1","verdict":"APPROVE","entry_mode":"close_confirm","trigger_offset_r":0.1,"trigger_ref":"signal_trigger","reason_code":"clean"}]</verdicts>`
	vs, found, breach := extractHunterV7Verdicts(good)
	if !found || breach != "" || len(vs) != 1 || vs[0].Verdict != VerdictApprove {
		t.Fatalf("good parse = %v found=%v breach=%q", vs, found, breach)
	}
	// Forbidden field voids the set.
	bad := `<verdicts>[{"signal_id":"s1","verdict":"APPROVE","leverage":5}]</verdicts>`
	if _, _, breach := extractHunterV7Verdicts(bad); !strings.HasPrefix(breach, "forbidden_field:") {
		t.Fatalf("forbidden field breach = %q", breach)
	}
	// Offset out of range.
	bad = `<verdicts>[{"signal_id":"s1","verdict":"APPROVE","trigger_offset_r":0.3}]</verdicts>`
	if _, _, breach := extractHunterV7Verdicts(bad); breach != "verdict_0_offset_out_of_range" {
		t.Fatalf("offset breach = %q", breach)
	}
	// Unknown verdict value.
	bad = `<verdicts>[{"signal_id":"s1","verdict":"MAYBE"}]</verdicts>`
	if _, _, breach := extractHunterV7Verdicts(bad); breach != "verdict_0_bad_verdict" {
		t.Fatalf("verdict breach = %q", breach)
	}
	// No block: not found, not a breach.
	if _, found, breach := extractHunterV7Verdicts("no verdicts here"); found || breach != "" {
		t.Fatalf("absent block = found %v breach %q", found, breach)
	}
}

func u51Ctx() *Context {
	mk := func(sym, id, tier string) CandidateCoin {
		c := CandidateCoin{Symbol: sym, Direction: "LONG", V7SetupType: "ignition_early_long", V7SignalID: id, V7ExecutionTier: tier, V7TP1Price: 106, V7TriggerPrice: 100, V7AIPriority: 80}
		c.V7Invalidation = local.V7InvalidationRule{Price: 98}
		return c
	}
	return &Context{CandidateCoins: []CandidateCoin{
		mk("AAAUSDT", "s1", "EXECUTABLE"),
		mk("BBBUSDT", "s2", "REVIEWABLE"),
	}}
}

func TestU51ApplyEnforce(t *testing.T) {
	ctx := u51Ctx()
	resp := `<verdicts>[{"signal_id":"s1","verdict":"APPROVE","entry_mode":"immediate","reason_code":"go"}]</verdicts>`
	legacy := []Decision{
		{Symbol: "AAAUSDT", Action: "open_long", Price: 1, Leverage: 20, PositionSizeUSD: 5000},
		{Symbol: "AAAUSDT", Action: "close_long", Leverage: 10, PositionSizeUSD: 300},
		{Symbol: "AAAUSDT", Action: "place_buy_limit"},
	}
	out := applyLLMContractV3(resp, legacy, ctx, map[string]float64{"AAAUSDT": 100}, LLMContractV3ModeEnforce)
	if len(out) != 2 {
		t.Fatalf("out = %+v, want synthesized open + sanitized close", out)
	}
	open := out[1]
	if open.Action != "open_long" || open.StopLoss != 98 || open.TakeProfit != 106 || open.HunterV7Verdict != VerdictApprove || open.Leverage != 0 || open.PositionSizeUSD != 0 {
		t.Fatalf("synthesized open = %+v", open)
	}
	if out[0].Action != "close_long" || out[0].Leverage != 0 || out[0].PositionSizeUSD != 0 {
		t.Fatalf("sanitized close = %+v", out[0])
	}
}

func TestU51DowngradeAndVeto(t *testing.T) {
	ctx := u51Ctx()
	resp := `<verdicts>[{"signal_id":"s1","verdict":"DOWNGRADE","reason_code":"thin"},{"signal_id":"s2","verdict":"DOWNGRADE","reason_code":"thin"}]</verdicts>`
	out := applyLLMContractV3(resp, nil, ctx, map[string]float64{"AAAUSDT": 100, "BBBUSDT": 50}, LLMContractV3ModeEnforce)
	// s1: EXECUTABLE -> REVIEWABLE still opens; s2: REVIEWABLE -> WATCH does not.
	if len(out) != 1 || out[0].Symbol != "AAAUSDT" || out[0].SelectedHunterV7Tier != "REVIEWABLE" {
		t.Fatalf("downgrade out = %+v", out)
	}
	if ctx.CandidateCoins[1].V7ExecutionTier != "WATCH" {
		t.Fatalf("s2 tier = %q, want WATCH", ctx.CandidateCoins[1].V7ExecutionTier)
	}
	// Veto: nothing.
	ctx = u51Ctx()
	out = applyLLMContractV3(`<verdicts>[{"signal_id":"s1","verdict":"VETO","reason_code":"against"}]</verdicts>`, nil, ctx, nil, LLMContractV3ModeEnforce)
	if len(out) != 0 {
		t.Fatalf("veto out = %+v", out)
	}
	// Breach under enforce: opens fail closed.
	ctx = u51Ctx()
	out = applyLLMContractV3(`<verdicts>[{"signal_id":"s1","verdict":"APPROVE","price":100}]</verdicts>`,
		[]Decision{{Symbol: "AAAUSDT", Action: "open_long"}}, ctx, nil, LLMContractV3ModeEnforce)
	if len(out) != 0 {
		t.Fatalf("breach out = %+v, want no decisions", out)
	}
}

func TestU51ShadowAndQueue(t *testing.T) {
	ctx := u51Ctx()
	legacy := []Decision{{Symbol: "AAAUSDT", Action: "open_long", Leverage: 20}}
	out := applyLLMContractV3(`<verdicts>[{"signal_id":"s1","verdict":"APPROVE"}]</verdicts>`, legacy, ctx, nil, LLMContractV3ModeShadow)
	if len(out) != 1 || out[0].Leverage != 20 {
		t.Fatalf("shadow must return decisions unchanged: %+v", out)
	}
	ctx.HunterV7PromptFinal = []HunterV7PromptFinalTier{
		{Symbol: "A", Tier: "EXECUTABLE"}, {Symbol: "B", Tier: "WATCH"},
		{Symbol: "C", Tier: "REVIEWABLE"}, {Symbol: "D", Tier: "EXECUTABLE"}, {Symbol: "E", Tier: "EXECUTABLE"},
	}
	q := hunterV7AdjudicationQueue(ctx)
	if len(q) != 3 || q[0].Symbol != "A" || q[1].Symbol != "C" || q[2].Symbol != "D" {
		t.Fatalf("queue = %+v", q)
	}
}
