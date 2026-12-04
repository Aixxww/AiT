package kernel

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Aixxww/AiT/logger"
)

// U51 — Prompt v3 bounded adjudication contract.
//
// The legacy grammar lets the model author whole trades (symbol,
// direction, price, leverage, size, stop, target). The audit
// traced a large share of the v7 defect chain to exactly that
// freedom. Under v3 the model's authority over a NEW open is a
// verdict on a code-selected candidate:
//
//	<verdicts>[
//	  {"signal_id":"...", "verdict":"APPROVE",
//	   "entry_mode":"close_confirm", "trigger_offset_r":0.10,
//	   "trigger_ref":"signal_trigger", "reason_code":"..."}
//	]</verdicts>
//
// The verdict object is a closed schema: any extra key (price,
// leverage, position size, stop, target, ...) voids the WHOLE
// verdict set — a contract breach is evidence, not something to
// repair silently. trigger_offset_r must lie in [0, 0.25].
// APPROVE / DOWNGRADE synthesize the open from the candidate
// with code-owned geometry (candidate invalidation + structural
// TP1, live price, sizing left to the execution policy chain);
// DOWNGRADE first demotes the candidate one tier in the cycle
// context. Position management keeps the legacy decision shape
// but is restricted to the reduce-only action set, with
// open-side fields stripped, and still passes the U42 guard at
// execution.
//
// Modes (risk_control.llm_contract_v3_mode): off (default),
// shadow (parse + validate + log; legacy decisions govern),
// enforce (verdicts govern opens).

const (
	LLMContractV3ModeShadow  = "shadow"
	LLMContractV3ModeEnforce = "enforce"

	// LLMContractV3TopK caps adjudicated candidates per cycle.
	LLMContractV3TopK = 3
	// LLMContractV3MaxTriggerOffsetR is the frozen upper bound
	// for trigger_offset_r.
	LLMContractV3MaxTriggerOffsetR = 0.25
)

// Verdict / entry-mode / trigger-ref vocabularies.
const (
	VerdictApprove   = "APPROVE"
	VerdictDowngrade = "DOWNGRADE"
	VerdictVeto      = "VETO"

	VerdictEntryImmediate    = "immediate"
	VerdictEntryPullback     = "pullback"
	VerdictEntryCloseConfirm = "close_confirm"
	VerdictEntryWaitConfirm  = "wait_confirm"

	VerdictTriggerRefSignal   = "signal_trigger"
	VerdictTriggerRefZone     = "zone_edge"
	VerdictTriggerRefClose    = "confirm_close"
	VerdictTriggerRefPullback = "pullback_limit"
)

// HunterV7Verdict is one bounded adjudication.
type HunterV7Verdict struct {
	SignalID       string   `json:"signal_id"`
	Symbol         string   `json:"symbol,omitempty"`
	Verdict        string   `json:"verdict"`
	EntryMode      string   `json:"entry_mode,omitempty"`
	TriggerOffsetR *float64 `json:"trigger_offset_r,omitempty"`
	TriggerRef     string   `json:"trigger_ref,omitempty"`
	ReasonCode     string   `json:"reason_code,omitempty"`
}

var reVerdictsTag = regexp.MustCompile(`(?s)<verdicts>(.*?)</verdicts>`)

var verdictAllowedKeys = map[string]bool{
	"signal_id": true, "symbol": true, "verdict": true,
	"entry_mode": true, "trigger_offset_r": true,
	"trigger_ref": true, "reason_code": true,
}

