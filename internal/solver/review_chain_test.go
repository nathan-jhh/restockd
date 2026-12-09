package solver

// homelab fork：缺出口代理时求解链不再回落到人工（避免误发「需要人工验证」）。

import (
	"context"
	"errors"
	"testing"
)

type recordSolver struct{ calls int }

func (r *recordSolver) Name() string       { return "record" }
func (r *recordSolver) Supports(Kind) bool { return true }
func (r *recordSolver) Solve(context.Context, Challenge) (Solution, error) {
	r.calls++
	return Solution{Token: "t"}, nil
}

func TestChainStopsOnProxyRequired(t *testing.T) {
	manual := &recordSolver{}
	chain := Chain{&ExternalSolver{Endpoint: "http://127.0.0.1:1/solve", RequireProxy: true}, manual}
	_, err := chain.Solve(context.Background(), Challenge{Kind: KindTurnstile, PageURL: "https://example.test/", Proxy: " "})
	if !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("err = %v, want ErrProxyRequired", err)
	}
	if manual.calls != 0 {
		t.Fatalf("fallback solver called %d times, want 0", manual.calls)
	}
}
