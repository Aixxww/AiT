package trader

import (
	"context"
	"errors"
	"testing"

	"github.com/Aixxww/AiT/datafetch"
)

// U31: the REST micro-refresh gets exactly one retry on transient failure.
func TestRefreshSymbolSnapshotWithRetryU31(t *testing.T) {
	want := &datafetch.SymbolSnapshot{}
	calls := 0
	flaky := func(ctx context.Context) (*datafetch.SymbolSnapshot, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("transient")
		}
		return want, nil
	}
	got, err := refreshSymbolSnapshotWithRetry(context.Background(), flaky)
	if err != nil || got != want || calls != 2 {
		t.Fatalf("flaky: got=%v err=%v calls=%d, want snap, nil, 2", got, err, calls)
	}

	calls = 0
	alwaysFail := func(ctx context.Context) (*datafetch.SymbolSnapshot, error) {
		calls++
		return nil, errors.New("down")
	}
	if _, err := refreshSymbolSnapshotWithRetry(context.Background(), alwaysFail); err == nil || calls != 2 {
		t.Fatalf("alwaysFail: err=%v calls=%d, want error after exactly 2 calls", err, calls)
	}

	calls = 0
	firstOK := func(ctx context.Context) (*datafetch.SymbolSnapshot, error) {
		calls++
		return want, nil
	}
	if _, err := refreshSymbolSnapshotWithRetry(context.Background(), firstOK); err != nil || calls != 1 {
		t.Fatalf("firstOK: err=%v calls=%d, want success in 1 call", err, calls)
	}
}
