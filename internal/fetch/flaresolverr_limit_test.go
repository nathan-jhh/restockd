package fetch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFlareSolverrConcurrencyGate(t *testing.T) {
	var inFlight atomic.Int32
	var maxSeen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","solution":{"url":"https://example.com","status":200,"response":"ok","cookies":[],"userAgent":"UA"}}`))
	}))
	defer srv.Close()

	cli := NewFlareSolverrClient(srv.URL, 5*time.Second)
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			session, _ := NewSession("https://example.com", nil, "")
			if _, err := cli.Do(context.Background(), session, &Request{Method: http.MethodGet, URL: "https://example.com"}, ""); err != nil {
				t.Errorf("flaresolverr do: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := maxSeen.Load(); got != 1 {
		t.Fatalf("expected max concurrency 1, saw %d", got)
	}
}

func TestChromeMarkProxyDial(t *testing.T) {
	orig := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	proxied := NewChromeClient(5*time.Second, "http://127.0.0.1:7910")
	wrapped := proxied.markProxyDial(orig)
	var opErr *net.OpError
	if !errors.As(wrapped, &opErr) || opErr.Op != "proxyconnect" {
		t.Fatalf("expected proxyconnect OpError, got %v", wrapped)
	}
	direct := NewChromeClient(5*time.Second, "")
	if got := direct.markProxyDial(orig); got != orig {
		t.Fatalf("direct client should not rewrite dial error")
	}
}
