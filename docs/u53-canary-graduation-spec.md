# U53 — Canary graduation and EV-gate promotion spec

Status: SPEC ONLY (no code in this unit). This document is the
contract the canary phase and any future Ŝ (EV gate) promotion
must satisfy. It binds U47 (runtime scope), U48 (risk caps),
U52 (Live-Shadow + Q5). Changing any number here is a new
decision, recorded with its evidence — not an implementation
detail.

## 1. Stage map

```
STOPPED → REPLAY_ONLY → LIVE_SHADOW → (Q5 PASS) → CANARY_LOCKED → STEADY
```

- LIVE_SHADOW runs the full chain with shadow fills (U52).
- Q5 PASS is the only key from LIVE_SHADOW to canary. The
  verdict comes from `cmd/q5eval` over one frozen run; a PASS
  printed on a run whose configuration changed mid-window is
  void — start a new run instead.
- CANARY_LOCKED with `allow_live_exchange_orders=true` is the
  first state in which real orders exist. STEADY is the same
  scope with the canary restrictions of §3 lifted; the U48
  ladder remains the production sizing in both.

## 2. Canary entry checklist (all required)

1. Q5 PASS for the current shadow run (all 13 gates).
2. The shadow run's configuration (strategy config, flags
   llm_contract_v3_mode / router_v2_mode /
   geometry_contract_mode / breaker_v2_mode, protector
   RLadderEnabled) is byte-identical to the configuration the
   canary will run. Any difference restarts the shadow clock.
3. Account equity, open positions (must be zero), and the
   daily-loss breaker state are read live and recorded in the
   run note before the scope file is flipped.
4. The operator (user) flips `config/runtime_scope.json`
   personally or by explicit instruction. The assistant never
   flips it on inference.

## 3. Canary restrictions (on top of the U48 ladder)

1. **Sizing**: U48 ladder unchanged — REVIEWABLE 0.75%,
   EXECUTABLE 1.0%, A-grade hard cap 1.25%. No canary-specific
   percentage is introduced.
2. **Tier**: EXECUTABLE only. REVIEWABLE candidates are
   observed, not traded, during canary.
3. **Concurrency**: at most 1 open position.
4. **Min-notional reality**: at ~$170 equity, a 0.75–1.0% risk
   budget is $1.28–$1.70; whenever the implied notional at the
   bound stop is under the $60 exchange minimum, U48 rejects
   (`min_notional_exceeds_risk_cap`). These rejections are
   EXPECTED canary behavior, are counted, and are never
   bypassed by widening risk or loosening the stop. A canary
   trade therefore only exists when the bound stop is tight
   enough (roughly ≤ 2.8% at 1.0% risk) — this selection is a
   known, accepted property of canary at this account size.
5. **Cluster pause**: 2 full stops inside one Beijing day
   pauses canary (scope back to LIVE_SHADOW) pending review.

## 4. Canary exit criteria (all required, then STEADY)

1. ≥ 7 calendar days in CANARY_LOCKED, AND
2. ≥ 35 filled canary trades (min-notional rejections do not
   count; if fills are scarce the clock extends — criteria are
   never loosened to end canary sooner), AND
3. Realized net mean over canary trades ≥ 0R, PF ≥ 1.0, max
   drawdown ≤ 6R, AND
4. Zero infrastructure incidents: no scope violation, no
   unguarded close (U42), no protector failure, no
   reconciliation ghost. Any incident restarts the 7-day
   clock after its root cause is fixed.

Failure of (3) at ≥ 35 trades ends canary: scope back to
LIVE_SHADOW, and the failure is analyzed against the shadow
run's Q5 evidence before any new attempt.

## 5. EV gate (Ŝ) promotion — from shadow to hard gate

Ŝ (U46) stays observe-only until ALL of the following hold.
The promotion itself is a separate implementation unit with
its own flag; this spec only fixes the evidence bar.

1. ≥ 300 shadow observations (frozen U50 snapshots carrying
   Ŝ) across ≥ 3 distinct market regimes.
2. Walk-forward calibration at η = 5 not worse than the M5
   baseline: Brier ≤ 0.17.
3. Discrimination exists: the would-reject bucket (Ŝ below the
   pre-registered threshold) has realized mean R negative with
   LCB90 < 0, on episode-deduplicated outcomes.
4. No adverse selection on the kept side: the kept bucket's
   mean R is no more than 0.05R worse than the unfiltered
   mean over the same window.
5. The threshold is pre-registered in the promotion unit's PR
   (chosen from the shadow distribution before looking at the
   kept/rejected split of the final window).

Until promotion, Ŝ may appear in prompts and logs as metadata
and must not reject, demote, or resize anything.

## 6. Kill criteria (any stage)

- Realized or shadow drawdown > 12R inside a window: stop,
  scope to STOPPED, review before any restart.
- Any evidence that fills, exits, or accounting diverge from
  the exchange or the native-bar record: stop and reconcile
  first (the U44 lesson: a scoreboard that flatters is worse
  than none).
- Configuration drift discovered mid-window voids the window.
