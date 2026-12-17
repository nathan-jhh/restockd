// Package payqr 提供纯本地支付二维码提取、规范化与 PNG 渲染能力。
//
// 所有二维码图片均在本地内存生成，绝不向任何第三方在线二维码服务发送支付链接。
package payqr

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/genguzzz/restockd/internal/domain"
)

const (
	// DefaultPNGSize 推送与下载使用的默认二维码边长（像素），兼顾清晰度与体积。
	DefaultPNGSize = 320
	// maxContentBytes 防止异常超长文本撑爆二维码编码与内存。
	maxContentBytes = 2048
)

var (
	// 支付宝原生扫码串：https://qr.alipay.com/... 或 alipays://...
	alipayQRURLPattern   = regexp.MustCompile(`https?://qr\.alipay\.com/[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+`)
	alipaySchemePattern  = regexp.MustCompile(`alipays://[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+`)
	// 微信支付原生扫码串：weixin://wxpay/... 或 weixin://wap/pay?...
	wechatSchemePattern  = regexp.MustCompile(`weixin://(?:wxpay|wap/pay)[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+`)
	// JS 中常见的二维码渲染调用：makeCode("...") / new QRCode(..., "...") / qrcode: "..."
	jsQRCallPattern      = regexp.MustCompile(`(?i)(?:makeCode|qrcode|qr_code|qrCodeUrl|code_url|codeUrl|paymentUrl|payment_url|pay_url|payUrl)\s*[:=(]\s*["']([^"'\\]{10,1000})["']`)
	// HTML data-qr / data-qrcode / data-code-url 属性
	htmlDataQRPattern    = regexp.MustCompile(`(?i)data-(?:qr|qrcode|code-url|pay-url)\s*=\s*["']([^"']{10,1000})["']`)
)

// EncodePNG 在本地内存将内容编码为 PNG 二维码字节（带标准白边）。
func EncodePNG(content string, size int) ([]byte, error) {
	cleaned, ok := SanitizeContent(content)
	if !ok {
		return nil, errors.New("payqr: invalid or empty qr content")
	}
	if size <= 0 {
		size = DefaultPNGSize
	}
	if size < 128 {
		size = 128
	}
	if size > 1024 {
		size = 1024
	}
	qr, err := qrcode.New(cleaned, qrcode.Medium)
	if err != nil {
		return nil, fmt.Errorf("payqr: encode: %w", err)
	}
	qr.DisableBorder = false
	png, err := qr.PNG(size)
	if err != nil {
		return nil, fmt.Errorf("payqr: png: %w", err)
	}
	return png, nil
}

// SanitizeContent 清洗并校验二维码内容：只接受合法的支付/网页协议且不含控制字符。
func SanitizeContent(raw string) (string, bool) {
	s := strings.TrimSpace(html.UnescapeString(raw))
	s = strings.ReplaceAll(s, `\/`, `/`)
	s = strings.ReplaceAll(s, `\u0026`, `&`)
	s = strings.ReplaceAll(s, `\u003d`, `=`)
	s = strings.ReplaceAll(s, `\u003f`, `?`)
	s = strings.TrimRight(s, `"'\\);,>}]`)
	if s == "" || len(s) > maxContentBytes {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	parsed, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "http", "https":
		if parsed.Host == "" {
			return "", false
		}
		return s, true
	case "alipays", "weixin":
		return s, true
	default:
		return "", false
	}
}

// AlipayDeepLink 为支付宝原生二维码构造移动端一键唤起链接。
func AlipayDeepLink(content string) string {
	cleaned, ok := SanitizeContent(content)
	if !ok {
		return ""
	}
	lower := strings.ToLower(cleaned)
	if strings.HasPrefix(lower, "alipays://") {
		return cleaned
	}
	parsed, err := url.Parse(cleaned)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "qr.alipay.com" || strings.HasSuffix(host, ".alipay.com") || strings.HasSuffix(host, ".alipayplus.com") {
		return "alipays://platformapi/startapp?saId=10000007&qrcode=" + url.QueryEscape(cleaned)
	}
	return ""
}

