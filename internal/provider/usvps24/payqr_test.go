package usvps24

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/fetch"
	"github.com/genguzzz/restockd/internal/provider"
)

func inertiaHTML(page pageData) string {
	raw, _ := json.Marshal(page)
	return `<!doctype html><div id="app" data-page="` + html.EscapeString(string(raw)) + `"></div>`
}

func TestUSVPS24ResolvePayQRsAlipayAndWechat(t *testing.T) {
	var externalGotCookie bool
	cashier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			externalGotCookie = true
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/qjm/alipay":
			_, _ = w.Write([]byte(`<html><body><div data-qr="https://qr.alipay.com/bax_usvps24_ok"></div></body></html>`))
		case "/qjm/wechat":
			_, _ = w.Write([]byte(`<html><body><script>makeCode("weixin://wxpay/bizpayurl?pr=wxUsVps24Ok");</script></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer cashier.Close()

	var requestedGateways []string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/invoices":
			props, _ := json.Marshal(map[string]any{
				"invoices": []map[string]any{
					{"id": 13480, "status": "cancelled", "total_cents": 7000, "currency": "CNY", "created_at": time.Now().UTC().Format(time.RFC3339)},
					{"id": 13999, "status": "unpaid", "total_cents": 7000, "currency": "CNY", "created_at": time.Now().UTC().Format(time.DateTime)},
				},
			})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(inertiaHTML(pageData{Component: "Invoices/Index", URL: "/invoices", Version: "v1", Props: props})))
		case r.Method == http.MethodGet && r.URL.Path == "/invoices/13999":
			props, _ := json.Marshal(map[string]any{
				"invoice":  map[string]any{"id": 13999, "status": "unpaid", "total_cents": 7000, "currency": "CNY"},
				"gateways": []string{"qianjimiao.wechat", "qianjimiao.alipay", "stripe.alipay", "stripe.card"},
			})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(inertiaHTML(pageData{Component: "Invoices/Show", URL: "/invoices/13999", Version: "v1", Props: props})))
		case r.Method == http.MethodPost && r.URL.Path == "/invoices/13999/pay":
			var body struct {
				Gateway string `json:"gateway"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			requestedGateways = append(requestedGateways, body.Gateway)
			if body.Gateway == "qianjimiao.wechat" {
				w.Header().Set("X-Inertia-Location", cashier.URL+"/qjm/wechat")
			} else {
				w.Header().Set("X-Inertia-Location", cashier.URL+"/qjm/alipay")
			}
			w.WriteHeader(http.StatusConflict)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()

	inst, err := New(domain.Site{ID: "usvps24", Kind: Kind, BaseURL: site.URL})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	p := inst.(*Provider)
	client, err := fetch.NewHTTPClient(0, "")
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}
	sess, err := fetch.NewSession(site.URL, []*http.Cookie{{Name: "laravel_session", Value: "secret"}}, "test-ua")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	env := provider.Env{Client: client, Session: sess}

	// 1. 默认自动模式（不带 InvoiceID，靠 /invoices 反查 13999 并回传 InvoiceID）
	res, err := p.ResolvePayQRs(context.Background(), env, provider.PayQRRequest{
		Result: domain.OrderResult{Total: domain.Money{Cents: 7000, Currency: "CNY"}, PayURL: "https://checkout.stripe.com/c/pay/cs_live_1"},
	})
	if err != nil {
		t.Fatalf("ResolvePayQRs auto failed: %v", err)
	}
	if res.InvoiceID != "13999" {
		t.Fatalf("expected backfilled invoice id 13999, got %q", res.InvoiceID)
	}
	if len(res.QRs) != 1 || res.QRs[0].Kind != domain.PayQRAlipay || !res.QRs[0].Native || res.QRs[0].Content != "https://qr.alipay.com/bax_usvps24_ok" {
		t.Fatalf("unexpected auto qrs: %+v", res.QRs)
	}

	// 2. 显式切换微信支付
	wxRes, err := p.ResolvePayQRs(context.Background(), env, provider.PayQRRequest{
		Result:  domain.OrderResult{InvoiceID: "13999"},
		Gateway: "qianjimiao.wechat",
	})
	if err != nil {
		t.Fatalf("ResolvePayQRs wechat failed: %v", err)
	}
	if len(wxRes.QRs) != 1 || wxRes.QRs[0].Kind != domain.PayQRWechat || !wxRes.QRs[0].Native || wxRes.QRs[0].Content != "weixin://wxpay/bizpayurl?pr=wxUsVps24Ok" {
		t.Fatalf("unexpected wechat qrs: %+v", wxRes.QRs)
	}
	if externalGotCookie {
		t.Fatal("usvps24 cookie must not leak to external cashier")
	}
	if len(requestedGateways) != 2 || requestedGateways[0] != "qianjimiao.alipay" || requestedGateways[1] != "qianjimiao.wechat" {
		t.Fatalf("unexpected gateways requested: %v", requestedGateways)
	}

	// 3. 已有非 Stripe 外部收银台链接时直接复用，不发冗余 POST /pay
	reuseRes, err := p.ResolvePayQRs(context.Background(), env, provider.PayQRRequest{
		Result: domain.OrderResult{InvoiceID: "13999", PayURL: cashier.URL + "/qjm/alipay"},
	})
	if err != nil || len(reuseRes.QRs) != 1 || !reuseRes.QRs[0].Native {
		t.Fatalf("reuse external cashier failed: %v %+v", err, reuseRes)
	}
	if len(requestedGateways) != 2 {
		t.Fatalf("expected no extra POST /pay when reusing cashier url, got %v", requestedGateways)
	}
}

func TestUSVPS24ResolvePayQRsLoginRedirectReturnsSessionExpired(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/invoices/13999":
			props, _ := json.Marshal(map[string]any{
				"invoice":  map[string]any{"id": 13999, "status": "unpaid"},
				"gateways": []string{"qianjimiao.alipay"},
			})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(inertiaHTML(pageData{Component: "Invoices/Show", URL: "/invoices/13999", Version: "v1", Props: props})))
		case r.Method == http.MethodPost && r.URL.Path == "/invoices/13999/pay":
			w.Header().Set("X-Inertia-Location", "/login")
			w.WriteHeader(http.StatusConflict)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()

	inst, _ := New(domain.Site{ID: "usvps24", Kind: Kind, BaseURL: site.URL})
	client, _ := fetch.NewHTTPClient(0, "")
	sess, _ := fetch.NewSession(site.URL, nil, "test-ua")
	_, err := inst.(*Provider).ResolvePayQRs(context.Background(), provider.Env{Client: client, Session: sess}, provider.PayQRRequest{
		Result: domain.OrderResult{InvoiceID: "13999"},
	})
	if !errors.Is(err, provider.ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired on /login X-Inertia-Location, got %v", err)
	}
}
