package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genguzzz/restockd/internal/engine"
	"github.com/genguzzz/restockd/internal/store"
)

func TestPasswordChangeInvalidatesOldSession(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng, err := engine.New(engine.Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()

	srv1, err := New(ctx, Options{Engine: eng, Store: st, Password: "old-password"})
	if err != nil {
		t.Fatal(err)
	}
	ts1 := httptest.NewServer(srv1)
	defer ts1.Close()

	resp, err := ts1.Client().Post(ts1.URL+"/api/login", "application/json", strings.NewReader(`{"password":"old-password"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %v %v", resp, err)
	}
	cookie := resp.Cookies()[0]
	resp.Body.Close()

	srv2, err := New(ctx, Options{Engine: eng, Store: st, Password: "new-password"})
	if err != nil {
		t.Fatal(err)
	}
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()

	req, _ := http.NewRequest(http.MethodGet, ts2.URL+"/api/me", nil)
	req.AddCookie(cookie)
	resp2, err := ts2.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old cookie must be rejected after password change, got %d", resp2.StatusCode)
	}
}

func TestCrossOriginWriteRejected(t *testing.T) {
	server := newTestServer(t)
	server.login()

	req, _ := http.NewRequest(http.MethodPost, server.http.URL+"/api/settings/test-notify", nil)
	req.AddCookie(server.cookie)
	req.Header.Set("Origin", "https://evil.example.com")
	resp, err := server.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", resp.StatusCode)
	}

	reqSame, _ := http.NewRequest(http.MethodPost, server.http.URL+"/api/settings/test-notify", nil)
	reqSame.AddCookie(server.cookie)
	reqSame.Header.Set("Origin", server.http.URL)
	respSame, err := server.client.Do(reqSame)
	if err != nil {
		t.Fatal(err)
	}
	respSame.Body.Close()
	if respSame.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for same-origin POST, got %d", respSame.StatusCode)
	}
}

func TestHealthzPlainAndJSON(t *testing.T) {
	server := newTestServer(t)
	resp, err := server.client.Get(server.http.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("plain healthz failed: %v %v", resp, err)
	}
	resp.Body.Close()

	resp2, body, _ := server.do(http.MethodGet, "/healthz?format=json", "")
	if resp2.StatusCode != http.StatusOK || body["ok"] != true {
		t.Fatalf("json healthz failed: %d %v", resp2.StatusCode, body)
	}
}
