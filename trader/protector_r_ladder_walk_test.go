package trader

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"os"
	"testing"
)

// U43 parity gate (plan amendment A2): the Go R-ladder walk must
// reproduce the frozen Python reference fixture
// (ait-replay/gen_u43_fixture.py over evaluate.py walk_ladder,
// 244 scored signals) to |dR| < 1e-6 on every row, gross and net,
// with identical event flags. If this test fails, the ladder spec
// was ported wrong — do not tune the fixture to fit.

type u43Fixture struct {
	Cost  float64       `json:"cost"`
	NRows int           `json:"n_rows"`
	Rows  []u43Row      `json:"rows"`
	Skip  []interface{} `json:"skipped"`
}

type u43Row struct {
	Symbol        string        `json:"symbol"`
	TsMs          int64         `json:"ts_ms"`
	Direction     string        `json:"direction"`
	E             float64       `json:"E"`
	D             float64       `json:"d"`
	TP1StructR    float64       `json:"tp1_struct_r"`
	Bars          [][]float64   `json:"bars"` // [ts, open, high, low, close]
	ExpectGrossR  float64       `json:"expect_gross_r"`
	ExpectNetR    float64       `json:"expect_net_r"`
	ExpectNetRC20 float64       `json:"expect_net_r_c20"`
	Events        rLadderEvents `json:"events"`
}

func TestU43RLadderWalkParity(t *testing.T) {
	// The fixture ships base64-wrapped (the repo push path is
	// text-only); unwrap to the original gzip bytes first.
	raw, err := os.ReadFile("testdata/u43_walk_fixture.json.gz.b64")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	dec := base64.NewDecoder(base64.StdEncoding, bytes.NewReader(raw))
	gzBytes, err := io.ReadAll(dec)
	if err != nil {
		t.Fatalf("decode fixture b64: %v", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		t.Fatalf("gzip fixture: %v", err)
	}
	var fx u43Fixture
	if err := json.NewDecoder(gz).Decode(&fx); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if fx.NRows != 244 || len(fx.Rows) != 244 {
		t.Fatalf("fixture must hold the full 244 scored signals, got n_rows=%d len=%d", fx.NRows, len(fx.Rows))
	}
	const tol = 1e-6
	for i, row := range fx.Rows {
		bars := make([]rLadderBar, len(row.Bars))
		for j, b := range row.Bars {
			bars[j] = rLadderBar{Open: b[1], High: b[2], Low: b[3], Close: b[4]}
		}
		gross, ev := simulateRLadderWalk(bars, row.E, row.D, row.Direction == "LONG", row.TP1StructR)
		if math.Abs(gross-row.ExpectGrossR) > tol {
			t.Fatalf("row %d %s@%d: gross R mismatch: go=%.10f py=%.10f", i, row.Symbol, row.TsMs, gross, row.ExpectGrossR)
		}
		if net := rLadderToNet(gross, row.D, fx.Cost); math.Abs(net-row.ExpectNetR) > tol {
			t.Fatalf("row %d %s@%d: net R mismatch: go=%.10f py=%.10f", i, row.Symbol, row.TsMs, net, row.ExpectNetR)
		}
		if net20 := rLadderToNet(gross, row.D, 0.0020); math.Abs(net20-row.ExpectNetRC20) > tol {
			t.Fatalf("row %d %s@%d: net R (c=0.20%%) mismatch: go=%.10f py=%.10f", i, row.Symbol, row.TsMs, net20, row.ExpectNetRC20)
		}
		if ev != row.Events {
			t.Fatalf("row %d %s@%d: events mismatch: go=%+v py=%+v", i, row.Symbol, row.TsMs, ev, row.Events)
		}
	}
}
