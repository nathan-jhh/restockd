package solver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 求解服务报失败时自动重试；鉴权等请求错误与图片验证码不重试。
func TestExternalSolverRetries(t *testing.T) {
	cases := []struct {
		name     string
		kind     Kind
		failures int
		status   int
		hits     int
		wantErr  string
	}{
		{"第二次通过", KindTurnstile, 1, http.StatusOK, 2, ""},
		{"三次都失败", KindTurnstile, 9, http.StatusOK, 3, "tried 3 times: solve failed: turnstile error code 300010"},
		{"请求错误不重试", KindTurnstile, 9, http.StatusUnauthorized, 1, "http 401"},
		{"图片不重试", KindImage, 9, http.StatusOK, 1, "solve failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits++
				if hits <= c.failures {
					w.WriteHeader(c.status)
					_, _ = fmt.Fprint(w, `{"error":"turnstile error code 300010"}`)
					return
				}
				_, _ = fmt.Fprint(w, `{"token":"T"}`)
			}))
			defer srv.Close()
			s := &ExternalSolver{Endpoint: srv.URL, RetryDelay: time.Millisecond}
			solution, err := s.Solve(context.Background(), Challenge{Kind: c.kind, SiteKey: "k", Image: []byte{1}})
			if hits != c.hits {
				t.Fatalf("hits=%d want %d", hits, c.hits)
			}
			if c.wantErr == "" {
				if err != nil || solution.Token != "T" {
					t.Fatalf("got %+v %v", solution, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err=%v want %q", err, c.wantErr)
			}
		})
	}
}

func TestExternalSolverRetryStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = fmt.Fprint(w, `{"error":"x"}`)
		time.AfterFunc(20*time.Millisecond, cancel)
	}))
	defer srv.Close()
	s := &ExternalSolver{Endpoint: srv.URL, RetryDelay: time.Minute}
	if _, err := s.Solve(ctx, Challenge{Kind: KindTurnstile}); err == nil || hits != 1 {
		t.Fatalf("err=%v hits=%d", err, hits)
	}
}
