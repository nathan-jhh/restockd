package egress

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/fetch"
)

type policyBrowser struct{ calls int }

func (b *policyBrowser) Do(context.Context, *fetch.Session, *fetch.Request, string) (*fetch.Response, error) {
	b.calls++
	return &fetch.Response{StatusCode: http.StatusOK}, nil
}

// 正常：返回第一个未冷却出口的代理；第一个冷却时换下一个节点出口。
func TestProxyRoutePicksFirstUncooled(t *testing.T) {
	health := NewHealth()
	c := &Client{SiteID: "s", Health: health, RequireProxy: true, Routes: []Route{
		{ID: "n01", Proxy: "http://u:p@r3s:7920"}, {ID: "n02", Proxy: "http://u:p@r3s:7921"},
	}}
	if p, err := c.ProxyRoute("https://shop.test/cart"); err != nil || p != "http://u:p@r3s:7920" {
		t.Fatalf("want n01, got %q %v", p, err)
	}
	health.cool(limitKey("s", "n01", "https://shop.test/cart"), time.Hour)
	if p, err := c.ProxyRoute("https://shop.test/cart"); err != nil || p != "http://u:p@r3s:7921" {
		t.Fatalf("want n02 after n01 cooled, got %q %v", p, err)
	}
}

// 全部冷却：报 ErrAllCooling（带限流等待时间），绝不返回空串当直连。
func TestProxyRouteAllCoolingIsError(t *testing.T) {
	health := NewHealth()
	c := &Client{SiteID: "s", Health: health, Routes: []Route{{ID: "n01", Proxy: "http://u:p@r3s:7920"}, {ID: "n02", Proxy: "http://u:p@r3s:7921"}}}
	health.cool(coolKey{route: "n01"}, time.Minute)
	health.cool(coolKey{route: "n02"}, 2*time.Minute)
	before := Guards().AllCooling
	p, err := c.ProxyRoute("https://shop.test/cart")
	var rl *fetch.RateLimitError
	if p != "" || !errors.Is(err, ErrAllCooling) || !errors.As(err, &rl) || rl.RetryAfter <= 0 || rl.RetryAfter > time.Minute {
		t.Fatalf("want ErrAllCooling with retry<=1m, got %q %v", p, err)
	}
	if Guards().AllCooling != before+1 {
		t.Fatal("all-cooling guard not counted")
	}
	// 兼容接口 ProxyFor 也只给空串，但调用方已改用 ProxyRoute
	if c.ProxyFor("https://shop.test/cart") != "" {
		t.Fatal("ProxyFor")
	}
}

// 仅代理时挑到直连出口（不应出现，防御）：报 ErrProxyRequired。
func TestProxyRouteRefusesDirectWhenProxyOnly(t *testing.T) {
	c := &Client{SiteID: "s", Health: NewHealth(), RequireProxy: true, Routes: []Route{{ID: Direct, Direct: true}}}
	if _, err := c.ProxyRoute("https://shop.test/"); !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("want ErrProxyRequired, got %v", err)
	}
	c.RequireProxy = false
	if p, err := c.ProxyRoute("https://shop.test/"); err != nil || p != "" {
		t.Fatalf("allow-direct keeps upstream behaviour, got %q %v", p, err)
	}
}

// 浏览器回落：仅代理时出口没有代理地址就拒绝，浏览器一次都不调用。
func TestBrowserFallbackRequiresProxy(t *testing.T) {
	challenge := &homelabStubClient{fn: func(context.Context, *fetch.Session, *fetch.Request) (*fetch.Response, error) {
		return nil, &fetch.ChallengeError{}
	}}
	browser := &policyBrowser{}
	c := &Client{SiteID: "s", Health: NewHealth(), Browser: browser, RequireProxy: true, Routes: []Route{{ID: Direct, Direct: true, Client: challenge}}}
	session, _ := fetch.NewSession("https://shop.test", nil, "")
	if _, err := c.Do(context.Background(), session, &fetch.Request{URL: "https://shop.test/"}); !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("want ErrProxyRequired, got %v", err)
	}
	if browser.calls != 0 {
		t.Fatalf("browser must not be called, got %d", browser.calls)
	}
	c.Routes = []Route{{ID: "n01", Proxy: "http://u:p@r3s:7920", Client: challenge}}
	if _, err := c.Do(context.Background(), session, &fetch.Request{URL: "https://shop.test/"}); err != nil || browser.calls != 1 {
		t.Fatalf("with proxy the browser fallback runs: %v calls=%d", err, browser.calls)
	}
}

// directRoute 明确标记 Direct。
func TestDirectRouteFlag(t *testing.T) {
	reg := NewRegistry(&homelabStubClient{}, time.Second, NewHealth())
	routes, err := reg.Routes("s", nil)
	if err != nil || len(routes) != 1 || !routes[0].Direct || routes[0].Proxy != "" {
		t.Fatalf("direct route flag: %+v %v", routes, err)
	}
}
