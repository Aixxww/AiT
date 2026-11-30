package kernel

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Aixxww/AiT/store"
)

// Unit U12 (P1-3): prompt narrow change — conditional entry instead of wait
// when the sole blocker is (a) closed-bar confirmation not yet occurred or
// (b) price temporarily outside the entry zone / beyond breakout edge within
// tolerance. Veto steps keep full veto power; no default-open language anywhere.

func TestU12_DoctrineProseConditionalInsteadOfWait_LegacyAndV2_ENAndZH(t *testing.T) {
	legacyEN := NewStrategyEngine(u11FixtureConfig("en"))
	legacyZH := NewStrategyEngine(u11FixtureConfig("zh"))
	hybridEN := NewStrategyEngine(u11HybridConfig("en"))
	hybridZH := NewStrategyEngine(u11HybridConfig("zh"))

	// 1. Legacy doctrine (EN + ZH, conditional entry enabled).
	legDocEN := hunterV7DoctrinePrompt(LangEnglish, legacyEN.hunterV7DoctrineInputs())
	legDocZH := hunterV7DoctrinePrompt(LangChinese, legacyZH.hunterV7DoctrineInputs())

	for _, want := range []string{
		// S1
		"sole blocker is an unconfirmed closed bar or price temporarily outside the entry zone within tolerance",
		// S2
		"except under the S3 conditional-entry rule",
		// S3 funnel: both named situations + vocabulary codes + trigger fields + veto restatement + no default-open
		"Conditional-entry exception (strictly two sole-blocker cases)",
		"the required closed-bar confirmation has not occurred yet",
		"5m_or_15m_close_below_trigger",
		"5m_or_15m_close_above_trigger",
		"5m_or_15m_close_through_breakout_level",
		"5m_or_15m_close_above_entry_zone",
		"price is temporarily outside the entry zone / beyond the breakout edge within tolerance",
		"live_price_in_entry_zone",
		"5m_or_15m_pullback_rejection_confirmed",
		"return open_long / open_short WITH a trigger object",
		"required_close from the existing confirmation vocabulary — never a bare price number",
		"trigger_price, expires_in_bars, action_if_triggered",
		"never a market open",
		"All other wait reasons remain wait; every veto step keeps full veto power unchanged",
		"hard_blocks and wait_only / reject_only boundaries",
		"playbook and regime / 1h / 4h fit",
		"S4 capped RR and stop discipline",
		"account/cooldown constraints",
		"never default to open",
		// S3 breakout consistency
		"never open at market — if that unconfirmed close is the sole blocker and all other rules pass, output a conditional open with a trigger object under S3",
		// S5 output contract
		"For a conditional open (open_long / open_short with a trigger object)",
	} {
		if !strings.Contains(legDocEN, want) {
			t.Errorf("legacy EN doctrine missing %q", want)
		}
	}

	for _, want := range []string{
		// §1
		"若唯一阻断仅为已收盘确认未到或价格暂出入场区（仍在容差内），可按 §3 输出带 trigger 对象的条件开仓而非 wait",
		// §2
		"按 §3 条件入场例外输出带 trigger 对象的 open，而非 wait",
		// §3
		"条件入场例外（仅限两类单一阻断）",
		"所要求的已收盘确认尚未发生",
		"5m_or_15m_close_below_trigger",
		"5m_or_15m_close_above_trigger",
		"5m_or_15m_close_through_breakout_level",
		"5m_or_15m_close_above_entry_zone",
		"价格暂时位于入场区外/突破沿容差带内",
		"live_price_in_entry_zone",
		"5m_or_15m_pullback_rejection_confirmed",
		"输出 open_long / open_short 并附带描述所等条件的 trigger 对象",
		"required_close 填现有词表中的确认代码、绝不填裸价位数字",
		"trigger_price 填触发价，expires_in_bars 填有效 K 线数，action_if_triggered 填对应开仓动作",
		"绝不市价成交",
		"其余一切阻断仍必须 wait；所有否决步保持不变并保留完整否决权",
		"hard_blocks 与 wait_only / reject_only 硬边界",
		"形态族剧本与 regime / 1h / 4h 高周期契合",
		"§4 封顶后 RR 与止损纪律",
		"账户与冷却约束",
		"不得默认开仓",
		// §3 breakout consistency
		"不得市价开仓——若未收盘确认是唯一阻断且其余规则全部通过，按 §3 条件入场例外输出带 trigger 对象的 open",
		// §5
		"条件开仓（open_long / open_short 带 trigger 对象）",
	} {
		if !strings.Contains(legDocZH, want) {
			t.Errorf("legacy ZH doctrine missing %q", want)
		}
	}

	// Legacy ZH/EN token parity MUST hold with ConditionalEntryEnabled = true as well.
	zhToks := doctrineTokens(legDocZH)
	enToks := doctrineTokens(legDocEN)
	if strings.Join(zhToks, " ") != strings.Join(enToks, " ") {
		t.Fatalf("legacy doctrine ZH/EN token parity failed with conditional entry enabled:\nZH: %v\nEN: %v", zhToks, enToks)
	}

	// 2. Hybrid V2 doctrine (EN + ZH, conditional entry enabled).
	v2DocEN := hunterV7DoctrineV2Prompt(LangEnglish, hybridEN.hunterV7DoctrineV2Options())
	v2DocZH := hunterV7DoctrineV2Prompt(LangChinese, hybridZH.hunterV7DoctrineV2Options())

	for _, want := range []string{
		// S1 role_full consistency
		"If every other rule passes and the sole blocker is an unconfirmed closed bar or price temporarily outside the entry zone within tolerance, you may output a conditional open_long / open_short with a trigger object under S3",
		// S3 funnel: both named situations + vocabulary + veto restatement + no default-open
		"Conditional-entry exception (strictly two sole-blocker cases)",
		"the required closed-bar confirmation has not occurred yet",
		"5m_or_15m_close_below_trigger",
		"5m_or_15m_close_above_trigger",
		"5m_or_15m_close_through_breakout_level",
		"5m_or_15m_close_above_entry_zone",
		"price is temporarily outside the entry zone / beyond the breakout edge within tolerance",
		"live_price_in_entry_zone",
		"5m_or_15m_pullback_rejection_confirmed",
		"return open_long / open_short WITH a trigger object describing the awaited condition",
		"required_close from the existing confirmation vocabulary — never a bare price number",
		"never a market open",
		"All other wait reasons remain wait; every veto step keeps full veto power unchanged",
		"backend execution.limits and guard blocks",
		"setup/regime and 1h/4h direction fit",
		"S4 capped RR and stop discipline",
		"account/cooldown constraints",
		"no default-open, no frequency targets",
		// S5 output contract
		"Conditional opens (open_long / open_short with a trigger object)",
	} {
		if !strings.Contains(v2DocEN, want) {
			t.Errorf("hybrid_v2 EN doctrine missing %q", want)
		}
	}

	for _, want := range []string{
		// §1 role_full consistency
		"若全部其他规则通过、唯一阻断仅为已收盘确认尚未发生或价格暂出入场区（仍在容差内），可按 §3 条件入场例外输出带 trigger 对象的 open_long / open_short",
		// §3 funnel
		"条件入场例外（仅限两类单一阻断）",
		"所要求的已收盘确认尚未发生",
		"5m_or_15m_close_below_trigger",
		"5m_or_15m_close_above_trigger",
		"5m_or_15m_close_through_breakout_level",
		"5m_or_15m_close_above_entry_zone",
		"价格暂时位于入场区外/突破沿容差带内",
		"live_price_in_entry_zone",
		"5m_or_15m_pullback_rejection_confirmed",
		"输出 open_long / open_short 并附带描述所等条件的 trigger 对象",
		"required_close 填现有词表中的确认代码、绝不填裸价位数字",
		"绝不市价成交",
		"其余一切阻断仍必须 wait；所有否决步保持不变并保留完整否决权",
		"后端 execution.limits 与守卫阻断",
		"形态剧本与高周期（1h/4h）方向契合",
		"§4 封顶后 RR 与止损纪律",
		"账户与冷却约束",
		"不设默认开仓、不设频率目标",
		// §5
		"条件开仓（open_long / open_short 带 trigger 对象）同样复用 signal.trigger_price",
	} {
		if !strings.Contains(v2DocZH, want) {
			t.Errorf("hybrid_v2 ZH doctrine missing %q", want)
		}
	}

	// 3. Full rendered system prompts: Output Format Field Description consistent &
	// NO default-open / frequency-target language anywhere.
	forbiddenDefaultOpen := []string{
		"default to open",
		"default open",
		"approve by default",
		"prove negative expected value",
		"prove negative ev",
		"target frequency",
		"默认批准",
		"证明负期望",
		"开仓频率目标",
	}
	for name, sys := range map[string]string{
		"legacy_en": legacyEN.BuildSystemPrompt(1000, ""),
		"legacy_zh": legacyZH.BuildSystemPrompt(1000, ""),
		"v2_en":     hybridEN.BuildSystemPrompt(1000, ""),
		"v2_zh":     hybridZH.BuildSystemPrompt(1000, ""),
	} {
		if !strings.Contains(sys, "and for any conditional open entry") {
			t.Errorf("%s system prompt missing conditional open entry in Output Format trigger bullet", name)
		}
		if !strings.Contains(sys, "confirmation code from the existing vocabulary — never a bare price number") {
			t.Errorf("%s system prompt missing required_close code guidance in Output Format", name)
		}
		// Strip explicit negations ("never default to open", "no default-open",
		// "不得默认开仓", "不设默认开仓") before asserting no default-open phrasing exists.
		cleaned := strings.ToLower(sys)
		cleaned = strings.ReplaceAll(cleaned, "never default to open", "")
		cleaned = strings.ReplaceAll(cleaned, "no default-open", "")
		cleaned = strings.ReplaceAll(cleaned, "不得默认开仓", "")
		cleaned = strings.ReplaceAll(cleaned, "不设默认开仓", "")
		for _, bad := range forbiddenDefaultOpen {
			if strings.Contains(cleaned, bad) {
				t.Errorf("%s system prompt contains forbidden default-open/frequency language %q", name, bad)
			}
		}
		if strings.Contains(cleaned, "默认开仓") {
			t.Errorf("%s system prompt contains unnegated 默认开仓", name)
		}
	}

	// 4. Disabled conditional entry stays inert (legacy emits no conditional rule;
	// v2 states conditional entry is off).
	offCfg := store.GetDefaultStrategyConfig("en")
	offCfg.CoinSource.SourceType = "hunter_v7"
	offCfg.CoinSource.Hunter = &store.HunterConfig{V7T2Enabled: true}
	offEngine := NewStrategyEngine(&offCfg)
	var preflight strings.Builder
	offEngine.writeHunterV7ExecutionPreflightPrompt(&preflight)
	if strings.Contains(preflight.String(), "conditional") {
		t.Fatalf("disabled legacy preflight must not emit conditional prose")
	}
	offV2 := hunterV7DoctrineV2Prompt(LangEnglish, hunterV7DoctrineV2Options{BarsPerTimeframe: 30, Timeframes: []string{"5m", "15m", "1h", "4h"}})
	if !strings.Contains(offV2, "Conditional entry is off in this strategy") || strings.Contains(offV2, "Conditional-entry exception") {
		t.Fatalf("disabled hybrid_v2 doctrine must state conditional entry is off and omit exception")
	}
}