// ExtractFromResponse 从收银台或账单页响应中提取支付二维码。
//
// 优先级：
//  1. 支付宝 / 微信原生扫码串（qr.alipay.com / alipays:// / weixin://wxpay/...）；
//  2. JSON / JS / data-* 属性中明确给出的二维码内容；
//  3. 若最终落地 pageURL 是与商家 baseURL 不同的外部托管收银台，则返回该收银台直链二维码。
func ExtractFromResponse(pageURL string, body []byte, baseURL, gateway string) []domain.PayQR {
	now := time.Now().UTC()
	var out []domain.PayQR
	text := unescapeBody(body)

	// 1. 直接扫描原生支付宝 / 微信扫码串
	for _, match := range alipayQRURLPattern.FindAllString(text, 8) {
		if qr, ok := buildNativeAlipay(match, gateway, now); ok {
			out = append(out, qr)
		}
	}
	for _, match := range alipaySchemePattern.FindAllString(text, 8) {
		if qr, ok := buildNativeAlipay(match, gateway, now); ok {
			out = append(out, qr)
		}
	}
	for _, match := range wechatSchemePattern.FindAllString(text, 8) {
		if qr, ok := buildNativeWechat(match, gateway, now); ok {
			out = append(out, qr)
		}
	}

	// 2. 解析 JSON 响应里的标准支付字段
	if trimmed := strings.TrimSpace(string(body)); strings.HasPrefix(trimmed, "{") {
		var obj any
		if json.Unmarshal(body, &obj) == nil {
			out = append(out, extractFromJSON(obj, baseURL, gateway, now)...)
		}
	}

	// 3. 解析 JS / HTML data-qr 属性里的候选链接
	for _, m := range jsQRCallPattern.FindAllStringSubmatch(text, 8) {
		if qr, ok := classifyCandidate(m[1], baseURL, gateway, now); ok {
			out = append(out, qr)
		}
	}
	for _, m := range htmlDataQRPattern.FindAllStringSubmatch(text, 8) {
		if qr, ok := classifyCandidate(m[1], baseURL, gateway, now); ok {
			out = append(out, qr)
		}
	}

	// 4. 若还没找到原生码，但 pageURL 本身已跳到外部托管收银台，返回免登收银台直链二维码
	if !hasNative(out) {
		if qr, ok := buildExternalCashier(pageURL, baseURL, gateway, now); ok {
			out = append(out, qr)
		}
	}

	return Normalize(out)
}

// FallbackFromPayURL 在无法提取原生扫码串时，用订单的 PayURL 生成兜底二维码。
func FallbackFromPayURL(payURL, baseURL, gateway string) []domain.PayQR {
	cleaned, ok := SanitizeContent(payURL)
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	if qr, ok := buildNativeFromURL(cleaned, gateway, now); ok {
		return Normalize([]domain.PayQR{qr})
	}
	if qr, ok := buildExternalCashier(cleaned, baseURL, gateway, now); ok {
		return Normalize([]domain.PayQR{qr})
	}
	return Normalize([]domain.PayQR{{
		Kind:      domain.PayQRInvoice,
		Label:     "账单付款页",
		Gateway:   gateway,
		Content:   cleaned,
		Native:    false,
		Note:      "手机扫码打开商家账单页完成支付",
		FetchedAt: now,
	}})
}

