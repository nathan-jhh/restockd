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

func TestFlareSolverrRedactsPathTokenInErrors(t *testing.T) {
	secret := "SUPER_SECRET_HUB_TOKEN_987654"
	// Point to an unreachable local port so httpClient.Do returns *url.Error containing the full endpoint URL.
	c := NewFlareSolverrClient("http://127.0.0.1:1/t/"+secret, time.Second)
	session, _ := NewSession("https://shop.test", nil, "")
	_, err := c.Do(context.Background(), session, &Request{URL: "https://shop.test/"}, "http://192.168.31.100:7910")
	if err == nil {
		t.Fatal("expected connection error")
	}
	if msg := err.Error(); msg == "" || containsString(msg, secret) {
		t.Fatalf("error leaked path token: %q", msg)
	} else if !containsString(msg, "/t/******") {
		t.Fatalf("expected masked /t/****** in error, got %q", msg)
	}
}

func containsString(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	}()
}
