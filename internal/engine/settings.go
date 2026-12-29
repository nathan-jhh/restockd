package engine

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/egress"
	"github.com/genguzzz/restockd/internal/notify"
)

// SettingsKey 设置在 settings 表中的键。
const SettingsKey = "app"

// SecretMask 密钥字段对外展示的占位符；写回时原样传回表示不修改。
const SecretMask = "******"

const (
	defaultIdleInterval   = time.Hour
	defaultOrderMarkTTL   = 12 * time.Hour
	defaultViewerInterval = 5 * time.Minute
	defaultManualTimeout  = 5 * time.Minute
)

// Settings 全局设置。
type Settings struct {
	Telegram     notify.TelegramConfig `json:"telegram"`
	Email        notify.EmailConfig    `json:"email"`
	Bark         notify.BarkConfig     `json:"bark"`
	Feishu       notify.FeishuConfig   `json:"feishu"`
	Solver       SolverSettings        `json:"solver"`
	Polling      PollingSettings       `json:"polling"`
	Egress       egress.Settings       `json:"egress"`
	Orders       OrderSettings         `json:"orders"`
	NotifyEvents []string              `json:"notify_events"`
	// NotifyEgress Telegram / Bark 发送用的代理出口 ID（homelab fork）；空为直连。飞书、邮件始终直连（国内服务）。
	NotifyEgress string `json:"notify_egress,omitempty"`
	// DirectDisabled 只读：服务是否以 -disable-direct 运行（GET 时由 API 填写，保存时忽略）。
	DirectDisabled bool `json:"direct_disabled,omitempty"`
}

// SolverSettings 验证码求解设置。
type SolverSettings struct {
	FlareSolverrURL  string `json:"flaresolverr_url"`
	ExternalURL      string `json:"external_url"`
	ExternalToken    string `json:"external_token"`
	ManualTimeoutSec int    `json:"manual_timeout_sec"`
}

// overlay 用 o 的非空字段覆盖 s。
func (s SolverSettings) overlay(o SolverSettings) SolverSettings {
	if o.FlareSolverrURL != "" {
		s.FlareSolverrURL = o.FlareSolverrURL
	}
	if o.ExternalURL != "" {
		s.ExternalURL = o.ExternalURL
	}
	if o.ExternalToken != "" {
		s.ExternalToken = o.ExternalToken
	}
	if o.ManualTimeoutSec > 0 {
		s.ManualTimeoutSec = o.ManualTimeoutSec
	}
	return s
}

func (s SolverSettings) manualTimeout() time.Duration {
	if s.ManualTimeoutSec > 0 {
		return time.Duration(s.ManualTimeoutSec) * time.Second
	}
	return defaultManualTimeout
}

// PollingSettings 无关注站点的降频策略；0 表示使用默认值。
type PollingSettings struct {
	IdleIntervalSec   int `json:"idle_interval_sec"`
	ViewerIntervalSec int `json:"viewer_interval_sec"`
}

func (p PollingSettings) idle() time.Duration {
	if p.IdleIntervalSec > 0 {
		return time.Duration(p.IdleIntervalSec) * time.Second
	}
	return defaultIdleInterval
}

func (p PollingSettings) viewer() time.Duration {
	if p.ViewerIntervalSec > 0 {
		return time.Duration(p.ViewerIntervalSec) * time.Second
	}
	return defaultViewerInterval
}

// OrderSettings 下单相关；0 表示使用默认值。
type OrderSettings struct {
	// MarkHours 商品上「已锁单 / 已试下单 / 上次失败」标记的有效期，同时是手动真实下单的防重复窗口。
	MarkHours int `json:"mark_hours"`
}

// MarkTTL 下单标记有效期（默认 12 小时）。
func (o OrderSettings) MarkTTL() time.Duration {
	if o.MarkHours > 0 {
		return time.Duration(o.MarkHours) * time.Hour
	}
	return defaultOrderMarkTTL
}

// DefaultSettings 初始设置。
func DefaultSettings() Settings {
	return Settings{
		Email:        notify.EmailConfig{Port: 587, StartTLS: true},
		Solver:       SolverSettings{FlareSolverrURL: "http://127.0.0.1:8191", ManualTimeoutSec: int(defaultManualTimeout / time.Second)},
		Polling:      PollingSettings{IdleIntervalSec: int(defaultIdleInterval / time.Second), ViewerIntervalSec: int(defaultViewerInterval / time.Second)},
		Orders:       OrderSettings{MarkHours: int(defaultOrderMarkTTL / time.Hour)},
		NotifyEvents: []string{string(domain.EventRestock), string(domain.EventOrder), string(domain.EventChallenge), string(domain.EventAccount)},
	}
}