// extractHunterV7Verdicts parses and strictly validates the
// verdict block. breach != "" means the block broke the contract
// and NO verdict may be used. found=false means the model simply
// emitted no verdict block (not a breach).
func extractHunterV7Verdicts(response string) (verdicts []HunterV7Verdict, found bool, breach string) {
	m := reVerdictsTag.FindStringSubmatch(response)
	if m == nil {
		return nil, false, ""
	}
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &raw); err != nil {
		return nil, true, "verdicts_json_unparseable"
	}
	for i, obj := range raw {
		for key := range obj {
			if !verdictAllowedKeys[key] {
				return nil, true, fmt.Sprintf("forbidden_field:%s", key)
			}
		}
		var v HunterV7Verdict
		bs, _ := json.Marshal(obj)
		if err := json.Unmarshal(bs, &v); err != nil {
			return nil, true, fmt.Sprintf("verdict_%d_unparseable", i)
		}
		switch v.Verdict {
		case VerdictApprove, VerdictDowngrade, VerdictVeto:
		default:
			return nil, true, fmt.Sprintf("verdict_%d_bad_verdict", i)
		}
		switch v.EntryMode {
		case "", VerdictEntryImmediate, VerdictEntryPullback, VerdictEntryCloseConfirm, VerdictEntryWaitConfirm:
		default:
			return nil, true, fmt.Sprintf("verdict_%d_bad_entry_mode", i)
		}
		switch v.TriggerRef {
		case "", VerdictTriggerRefSignal, VerdictTriggerRefZone, VerdictTriggerRefClose, VerdictTriggerRefPullback:
		default:
			return nil, true, fmt.Sprintf("verdict_%d_bad_trigger_ref", i)
		}
		if v.TriggerOffsetR != nil && (*v.TriggerOffsetR < 0 || *v.TriggerOffsetR > LLMContractV3MaxTriggerOffsetR) {
			return nil, true, fmt.Sprintf("verdict_%d_offset_out_of_range", i)
		}
		if v.SignalID == "" && v.Symbol == "" {
			return nil, true, fmt.Sprintf("verdict_%d_no_identity", i)
		}
		verdicts = append(verdicts, v)
	}
	return verdicts, true, ""
}

// llmContractV3ReduceOnlyActions is the position-management set
// allowed under v3. Anything else from the model is dropped.
var llmContractV3ReduceOnlyActions = map[string]bool{
	"close_long": true, "close_short": true, "partial_close": true,
	"update_stop_loss": true, "update_take_profit": true,
	"hold": true, "wait": true,
}

func isOpenAction(action string) bool {
	return action == "open_long" || action == "open_short"
}

// hunterV7AdjudicationQueue returns the top-K prompt-final
// candidates eligible for adjudication (EXECUTABLE / REVIEWABLE),
// in prompt order.
func hunterV7AdjudicationQueue(ctx *Context) []HunterV7PromptFinalTier {
	if ctx == nil {
		return nil
	}
	out := make([]HunterV7PromptFinalTier, 0, LLMContractV3TopK)
	for _, f := range ctx.HunterV7PromptFinal {
		if f.Tier != "EXECUTABLE" && f.Tier != "REVIEWABLE" {
			continue
		}
		out = append(out, f)
		if len(out) >= LLMContractV3TopK {
			break
		}
	}
	return out
}

// demoteTierOne drops a tier one grade; "" for WATCH (no further).
func demoteTierOne(tier string) string {
	switch tier {
	case "EXECUTABLE":
		return "REVIEWABLE"
	case "REVIEWABLE":
		return "WATCH"
	}
	return ""
}

