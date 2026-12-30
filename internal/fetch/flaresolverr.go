package fetch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// FlareSolverrClient 通过 FlareSolverr（真实浏览器）发请求，用于 Cloudflare 托管质询站点。
//
// 每次请求把会话 Cookie 带给浏览器，并把浏览器拿到的 Cookie（含 cf_clearance）与 UA 写回会话，
// 之后普通 HTTP 客户端即可复用 cf_clearance。cf_clearance 绑定出口 IP，因此浏览器必须走与原请求
// 相同的代理（见 egress.Client.Browser）。
type FlareSolverrClient struct {
	endpoint   string
	httpClient *http.Client
	maxTimeout time.Duration
	// sem 并发闸门（默认 1）：防止多站点同时唤醒拉起多个 Chromium 实例导致低内存主机 OOM。
	sem chan struct{}
	// RequireProxy 仅代理策略（homelab fork）：proxyURL 为空时拒绝，不让 FlareSolverr 的浏览器直连。
	RequireProxy bool
	// OnProxyMissing 拦截时回调（engine 用来计数），可为 nil。
	OnProxyMissing func()
}

// ErrFlareProxyRequired 仅代理策略下，交给 FlareSolverr 的请求没有代理地址。
var ErrFlareProxyRequired = errors.New("flaresolverr: proxy required (direct egress disabled)")

// FlareProxyError 浏览器过质询时，经由当前代理访问目标站点发生网络/代理断连或过盾超时。
// 这类错误通常是当前出口节点自身丢包、断流或被该出口路由阻断所致，与 FlareSolverr 服务本身无关，
// 出口层可据此对幂等请求切换至下一个出口并短暂冷却故障出口。
type FlareProxyError struct {
	Message string
}

func (e *FlareProxyError) Error() string {
	return "flaresolverr: " + e.Message
}

// NewFlareSolverrClient endpoint 形如 http://127.0.0.1:8191；默认串行（maxConcurrent=1）。
func NewFlareSolverrClient(endpoint string, maxTimeout time.Duration) *FlareSolverrClient {
	return NewFlareSolverrClientWithLimit(endpoint, maxTimeout, 1)
}

// NewFlareSolverrClientWithLimit 指定最大并发浏览器请求数（<=0 时按 1 处理）。
func NewFlareSolverrClientWithLimit(endpoint string, maxTimeout time.Duration, maxConcurrent int) *FlareSolverrClient {
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	return &FlareSolverrClient{
		endpoint:   strings.TrimRight(endpoint, "/") + "/v1",
		httpClient: &http.Client{Timeout: maxTimeout + 15*time.Second},
		maxTimeout: maxTimeout,
		sem:        make(chan struct{}, maxConcurrent),
	}
}

type flareCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain,omitempty"`
	Path     string  `json:"path,omitempty"`
	Expires  float64 `json:"expires,omitempty"`
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
}

type flareRequest struct {
	Cmd        string        `json:"cmd"`
	URL        string        `json:"url"`
	MaxTimeout int64         `json:"maxTimeout"`
	Cookies    []flareCookie `json:"cookies,omitempty"`
	PostData   string        `json:"postData,omitempty"`
	Proxy      *flareProxy   `json:"proxy,omitempty"`
}