// Redacted 对外展示的副本：密钥打码，列表字段不为 null。
func (s Settings) Redacted() Settings {
	s.Telegram.BotToken = mask(s.Telegram.BotToken)
	s.Email.Password = mask(s.Email.Password)
	s.Bark.DeviceURLs = mask(s.Bark.DeviceURLs)
	s.Feishu.WebhookURL = mask(s.Feishu.WebhookURL)
	s.Feishu.Secret = mask(s.Feishu.Secret)
	s.Solver.FlareSolverrURL = redactPathTokenURL(s.Solver.FlareSolverrURL)
	s.Solver.ExternalToken = mask(s.Solver.ExternalToken)
	proxies := make([]egress.Proxy, len(s.Egress.Proxies))
	for i, proxy := range s.Egress.Proxies {
		proxy.URL = redactProxyURL(proxy.URL)
		proxies[i] = proxy
	}
	s.Egress.Proxies = proxies
	s.Egress.Default = append([]string{}, s.Egress.Default...)
	s.NotifyEvents = append([]string{}, s.NotifyEvents...)
	return s
}

// withSecretsFrom 把传回的打码字段还原为 current 中的原值（代理地址只还原密码）。
func (s Settings) withSecretsFrom(current Settings) Settings {
	s.Telegram.BotToken = keep(s.Telegram.BotToken, current.Telegram.BotToken)
	s.Email.Password = keep(s.Email.Password, current.Email.Password)
	s.Bark.DeviceURLs = keep(s.Bark.DeviceURLs, current.Bark.DeviceURLs)
	s.Feishu.WebhookURL = keep(s.Feishu.WebhookURL, current.Feishu.WebhookURL)
	s.Feishu.Secret = keep(s.Feishu.Secret, current.Feishu.Secret)
	s.Solver.FlareSolverrURL = mergePathTokenURL(s.Solver.FlareSolverrURL, current.Solver.FlareSolverrURL)
	s.Solver.ExternalToken = keep(s.Solver.ExternalToken, current.Solver.ExternalToken)
	stored := map[string]string{}
	for _, proxy := range current.Egress.Proxies {
		stored[proxy.ID] = proxy.URL
	}
	proxies := make([]egress.Proxy, len(s.Egress.Proxies))
	for i, proxy := range s.Egress.Proxies {
		proxy.URL = mergeProxyURL(proxy.URL, stored[proxy.ID])
		proxies[i] = proxy
	}
	s.Egress.Proxies = proxies
	return s
}

// Validate 代理 ID 必填、唯一且不能是内置的 direct。
func (s Settings) Validate() error {
	seen := map[string]bool{}
	for _, proxy := range s.Egress.Proxies {
		id := strings.TrimSpace(proxy.ID)
		if id == "" || id == egress.Direct {
			return invalidf("proxy id is required and must not be %q", egress.Direct)
		}
		if seen[id] {
			return invalidf("duplicate proxy id %q", id)
		}
		seen[id] = true
		if raw := strings.TrimSpace(proxy.URL); raw != "" {
			// 地址格式（homelab fork）：报错只带出口 ID，不回显可能含口令的地址。
			if raw != proxy.URL {
				return invalidf("proxy %q: url must not have leading or trailing spaces", id)
			}
			parsed, err := url.Parse(raw)
			if err != nil || parsed.Host == "" || parsed.Port() == "" || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, parsed.Scheme) {
				return invalidf("proxy %q: url must be http(s)://, socks5:// or socks5h://host:port", id)
			}
		}
	}
	return nil
}

func mask(value string) string {
	if value == "" {
		return ""
	}
	return SecretMask
}

func keep(incoming, current string) string {
	if incoming == SecretMask {
		return current
	}
	return incoming
}

