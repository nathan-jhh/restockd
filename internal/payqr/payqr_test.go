package payqr

import (
	"bytes"
	"image/png"
	"strings"
	"testing"

	"github.com/genguzzz/restockd/internal/domain"
)

func TestEncodePNG(t *testing.T) {
	data, err := EncodePNG("https://qr.alipay.com/bax01234567890", 0)
	if err != nil {
		t.Fatalf("EncodePNG failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("invalid png: %v", err)
	}
	if img.Bounds().Dx() != DefaultPNGSize || img.Bounds().Dy() != DefaultPNGSize {
		t.Fatalf("unexpected dimensions: %v", img.Bounds())
	}

	if _, err := EncodePNG("javascript:alert(1)", 256); err == nil {
		t.Fatal("expected error for javascript: scheme")
	}
}

func TestExtractFromResponseNativeAndDeepLink(t *testing.T) {
	htmlBody := []byte(`
		<html><body>
		<script>
			var cfg = {"qrCodeUrl":"https:\/\/qr.alipay.com\/bax0987654321?t=1\u0026s=2"};
			makeCode('weixin://wxpay/bizpayurl?pr=AbCdEf123'),init();
		</script>
		</body></html>
	`)
	qrs := ExtractFromResponse("https://cashier.antom.com/pay/123", htmlBody, "https://www.dmit.io", "antom_alipay_cn")
	if len(qrs) != 2 {
		t.Fatalf("got %d qrs, want 2: %+v", len(qrs), qrs)
	}
	if qrs[0].Kind != domain.PayQRAlipay || !qrs[0].Native {
		t.Fatalf("first qr should be native alipay: %+v", qrs[0])
	}
	if qrs[0].Content != "https://qr.alipay.com/bax0987654321?t=1&s=2" {
		t.Fatalf("unexpected alipay content: %q", qrs[0].Content)
	}
	if !strings.HasPrefix(qrs[0].DeepLink, "alipays://platformapi/startapp?saId=10000007&qrcode=") {
		t.Fatalf("missing alipay deep link: %q", qrs[0].DeepLink)
	}
	if qrs[1].Kind != domain.PayQRWechat || !qrs[1].Native || qrs[1].Content != "weixin://wxpay/bizpayurl?pr=AbCdEf123" {
		t.Fatalf("second qr should be native wechat without trailing js chars: %+v", qrs[1])
	}
}

func TestNormalizeStripsMaliciousDeepLink(t *testing.T) {
	qrs := Normalize([]domain.PayQR{{
		Kind:     domain.PayQRCashier,
		Label:    "test",
		Content:  "https://checkout.stripe.com/c/pay/cs_123",
		DeepLink: "javascript:alert(document.cookie)",
	}})
	if len(qrs) != 1 || qrs[0].DeepLink != "" {
		t.Fatalf("malicious deep link must be stripped: %+v", qrs)
	}
	if SanitizeHTTPURL("javascript:alert(1)") != "" {
		t.Fatal("SanitizeHTTPURL must reject javascript:")
	}
}

func TestValidateFetchURLBlocksSSRF(t *testing.T) {
	for _, bad := range []string{
		"http://127.0.0.1:8191/v1",
		"http://169.254.169.254/latest/meta-data/",
		"http://192.168.31.100:7910/",
		"http://10.0.0.1/",
		"http://localhost:8088/",
		"http://[::1]:8088/",
		"file:///etc/passwd",
	} {
		if _, err := ValidateFetchURL(bad, "https://www.dmit.io"); err == nil {
			t.Fatalf("expected SSRF block for %q", bad)
		}
	}
	// 合法公网域名放行
	if _, err := ValidateFetchURL("https://cashier.antom.com/pay/123", "https://www.dmit.io"); err != nil {
		t.Fatalf("expected valid public url, got %v", err)
	}
	// 本地 httptest 环回 baseURL 放行环回测试目标
	if _, err := ValidateFetchURL("http://127.0.0.1:54321/pay", "http://127.0.0.1:12345"); err != nil {
		t.Fatalf("expected loopback allowed for local test baseURL, got %v", err)
	}
}

func TestSpoofedDomainNotTreatedAsAlipay(t *testing.T) {
	if AlipayDeepLink("https://evil-alipay.com/phish") != "" {
		t.Fatal("spoofed domain must not generate alipay deep link")
	}
	qrs := ExtractFromResponse("https://evil-alipay.com/pay", []byte(`<html></html>`), "https://www.dmit.io", "")
	if len(qrs) != 1 || qrs[0].Label == "支付宝收银台" || qrs[0].DeepLink != "" {
		t.Fatalf("spoofed domain misclassified: %+v", qrs)
	}
}

func TestExtractFromResponseCashierFallback(t *testing.T) {
	qrs := ExtractFromResponse("https://pay.qianjimiao.example/order/9988", []byte(`<html><body>loading...</body></html>`), "https://usvps24.com", "qianjimiao.wechat")
	if len(qrs) != 1 {
		t.Fatalf("got %d qrs, want 1: %+v", len(qrs), qrs)
	}
	if qrs[0].Kind != domain.PayQRCashier || qrs[0].Native || qrs[0].Label != "微信收银台" {
		t.Fatalf("unexpected cashier qr: %+v", qrs[0])
	}
}

func TestFallbackFromPayURL(t *testing.T) {
	stripeQRs := FallbackFromPayURL("https://checkout.stripe.com/c/pay/cs_live_123", "https://usvps24.com", "stripe")
	if len(stripeQRs) != 1 || stripeQRs[0].Kind != domain.PayQRCashier || stripeQRs[0].Label != "Stripe 收银台" {
		t.Fatalf("unexpected stripe fallback: %+v", stripeQRs)
	}

	invQRs := FallbackFromPayURL("https://www.dmit.io/viewinvoice.php?id=12909856", "https://www.dmit.io", "stripe_next")
	if len(invQRs) != 1 || invQRs[0].Kind != domain.PayQRInvoice || invQRs[0].Label != "账单付款页" {
		t.Fatalf("unexpected invoice fallback: %+v", invQRs)
	}
}