// Normalize 校验、去重、补齐深链并按「支付宝原生 → 微信原生 → 外部收银台 → 账单页」排序。
func Normalize(qrs []domain.PayQR) []domain.PayQR {
	if len(qrs) == 0 {
		return nil
	}
	byContent := map[string]domain.PayQR{}
	for _, item := range qrs {
		cleaned, ok := SanitizeContent(item.Content)
		if !ok {
			continue
		}
		item.Content = cleaned
		if item.Kind == domain.PayQRAlipay && item.DeepLink == "" {
			item.DeepLink = AlipayDeepLink(cleaned)
		}
		if existing, dup := byContent[cleaned]; dup {
			if rankQR(item) < rankQR(existing) || (rankQR(item) == rankQR(existing) && len(item.Note) > len(existing.Note)) {
				byContent[cleaned] = item
			}
			continue
		}
		byContent[cleaned] = item
	}
	if len(byContent) == 0 {
		return nil
	}
	out := make([]domain.PayQR, 0, len(byContent))
	for _, item := range byContent {
		out = append(out, item)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := rankQR(out[i]), rankQR(out[j])
		if ri != rj {
			return ri < rj
		}
		return out[i].Label < out[j].Label
	})
	return out
}

func rankQR(qr domain.PayQR) int {
	switch qr.Kind {
	case domain.PayQRAlipay:
		if qr.Native {
			return 0
		}
		return 1
	case domain.PayQRWechat:
		if qr.Native {
			return 2
		}
		return 3
	case domain.PayQRCashier:
		return 4
	default:
		return 5
	}
}

func hasNative(qrs []domain.PayQR) bool {
	for _, qr := range qrs {
		if qr.Native {
			return true
		}
	}
	return false
}

func unescapeBody(body []byte) string {
	text := string(body)
	text = strings.ReplaceAll(text, `\/`, `/`)
	text = strings.ReplaceAll(text, `\u0026`, `&`)
	text = strings.ReplaceAll(text, `\u003d`, `=`)
	text = strings.ReplaceAll(text, `\u003f`, `?`)
	return html.UnescapeString(text)
}

func buildNativeAlipay(raw, gateway string, now time.Time) (domain.PayQR, bool) {
	cleaned, ok := SanitizeContent(raw)
	if !ok {
		return domain.PayQR{}, false
	}
	note := "打开支付宝扫一扫直接付款"
	var expires time.Time
	if strings.Contains(strings.ToLower(gateway), "antom") {
		note = "支付宝扫一扫直付（Antom 动态码，约 14 分钟有效）"
		expires = now.Add(14 * time.Minute)
	}
	return domain.PayQR{
		Kind:      domain.PayQRAlipay,
		Label:     "支付宝扫码",
		Gateway:   gateway,
		Content:   cleaned,
		DeepLink:  AlipayDeepLink(cleaned),
		Native:    true,
		Note:      note,
		FetchedAt: now,
		ExpiresAt: expires,
	}, true
}

func buildNativeWechat(raw, gateway string, now time.Time) (domain.PayQR, bool) {
	cleaned, ok := SanitizeContent(raw)
	if !ok {
		return domain.PayQR{}, false
	}
	return domain.PayQR{
		Kind:      domain.PayQRWechat,
		Label:     "微信扫码",
		Gateway:   gateway,
		Content:   cleaned,
		Native:    true,
		Note:      "打开微信扫一扫直接付款（建议用另一设备或电脑屏幕扫码）",
		FetchedAt: now,
		ExpiresAt: now.Add(15 * time.Minute),
	}, true
}

func buildNativeFromURL(cleaned, gateway string, now time.Time) (domain.PayQR, bool) {
	lower := strings.ToLower(cleaned)
	if strings.HasPrefix(lower, "alipays://") || strings.Contains(lower, "://qr.alipay.com/") {
		return buildNativeAlipay(cleaned, gateway, now)
	}
	if strings.HasPrefix(lower, "weixin://wxpay") || strings.HasPrefix(lower, "weixin://wap/pay") {
		return buildNativeWechat(cleaned, gateway, now)
	}
	return domain.PayQR{}, false
}

