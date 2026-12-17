package usvps24

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/fetch"
	"github.com/genguzzz/restockd/internal/payqr"
	"github.com/genguzzz/restockd/internal/provider"
)

var _ provider.PayQRResolver = (*Provider)(nil)

type invoiceListItem struct {
	ID         int64  `json:"id"`
	Number     string `json:"number"`
	Status     string `json:"status"`
	TotalCents int64  `json:"total_cents"`
	Currency   string `json:"currency"`
	CreatedAt  string `json:"created_at"`
}

type invoiceShowProps struct {
	Errors  map[string]any `json:"errors"`
	Invoice struct {
		ID         int64  `json:"id"`
		Number     string `json:"number"`
		Status     string `json:"status"`
		TotalCents int64  `json:"total_cents"`
		Currency   string `json:"currency"`
	} `json:"invoice"`
	Gateways []string `json:"gateways"`
	Flash    struct {
		Success string `json:"success"`
		Error   string `json:"error"`
	} `json:"flash"`
}

// lookupRecentInvoiceID 在 /cart/checkout 外跳 Stripe 丢失账单号时，从 /invoices 列表按「未付款 + 金额一致 + 近期创建」补齐账单号。
func (p *Provider) lookupRecentInvoiceID(ctx context.Context, env provider.Env, total domain.Money, since time.Time) string {
	page, err := p.getPage(ctx, env, "/invoices")
	if err != nil || page.Component == "Auth/Login" {
		return ""
	}
	var rawProps struct {
		Invoices json.RawMessage `json:"invoices"`
	}
	if err := json.Unmarshal(page.Props, &rawProps); err != nil || len(rawProps.Invoices) == 0 {
		return ""
	}
	items := decodeInvoiceList(rawProps.Invoices)
	var bestID int64
	// 无明确下单时间时默认只查最近 24 小时内的未付账单，避免误配历史陈年账单
	cutoff := since.Add(-3 * time.Minute)
	if since.IsZero() {
		cutoff = time.Now().UTC().Add(-24 * time.Hour)
	}
	for _, item := range items {
		if !strings.EqualFold(item.Status, "unpaid") {
			continue
		}
		if total.Cents > 0 && item.TotalCents != total.Cents {
			continue
		}
		if total.Currency != "" && item.Currency != "" && !strings.EqualFold(item.Currency, total.Currency) {
			continue
		}
		if item.CreatedAt != "" {
			if created, ok := parseInvoiceTime(item.CreatedAt); ok && created.Before(cutoff) {
				continue
			}
		}
		if item.ID > bestID {
			bestID = item.ID
		}
	}
	if bestID <= 0 {
		return ""
	}
	return strconv.FormatInt(bestID, 10)
}

func parseInvoiceTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, time.DateTime, "2006-01-02T15:04:05"} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts.UTC(), true
		}
	}
	return time.Time{}, false
}

func decodeInvoiceList(raw json.RawMessage) []invoiceListItem {
	var list []invoiceListItem
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var paged struct {
		Data []invoiceListItem `json:"data"`
	}
	if json.Unmarshal(raw, &paged) == nil {
		return paged.Data
	}
	return nil
}

