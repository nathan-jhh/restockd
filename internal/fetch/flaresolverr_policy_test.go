package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 仅代理：没有代理地址就不发给 FlareSolverr，并回调计数。
func TestFlareSolverrRequiresProxy(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	c := NewFlareSolverrClient(srv.URL, time.Second)
	c.RequireProxy = true
	missed := 0
	c.OnProxyMissing = func() { missed++ }
	session, _ := NewSession("https://shop.test", nil, "")
	if _, err := c.Do(context.Background(), session, &Request{URL: "https://shop.test/"}, ""); !errors.Is(err, ErrFlareProxyRequired) {
		t.Fatalf("want ErrFlareProxyRequired, got %v", err)
	}
	if hits != 0 || missed != 1 {
		t.Fatalf("hits=%d missed=%d", hits, missed)
	}
}