func buildExternalCashier(pageURL, baseURL, gateway string, now time.Time) (domain.PayQR, bool) {
	cleaned, ok := SanitizeContent(pageURL)
	if !ok {
		return domain.PayQR{}, false
	}
	parsed, err := url.Parse(cleaned)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return domain.PayQR{}, false
	}
	if sameHost(parsed.Hostname(), baseURL) {
		return domain.PayQR{}, false
	}
	lowerPath := strings.ToLower(parsed.Path)
	if strings.Contains(lowerPath, "/login") || strings.Contains(lowerPath, "login.php") {
		return domain.PayQR{}, false
	}
	label, note := describeCashier(parsed.Hostname(), gateway)
	qr := domain.PayQR{
		Kind:      domain.PayQRCashier,
		Label:     label,
		Gateway:   gateway,
		Content:   cleaned,
		Native:    false,
		Note:      note,
		FetchedAt: now,
	}
	if strings.Contains(strings.ToLower(parsed.Hostname()), "alipay") {
		qr.DeepLink = AlipayDeepLink(cleaned)
	}
	return qr, true
}

func describeCashier(host, gateway string) (label, note string) {
	h := strings.ToLower(host)
	g := strings.ToLower(gateway)
	switch {
	case strings.Contains(h, "stripe.com"):
		return "Stripe 收银台", "免登录商家后台，手机扫码直接进入 Stripe 支付页"
	case strings.Contains(h, "antom") || strings.Contains(h, "alipay") || strings.Contains(g, "alipay"):
		return "支付宝收银台", "免登录商家后台，扫码或点链接进入支付宝收银台"
	case strings.Contains(g, "wechat") || strings.Contains(g, "wxpay") || strings.Contains(g, "weixin"):
		return "微信收银台", "免登录商家后台，扫码或点链接打开微信支付收银台"
	case strings.Contains(h, "cryptomus") || strings.Contains(g, "crypto"):
		return "加密货币收银台", "免登录商家后台，扫码进入加密货币收银台"
	case strings.Contains(h, "paypal.com") || strings.Contains(g, "paypal"):
		return "PayPal 收银台", "免登录商家后台，扫码进入 PayPal 付款页"
	default:
		return "第三方收银台", "免登录商家后台，手机扫码直接打开付款页"
	}
}

func classifyCandidate(raw, baseURL, gateway string, now time.Time) (domain.PayQR, bool) {
	cleaned, ok := SanitizeContent(raw)
	if !ok {
		return domain.PayQR{}, false
	}
	if qr, ok := buildNativeFromURL(cleaned, gateway, now); ok {
		return qr, true
	}
	// 过滤明显静态资源（JS/CSS/图片/字体）避免误判
	lower := strings.ToLower(cleaned)
	for _, ext := range []string{".js", ".css", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".ico", ".woff", ".woff2"} {
		if strings.HasSuffix(lower, ext) || strings.Contains(lower, ext+"?") {
			return domain.PayQR{}, false
		}
	}
	return buildExternalCashier(cleaned, baseURL, gateway, now)
}

var jsonQRKeys = map[string]bool{
	"qr_code": true, "qrcode": true, "qrcodeurl": true, "qr_url": true,
	"code_url": true, "codeurl": true, "paymenturl": true, "payment_url": true,
	"pay_url": true, "payurl": true, "normalurl": true, "applink": true, "schemeurl": true,
}

func extractFromJSON(value any, baseURL, gateway string, now time.Time) []domain.PayQR {
	var out []domain.PayQR
	switch typed := value.(type) {
	case map[string]any:
		for k, v := range typed {
			if str, ok := v.(string); ok && jsonQRKeys[strings.ToLower(k)] {
				if qr, matched := classifyCandidate(str, baseURL, gateway, now); matched {
					out = append(out, qr)
				}
				continue
			}
			out = append(out, extractFromJSON(v, baseURL, gateway, now)...)
		}
	case []any:
		for _, item := range typed {
			out = append(out, extractFromJSON(item, baseURL, gateway, now)...)
		}
	}
	return out
}

func sameHost(host, baseURL string) bool {
	if baseURL == "" || host == "" {
		return false
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	h1 := strings.TrimPrefix(strings.ToLower(host), "www.")
	h2 := strings.TrimPrefix(strings.ToLower(base.Hostname()), "www.")
	return h1 != "" && h1 == h2
}