// ResolvePayQRs 实现 provider.PayQRResolver：通过 USVPS24 账单页 /invoices/{id} 发起
// qianjimiao.alipay / qianjimiao.wechat 等扫码收银台请求并提取原生支付二维码，并回传补齐的 InvoiceID。
func (p *Provider) ResolvePayQRs(ctx context.Context, env provider.Env, req provider.PayQRRequest) (provider.PayQRResolution, error) {
	invoiceID := strings.TrimSpace(req.Result.InvoiceID)
	if invoiceID == "" && req.Result.PayURL != "" {
		if m := invoiceURLPattern.FindStringSubmatch(req.Result.PayURL); m != nil {
			invoiceID = m[1]
		}
	}
	if invoiceID == "" {
		invoiceID = p.lookupRecentInvoiceID(ctx, env, req.Result.Total, time.Time{})
	}

	// 若未指定切换新网关且下单时已拿到非 Stripe 的外部托管收银台 URL（如钱迹猫），直接拉该页提码，避免重复 POST /pay 触发 paymentPending 冲突
	if strings.TrimSpace(req.Gateway) == "" && isReusableExternalCashier(req.Result.PayURL, p.baseURL) {
		if qrs, err := p.extractCashierURL(ctx, env, req.Result.PayURL, "qianjimiao"); err == nil && len(qrs) > 0 {
			return provider.PayQRResolution{QRs: qrs, InvoiceID: invoiceID}, nil
		}
	}

	if invoiceID == "" {
		return provider.PayQRResolution{QRs: payqr.FallbackFromPayURL(req.Result.PayURL, p.baseURL, req.Gateway)}, nil
	}

	path := "/invoices/" + invoiceID
	page, err := p.getPage(ctx, env, path)
	if err != nil {
		return provider.PayQRResolution{}, err
	}
	if page.Component == "Auth/Login" {
		return provider.PayQRResolution{}, provider.ErrSessionExpired
	}
	var props invoiceShowProps
	if err := json.Unmarshal(page.Props, &props); err != nil {
		return provider.PayQRResolution{}, fmt.Errorf("decode invoice: %w", err)
	}
	if props.Invoice.Status != "" && !strings.EqualFold(props.Invoice.Status, "unpaid") {
		return provider.PayQRResolution{}, fmt.Errorf("账单 %s 状态为 %s，无需支付", invoiceID, props.Invoice.Status)
	}

	target := pickUSVPS24QRGateway(req.Gateway, props.Gateways)
	if target == "" {
		return provider.PayQRResolution{
			QRs:       payqr.FallbackFromPayURL(cmp.Or(req.Result.PayURL, p.baseURL+path), p.baseURL, req.Gateway),
			InvoiceID: invoiceID,
		}, nil
	}

	resp, err := p.postInvoicePay(ctx, env, path, target, page.Version)
	if err != nil {
		return provider.PayQRResolution{}, err
	}
	if resp.StatusCode >= http.StatusBadRequest && resp.StatusCode != http.StatusConflict {
		return provider.PayQRResolution{}, fmt.Errorf("invoice pay http %d", resp.StatusCode)
	}

	// Inertia 外跳到外部收银台（钱迹猫 / Stripe）或会话失效跳转 /login
	if location := strings.TrimSpace(resp.Header.Get("X-Inertia-Location")); location != "" {
		resolved := resolveAgainst(p.baseURL, location)
		if payqr.SameOrigin(resolved, p.baseURL) && strings.Contains(strings.ToLower(resolved), "/login") {
			return provider.PayQRResolution{}, provider.ErrSessionExpired
		}
		qrs, extErr := p.extractCashierURL(ctx, env, resolved, target)
		if extErr != nil {
			return provider.PayQRResolution{}, extErr
		}
		return provider.PayQRResolution{QRs: qrs, InvoiceID: invoiceID}, nil
	}

	if qrs := payqr.ExtractFromResponse(resp.URL, resp.Body, p.baseURL, target); len(qrs) > 0 {
		return provider.PayQRResolution{QRs: qrs, InvoiceID: invoiceID}, nil
	}

	// 检查 Inertia 错误提示或登录重定向
	if p2, parseErr := ParsePage(resp.Body); parseErr == nil {
		if p2.Component == "Auth/Login" {
			return provider.PayQRResolution{}, provider.ErrSessionExpired
		}
		var errProps struct {
			Errors map[string]any `json:"errors"`
			Flash  struct {
				Error string `json:"error"`
			} `json:"flash"`
		}
		_ = json.Unmarshal(p2.Props, &errProps)
		if msg := cmp.Or(first(laravelErrors(errProps.Errors)), errProps.Flash.Error); msg != "" {
			return provider.PayQRResolution{}, fmt.Errorf("usvps24 pay (%s): %s", target, msg)
		}
	}

	return provider.PayQRResolution{
		QRs:       payqr.FallbackFromPayURL(cmp.Or(req.Result.PayURL, p.baseURL+path), p.baseURL, target),
		InvoiceID: invoiceID,
	}, nil
}

