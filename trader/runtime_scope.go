package trader

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/Aixxww/AiT/logger"
)

// U47 — runtime scope gate (Aletheia-style). A small JSON file is
// the single source of truth for what this process is allowed to
// do:
//
//	STOPPED       no cycles, no order dispatch at all
//	REPLAY_ONLY   cycles and analysis run; no live exchange orders
//	LIVE_SHADOW   like REPLAY_ONLY for the real book; U52's shadow
//	              simulator (separate book) may paper-fill
//	CANARY_LOCKED live orders allowed only when the file also sets
//	              allow_live_exchange_orders=true (caps: U48/U53)
//
// Fail-closed everywhere: a missing, unreadable, corrupt, or
// unknown-mode file resolves to STOPPED. The file is re-read
// whenever it changes on disk, so flipping it is a live kill lever
// that needs no redeploy. The shipped file is STOPPED.
//
// The gate is armed per strategy via
// RiskControl.RuntimeScopeGateEnabled (default off, which
// preserves the legacy behavior exactly). The position protector
// is deliberately NOT gated: positions that already exist keep
// their protection in every scope.

const (
	RuntimeScopeStopped      = "STOPPED"
	RuntimeScopeReplayOnly   = "REPLAY_ONLY"
	RuntimeScopeLiveShadow   = "LIVE_SHADOW"
	RuntimeScopeCanaryLocked = "CANARY_LOCKED"

	DefaultRuntimeScopeFile = "config/runtime_scope.json"
)

// RuntimeScope is the parsed scope file (schema v1).
type RuntimeScope struct {
	SchemaVersion           int    `json:"schema_version"`
	Mode                    string `json:"mode"`
	AllowLiveExchangeOrders bool   `json:"allow_live_exchange_orders"`
	Note                    string `json:"note,omitempty"`
}

// StoppedRuntimeScope is the fail-closed default.
func StoppedRuntimeScope() RuntimeScope {
	return RuntimeScope{SchemaVersion: 1, Mode: RuntimeScopeStopped}
}

// ParseRuntimeScope parses scope-file bytes; anything invalid
// resolves to STOPPED.
func ParseRuntimeScope(raw []byte) RuntimeScope {
	var s RuntimeScope
	if err := json.Unmarshal(raw, &s); err != nil {
		return StoppedRuntimeScope()
	}
	switch strings.ToUpper(strings.TrimSpace(s.Mode)) {
	case RuntimeScopeStopped, RuntimeScopeReplayOnly, RuntimeScopeLiveShadow, RuntimeScopeCanaryLocked:
		s.Mode = strings.ToUpper(strings.TrimSpace(s.Mode))
		return s
	default:
		return StoppedRuntimeScope()
	}
}

// LoadRuntimeScopeFile reads and parses the scope file; any
// failure resolves to STOPPED.
func LoadRuntimeScopeFile(path string) RuntimeScope {
	raw, err := os.ReadFile(path)
	if err != nil {
		return StoppedRuntimeScope()
	}
	return ParseRuntimeScope(raw)
}

// AllowsCycles reports whether trading cycles may run.
func (s RuntimeScope) AllowsCycles() bool { return s.Mode != RuntimeScopeStopped }

// AllowsLiveOrders reports whether live exchange order dispatch
// (opens) is permitted.
func (s RuntimeScope) AllowsLiveOrders() bool {
	return s.Mode == RuntimeScopeCanaryLocked && s.AllowLiveExchangeOrders
}

// AllowsReduceActions reports whether LLM reduce/close actions may
// dispatch. Blocked only in STOPPED: in every other scope a real
// position must never be trapped by the gate.
func (s RuntimeScope) AllowsReduceActions() bool { return s.Mode != RuntimeScopeStopped }

// runtimeScopeGate caches the scope file by mtime/size.
type runtimeScopeGate struct {
	path string
	mu   sync.Mutex
	last os.FileInfo
	cur  RuntimeScope
	seen bool
}

