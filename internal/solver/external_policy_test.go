package solver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 仅代理：需要联网的验证码没带代理就不发给求解服务；图片验证码照常发。
func TestExternalSolverRequiresProxy(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"token":"T"}`))
	}))
	defer srv.Close()
	s := &ExternalSolver{Endpoint: srv.URL, RequireProxy: true}
	if _, err := s.Solve(context.Background(), Challenge{Kind: KindTurnstile, SiteKey: "k", PageURL: "https://shop.test/"}); !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("want ErrProxyRequired, got %v", err)
	}
	if hits != 0 {
		t.Fatalf("solver service must not be called, hits=%d", hits)
	}
	if _, err := s.Solve(context.Background(), Challenge{Kind: KindTurnstile, SiteKey: "k", Proxy: "http://u:p@r3s:7920"}); err != nil || hits != 1 {
		t.Fatalf("with proxy: %v hits=%d", err, hits)
	}
	if _, err := s.Solve(context.Background(), Challenge{Kind: KindImage, Image: []byte{1}}); err != nil || hits != 2 {
		t.Fatalf("image without proxy is fine: %v hits=%d", err, hits)
	}
	s.RequireProxy = false
	if _, err := s.Solve(context.Background(), Challenge{Kind: KindTurnstile, SiteKey: "k"}); err != nil || hits != 3 {
		t.Fatalf("allow-direct keeps upstream behaviour: %v hits=%d", err, hits)
	}
}
