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

// lookupRecentInvoiceID 在 /cart/checkout 外跳 Stripe 丢失账单号时，从 /invoices 列表按「未付款 + 金额一致 + 下单时间之后」补齐账单号。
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
	cutoff := since.Add(-3 * time.Minute)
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
		if !since.IsZero() && item.CreatedAt != "" {
			if created, parseErr := time.Parse(time.RFC3339, item.CreatedAt); parseErr == nil && created.Before(cutoff) {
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
// qianjimiao.alipay / qianjimiao.wechat 等扫码收银台请求并提取原生支付二维码。
func (p *Provider) ResolvePayQRs(ctx context.Context, env provider.Env, req provider.PayQRRequest) ([]domain.PayQR, error) {
	invoiceID := strings.TrimSpace(req.Result.InvoiceID)
	if invoiceID == "" && req.Result.PayURL != "" {
		if m := invoiceURLPattern.FindStringSubmatch(req.Result.PayURL); m != nil {
			invoiceID = m[1]
		}
	}
	if invoiceID == "" {
		invoiceID = p.lookupRecentInvoiceID(ctx, env, req.Result.Total, time.Time{})
	}
	if invoiceID == "" {
		return payqr.FallbackFromPayURL(req.Result.PayURL, p.baseURL, req.Gateway), nil
	}

	path := "/invoices/" + invoiceID
	page, err := p.getPage(ctx, env, path)
	if err != nil {
		return nil, err
	}
	if page.Component == "Auth/Login" {
		return nil, provider.ErrSessionExpired
	}
	var props invoiceShowProps
	if err := json.Unmarshal(page.Props, &props); err != nil {
		return nil, fmt.Errorf("decode invoice: %w", err)
	}
	if props.Invoice.Status != "" && !strings.EqualFold(props.Invoice.Status, "unpaid") {
		return nil, fmt.Errorf("账单 %s 状态为 %s，无需支付", invoiceID, props.Invoice.Status)
	}

	target := pickUSVPS24QRGateway(req.Gateway, props.Gateways)
	if target == "" {
		return payqr.FallbackFromPayURL(cmp.Or(req.Result.PayURL, p.baseURL+path), p.baseURL, req.Gateway), nil
	}

	resp, err := p.postInvoicePay(ctx, env, path, target, page.Version)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest && resp.StatusCode != http.StatusConflict {
		return nil, fmt.Errorf("invoice pay http %d", resp.StatusCode)
	}

	// Inertia 外跳到外部收银台（钱迹猫 / Stripe）
	if location := strings.TrimSpace(resp.Header.Get("X-Inertia-Location")); location != "" {
		resolved := resolveAgainst(p.baseURL, location)
		return p.extractCashierURL(ctx, env, resolved, target), nil
	}

	// 若直接返回页面或重定向到了外部收银台
	if qrs := payqr.ExtractFromResponse(resp.URL, resp.Body, p.baseURL, target); len(qrs) > 0 {
		return qrs, nil
	}

	// 检查 Inertia 错误提示
	if p2, parseErr := ParsePage(resp.Body); parseErr == nil {
		var errProps struct {
			Errors map[string]any `json:"errors"`
			Flash  struct {
				Error string `json:"error"`
			} `json:"flash"`
		}
		_ = json.Unmarshal(p2.Props, &errProps)
		if msg := cmp.Or(first(laravelErrors(errProps.Errors)), errProps.Flash.Error); msg != "" {
			return nil, fmt.Errorf("usvps24 pay (%s): %s", target, msg)
		}
	}

	return payqr.FallbackFromPayURL(cmp.Or(req.Result.PayURL, p.baseURL+path), p.baseURL, target), nil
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
		Method: http.MethodPost,
		URL:    p.baseURL + invoicePath + "/pay",
		JSON:   body,
		Header: header,
	})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == 419 {
		return nil, provider.ErrSessionExpired
	}
	return resp, nil
}

func (p *Provider) extractCashierURL(ctx context.Context, env provider.Env, targetURL, gateway string) []domain.PayQR {
	if targetURL == "" {
		return nil
	}
	if parsed, err := url.Parse(targetURL); err == nil {
		h := strings.ToLower(parsed.Hostname())
		if h == "checkout.stripe.com" || strings.HasSuffix(h, ".stripe.com") {
			return payqr.FallbackFromPayURL(targetURL, p.baseURL, gateway)
		}
	}
	// 请求第三方收银台（如钱迹猫）时使用空 Cookie 会话，不向第三方泄露 usvps24 会话
	ua := ""
	if env.Session != nil {
		ua = env.Session.UserAgent()
	}
	extSess, _ := fetch.NewSession(targetURL, nil, ua)
	resp, err := env.Client.Do(ctx, extSess, &fetch.Request{Method: http.MethodGet, URL: targetURL})
	if err != nil || resp.StatusCode >= http.StatusBadRequest {
		return payqr.FallbackFromPayURL(targetURL, p.baseURL, gateway)
	}
	qrs := payqr.ExtractFromResponse(cmp.Or(resp.URL, targetURL), resp.Body, p.baseURL, gateway)
	if len(qrs) > 0 {
		return qrs
	}
	return payqr.FallbackFromPayURL(cmp.Or(resp.URL, targetURL), p.baseURL, gateway)
}

// pickUSVPS24QRGateway 选择单个目标支付方式，避免对同一账单连续发起多次 /pay 触发站点 paymentPending 冲突。
func pickUSVPS24QRGateway(preferred string, offered []string) string {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		for _, gw := range offered {
			if strings.EqualFold(gw, preferred) {
				return gw
			}
		}
		lower := strings.ToLower(preferred)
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
