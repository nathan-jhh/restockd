package whmcs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/fetch"
	"github.com/genguzzz/restockd/internal/payqr"
	"github.com/genguzzz/restockd/internal/provider"
	"github.com/genguzzz/restockd/internal/provider/htmlutil"
)

var _ provider.PayQRResolver = (*Provider)(nil)

// ResolvePayQRs 实现 provider.PayQRResolver：从 WHMCS 账单页识别或切换到扫码支付方式并提取支付二维码。
func (p *Provider) ResolvePayQRs(ctx context.Context, env provider.Env, req provider.PayQRRequest) ([]domain.PayQR, error) {
	return ResolveInvoicePayQRs(ctx, env, p.baseURL, req, "")
}

// ResolveInvoicePayQRs 通用 WHMCS 账单二维码提取器（供 whmcs / vmiss / dmit 共用）。
// langQuery 可传如 "language=english" 以固定界面语言。
func ResolveInvoicePayQRs(ctx context.Context, env provider.Env, baseURL string, req provider.PayQRRequest, langQuery string) ([]domain.PayQR, error) {
	invoiceID := strings.TrimSpace(req.Result.InvoiceID)
	if invoiceID == "" && req.Result.PayURL != "" {
		if m := invoicePattern.FindStringSubmatch(req.Result.PayURL); m != nil {
			invoiceID = m[1]
		}
	}
	if invoiceID == "" {
		return payqr.FallbackFromPayURL(req.Result.PayURL, baseURL, req.Gateway), nil
	}

	invoicePath := "/viewinvoice.php?id=" + invoiceID
	if langQuery != "" {
		invoicePath += "&" + langQuery
	}
	loaded, err := fetchInvoiceAuth(ctx, env, &fetch.Request{Method: http.MethodGet, URL: baseURL + invoicePath})
	if err != nil {
		return nil, err
	}
	if status := invoiceStatus(loaded.doc); status == "paid" || status == "cancelled" || status == "refunded" {
		return nil, fmt.Errorf("%w: 账单 %s 状态为 %s，无需支付", ErrInvoiceNotUnpaid, invoiceID, status)
	}

	gwForm, currentGW, offered := findGatewaySwitchForm(loaded.doc)
	targets := pickQRGateways(req.Gateway, currentGW, offered)
	if len(targets) == 0 {
		// 账单页未提供切换菜单，直接从当前账单页提取
		targets = []string{cmp.Or(req.Gateway, currentGW)}
	}

	var collected []domain.PayQR
	activePage := loaded
	activeGW := currentGW

	for _, target := range targets {
		pageForGW := activePage
		if target != "" && !strings.EqualFold(target, activeGW) && gwForm != nil {
			switched, switchErr := switchInvoiceGateway(ctx, env, baseURL, activePage, gwForm, target)
			if switchErr != nil {
				env.Logger().Warn("whmcs switch invoice gateway failed", "invoice", invoiceID, "gateway", target, "err", switchErr)
				continue
			}
			pageForGW = switched
			activePage = switched
			activeGW = target
			gwForm, _, _ = findGatewaySwitchForm(switched.doc)
		}
		qrs := extractFromInvoicePage(ctx, env, baseURL, pageForGW, target)
		collected = append(collected, qrs...)
	}

	// 若未提取到任何原生扫码串，但当前未尝试原默认网关（如 stripe_next），再尝试跟进原默认网关拿外部托管收银台直链
	if len(collected) == 0 && req.Gateway == "" && currentGW != "" && !containsFold(targets, currentGW) {
		pageForGW := activePage
		if !strings.EqualFold(currentGW, activeGW) && gwForm != nil {
			if switched, switchErr := switchInvoiceGateway(ctx, env, baseURL, activePage, gwForm, currentGW); switchErr == nil {
				pageForGW = switched
			}
		}
		collected = append(collected, extractFromInvoicePage(ctx, env, baseURL, pageForGW, currentGW)...)
	}

	normalized := payqr.Normalize(collected)
	if len(normalized) == 0 {
		return payqr.FallbackFromPayURL(cmp.Or(req.Result.PayURL, baseURL+"/viewinvoice.php?id="+invoiceID), baseURL, cmp.Or(req.Gateway, currentGW)), nil
	}
	return normalized, nil
}

func fetchInvoiceAuth(ctx context.Context, env provider.Env, req *fetch.Request) (*page, error) {
	loaded, err := fetchPage(ctx, env, req)
	if err != nil {
		return nil, err
	}
	if strings.Contains(loaded.resp.URL, "email_verification") {
		return nil, fmt.Errorf("%w: account email is not verified", provider.ErrSessionExpired)
	}
	if isLoginPage(loaded.doc, loaded.resp.URL) {
		return nil, provider.ErrSessionExpired
	}
	return loaded, nil
}

