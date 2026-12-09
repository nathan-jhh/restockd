package engine

// 出口策略（homelab fork）：-disable-direct 时，保存设置／站点就拦住会导致直连的配置，
// 运行时把「仅代理」传给出口客户端、求解服务和 FlareSolverr，通知里的海外通道（Telegram、Bark）走指定代理出口。

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/genguzzz/restockd/internal/egress"
)

// overseasNotifyTimeout 海外通知通道经代理发送的超时。
const overseasNotifyTimeout = 15 * time.Second

// proxyOnly 是否仅代理（禁用直连）。
func (e *Engine) proxyOnly() bool { return !e.egress.DirectAllowed() }

// validateEgressPolicy 仅代理时：默认出口不得含 direct、不得为空、至少一个启用的代理；
// 通知出口若填写必须是登记的代理；启用了 Telegram / Bark 就必须指定通知出口。
func (e *Engine) validateEgressPolicy(s Settings) error {
	enabled := map[string]bool{}
	for _, proxy := range s.Egress.Proxies {
		if proxy.Enabled && strings.TrimSpace(proxy.URL) != "" {
			enabled[proxy.ID] = true
		}
	}
	if s.NotifyEgress != "" && !enabled[s.NotifyEgress] {
		return invalidf("通知出口 %q 不是已启用的代理出口", s.NotifyEgress)
	}
	if !e.proxyOnly() {
		return nil
	}
	if slices.Contains(s.Egress.Default, egress.Direct) {
		return invalidf("已禁用直连（-disable-direct）：默认出口不能包含直连")
	}
	ready := false
	for _, id := range s.Egress.Default {
		ready = ready || enabled[id]
	}
	if !ready {
		return invalidf("已禁用直连（-disable-direct）：默认出口里至少要有一个已启用的代理出口")
	}
	if s.NotifyEgress == "" && ((s.Telegram.Enabled) || (s.Bark.Enabled)) {
		return invalidf("已禁用直连（-disable-direct）：启用 Telegram / Bark 时必须指定通知出口")
	}
	return nil
}

// validateSiteEgress 仅代理时站点出口列表不能含 direct。
func (e *Engine) validateSiteEgress(ids []string) error {
	if e.proxyOnly() && slices.Contains(ids, egress.Direct) {
		return invalidf("已禁用直连（-disable-direct）：站点出口不能包含直连")
	}
	return nil
}

// EgressReady 仅代理时默认出口里是否至少有一个启用的代理；允许直连时恒为 true。
func (e *Engine) EgressReady() bool {
	if !e.proxyOnly() {
		return true
	}
	s := e.Settings()
	for _, id := range s.Egress.Default {
		for _, proxy := range s.Egress.Proxies {
			if proxy.ID == id && proxy.Enabled && strings.TrimSpace(proxy.URL) != "" {
				return true
			}
		}
	}
	return false
}

// notifyClient 通知出口对应的 HTTP 客户端；未指定或找不到时返回 nil（Telegram / Bark 用默认直连客户端）。
func notifyClient(s Settings) *http.Client {
	if s.NotifyEgress == "" {
		return nil
	}
	for _, proxy := range s.Egress.Proxies {
		if proxy.ID != s.NotifyEgress || !proxy.Enabled {
			continue
		}
		parsed, err := url.Parse(strings.TrimSpace(proxy.URL))
		if err != nil || parsed.Host == "" {
			return nil
		}
		return &http.Client{Timeout: overseasNotifyTimeout, Transport: &http.Transport{Proxy: http.ProxyURL(parsed), IdleConnTimeout: 90 * time.Second}}
	}
	return nil
}