// flareProxy 浏览器不接受 URL 里的账号密码，需拆成单独字段。
type flareProxy struct {
	URL      string `json:"url"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

func toFlareProxy(proxyURL string) (*flareProxy, error) {
	if proxyURL == "" {
		return nil, nil
	}
	parsed, err := url.Parse(proxyURL)
	if err != nil {
		return nil, errInvalidProxyURL // 不带原始地址（可能含口令）
	}
	proxy := &flareProxy{}
	if parsed.User != nil {
		proxy.Username = parsed.User.Username()
		proxy.Password, _ = parsed.User.Password()
		parsed.User = nil
	}
	proxy.URL = parsed.String()
	return proxy, nil
}

type flareResponse struct {
	Status   string `json:"status"`
	Message  string `json:"message"`
	Solution struct {
		URL       string            `json:"url"`
		Status    int               `json:"status"`
		Headers   map[string]string `json:"headers"`
		Response  string            `json:"response"`
		Cookies   []flareCookie     `json:"cookies"`
		UserAgent string            `json:"userAgent"`
	} `json:"solution"`
}

// Do 经 proxyURL（空为直连）用浏览器发请求。浏览器只能发 GET 与表单 POST，且不带自定义请求头：
// JSON 请求返回错误，调用方应先用 GET 过质询、再用普通客户端重发（见 egress.Client）。
// 连不上 FlareSolverr 等错误不包装原始网络错误，避免被出口层误判为出口故障。
func (c *FlareSolverrClient) Do(ctx context.Context, session *Session, req *Request, proxyURL string) (*Response, error) {
	if c.RequireProxy && strings.TrimSpace(proxyURL) == "" {
		if c.OnProxyMissing != nil {
			c.OnProxyMissing()
		}
		return nil, fmt.Errorf("%s: %w", req.URL, ErrFlareProxyRequired)
	}
	if req.JSON != nil {
		return nil, fmt.Errorf("flaresolverr: json body not supported")
	}
	if c.sem != nil {
		select {
		case c.sem <- struct{}{}:
			defer func() { <-c.sem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	payload := flareRequest{Cmd: "request.get", URL: req.URL, MaxTimeout: c.maxTimeout.Milliseconds()}
	if req.Method == http.MethodPost {
		payload.Cmd = "request.post"
		// FlareSolverr 构造表单提交时不把 '+' 还原为空格，须用 %20（如 SSH 公钥含空格）。
		payload.PostData = strings.ReplaceAll(req.Form.Encode(), "+", "%20")
	}
	proxy, err := toFlareProxy(proxyURL)
	if err != nil {
		return nil, err
	}
	payload.Proxy = proxy
	for _, cookie := range session.Cookies() {
		payload.Cookies = append(payload.Cookies, flareCookie{Name: cookie.Name, Value: cookie.Value})
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpResp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("flaresolverr: %s", redactFlarePathToken(err.Error()))
	}
	defer httpResp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(httpResp.Body, maxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("flaresolverr: read: %s", redactFlarePathToken(err.Error()))
	}
	var parsed flareResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("flaresolverr: decode: %w", err)
	}
	if parsed.Status != "ok" {
		msg := redactFlarePathToken(parsed.Message)
		if isFlareRetryableStatus(httpResp.StatusCode) && isFlareProxyErrorMessage(msg) {
			return nil, &FlareProxyError{Message: msg}
		}
		return nil, fmt.Errorf("flaresolverr: %s", msg)
	}
	if session != nil {
		session.SetUserAgent(parsed.Solution.UserAgent)
		session.SetCookies(filterCookiesForURL(toHTTPCookies(parsed.Solution.Cookies), req.URL))
	}
	header := http.Header{}
	for key, value := range parsed.Solution.Headers {
		header.Set(key, value)
	}
	status := parsed.Solution.Status
	if status == 0 {
		status = http.StatusOK
	}
	resp := &Response{StatusCode: status, Header: header, Body: []byte(parsed.Solution.Response), URL: parsed.Solution.URL}
	return resp, Classify(resp)
}

func toHTTPCookies(cookies []flareCookie) []*http.Cookie {
	out := make([]*http.Cookie, 0, len(cookies))
	for _, cookie := range cookies {
		item := &http.Cookie{Name: cookie.Name, Value: cookie.Value, Domain: cookie.Domain, Path: cookie.Path, HttpOnly: cookie.HTTPOnly, Secure: cookie.Secure}
		if cookie.Expires > 0 {
			item.Expires = time.Unix(int64(cookie.Expires), 0)
		}
		out = append(out, item)
	}
	return out
}

// filterCookiesForURL 只保留属于请求目标域名的 Cookie，防止经 FlareSolverr 跳转到第三方域名时把外部 Cookie 倒灌进商家会话。
func filterCookiesForURL(cookies []*http.Cookie, rawURL string) []*http.Cookie {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return cookies
	}
	targetHost := strings.ToLower(parsed.Hostname())
	out := make([]*http.Cookie, 0, len(cookies))
	for _, c := range cookies {
		dom := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(c.Domain)), ".")
		if dom == "" || targetHost == dom || strings.HasSuffix(targetHost, "."+dom) {
			out = append(out, c)
		}
	}
	return out
}

// redactFlarePathToken 隐去错误文本中的 /t/<token> 路径段，避免调用失败时把鉴权令牌写进日志或事件。
func redactFlarePathToken(raw string) string {
	if !strings.Contains(raw, "/t/") {
		return raw
	}
	var b strings.Builder
	s := raw
	for {
		i := strings.Index(s, "/t/")
		if i < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:i+3])
		rest := s[i+3:]
		end := strings.IndexAny(rest, "/ \"'?)&\t\r\n")
		if end < 0 {
			b.WriteString("******")
			break
		}
		b.WriteString("******")
		s = rest[end:]
	}
	return b.String()
}

// isFlareRetryableStatus 排除中台/求解器自身的鉴权、参数、策略拒绝及限流/过载错误，
// 避免把 400/401/403/404/409/429/503 误判为出口代理故障去无意义遍历全部出口。
func isFlareRetryableStatus(code int) bool {
	if code >= http.StatusBadRequest && code < http.StatusInternalServerError {
		return false
	}
	return code != http.StatusServiceUnavailable
}

// isFlareProxyErrorMessage 判断浏览器过质询报错是否属于代理/网络断连或过盾超时。
func isFlareProxyErrorMessage(msg string) bool {
	lower := strings.ToLower(msg)
	for _, token := range []string{
		"net::err_connection_closed",
		"net::err_timed_out",
		"net::err_connection_reset",
		"net::err_connection_aborted",
		"net::err_connection_refused",
		"net::err_proxy_",
		"net::err_tunnel_",
		"net::err_socket_",
		"net::err_empty_response",
		"net::err_name_not_resolved",
		"net::err_ssl_protocol_error",
		"net::err_http2_protocol_error",
		"cloudflare challenge not solved",
		"page did not settle",
		"context deadline exceeded",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return strings.Contains(lower, "timeout") && strings.Contains(lower, "exceeded")
}