func invoiceStatus(doc *goquery.Document) string {
	// WHMCS 账单状态徽章常见类名：.invoice-status .paid / .unpaid / .cancelled / .refunded
	for _, cls := range []string{".invoice-status .paid", ".invoice-status .cancelled", ".invoice-status .refunded", "span.paid", "span.cancelled", "span.refunded"} {
		if node := doc.Find(cls).First(); node.Length() > 0 {
			text := strings.ToLower(htmlutil.CleanText(node.Text()))
			switch {
			case strings.Contains(text, "unpaid") || strings.Contains(text, "未付"):
				return "unpaid"
			case strings.Contains(text, "paid") || strings.Contains(text, "已付"):
				return "paid"
			case strings.Contains(text, "cancel") || strings.Contains(text, "取消"):
				return "cancelled"
			case strings.Contains(text, "refund") || strings.Contains(text, "退款"):
				return "refunded"
			}
		}
	}
	return ""
}

func findGatewaySwitchForm(doc *goquery.Document) (form *goquery.Selection, current string, offered []string) {
	sel := doc.Find(`form select[name="gateway"]`).First()
	if sel.Length() == 0 {
		return nil, "", nil
	}
	form = sel.Closest("form")
	seen := map[string]bool{}
	sel.Find("option").Each(func(_ int, opt *goquery.Selection) {
		val := strings.TrimSpace(opt.AttrOr("value", ""))
		if val == "" {
			return
		}
		if _, selected := opt.Attr("selected"); selected {
			current = val
		}
		if !seen[val] {
			seen[val] = true
			offered = append(offered, val)
		}
	})
	if current == "" && len(offered) > 0 {
		current = offered[0]
	}
	return form, current, offered
}

func switchInvoiceGateway(ctx context.Context, env provider.Env, baseURL string, current *page, form *goquery.Selection, gateway string) (*page, error) {
	values := htmlutil.FormValues(form)
	values.Set("gateway", gateway)
	if values.Get("token") == "" {
		if tok := htmlutil.CSRFToken(current.doc, current.resp.Body); tok != "" {
			values.Set("token", tok)
		}
	}
	action := htmlutil.Resolve(cmp.Or(current.resp.URL, baseURL), cmp.Or(form.AttrOr("action", ""), current.resp.URL))
	method := strings.ToUpper(strings.TrimSpace(form.AttrOr("method", http.MethodPost)))
	req := &fetch.Request{Method: method, URL: action}
	if method == http.MethodGet {
		parsed, err := url.Parse(action)
		if err != nil {
			return nil, err
		}
		q := parsed.Query()
		for k, vs := range values {
			if len(vs) > 0 {
				q.Set(k, vs[0])
			}
		}
		parsed.RawQuery = q.Encode()
		req.URL = parsed.String()
	} else {
		req.Form = values
	}
	return fetchInvoiceAuth(ctx, env, req)
}

// pickQRGateways 按「显式指定 → 支付宝系 → 微信系 → 聚合系 → 当前默认」选出最多 2 个值得提取二维码的网关。
func pickQRGateways(preferred, current string, offered []string) []string {
	if preferred = strings.TrimSpace(preferred); preferred != "" {
		if matched := matchGateway(preferred, offered); matched != "" {
			return []string{matched}
		}
		return []string{preferred}
	}
	var alipayGW, wechatGW, aggGW string
	for _, gw := range offered {
		lower := strings.ToLower(gw)
		switch {
		case isCardOrOfflineGateway(lower):
			continue
		case alipayGW == "" && (strings.Contains(lower, "alipay") || strings.Contains(lower, "antom")):
			alipayGW = gw
		case wechatGW == "" && (strings.Contains(lower, "wechat") || strings.Contains(lower, "wxpay") || strings.Contains(lower, "weixin")):
			wechatGW = gw
		case aggGW == "" && (strings.Contains(lower, "qianjimiao") || strings.Contains(lower, "epay") || strings.Contains(lower, "hupijiao") || strings.Contains(lower, "xunhupay") || strings.Contains(lower, "yipay")):
			aggGW = gw
		}
	}
	var out []string
	if alipayGW != "" {
		out = append(out, alipayGW)
	}
	if wechatGW != "" && !strings.EqualFold(wechatGW, alipayGW) {
		out = append(out, wechatGW)
	}
	if len(out) == 0 && aggGW != "" {
		out = append(out, aggGW)
	}
	if len(out) == 0 && current != "" && !isOfflineGateway(strings.ToLower(current)) {
		out = append(out, current)
	}
	return out
}

func matchGateway(preferred string, offered []string) string {
	for _, gw := range offered {
		if strings.EqualFold(gw, preferred) {
			return gw
		}
	}
	lowerPref := strings.ToLower(preferred)
	for _, gw := range offered {
		if strings.Contains(strings.ToLower(gw), lowerPref) {
			return gw
		}
	}
	return ""
}