func TestU12_StrategyTemplatesConsistentAndPreserveVetoes(t *testing.T) {
	s07 := loadStrategyTemplate(t, strategyTemplateRedesigned)
	if !strings.Contains(s07.PromptSections.DecisionProcess, "若开启条件入场且唯一阻断是步骤3暂出区或步骤4未收盘确认（1/2/5/6/7全过），按§3输出带trigger的open，其余仍wait") {
		t.Fatalf("strategy-07 decision_process missing P1-3 scoped conditional-entry instruction")
	}
	// Steps 1/2/6/7 remain intact as vetoes.
	for _, veto := range []string{
		"1. 硬边界与 execution_contract.hard_blocks（backend_guard_risk）",
		"2. setup_type 对应 §3 剧本",
		"6. 按 §4 计算 capped TP、effective_rr 与止损缓冲",
		"7. 冷却与账户约束（account_risk）",
	} {
		if !strings.Contains(s07.PromptSections.DecisionProcess, veto) {
			t.Errorf("strategy-07 veto step altered: missing %q", veto)
		}
	}

	s08 := loadStrategyTemplate(t, strategyTemplateFamilyChecklists)
	for _, want := range []string{
		"唯一阻断例外（仅开启条件入场时生效）",
		"步骤 3 价格暂出入场区（容差带内）或步骤 4 所要求的已收盘确认尚未发生",
		"required_close 填现有词表中的确认代码、绝不填价位数字",
		"其余一切阻断仍为 wait，步骤 1/2/6/7 否决权不变",
	} {
		if !strings.Contains(s08.PromptSections.DecisionProcess, want) {
			t.Errorf("strategy-08 decision_process missing %q", want)
		}
	}
	if !strings.Contains(s08.PromptSections.EntryStandards, "步骤 1/2/6/7 的否决权不变") {
		t.Errorf("strategy-08 entry_standards supplement missing P1-3 veto restatement")
	}
}

