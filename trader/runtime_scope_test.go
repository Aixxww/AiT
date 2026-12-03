package trader

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Aixxww/AiT/kernel"
	"github.com/Aixxww/AiT/store"
)

// U47: fail-closed parsing — anything but a valid known mode is
// STOPPED, and only CANARY_LOCKED + the orders flag allows opens.
func TestU47RuntimeScopeParsingFailClosed(t *testing.T) {
	for _, raw := range []string{"", "{", `{"mode":"BOGUS"}`, `{"mode":""}`} {
		if s := ParseRuntimeScope([]byte(raw)); s.Mode != RuntimeScopeStopped {
			t.Fatalf("ParseRuntimeScope(%q) = %v, want STOPPED", raw, s.Mode)
		}
	}
	if s := LoadRuntimeScopeFile(filepath.Join(t.TempDir(), "missing.json")); s.Mode != RuntimeScopeStopped {
		t.Fatalf("missing file = %v, want STOPPED", s.Mode)
	}
	s := ParseRuntimeScope([]byte(`{"schema_version":1,"mode":"canary_locked","allow_live_exchange_orders":true}`))
	if s.Mode != RuntimeScopeCanaryLocked || !s.AllowsLiveOrders() {
		t.Fatalf("canary scope = %+v, want live orders allowed", s)
	}
	s = ParseRuntimeScope([]byte(`{"mode":"CANARY_LOCKED","allow_live_exchange_orders":false}`))
	if s.AllowsLiveOrders() {
		t.Fatalf("canary without flag must not allow opens: %+v", s)
	}
	s = ParseRuntimeScope([]byte(`{"mode":"REPLAY_ONLY"}`))
	if !s.AllowsCycles() || s.AllowsLiveOrders() || !s.AllowsReduceActions() {
		t.Fatalf("replay scope semantics wrong: %+v", s)
	}
}

// U47: with the gate armed and the shipped-style STOPPED file, the
// adapter refuses opens and reduces, and the cycle check fails;
// flipping the file live (no restart) re-opens the gate.
func TestU47ScopeGateEnforcementAndLiveFlip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime_scope.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"mode":"STOPPED","allow_live_exchange_orders":false}`), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := AutoTraderConfig{StrategyConfig: &store.StrategyConfig{}}
	cfg.StrategyConfig.RiskControl.RuntimeScopeGateEnabled = true
	cfg.StrategyConfig.RiskControl.RuntimeScopeFile = path
	at := &AutoTrader{config: cfg}

	if err := at.checkRuntimeScopeForCycle(); err == nil {
		t.Fatal("STOPPED scope must fail the cycle check")
	}
	dec := &kernel.Decision{Action: "open_long", Symbol: "TESTUSDT"}
	if err := at.executeDecisionWithRecord(nil, dec, nil); err == nil {
		t.Fatal("STOPPED scope must refuse opens at the adapter")
	}
	dec.Action = "close_long"
	if err := at.executeDecisionWithRecord(nil, dec, nil); err == nil {
		t.Fatal("STOPPED scope must refuse reduce actions at the adapter")
	}

	// Flip the file: the same trader must see CANARY_LOCKED.
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"mode":"CANARY_LOCKED","allow_live_exchange_orders":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := at.checkRuntimeScopeForCycle(); err != nil {
		t.Fatalf("CANARY_LOCKED must allow cycles: %v", err)
	}
	if err := at.checkRuntimeScopeForAction("open_long"); err != nil {
		t.Fatalf("CANARY_LOCKED + flag must allow opens: %v", err)
	}

	// Gate disarmed: legacy behavior, checks always pass.
	at2 := &AutoTrader{config: AutoTraderConfig{StrategyConfig: &store.StrategyConfig{}}}
	if err := at2.checkRuntimeScopeForCycle(); err != nil {
		t.Fatalf("disarmed gate must not block cycles: %v", err)
	}
	if err := at2.checkRuntimeScopeForAction("open_long"); err != nil {
		t.Fatalf("disarmed gate must not block opens: %v", err)
	}
}