func isOfflineGateway(lower string) bool {
	return strings.Contains(lower, "banktransfer") || strings.Contains(lower, "mailin")
}

func isCardOrOfflineGateway(lower string) bool {
	return isOfflineGateway(lower) || strings.Contains(lower, "creditcard") || lower == "stripe" || lower == "stripe_next" || strings.Contains(lower, "paypal")
}

func containsFold(items []string, target string) bool {
	for _, item := range items {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

// extractFromInvoicePage 先在账单页内直接提取内嵌二维码，再跟进支付按钮/表单到外部收银台提取。
func extractFromInvoicePage(ctx context.Context, env provider.Env, baseURL string, inv *page, gateway string) []domain.PayQR {
	// 1. 直接扫描账单页本身（覆盖 AlipayF2F / MotionPay 等直接在 viewinvoice.php 内嵌二维码的模块）
	direct := payqr.ExtractFromResponse(inv.resp.URL, inv.resp.Body, baseURL, gateway)
	if hasNativeQR(direct) {
		return direct
	}

	// 2. 在支付按钮容器查找支付提交表单或跳转链接
	container := inv.doc.Find(".payment-btn-container, #payment-btn-container, .invoice-payment-container").First()
	if container.Length() == 0 {
		container = inv.doc.Selection
	}

	if payForm := findPaymentActionForm(container, inv.resp.URL); payForm != nil {
		if qrs := followPaymentForm(ctx, env, baseURL, inv.resp.URL, payForm, gateway, 0); len(qrs) > 0 {
			return qrs
		}
	}
	if payLink := findPaymentActionLink(container, inv.resp.URL, baseURL); payLink != "" {
		if qrs := followPaymentURL(ctx, env, baseURL, payLink, gateway, 0); len(qrs) > 0 {
			return qrs
		}
	}
	return direct
}

func findPaymentActionForm(scope *goquery.Selection, pageURL string) *goquery.Selection {
	var found *goquery.Selection
	scope.Find("form").EachWithBreak(func(_ int, form *goquery.Selection) bool {
		if form.Find(`select[name="gateway"]`).Length() > 0 {
			return true
		}
		if form.Find(`input[name="applycredit"], input[name="creditamount"], input[name="ccnumber"], input[name="cardnum"], input[name="password"]`).Length() > 0 {
			return true
		}
		action := strings.TrimSpace(form.AttrOr("action", ""))
		if action == "" {
			return true
		}
		resolved := htmlutil.Resolve(pageURL, action)
		lower := strings.ToLower(resolved)
		if strings.Contains(lower, "viewinvoice.php") || strings.Contains(lower, "login") || strings.Contains(lower, "logout") {
			return true
		}
		found = form
		return false
	})
	return found
}

func findPaymentActionLink(scope *goquery.Selection, pageURL, baseURL string) string {
	var found string
	scope.Find("a[href]").EachWithBreak(func(_ int, a *goquery.Selection) bool {
		href := strings.TrimSpace(a.AttrOr("href", ""))
		if href == "" || strings.HasPrefix(href, "#") || strings.HasPrefix(strings.ToLower(href), "javascript:") {
			return true
		}
		resolved := htmlutil.Resolve(pageURL, href)
		lower := strings.ToLower(resolved)
		if strings.Contains(lower, "viewinvoice.php") || strings.Contains(lower, "dl.php") || strings.Contains(lower, "clientarea.php") || strings.Contains(lower, "logout") {
			return true
		}
		isGatewayScript := strings.Contains(lower, "/modules/gateways/") || strings.Contains(lower, "pay") || strings.Contains(lower, "checkout")
		isExternal := !sameOriginHost(resolved, baseURL)
		if isGatewayScript || isExternal {
			found = resolved
			return false
		}
		return true
	})
	return found
}

const maxCashierHops = 2

func followPaymentForm(ctx context.Context, env provider.Env, baseURL, pageURL string, form *goquery.Selection, gateway string, depth int) []domain.PayQR {
	if depth > maxCashierHops {
		return nil
	}
	action := htmlutil.Resolve(pageURL, form.AttrOr("action", ""))
	if action == "" {
		return nil
	}
	// 如果目标本身是 Stripe Checkout 等已知外部托管页，不额外请求外部页以免触发反爬，直接返回直链二维码
	if isDirectCashierHost(action) {
		return payqr.FallbackFromPayURL(action, baseURL, gateway)
	}
	values := htmlutil.FormValues(form)
	method := strings.ToUpper(strings.TrimSpace(form.AttrOr("method", http.MethodPost)))
	req := &fetch.Request{Method: method, URL: action}
	if method == http.MethodGet {
		parsed, err := url.Parse(action)
		if err != nil {
			return nil
		}
		q := parsed.Query()
		for k, vs := range values {
			if len(vs) > 0 {
				q.Set(k, vs[0])
			}
		}
		parsed.RawQuery = q.Encode()
		req.URL = parsed.String()
	} else {
		req.Form = values
	}
	return executeCashierRequest(ctx, env, baseURL, req, gateway, depth)
}

func followPaymentURL(ctx context.Context, env provider.Env, baseURL, targetURL, gateway string, depth int) []domain.PayQR {
	if depth > maxCashierHops || targetURL == "" {
		return nil
	}
	if isDirectCashierHost(targetURL) {
		return payqr.FallbackFromPayURL(targetURL, baseURL, gateway)
	}
	return executeCashierRequest(ctx, env, baseURL, &fetch.Request{Method: http.MethodGet, URL: targetURL}, gateway, depth)
}

func executeCashierRequest(ctx context.Context, env provider.Env, baseURL string, req *fetch.Request, gateway string, depth int) []domain.PayQR {
	// 跨域访问第三方收银台时使用干净无 Cookie 会话，绝不向外部网关发送商家账号 Cookie。
	sess := env.Session
	if !sameOriginHost(req.URL, baseURL) {
		sess = isolatedSession(req.URL, env.Session)
	}
	resp, err := env.Client.Do(ctx, sess, req)
	if err != nil {
		// 即使无法继续拉取收银台内容，只要目标已是外部收银台 URL 仍可返回直链二维码
		if !sameOriginHost(req.URL, baseURL) {
			return payqr.FallbackFromPayURL(req.URL, baseURL, gateway)
		}
		return nil
	}
	if resp.StatusCode >= http.StatusBadRequest {
		if !sameOriginHost(resp.URL, baseURL) {
			return payqr.FallbackFromPayURL(resp.URL, baseURL, gateway)
		}
		return nil
	}
	qrs := payqr.ExtractFromResponse(resp.URL, resp.Body, baseURL, gateway)
	if hasNativeQR(qrs) {
		return qrs
	}
	// 部分网关中间页返回一个自动提交到支付宝/Antom 的隐藏表单，最多继续跟进 1 次
	if depth < maxCashierHops {
		if doc, err := htmlutil.Parse(resp.Body); err == nil {
			if nextForm := findAutoSubmitForm(doc, resp.URL); nextForm != nil {
				if next := followPaymentForm(ctx, env, baseURL, resp.URL, nextForm, gateway, depth+1); len(next) > 0 {
					return next
				}
			}
		}
	}
	return qrs
}

func findAutoSubmitForm(doc *goquery.Document, pageURL string) *goquery.Selection {
	var found *goquery.Selection
	doc.Find("form[action]").EachWithBreak(func(_ int, form *goquery.Selection) bool {
		if form.Find(`input[name="password"], input[name="ccnumber"], input[name="cardnum"]`).Length() > 0 {
			return true
		}
		action := strings.TrimSpace(form.AttrOr("action", ""))
		if action == "" {
			return true
		}
		resolved := htmlutil.Resolve(pageURL, action)
		if resolved == pageURL {
			return true
		}
		found = form
		return false
	})
	return found
}

func isolatedSession(targetURL string, base *fetch.Session) *fetch.Session {
	ua := ""
	if base != nil {
		ua = base.UserAgent()
	}
	sess, err := fetch.NewSession(targetURL, nil, ua)
	if err != nil {
		return nil
	}
	return sess
}

func sameOriginHost(rawURL, baseURL string) bool {
	u1, err1 := url.Parse(rawURL)
	u2, err2 := url.Parse(baseURL)
	if err1 != nil || err2 != nil {
		return false
	}
	h1 := strings.TrimPrefix(strings.ToLower(u1.Hostname()), "www.")
	h2 := strings.TrimPrefix(strings.ToLower(u2.Hostname()), "www.")
	if h1 == "" || h1 != h2 {
		return false
	}
	return effectivePort(u1) == effectivePort(u2)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// isDirectCashierHost Stripe Checkout / PayPal 等强反爬 SPA 收银台不做服务端二次抓取，直接将直链生成二维码。
func isDirectCashierHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return strings.HasSuffix(h, "checkout.stripe.com") || h == "checkout.stripe.com" || strings.HasSuffix(h, ".paypal.com") || h == "paypal.com"
}

func hasNativeQR(qrs []domain.PayQR) bool {
	for _, qr := range qrs {
		if qr.Native {
			return true
		}
	}
	return false
}

// ErrInvoiceNotUnpaid 用于区分明确无需付款的账单（保留语义清晰）。
var ErrInvoiceNotUnpaid = errors.New("invoice is not unpaid")
