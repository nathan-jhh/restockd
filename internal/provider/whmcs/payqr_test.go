package whmcs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/fetch"
	"github.com/genguzzz/restockd/internal/provider"
)

func TestResolveInvoicePayQRsSwitchToAlipayAndIsolateCookie(t *testing.T) {
	var externalGotCookie bool
	cashier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			externalGotCookie = true
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><body><script>var qrCodeUrl="https:\/\/qr.alipay.com\/bax0555666777";</script></body></html>`))
	}))
	defer cashier.Close()

	var switchedTo string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Method == http.MethodPost && r.URL.Path == "/viewinvoice.php" {
			_ = r.ParseForm()
			switchedTo = r.FormValue("gateway")
			_, _ = w.Write([]byte(`<html><body>
				<div class="invoice-status"><span class="unpaid">Unpaid</span></div>
				<form method="post" action="/viewinvoice.php?id=12909856">
					<input type="hidden" name="token" value="tok1"/>
					<select name="gateway">
						<option value="stripe_next">Stripe</option>
						<option value="antom_alipay_cn" selected>Alipay</option>
					</select>
				</form>
				<div class="payment-btn-container">
					<form method="post" action="` + cashier.URL + `/pay">
						<input type="hidden" name="invoice" value="12909856"/>
						<button type="submit">Pay Now</button>
					</form>
				</div>
			</body></html>`))
			return
		}
		if r.URL.Path == "/viewinvoice.php" {
			_, _ = w.Write([]byte(`<html><body>
				<div class="invoice-status"><span class="unpaid">Unpaid</span></div>
				<form method="post" action="/viewinvoice.php?id=12909856">
					<input type="hidden" name="token" value="tok1"/>
					<input type="hidden" name="paymentmethod" value="change"/>
					<select name="gateway">
						<option value="stripe_next" selected>Stripe</option>
						<option value="antom_alipay_cn">Alipay</option>
						<option value="banktransfer">Bank</option>
					</select>
				</form>
				<div class="payment-btn-container">
					<a href="https://checkout.stripe.com/c/pay/cs_live_test">Pay</a>
				</div>
			</body></html>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer site.Close()

	client, err := fetch.NewHTTPClient(0, "")
	if err != nil {
		t.Fatalf("NewHTTP: %v", err)
	}
	sess, err := fetch.NewSession(site.URL, []*http.Cookie{{Name: "WHMCSUser", Value: "secret-cookie"}}, "test-ua")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	env := provider.Env{Client: client, Session: sess}
	qrs, err := ResolveInvoicePayQRs(context.Background(), env, site.URL, provider.PayQRRequest{
		Result: domain.OrderResult{InvoiceID: "12909856", PayURL: site.URL + "/viewinvoice.php?id=12909856"},
	}, "language=english")
	if err != nil {
		t.Fatalf("ResolveInvoicePayQRs failed: %v", err)
	}
	if switchedTo != "antom_alipay_cn" {
		t.Fatalf("expected switch to antom_alipay_cn, got %q", switchedTo)
	}
	if externalGotCookie {
		t.Fatal("merchant cookie must not be sent to third-party cashier host")
	}
	if len(qrs) != 1 || qrs[0].Kind != domain.PayQRAlipay || !qrs[0].Native || qrs[0].Content != "https://qr.alipay.com/bax0555666777" {
		t.Fatalf("unexpected qrs: %+v", qrs)
	}
	if !strings.HasPrefix(qrs[0].DeepLink, "alipays://") {
		t.Fatalf("expected alipay deep link, got %q", qrs[0].DeepLink)
	}
}

func TestResolveInvoicePayQRsRejectsPaidInvoice(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><body><div class="invoice-status"><span class="paid">Paid</span></div></body></html>`))
	}))
	defer site.Close()

	client, err := fetch.NewHTTPClient(0, "")
	if err != nil {
		t.Fatalf("NewHTTP: %v", err)
	}
	sess, err := fetch.NewSession(site.URL, nil, "test-ua")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	env := provider.Env{Client: client, Session: sess}
	_, err = ResolveInvoicePayQRs(context.Background(), env, site.URL, provider.PayQRRequest{
		Result: domain.OrderResult{InvoiceID: "12909856"},
	}, "")
	if err == nil || !strings.Contains(err.Error(), "paid") {
		t.Fatalf("expected paid invoice error, got %v", err)
	}
}