// applyLLMContractV3 enforces (or shadows) the v3 contract on one
// cycle's parsed decisions. It returns the governing decision
// set. Under shadow the input is returned unchanged.
func applyLLMContractV3(response string, decisions []Decision, ctx *Context, priceMap map[string]float64, mode string) []Decision {
	if mode != LLMContractV3ModeShadow && mode != LLMContractV3ModeEnforce {
		return decisions
	}
	verdicts, found, breach := extractHunterV7Verdicts(response)
	enforce := mode == LLMContractV3ModeEnforce
	if breach != "" {
		logger.Infof("  ⛔ [U51] verdict contract breach: %s (verdict set void)", breach)
		if enforce {
			// Fail closed for opens; management still flows
			// through the reduce-only filter below.
			verdicts = nil
			found = true
		} else {
			return decisions
		}
	}
	if !found {
		if enforce {
			logger.Infof("  ⛔ [U51] no <verdicts> block under contract v3 enforce: legacy opens dropped")
		} else {
			logger.Infof("  🧪 [U51-SHADOW] no <verdicts> block in response")
			return decisions
		}
	}
	if !enforce {
		logger.Infof("  🧪 [U51-SHADOW] %d verdict(s) parsed; legacy decisions govern", len(verdicts))
		for _, v := range verdicts {
			logger.Infof("  🧪 [U51-SHADOW] verdict %s %s mode=%s offset=%v ref=%s reason=%s", v.SignalID, v.Verdict, v.EntryMode, v.TriggerOffsetR, v.TriggerRef, v.ReasonCode)
		}
		return decisions
	}

	// Enforce: partition and rebuild.
	out := make([]Decision, 0, len(decisions))
	droppedOpens := 0
	for _, d := range decisions {
		if isOpenAction(d.Action) {
			droppedOpens++
			continue
		}
		if !llmContractV3ReduceOnlyActions[d.Action] {
			logger.Infof("  ⛔ [U51] dropped non-reduce action %s %s under contract v3", d.Action, d.Symbol)
			continue
		}
		// Reduce-only sanitation: open-side fields are void.
		d.Leverage = 0
		d.PositionSizeUSD = 0
		d.RiskUSD = 0
		out = append(out, d)
	}
	if droppedOpens > 0 {
		logger.Infof("  ⛔ [U51] dropped %d legacy open decision(s) under contract v3 (opens come from verdicts only)", droppedOpens)
	}

	// Candidate lookup: by signal ID, else unique symbol.
	byID := make(map[string]*CandidateCoin)
	bySymbol := make(map[string]*CandidateCoin)
	symbolAmbiguous := make(map[string]bool)
	for i := range ctx.CandidateCoins {
		c := &ctx.CandidateCoins[i]
		if c.V7SignalID != "" {
			byID[c.V7SignalID] = c
		}
		if prev, ok := bySymbol[c.Symbol]; ok && prev != c {
			symbolAmbiguous[c.Symbol] = true
		} else {
			bySymbol[c.Symbol] = c
		}
	}
	seen := make(map[string]bool)
	adjudicated := 0
	for _, v := range verdicts {
		var cand *CandidateCoin
		if v.SignalID != "" {
			cand = byID[v.SignalID]
		}
		if cand == nil && v.Symbol != "" && !symbolAmbiguous[v.Symbol] {
			cand = bySymbol[v.Symbol]
		}
		if cand == nil {
			logger.Infof("  ⚠ [U51] verdict for unknown candidate (id=%q symbol=%q) skipped", v.SignalID, v.Symbol)
			continue
		}
		key := cand.Symbol + "|" + cand.V7SetupType
		if seen[key] {
			continue
		}
		seen[key] = true
		adjudicated++
		if adjudicated > LLMContractV3TopK {
			logger.Infof("  ⚠ [U51] verdict beyond top-K=%d ignored (%s)", LLMContractV3TopK, cand.Symbol)
			break
		}
		if v.Verdict == VerdictVeto {
			logger.Infof("  🚫 [U51] VETO %s (%s)", cand.Symbol, v.ReasonCode)
			continue
		}
		if v.Verdict == VerdictDowngrade {
			demoted := demoteTierOne(cand.V7ExecutionTier)
			logger.Infof("  ⬇ [U51] DOWNGRADE %s tier %s -> %s (%s)", cand.Symbol, cand.V7ExecutionTier, demoted, v.ReasonCode)
			cand.V7ExecutionTier = demoted
			if demoted == "" || demoted == "WATCH" {
				continue // demoted out of the executable set
			}
		}
		out = append(out, synthesizeVerdictDecision(cand, v, priceMap))
	}
	return out
}

