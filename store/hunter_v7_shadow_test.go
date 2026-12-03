package store

import (
	"fmt"
	"testing"
	"time"
)

// U52: shadow ledger round-trip.
func TestU52ShadowLedgerRoundTrip(t *testing.T) {
	st := newCustomModelTestStore(t)
	sh := st.HunterV7Shadow()
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	run, err := sh.CurrentRun(now)
	if err != nil {
		t.Fatalf("CurrentRun: %v", err)
	}
	trade := &HunterV7ShadowTrade{
		RunID: run.ID, Symbol: "AAAUSDT", Direction: "LONG",
		SetupType: "alt_ladder_momentum_long", EntryMode: "immediate",
		EntryPrice: 100, EntryAt: now, StopPrice: 96, TP1Price: 105,
		StopDistPct: 0.04, Status: "open",
	}
	if err := sh.CreateTrade(trade); err != nil {
		t.Fatalf("CreateTrade: %v", err)
	}
	open, err := sh.OpenTrades(run.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("OpenTrades = %d, %v", len(open), err)
	}
	if err := sh.CloseTrade(trade.ID, 103, now.Add(time.Hour), 0.72, true, false, false); err != nil {
		t.Fatalf("CloseTrade: %v", err)
	}
	open, _ = sh.OpenTrades(run.ID)
	if len(open) != 0 {
		t.Fatalf("trade still open after close: %d", len(open))
	}
	all, _ := sh.TradesForRun(run.ID)
	if len(all) != 1 || all[0].Status != "closed" || all[0].RealizedR != 0.72 {
		t.Fatalf("closed trade wrong: %+v", all)
	}
}

// q5Fixture builds n closed trades engineered to pass every
// gate: entries 5h apart (no dedup loss), 60% ladder wins.
func q5Fixture(n int, start time.Time) []HunterV7ShadowTrade {
	var out []HunterV7ShadowTrade
	for i := 0; i < n; i++ {
		tr := HunterV7ShadowTrade{
			Symbol:    fmt.Sprintf("S%02dUSDT", i%25),
			Direction: "LONG", SetupType: "alt_ladder_momentum_long",
			EntryMode: "immediate", Status: "closed",
			EntryAt: start.Add(time.Duration(i) * 5 * time.Hour),
		}
		switch i % 10 {
		case 0, 1, 2: // full stops (30%)
			tr.RealizedR = -1.0
			tr.FullStop = true
		case 3, 4: // small losses with TP0 touched on two
			tr.RealizedR = -0.3
			tr.TP0Hit = i%10 == 3
		default: // wins (50%): TP0+TP1 on most
			tr.RealizedR = 1.30
			tr.TP0Hit = true
			tr.TP1Hit = i%10 != 9
		}
		out = append(out, tr)
	}
	return out
}

func TestU52Q5EvaluatorPassAndFail(t *testing.T) {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	trades := q5Fixture(100, start)
	in := Q5Input{
		RunStartedAt:  start,
		Now:           start.Add(20 * 24 * time.Hour),
		ClosedTrades:  trades,
		Regimes:       map[string]bool{"trend_up": true, "range": true, "trend_down": true},
		SnapwideShare: 0.10,
		OD2MeanR:      0.05,
		OD2Available:  true,
	}
	rep := EvaluateQ5(in)
	if !rep.Pass {
		for _, g := range rep.Gates {
			if !g.Pass {
				t.Logf("failing gate: %s = %s", g.Name, g.Value)
			}
		}
		t.Fatalf("engineered fixture must pass Q5: episodes=%d mean=%.3f lcb=%.3f pf=%.2f dd=%.2f tp0=%.2f tp1=%.2f stop=%.2f",
			rep.Episodes, rep.MeanR, rep.LCB90, rep.PF, rep.MaxDrawdown, rep.TP0Rate, rep.TP1Rate, rep.StopRate)
	}

	// Flip every outcome sign: the mean/LCB/PF gates must fail.
	neg := q5Fixture(100, start)
	for i := range neg {
		neg[i].RealizedR = -neg[i].RealizedR
	}
	in.ClosedTrades = neg
	if rep := EvaluateQ5(in); rep.Pass {
		t.Fatal("negated fixture must not pass Q5")
	}

	// Missing evidence fails closed.
	empty := EvaluateQ5(Q5Input{RunStartedAt: start, Now: start.Add(20 * 24 * time.Hour), SnapwideShare: -1})
	if empty.Pass {
		t.Fatal("empty evidence must not pass Q5")
	}
}
