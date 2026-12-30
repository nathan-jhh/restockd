package fetch

import (
	"context"
	"encoding/json"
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

func TestFlareSolverrClassifiesProxyErrors(t *testing.T) {
	cases := []struct {
		name           string
		httpStatus     int
		message        string
		wantProxyErr   bool
		mustNotContain string
		mustContain    string
	}{
		{
			name:         "connection closed",
			httpStatus:   http.StatusOK,
			message:      "Error: Page.goto: net::ERR_CONNECTION_CLOSED at https://www.dmit.io/cart.php",
			wantProxyErr: true,
		},
		{
			name:         "cf challenge timeout",
			httpStatus:   http.StatusOK,
			message:      "Cloudflare challenge not solved within 60s",
			wantProxyErr: true,
		},
		{
			name:         "page did not settle",
			httpStatus:   http.StatusOK,
			message:      "Cloudflare challenge re-triggered or page did not settle within 60s",
			wantProxyErr: true,
		},
		{
			name:         "playwright goto timeout",
			httpStatus:   http.StatusOK,
			message:      "TimeoutError: Page.goto: Timeout 45000ms exceeded.",
			wantProxyErr: true,
		},
		{
			name:           "redacts path token in message",
			httpStatus:     http.StatusOK,
			message:        "Error: Page.goto: net::ERR_TIMED_OUT at http://127.0.0.1:8190/t/SECRET_TOKEN_123/v1",
			wantProxyErr:   true,
			mustNotContain: "SECRET_TOKEN_123",
			mustContain:    "/t/******",
		},
		{
			name:         "401 unauthorized not proxy error",
			httpStatus:   http.StatusUnauthorized,
			message:      "unauthorized",
			wantProxyErr: false,
		},
		{
			name:         "403 policy deny not proxy error even with net keyword",
			httpStatus:   http.StatusForbidden,
			message:      "proxy_not_allowed net::ERR_PROXY_CONNECTION_FAILED",
			wantProxyErr: false,
		},
		{
			name:         "503 busy not proxy error even with deadline keyword",
			httpStatus:   http.StatusServiceUnavailable,
			message:      "context deadline exceeded",
			wantProxyErr: false,
		},
		{
			name:         "non-network error not proxy error",
			httpStatus:   http.StatusOK,
			message:      "unsupported cmd",
			wantProxyErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.httpStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":  "error",
					"message": tc.message,
				})
			}))
			defer srv.Close()

			c := NewFlareSolverrClient(srv.URL, 5*time.Second)
			session, _ := NewSession("https://www.dmit.io", nil, "")
			_, err := c.Do(context.Background(), session, &Request{URL: "https://www.dmit.io/cart.php"}, "http://192.168.31.100:7921")
			if err == nil {
				t.Fatal("expected error")
			}
			var proxyErr *FlareProxyError
			gotProxyErr := errors.As(err, &proxyErr)
			if gotProxyErr != tc.wantProxyErr {
				t.Fatalf("errors.As(FlareProxyError) = %v, want %v (err=%v)", gotProxyErr, tc.wantProxyErr, err)
			}
			if tc.mustNotContain != "" && containsString(err.Error(), tc.mustNotContain) {
				t.Fatalf("error leaked secret: %q", err.Error())
			}
			if tc.mustContain != "" && !containsString(err.Error(), tc.mustContain) {
				t.Fatalf("error missing expected substring %q: %q", tc.mustContain, err.Error())
			}
		})
	}
}
