// q5eval prints the U52 Q5 graduation report for the latest
// live-shadow run in a trader DB.
//
// Usage: q5eval -db /root/ait/data/data.db [-run N]
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/Aixxww/AiT/store"
)

func main() {
	dbPath := flag.String("db", "", "path to the trader sqlite DB")
	runID := flag.Int64("run", 0, "shadow run id (0 = latest)")
	flag.Parse()
	if *dbPath == "" {
		fmt.Fprintln(os.Stderr, "usage: q5eval -db <path> [-run N]")
		os.Exit(2)
	}
	st, err := store.New(*dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open db: %v\n", err)
		os.Exit(1)
	}
	sh := st.HunterV7Shadow()
	run, err := sh.CurrentRun(time.Now().UTC())
	if err != nil {
		fmt.Fprintf(os.Stderr, "run lookup: %v\n", err)
		os.Exit(1)
	}
	if *runID > 0 {
		row, err := sh.RunByID(*runID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "run %d: %v\n", *runID, err)
			os.Exit(1)
		}
		run = row
	}
	trades, err := sh.TradesForRun(run.ID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "trades: %v\n", err)
		os.Exit(1)
	}
	var closed []store.HunterV7ShadowTrade
	for _, t := range trades {
		if t.Status == "closed" {
			closed = append(closed, t)
		}
	}
	regimes, err := sh.WindowRegimes(run.StartedAt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "regimes: %v\n", err)
		os.Exit(1)
	}
	snapwide, od2Mean, od2OK, err := sh.WindowEvidence(run.StartedAt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "evidence: %v\n", err)
		os.Exit(1)
	}
	in := store.Q5Input{
		RunStartedAt:  run.StartedAt,
		Now:           time.Now().UTC(),
		ClosedTrades:  closed,
		Regimes:       regimes,
		SnapwideShare: snapwide,
		OD2MeanR:      od2Mean,
		OD2Available:  od2OK,
	}
	rep := store.EvaluateQ5(in)
	fmt.Printf("Q5 report — run %d started %s | trades closed %d / total %d\n", run.ID, run.StartedAt.Format(time.RFC3339), rep.Trades, len(trades))
	fmt.Printf("episodes=%d symbols=%d meanR=%.4f lcb90=%.4f pf=%.3f maxDD=%.2fR tp0=%.2f tp1=%.2f stop=%.2f\n",
		rep.Episodes, rep.Symbols, rep.MeanR, rep.LCB90, rep.PF, rep.MaxDrawdown, rep.TP0Rate, rep.TP1Rate, rep.StopRate)
	for _, g := range rep.Gates {
		mark := "PASS"
		if !g.Pass {
			mark = "FAIL"
		}
		fmt.Printf("  [%s] %-22s %s\n", mark, g.Name, g.Value)
	}
	if rep.Pass {
		fmt.Println("VERDICT: Q5 PASS")
	} else {
		fmt.Println("VERDICT: Q5 NOT YET")
	}
}