func TestU12_U8Interplay_OpenMalformedTriggerRemainsFailClosed(t *testing.T) {
	before := store.DecisionTriggerCoercionCount()

	// 1. Open decision with numeric required_close MUST stay strictly fail-closed (no coercion).
	malformedOpen := `<reasoning>test</reasoning><decision>[{"symbol":"ICNTUSDT","action":"open_short","leverage":5,"position_size_usd":100,"price":0.2935,"stop_loss":0.301,"take_profit":0.279,"confidence":80,"trigger":{"trigger_price":0.2935,"required_close":0.2935,"expires_in_bars":6,"action_if_triggered":"open_short"}}]</decision>`
	if _, err := extractDecisions(malformedOpen); err == nil {
		t.Fatalf("open_short with numeric trigger.required_close must fail closed")
	}
	var direct Decision
	if err := json.Unmarshal([]byte(`{"symbol":"ICNTUSDT","action":"open_long","leverage":5,"position_size_usd":100,"trigger":{"trigger_price":100,"required_close":100.5}}`), &direct); err == nil {
		t.Fatalf("direct json.Unmarshal of open_long with numeric trigger.required_close must fail closed")
	}
	if got := store.DecisionTriggerCoercionCount(); got != before {
		t.Fatalf("open_short/open_long malformed trigger must not increment wait coercion counter: before=%d after=%d", before, got)
	}

	// 2. Open decision with valid string required_close parses cleanly.
	validOpen := `<reasoning>test</reasoning><decision>[{"symbol":"ICNTUSDT","action":"open_short","leverage":5,"position_size_usd":100,"price":0.2935,"stop_loss":0.301,"take_profit":0.279,"confidence":80,"trigger":{"trigger_price":0.2935,"required_close":"5m_or_15m_close_below_trigger","expires_in_bars":6,"action_if_triggered":"open_short"}}]</decision>`
	decs, err := extractDecisions(validOpen)
	if err != nil {
		t.Fatalf("valid open_short with string trigger.required_close failed to parse: %v", err)
	}
	if len(decs) != 1 || decs[0].Trigger == nil || decs[0].Trigger.RequiredClose != "5m_or_15m_close_below_trigger" || decs[0].Trigger.TriggerPrice != 0.2935 || decs[0].Trigger.ExpiresInBars != 6 {
		t.Fatalf("unexpected parsed open trigger: %+v", decs)
	}

	// 3. Wait decision with numeric required_close continues to lexically coerce (U8 wait-only preserved).
	waitRaw := `<reasoning>test</reasoning><decision>[{"symbol":"ICNTUSDT","action":"wait","blocked_reason_code":"confirmation_missing","trigger":{"trigger_price":0.2935,"required_close":0.2935,"expires_in_bars":6}}]</decision>`
	waitDecs, err := extractDecisions(waitRaw)
	if err != nil {
		t.Fatalf("wait trigger coercion regressed: %v", err)
	}
	if len(waitDecs) != 1 || waitDecs[0].Trigger == nil || waitDecs[0].Trigger.RequiredClose != "0.2935" {
		t.Fatalf("unexpected wait trigger: %+v", waitDecs)
	}
	if got := store.DecisionTriggerCoercionCount(); got != before+1 {
		t.Fatalf("wait trigger coercion counter = %d, want %d", got, before+1)
	}
}