func (g *runtimeScopeGate) Current() RuntimeScope {
	if g == nil || g.path == "" {
		return StoppedRuntimeScope()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	info, err := os.Stat(g.path)
	if err != nil {
		g.cur = StoppedRuntimeScope()
		g.seen = true
		g.last = nil
		return g.cur
	}
	if g.seen && g.last != nil && info.ModTime().Equal(g.last.ModTime()) && info.Size() == g.last.Size() {
		return g.cur
	}
	g.cur = LoadRuntimeScopeFile(g.path)
	g.last = info
	g.seen = true
	return g.cur
}

// scopeGateFor builds (once) the trader's scope gate from config.
func (at *AutoTrader) scopeGate() *runtimeScopeGate {
	if at == nil {
		return nil
	}
	at.scopeGateOnce.Do(func() {
		path := DefaultRuntimeScopeFile
		if at.config.StrategyConfig != nil {
			if p := strings.TrimSpace(at.config.StrategyConfig.RiskControl.RuntimeScopeFile); p != "" {
				path = p
			}
		}
		at.scopeGateInst = &runtimeScopeGate{path: path}
	})
	return at.scopeGateInst
}

// runtimeScopeEnabled reports whether the scope gate is armed for
// this trader's strategy.
func (at *AutoTrader) runtimeScopeEnabled() bool {
	return at != nil && at.config.StrategyConfig != nil && at.config.StrategyConfig.RiskControl.RuntimeScopeGateEnabled
}

// currentRuntimeScope resolves the effective scope; a disarmed
// gate reports CANARY_LOCKED+orders so legacy behavior is exact.
func (at *AutoTrader) currentRuntimeScope() RuntimeScope {
	if !at.runtimeScopeEnabled() {
		return RuntimeScope{SchemaVersion: 1, Mode: RuntimeScopeCanaryLocked, AllowLiveExchangeOrders: true}
	}
	return at.scopeGate().Current()
}

// checkRuntimeScopeForCycle is the per-cycle checkpoint.
func (at *AutoTrader) checkRuntimeScopeForCycle() error {
	s := at.currentRuntimeScope()
	if !s.AllowsCycles() {
		return fmt.Errorf("runtime scope %s: cycles disabled (U47 gate)", s.Mode)
	}
	return nil
}

// checkRuntimeScopeForAction is the order-adapter checkpoint.
func (at *AutoTrader) checkRuntimeScopeForAction(action string) error {
	if !at.runtimeScopeEnabled() {
		return nil
	}
	s := at.currentRuntimeScope()
	switch action {
	case "open_long", "open_short":
		// U52: under LIVE_SHADOW the open flows through the whole
		// gate chain and is converted to a shadow fill at the
		// dispatch seam (placeOpenOrderWithLifecycle) — it never
		// reaches the exchange.
		if s.Mode == RuntimeScopeLiveShadow {
			return nil
		}
		if !s.AllowsLiveOrders() {
			return fmt.Errorf("⛔ [U47] runtime scope %s blocks live open %s (allow_live_exchange_orders=%v)", s.Mode, action, s.AllowLiveExchangeOrders)
		}
	default:
		if !s.AllowsReduceActions() {
			return fmt.Errorf("⛔ [U47] runtime scope %s blocks action %s", s.Mode, action)
		}
	}
	return nil
}

// logRuntimeScopeAtStartup is the boot checkpoint: evaluate and
// announce the scope whenever a trader run starts.
func (at *AutoTrader) logRuntimeScopeAtStartup() {
	if !at.runtimeScopeEnabled() {
		return
	}
	s := at.scopeGate().Current()
	logger.Warnf("🧭 [U47] runtime scope at startup: mode=%s allow_live_exchange_orders=%v (file=%s)", s.Mode, s.AllowLiveExchangeOrders, at.scopeGate().path)
	if s.Mode == RuntimeScopeStopped {
		logger.Warnf("⛔ [U47] scope is STOPPED: cycles and order dispatch are disabled until the scope file changes")
	}
}