// synthesizeVerdictDecision builds the open decision for an
// APPROVE (or surviving DOWNGRADE) verdict from code-owned data
// only: live price, the candidate's structural invalidation and
// TP1, the candidate's own priority as confidence. Leverage and
// position size stay zero — the execution policy chain (U48
// caps, legacy sizing) owns them.
func synthesizeVerdictDecision(cand *CandidateCoin, v HunterV7Verdict, priceMap map[string]float64) Decision {
	long := strings.EqualFold(cand.Direction, "LONG")
	action := "open_short"
	if long {
		action = "open_long"
	}
	price := priceMap[cand.Symbol]
	if price <= 0 && cand.V7PriceContext != nil {
		price = cand.V7PriceContext.Last
	}
	d := Decision{
		Symbol:                   cand.Symbol,
		Action:                   action,
		Price:                    price,
		StopLoss:                 cand.V7Invalidation.Price,
		TakeProfit:               cand.V7TP1Price,
		Confidence:               int(cand.V7AIPriority + 0.5),
		SelectedHunterV7SignalID: cand.V7SignalID,
		SelectedHunterV7Tier:     cand.V7ExecutionTier,
		SelectedHunterV7Setup:    cand.V7SetupType,
		HunterV7Verdict:          v.Verdict,
		HunterV7VerdictReason:    v.ReasonCode,
		Reasoning:                "contract v3 verdict " + v.Verdict,
	}
	if d.Confidence < 0 {
		d.Confidence = 0
	}
	if d.Confidence > 100 {
		d.Confidence = 100
	}
	// Entry mode: anything but an explicit immediate verdict
	// routes through the conditional-entry machinery, with the
	// trigger offset applied against the signal trigger in
	// R units (deeper pullback for longs, higher for shorts).
	if v.EntryMode != "" && v.EntryMode != VerdictEntryImmediate {
		trigger := cand.V7TriggerPrice
		if trigger <= 0 {
			trigger = price
		}
		if v.TriggerOffsetR != nil && *v.TriggerOffsetR > 0 && cand.V7Invalidation.Price > 0 && trigger > 0 {
			r := absf(trigger - cand.V7Invalidation.Price)
			if long {
				trigger -= *v.TriggerOffsetR * r
			} else {
				trigger += *v.TriggerOffsetR * r
			}
		}
		d.HunterV7ConditionalEntry = true
		d.HunterV7TriggerPrice = trigger
		d.HunterV7InvalidationPrice = cand.V7Invalidation.Price
	}
	return d
}

func absf(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

// LLMContractV3SystemBlock is the system-prompt contract text
// (archetype table + practice alignment + the closed schema).
func LLMContractV3SystemBlock() string {
	return `

## ADJUDICATION CONTRACT v3 (binding output rules)
You do NOT author trades. For new entries you adjudicate the candidates listed in the ADJUDICATION QUEUE — at most 3, one verdict each — and answer ONLY with a <verdicts> JSON array. Each verdict object may contain ONLY these keys: signal_id, symbol, verdict, entry_mode, trigger_offset_r, trigger_ref, reason_code. Any price, leverage, position-size, stop or target field voids your entire answer.
- verdict: APPROVE (enter as planned), DOWNGRADE (enter one tier lower — smaller, conditional), VETO (do not enter).
- entry_mode: immediate | pullback | close_confirm | wait_confirm.
- trigger_offset_r: a number in [0, 0.25] — how deep past the signal trigger (in R) the conditional entry waits.
- trigger_ref: signal_trigger | zone_edge | confirm_close | pullback_limit.
Archetype alignment (4H sets direction, 1H structure, 15m execution): judge each candidate against its archetype — momentum continuation, breakout retest, pullback reversal, range expansion. One supporting timeframe plus one neutral timeframe is enough to APPROVE; a missing or conflicting background timeframe means DOWNGRADE, not VETO, unless the candidate trades directly against the 4H direction, which is a VETO.
Position management uses the normal decision format but ONLY these actions: close_long, close_short, partial_close, update_stop_loss, update_take_profit, hold, wait. Never emit open_long / open_short decisions — entries exist only as verdicts.
Emit exactly one <verdicts> block per answer. Do NOT wrap verdicts inside <decision> and do NOT put verdict objects in the <decision> array — a verdict outside <verdicts> is unread and the cycle's entries are dropped.
`
}

// LLMContractV3QueueText renders the adjudication queue for the
// user prompt.
func LLMContractV3QueueText(ctx *Context) string {
	queue := hunterV7AdjudicationQueue(ctx)
	if len(queue) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## ADJUDICATION QUEUE (contract v3 — verdicts only, see system rules)\n")
	for i, f := range queue {
		fmt.Fprintf(&b, "%d. signal_id=%s symbol=%s setup=%s tier=%s (%s)\n", i+1, f.SignalID, f.Symbol, f.SetupType, f.Tier, f.TierReason)
	}
	return b.String()
}