// U12b F2 regression test: runs a non-stamped U12 conditional open end-to-end
// through parseFullDecisionResponseWithTiers (not just hand-constructed
// Decisions into runGuardedDecision) using the review's exact PONSUSDT fixture
// (live 99.1, trigger 100.0, SL 103.0, TP 95.0 -> gross RR 1.67 at trigger
// vs 1.051 at live, fee-net ≈1.54 vs ≈0.98, with 1.2 floor) and asserts it
// is NOT demoted, while keeping
// trigger-less opens, stamped #162/U11 candidates, bare AUD-B5 triggers, and
// non-Hunter-v7 mode unchanged.
func TestU12b_F2_KernelParseRREntryPriceUsesTriggerForU12ConditionalOpens(t *testing.T) {
	ponsCand := CandidateCoin{
		Symbol:             "PONSUSDT",
		Direction:          "SHORT",
		V7SignalID:         "sig-u12-pons",
		V7SetupType:        "alt_ladder_breakdown_short",
		V7ExecutionTier:    "REVIEWABLE",
		V7ConditionalEntry: false, // non-stamped U12 candidate
		V7RequiredRR:       1.2,
	}
	ponsResp := `<reasoning>PONSUSDT overshot below zone; await pullback rejection at 100.0</reasoning>` +
		`<decision>[{"symbol":"PONSUSDT","action":"open_short","leverage":10,"position_size_usd":50,` +
		`"price":100.0,"stop_loss":103.0,"take_profit":95.0,"confidence":80,` +
		`"selected_hunter_v7_signal_id":"sig-u12-pons",` +
		`"trigger":{"trigger_price":100.0,"required_close":"5m_or_15m_pullback_rejection_confirmed","expires_in_bars":8,"action_if_triggered":"open_short"}}]</decision>`

	prices := map[string]float64{"PONSUSDT": 99.1}
	fd, err := parseFullDecisionResponseWithTiers(
		ponsResp, 1000, 20, 20, 10, 10, nil, true, prices,
		FixedDecisionRRFloor(1.2), 60, store.DefaultV7FeeNetCostPct, unknownHunterV7TierCounts, []CandidateCoin{ponsCand},
	)
	if err != nil || len(fd.Decisions) != 1 {
		t.Fatalf("parse PONSUSDT U12 open failed: err=%v fd=%+v", err, fd)
	}
	got := fd.Decisions[0]
	if got.Action != "open_short" || got.ValidatorRejection != "" || got.BlockedReasonCode != "" {
		t.Fatalf("PONSUSDT U12 open (fee-net RR ≈1.54 at trigger 100.0 vs ≈0.98 at live 99.1; gross 1.67 / 1.051) must NOT be demoted, got %+v", got)
	}
	if got.Trigger == nil || got.Trigger.TriggerPrice != 100.0 || got.HunterV7ConditionalEntry {
		t.Fatalf("unexpected hydrated PONSUSDT U12 decision: %+v", got)
	}

	// Situation (a) LONG breakout where stop_loss sits above livePrice (live RR=0)
	// but trigger gross RR = (105.0 - 102.0)/(102.0 - 100.4) = 1.875 (fee-net ≈1.62) >= 1.2.
	longCand := CandidateCoin{
		Symbol:             "BRKUSDT",
		Direction:          "LONG",
		V7SignalID:         "sig-u12-brk",
		V7SetupType:        "trend_breakout_long",
		V7ExecutionTier:    "REVIEWABLE",
		V7ConditionalEntry: false,
		V7RequiredRR:       1.2,
	}
	longResp := `<decision>[{"symbol":"BRKUSDT","action":"open_long","leverage":5,"position_size_usd":50,` +
		`"price":102.0,"stop_loss":100.4,"take_profit":105.0,"confidence":80,` +
		`"selected_hunter_v7_signal_id":"sig-u12-brk",` +
		`"trigger":{"trigger_price":102.0,"required_close":"5m_or_15m_close_above_trigger","expires_in_bars":6,"action_if_triggered":"open_long"}}]</decision>`
	fdLong, err := parseFullDecisionResponseWithTiers(
		longResp, 1000, 20, 20, 10, 10, nil, true, map[string]float64{"BRKUSDT": 100.2},
		FixedDecisionRRFloor(1.2), 60, store.DefaultV7FeeNetCostPct, unknownHunterV7TierCounts, []CandidateCoin{longCand},
	)
	if err != nil || len(fdLong.Decisions) != 1 || fdLong.Decisions[0].Action != "open_long" || fdLong.Decisions[0].ValidatorRejection != "" {
		t.Fatalf("Situation (a) LONG breakout U12 open must NOT be demoted, got err=%v fd=%+v", err, fdLong)
	}

	// Narrow scope checks:
	// 1. Trigger-less open on the exact same PONSUSDT fixture MUST still demote (live gross RR 1.051, fee-net ≈0.98 < 1.2).
	noTrigResp := `<decision>[{"symbol":"PONSUSDT","action":"open_short","leverage":10,"position_size_usd":50,` +
		`"price":100.0,"stop_loss":103.0,"take_profit":95.0,"confidence":80,` +
		`"selected_hunter_v7_signal_id":"sig-u12-pons"}]</decision>`
	fdNoTrig, err := parseFullDecisionResponseWithTiers(
		noTrigResp, 1000, 20, 20, 10, 10, nil, true, prices,
		FixedDecisionRRFloor(1.2), 60, store.DefaultV7FeeNetCostPct, unknownHunterV7TierCounts, []CandidateCoin{ponsCand},
	)
	if err != nil || len(fdNoTrig.Decisions) != 1 || fdNoTrig.Decisions[0].Action != "wait" || !strings.Contains(fdNoTrig.Decisions[0].ValidatorRejection, "risk/reward") {
		t.Fatalf("trigger-less open at live 99.1 (gross RR 1.051, fee-net ≈0.98 < 1.2) must still demote, got err=%v fd=%+v", err, fdNoTrig)
	}

	// 2. Stamped #162/U11 candidate MUST keep using hydrated backend HunterV7TriggerPrice (99.1 -> demote), ignoring LLM trigger_price 100.0.
	stampedCand := ponsCand
	stampedCand.V7ConditionalEntry = true
	stampedCand.V7TriggerPrice = 99.1
	fdStamped, err := parseFullDecisionResponseWithTiers(
		ponsResp, 1000, 20, 20, 10, 10, nil, true, map[string]float64{"PONSUSDT": 100.0},
		FixedDecisionRRFloor(1.2), 60, store.DefaultV7FeeNetCostPct, unknownHunterV7TierCounts, []CandidateCoin{stampedCand},
	)
	if err != nil || len(fdStamped.Decisions) != 1 || fdStamped.Decisions[0].Action != "wait" || !strings.Contains(fdStamped.Decisions[0].ValidatorRejection, "risk/reward") {
		t.Fatalf("stamped #162/U11 candidate must still measure RR from backend trigger 99.1 and demote, got err=%v fd=%+v", err, fdStamped)
	}

	// 3. Non-Hunter-v7 strategy (hunterV7Mode=false) MUST NOT use LLM trigger_price (keeps AUD-B5 protection on market opens).
	fdNonV7, err := parseFullDecisionResponseWithTiers(
		ponsResp, 1000, 20, 20, 10, 10, nil, false, prices,
		FixedDecisionRRFloor(1.2), 60, store.DefaultV7FeeNetCostPct, unknownHunterV7TierCounts, nil,
	)
	if err != nil || len(fdNonV7.Decisions) != 1 || fdNonV7.Decisions[0].Action != "wait" || !strings.Contains(fdNonV7.Decisions[0].ValidatorRejection, "risk/reward") {
		t.Fatalf("non-Hunter-v7 open with trigger must still measure RR at live price 99.1 and demote, got err=%v fd=%+v", err, fdNonV7)
	}

	// 4. Bare/non-P1-3 trigger (e.g. taker code) MUST still measure RR at live price 99.1 and demote.
	badCodeResp := `<decision>[{"symbol":"PONSUSDT","action":"open_short","leverage":10,"position_size_usd":50,` +
		`"price":100.0,"stop_loss":103.0,"take_profit":95.0,"confidence":80,` +
		`"selected_hunter_v7_signal_id":"sig-u12-pons",` +
		`"trigger":{"trigger_price":100.0,"required_close":"taker_buy_15m_lt_0_48","expires_in_bars":6}}]</decision>`
	fdBadCode, err := parseFullDecisionResponseWithTiers(
		badCodeResp, 1000, 20, 20, 10, 10, nil, true, prices,
		FixedDecisionRRFloor(1.2), 60, store.DefaultV7FeeNetCostPct, unknownHunterV7TierCounts, []CandidateCoin{ponsCand},
	)
	if err != nil || len(fdBadCode.Decisions) != 1 || fdBadCode.Decisions[0].Action != "wait" || !strings.Contains(fdBadCode.Decisions[0].ValidatorRejection, "risk/reward") {
		t.Fatalf("non-P1-3 required_close trigger must not bypass live-price RR check, got err=%v fd=%+v", err, fdBadCode)
	}
}

