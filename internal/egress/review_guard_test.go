package egress

// homelab fork：2026-12-09 代码审查修复的回归测试。

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/genguzzz/restockd/internal/fetch"
)

type countingClient struct{ calls int }

func (c *countingClient) Do(context.Context, *fetch.Session, *fetch.Request) (*fetch.Response, error) {
	c.calls++
	return &fetch.Response{StatusCode: http.StatusOK}, nil
}

// 仅代理时，无代理的出口连主请求都不能发出（不只是浏览器回落）。
func TestRequireProxyRefusesMainRequestWithoutProxy(t *testing.T) {
	direct := &countingClient{}
	client := &Client{SiteID: "s", Routes: []Route{{ID: "x", Client: direct, Direct: true}}, Health: NewHealth(), RequireProxy: true}
	_, err := client.Do(context.Background(), nil, &fetch.Request{URL: "https://example.test/"})
	if !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("err = %v, want ErrProxyRequired", err)
	}
	if direct.calls != 0 {
		t.Fatalf("direct client called %d times, want 0", direct.calls)
	}
	blank := &countingClient{}
	client.Routes = []Route{{ID: "y", Client: blank, Proxy: "  "}}
	if _, err := client.Do(context.Background(), nil, &fetch.Request{URL: "https://example.test/"}); !errors.Is(err, ErrProxyRequired) || blank.calls != 0 {
		t.Fatalf("blank proxy: err=%v calls=%d", err, blank.calls)
	}
}

// 没有出口时 ProxyRoute 报 ErrNoEgress（与 Do 一致），不算作全部冷却。
func TestProxyRouteNoRoutes(t *testing.T) {
	client := &Client{SiteID: "s", Health: NewHealth(), RequireProxy: true}
	if _, err := client.ProxyRoute("https://example.test/"); !errors.Is(err, ErrNoEgress) || errors.Is(err, ErrAllCooling) {
		t.Fatalf("err = %v, want ErrNoEgress", err)
	}
}
