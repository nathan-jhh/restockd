package solver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/genguzzz/restockd/internal/egress"

	"github.com/genguzzz/restockd/internal/fetch"
)

// ExternalSolver 调用用户自配的 HTTP 求解服务。约定：
//
//	POST <endpoint>  Authorization: Bearer <token>
//	请求 {"kind":"turnstile","site_key":"...","page_url":"...","action":"..."}，隐形 reCAPTCHA v2 另带 "invisible":true；
//	图片验证码 {"kind":"image","image":"<base64>","page_url":"..."}，响应的 token 即识别出的字符；
//	站点走代理出口时另带 "proxy":"socks5://host:port"，求解服务应经该代理生成 token
//	响应 {"token":"...","cookies":"a=1; b=2","user_agent":"..."}，失败时 {"error":"..."}
//
// 用户可以把它接到自己的服务上（自建浏览器农场、第三方打码平台的转换层等），本程序不内置任何打码实现。
type ExternalSolver struct {
	Endpoint string
	Token    string
	Kinds    []Kind
	Client   *http.Client
	// RequireProxy 仅代理策略（homelab fork）：需要联网的验证码（非图片）没有出口代理时不发给求解服务，
	// 否则求解服务的浏览器会直连。
	RequireProxy bool
	// RetryDelay 求解服务报失败后、再试一次前的等待；0 用默认值。
	RetryDelay time.Duration
}

// 求解服务报失败（Cloudflare 的通用错误码、超时没出 token 等）多半是偶发，换一个新浏览器再试常能通过，
// 所以先自动重试再转人工。总时长要给后面的人工等待留余地（锁单总超时 8 分钟，人工默认 5 分钟）。
const (
	externalMaxAttempts = 3
	externalRetryBudget = 100 * time.Second // 超过这么久就不再开始新的一次
	externalRetryDelay  = 2 * time.Second
)

// errSolveFailed 求解服务正常响应，但这次没解出来：只有这种错误值得重试。
var errSolveFailed = errors.New("solve failed")

// ErrProxyRequired 仅代理策略下，需要联网的验证码没有带出口代理。
var ErrProxyRequired = errors.New("external solver: proxy required (direct egress disabled)")

// Name 实现 Solver。
func (s *ExternalSolver) Name() string { return "external" }

// Supports 未配置 Kinds 时视为支持全部类型。
func (s *ExternalSolver) Supports(kind Kind) bool {
	return s.Endpoint != "" && (len(s.Kinds) == 0 || slices.Contains(s.Kinds, kind))
}

type externalResponse struct {
	Token     string `json:"token"`
	Cookies   string `json:"cookies"`
	UserAgent string `json:"user_agent"`
	Error     string `json:"error"`
}

// Solve 实现 Solver：联网验证码没解出来时自动重试；图片验证码重试同一张图结果不变，由 provider 换图。
func (s *ExternalSolver) Solve(ctx context.Context, challenge Challenge) (Solution, error) {
	started := time.Now()
	delay := s.RetryDelay
	if delay <= 0 {
		delay = externalRetryDelay
	}
	for attempt := 1; ; attempt++ {
		solution, err := s.solveOnce(ctx, challenge)
		if err == nil || challenge.Kind == KindImage || !errors.Is(err, errSolveFailed) {
			return solution, err
		}
		if attempt == externalMaxAttempts || time.Since(started) > externalRetryBudget {
			return Solution{}, fmt.Errorf("tried %d times: %w", attempt, err)
		}
		slog.Warn("captcha solve failed, retrying", "site", challenge.SiteID, "kind", challenge.Kind, "purpose", challenge.Purpose, "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return Solution{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (s *ExternalSolver) solveOnce(ctx context.Context, challenge Challenge) (Solution, error) {
	if s.RequireProxy && strings.TrimSpace(challenge.Proxy) == "" && challenge.Kind != KindImage {
		egress.CountProxyMissing()
		return Solution{}, fmt.Errorf("%s on %s: %w", challenge.Kind, challenge.PageURL, ErrProxyRequired)
	}
	payload := map[string]any{"kind": string(challenge.Kind), "site_key": challenge.SiteKey, "page_url": challenge.PageURL, "action": challenge.Action}
	if challenge.Invisible {
		payload["invisible"] = true
	}
	if challenge.Click != "" {
		payload["click"] = challenge.Click
	}
	if challenge.Proxy != "" {
		payload["proxy"] = challenge.Proxy
	}
	if len(challenge.Image) > 0 {
		payload["image"] = base64.StdEncoding.EncodeToString(challenge.Image)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return Solution{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return Solution{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 180 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return Solution{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Solution{}, err
	}
	var parsed externalResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return Solution{}, fmt.Errorf("decode: %w (http %d)", err, resp.StatusCode)
	}
	if parsed.Error != "" && resp.StatusCode == http.StatusOK {
		return Solution{}, fmt.Errorf("%w: %s", errSolveFailed, parsed.Error)
	}
	if parsed.Error != "" || resp.StatusCode >= 400 {
		return Solution{}, fmt.Errorf("http %d: %s", resp.StatusCode, parsed.Error)
	}
	solution := Solution{Token: parsed.Token, UserAgent: parsed.UserAgent, SolvedBy: s.Name()}
	if parsed.Cookies != "" {
		cookies, err := fetch.ParseCookies(parsed.Cookies)
		if err != nil {
			return Solution{}, fmt.Errorf("cookies: %w", err)
		}
		solution.Cookies = cookies
	}
	if solution.Token == "" && len(solution.Cookies) == 0 {
		return Solution{}, fmt.Errorf("empty solution")
	}
	return solution, nil
}