// U12b F8(a) regression test: verifies legacy doctrine Reversal-repair
// (mms_bottom_wake) and S3/#173 passthrough adjudication prose are scoped
// consistently with the P1-3 conditional-open exception when conditional entry
// is enabled, stay byte-identical when disabled, preserve ZH/EN token parity,
// and keep strategy-07 step 4 aligned within prompt byte budget.
func TestU12b_F8_LegacyProseConsistencyPassthroughAndReversal(t *testing.T) {
	onEN := hunterV7DoctrinePrompt(LangEnglish, NewStrategyEngine(u11FixtureConfig("en")).hunterV7DoctrineInputs())
	onZH := hunterV7DoctrinePrompt(LangChinese, NewStrategyEngine(u11FixtureConfig("zh")).hunterV7DoctrineInputs())

	for _, want := range []string{
		"wait with blocked_reason_code confirmation_missing and name the code in reasoning (except when <code> is one of the two S3 conditional-entry sole blockers below and all other rules pass, in which case output a conditional open with a trigger object under S3 instead of wait).",
		"mms_bottom_wake never opens at market before a 5m/15m breakout confirms — if that unconfirmed breakout close is the sole blocker and all other rules pass, output a conditional open with a trigger object under S3; otherwise wait.",
	} {
		if !strings.Contains(onEN, want) {
			t.Errorf("legacy EN doctrine missing F8(a) scoped prose: %q", want)
		}
	}
	for _, want := range []string{
		"以 confirmation_missing 为 blocked_reason_code、在 reasoning 中点名该 code（若 <code> 属于下文 §3 条件入场例外的两类单一阻断之一且其余规则全部通过，按 §3 输出带 trigger 对象的条件开仓，而非 wait）。",
		"mms_bottom_wake 不得在 5m/15m 突破确认前市价开仓——若该未收盘突破确认是唯一阻断且其余规则全部通过，按 §3 输出带 trigger 对象的条件开仓；否则 wait。",
	} {
		if !strings.Contains(onZH, want) {
			t.Errorf("legacy ZH doctrine missing F8(a) scoped prose: %q", want)
		}
	}
	if strings.Join(doctrineTokens(onZH), " ") != strings.Join(doctrineTokens(onEN), " ") {
		t.Fatalf("F8(a) broke legacy ZH/EN doctrine token parity")
	}

	offCfg := store.GetDefaultStrategyConfig("en")
	offCfg.CoinSource.SourceType = "hunter_v7"
	offCfg.CoinSource.Hunter = &store.HunterConfig{V7T2Enabled: true}
	offEN := hunterV7DoctrinePrompt(LangEnglish, NewStrategyEngine(&offCfg).hunterV7DoctrineInputs())
	offZH := hunterV7DoctrinePrompt(LangChinese, NewStrategyEngine(&offCfg).hunterV7DoctrineInputs())
	if !strings.Contains(offEN, "mms_bottom_wake opens only after a 5m/15m breakout confirms.") {
		t.Errorf("disabled legacy EN doctrine altered mms_bottom_wake prose")
	}
	if !strings.Contains(offZH, "mms_bottom_wake 须 5m/15m 突破确认后才开。") {
		t.Errorf("disabled legacy ZH doctrine altered mms_bottom_wake prose")
	}
	if strings.Contains(offEN, "conditional open with a trigger object") || strings.Contains(offZH, "条件入场例外") {
		t.Errorf("disabled legacy doctrine must not emit conditional-open prose")
	}

	s07 := loadStrategyTemplate(t, strategyTemplateRedesigned)
	if !strings.Contains(s07.PromptSections.DecisionProcess, "仍以 confirmation_missing 在本步阻断并在 reasoning 中点名该 code（见文末例外）。") {
		t.Errorf("strategy-07 step 4 missing F8(a) conditional-exception pointer")
	}
}