func (p *Provider) postInvoicePay(ctx context.Context, env provider.Env, invoicePath, gateway, version string) (*fetch.Response, error) {
	body, err := json.Marshal(map[string]any{
		"gateway":           gateway,
		"accept_cross_only": false,
	})
	if err != nil {
		return nil, err
	}
	header := http.Header{
		"X-Requested-With":  {"XMLHttpRequest"},
		"Accept":            {"text/html, application/xhtml+xml"},
		"X-Inertia":         {"true"},
		"X-Inertia-Version": {version},
		"Referer":           {p.baseURL + invoicePath},
	}
	if token := xsrfToken(env.Session); token != "" {
		header.Set("X-XSRF-TOKEN", token)
	}
	resp, err := env.Client.Do(ctx, env.Session, &fetch.Request{
		Method:     http.MethodPost,
		URL:        p.baseURL + invoicePath + "/pay",
		JSON:       body,
		Header:     header,
		NoRedirect: true,
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == 419 {
		return nil, provider.ErrSessionExpired
	}
	return resp, nil
}

func (p *Provider) extractCashierURL(ctx context.Context, env provider.Env, targetURL, gateway string) ([]domain.PayQR, error) {
	if targetURL == "" {
		return nil, nil
	}
	// 直接为原生扫码协议或 qr.alipay.com：无需发起 HTTP 请求
	if direct := payqr.FallbackFromPayURL(targetURL, p.baseURL, gateway); len(direct) > 0 && direct[0].Native {
		return direct, nil
	}
	if isStripeHost(targetURL) {
		return payqr.FallbackFromPayURL(targetURL, p.baseURL, gateway), nil
	}
	current := targetURL
	ua := ""
	if env.Session != nil {
		ua = env.Session.UserAgent()
	}
	for hop := 0; hop < 3; hop++ {
		safeURL, valErr := payqr.ValidateFetchURL(current, p.baseURL)
		if valErr != nil {
			return nil, nil
		}
		if payqr.SameOrigin(safeURL, p.baseURL) && strings.Contains(strings.ToLower(safeURL), "/login") {
			return nil, provider.ErrSessionExpired
		}
		extSess, sessErr := fetch.NewSession(safeURL, nil, ua)
		if sessErr != nil {
			return payqr.FallbackFromPayURL(safeURL, p.baseURL, gateway), nil
		}
		resp, err := env.Client.Do(ctx, extSess, &fetch.Request{Method: http.MethodGet, URL: safeURL, NoRedirect: true})
		if err != nil {
			return payqr.FallbackFromPayURL(safeURL, p.baseURL, gateway), nil
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			if loc == "" {
				break
			}
			next := resolveAgainst(safeURL, loc)
			if direct := payqr.FallbackFromPayURL(next, p.baseURL, gateway); len(direct) > 0 && direct[0].Native {
				return direct, nil
			}
			if isStripeHost(next) {
				return payqr.FallbackFromPayURL(next, p.baseURL, gateway), nil
			}
			current = next
			continue
		}
		if resp.StatusCode >= http.StatusBadRequest {
			return payqr.FallbackFromPayURL(safeURL, p.baseURL, gateway), nil
		}
		if qrs := payqr.ExtractFromResponse(cmp.Or(resp.URL, safeURL), resp.Body, p.baseURL, gateway); len(qrs) > 0 {
			return qrs, nil
		}
		return payqr.FallbackFromPayURL(cmp.Or(resp.URL, safeURL), p.baseURL, gateway), nil
	}
	return payqr.FallbackFromPayURL(current, p.baseURL, gateway), nil
}

func isStripeHost(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(parsed.Hostname())
	return h == "checkout.stripe.com" || strings.HasSuffix(h, ".stripe.com")
}

func isReusableExternalCashier(rawURL, baseURL string) bool {
	if payqr.SanitizeHTTPURL(rawURL) == "" {
		return false
	}
	if payqr.SameOrigin(rawURL, baseURL) || isStripeHost(rawURL) {
		return false
	}
	return true
}

// pickUSVPS24QRGateway 选择单个目标支付方式，避免对同一账单连续发起多次 /pay 触发站点 paymentPending 冲突。
func pickUSVPS24QRGateway(preferred string, offered []string) string {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		lower := strings.ToLower(preferred)
		// 用户下单若选了默认 stripe 信用卡/未指定扫码渠道，自动模式仍走扫码优先；仅明确指定扫码网关或账单列表中的网关时使用
		for _, gw := range offered {
			if strings.EqualFold(gw, preferred) {
				return gw
			}
		}
		switch {
		case strings.Contains(lower, "wechat") || strings.Contains(lower, "wx"):
			if m := firstMatch(offered, "qianjimiao.wechat", "wechat"); m != "" {
				return m
			}
		case strings.Contains(lower, "alipay"):
			if m := firstMatch(offered, "qianjimiao.alipay", "stripe.alipay", "alipay"); m != "" {
				return m
			}
		case strings.Contains(lower, "qianjimiao"):
			if m := firstMatch(offered, "qianjimiao.alipay", "qianjimiao.wechat", "qianjimiao"); m != "" {
				return m
			}
		}
		return preferred
	}
	return firstMatch(offered, "qianjimiao.alipay", "qianjimiao", "qianjimiao.wechat", "stripe.alipay")
}

func firstMatch(offered []string, candidates ...string) string {
	for _, want := range candidates {
		for _, gw := range offered {
			if strings.EqualFold(gw, want) {
				return gw
			}
		}
	}
	for _, want := range candidates {
		lw := strings.ToLower(want)
		for _, gw := range offered {
			if strings.Contains(strings.ToLower(gw), lw) {
				return gw
			}
		}
	}
	return ""
}

func resolveAgainst(baseURL, raw string) string {
	target, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return raw
	}
	return base.ResolveReference(target).String()
}
