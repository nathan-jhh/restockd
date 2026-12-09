package egress

// 出口策略（homelab fork）：「空代理地址＝直连」这条约定只在「允许直连」时成立。
// 仅代理（-disable-direct）时，任何拿不到代理出口的出网都报错，而不是悄悄直连：
//   - Client.ProxyRoute：给验证码求解服务等外部浏览器挑出口，全部冷却时返回限流错误，不返回空串；
//   - Client.RequireProxy：交给浏览器（FlareSolverr）前再查一次，代理地址为空就拒绝；
//   - 守卫计数（GuardStats）供 /healthz 观察。

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/genguzzz/restockd/internal/fetch"
)

// ErrProxyRequired 仅代理策略下，要发出的请求没有代理出口。
var ErrProxyRequired = errors.New("proxy egress required: direct egress is disabled")

// ErrAllCooling 站点的出口全部处于冷却。
var ErrAllCooling = errors.New("all egress routes cooling down")

var (
	guardDirectRefused atomic.Int64 // 站点出口列表里的 direct 被跳过 / 拒绝
	guardAllCooling    atomic.Int64 // 求解前挑出口时全部冷却
	guardProxyMissing  atomic.Int64 // 交给浏览器 / 求解服务前发现没有代理地址
)

// GuardStats 守卫拦截计数（进程启动以来）。
type GuardStats struct {
	DirectRefused int64 `json:"direct_refused"`
	AllCooling    int64 `json:"all_cooling"`
	ProxyMissing  int64 `json:"proxy_missing"`
}

// Guards 当前守卫计数。
func Guards() GuardStats {
	return GuardStats{DirectRefused: guardDirectRefused.Load(), AllCooling: guardAllCooling.Load(), ProxyMissing: guardProxyMissing.Load()}
}

// CountProxyMissing 供其它包（求解服务、FlareSolverr 客户端）在最后一跳拦截时计数。
func CountProxyMissing() { guardProxyMissing.Add(1) }

// ProxyRoute 对 rawURL 接下来会用的出口：第一个未冷却的出口的代理地址（直连出口为空串）。
// 全部冷却时返回包装了 *fetch.RateLimitError 的 ErrAllCooling（调用方按限流稍后重试，与 Do 一致：
// 全部冷却时连请求都不发，求出来的 token 也交不出去）；仅代理时挑到直连出口返回 ErrProxyRequired。
func (c *Client) ProxyRoute(rawURL string) (string, error) {
	if len(c.Routes) == 0 {
		return "", ErrNoEgress
	}
	var soonest time.Duration
	for _, route := range c.Routes {
		wait := c.Health.Cooling(c.SiteID, route.ID, rawURL)
		if wait <= 0 {
			if c.RequireProxy && strings.TrimSpace(route.Proxy) == "" {
				guardProxyMissing.Add(1)
				c.logWarn("egress guard: direct route refused", "route", route.ID, "url", rawURL)
				return "", fmt.Errorf("site %s route %s: %w", c.SiteID, route.ID, ErrProxyRequired)
			}
			return route.Proxy, nil
		}
		if soonest == 0 || wait < soonest {
			soonest = wait
		}
	}
	guardAllCooling.Add(1)
	c.logWarn("egress guard: all routes cooling, not solving", "site", c.SiteID, "url", rawURL, "retry_after", soonest)
	return "", fmt.Errorf("site %s: %w: %w", c.SiteID, ErrAllCooling, &fetch.RateLimitError{RetryAfter: soonest})
}

func (c *Client) logWarn(msg string, args ...any) {
	if c.Log != nil {
		c.Log.Warn(msg, args...)
	}
}