// redactProxyURL 隐去代理地址里的密码：socks5://user:******@host:port。
func redactProxyURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User == nil {
		return raw
	}
	if _, has := parsed.User.Password(); !has {
		return raw
	}
	// 按解析结果重组（homelab fork）：原写法按 User.String() 做字符串替换，口令含小写百分号编码时匹配不上会原样回显。
	// 星号不能交给 url 编码（会变成 %2A，mergeProxyURL 认不出打码值），所以去掉 userinfo 后手工拼回。
	user := url.User(parsed.User.Username()).String()
	parsed.User = nil
	prefix := parsed.Scheme + "://"
	rest, ok := strings.CutPrefix(parsed.String(), prefix)
	if !ok {
		return SecretMask
	}
	return prefix + user + ":" + SecretMask + "@" + rest
}

// mergeProxyURL 传回的地址密码为打码值时换回 stored 中的密码，其余部分（主机、端口、用户名）以传回的为准。
func mergeProxyURL(incoming, stored string) string {
	parsed, err := url.Parse(incoming)
	if err != nil || parsed.User == nil {
		return incoming
	}
	if password, has := parsed.User.Password(); !has || password != SecretMask {
		return incoming
	}
	parsed.User = url.User(parsed.User.Username())
	if old, err := url.Parse(stored); err == nil && old.User != nil {
		if password, has := old.User.Password(); has {
			parsed.User = url.UserPassword(parsed.User.Username(), password)
		}
	}
	return parsed.String()
}

// redactPathTokenURL 隐去类似 http://127.0.0.1:8190/t/<token> 里的路径令牌。
func redactPathTokenURL(raw string) string {
	idx := strings.Index(raw, "/t/")
	if idx < 0 {
		return raw
	}
	rest := raw[idx+3:]
	if rest == "" {
		return raw
	}
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		if slash == 0 {
			return raw
		}
		return raw[:idx+3] + SecretMask + rest[slash:]
	}
	return raw[:idx+3] + SecretMask
}

// mergePathTokenURL 回写带 /t/****** 打码地址时还原 stored 中的路径令牌。
func mergePathTokenURL(incoming, stored string) string {
	const marker = "/t/" + SecretMask
	idx := strings.Index(incoming, marker)
	if idx < 0 {
		return incoming
	}
	after := incoming[idx+len(marker):]
	if after != "" && !strings.HasPrefix(after, "/") {
		return incoming
	}
	sIdx := strings.Index(stored, "/t/")
	if sIdx < 0 {
		return incoming
	}
	sRest := stored[sIdx+3:]
	var storedTok string
	if slash := strings.IndexByte(sRest, '/'); slash >= 0 {
		storedTok = sRest[:slash]
	} else {
		storedTok = sRest
	}
	if storedTok == "" || storedTok == SecretMask {
		return incoming
	}
	return incoming[:idx+3] + storedTok + after
}

// Settings 当前设置副本（含密钥，对外请用 Redacted）。
func (e *Engine) Settings() Settings {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.settings
}

// SaveSettings 还原打码密钥、校验、持久化并应用；删除的代理同时从各站点出口列表中移除。
func (e *Engine) SaveSettings(ctx context.Context, incoming Settings) error {
	e.settingsMu.Lock()
	defer e.settingsMu.Unlock()
	settings := incoming.withSecretsFrom(e.Settings())
	settings.DirectDisabled = false
	if err := settings.Validate(); err != nil {
		return err
	}
	if err := e.validateEgressPolicy(settings); err != nil {
		return err
	}
	if err := e.store.PutSetting(ctx, SettingsKey, settings); err != nil {
		return err
	}
	e.ApplySettings(settings)
	return e.pruneSiteEgress(ctx, settings.Egress)
}

// pruneSiteEgress 去掉站点出口列表里已不存在的出口 ID（否则站点会一直报 ErrNoEgress）。
func (e *Engine) pruneSiteEgress(ctx context.Context, settings egress.Settings) error {
	known := map[string]bool{egress.Direct: true}
	for _, proxy := range settings.Proxies {
		known[proxy.ID] = true
	}
	e.docMu.Lock()
	defer e.docMu.Unlock()
	sites, err := e.store.ListSites(ctx)
	if err != nil {
		return err
	}
	for _, site := range sites {
		pruned := slices.DeleteFunc(slices.Clone(site.Egress), func(id string) bool { return !known[id] })
		if len(pruned) == len(site.Egress) {
			continue
		}
		site.Egress = pruned
		if err := e.store.SaveSite(ctx, site); err != nil {
			return err
		}
		e.bus.Publish("site", site)
	}
	return nil
}
