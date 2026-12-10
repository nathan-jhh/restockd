package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/genguzzz/restockd/internal/updater"
)

// 禁用直连时更新检查不得发出任何请求（homelab fork 约束）。
func TestUpdateCheckBlockedWhenDirectDisabled(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()
	source := updater.Source{API: srv.URL, Client: &http.Client{Transport: errTransport{errUpdateCheckDisabled}}}
	checker := &updater.Checker{Source: source, Current: "v0.0.1"}
	info := checker.Check(context.Background())
	if hits.Load() != 0 {
		t.Fatalf("update check reached the network: %d requests", hits.Load())
	}
	if info.Error == "" || info.Available {
		t.Fatalf("want blocked error, got %+v", info)
	}
	if _, err := source.Releases(context.Background()); !errors.Is(err, errUpdateCheckDisabled) {
		t.Fatalf("want errUpdateCheckDisabled, got %v", err)
	}
}
