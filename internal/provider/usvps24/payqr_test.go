package usvps24

import (
	"context"
	"encoding/json"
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
					{"id": 13999, "status": "unpaid", "total_cents": 7000, "currency": "CNY", "created_at": time.Now().UTC().Format(time.RFC3339)},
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
		t.Fatalf("NewHTTP: %v", err)
	}
	sess, err := fetch.NewSession(site.URL, []*http.Cookie{{Name: "laravel_session", Value: "secret"}}, "test-ua")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	env := provider.Env{Client: client, Session: sess}

	// 1. 默认自动模式（不带 InvoiceID，靠 /invoices 反查 13999，并自动选 qianjimiao.alipay）
	qrs, err := p.ResolvePayQRs(context.Background(), env, provider.PayQRRequest{
		Result: domain.OrderResult{Total: domain.Money{Cents: 7000, Currency: "CNY"}, PayURL: "https://checkout.stripe.com/c/pay/cs_live_1"},
	})
	if err != nil {
		t.Fatalf("ResolvePayQRs auto failed: %v", err)
	}
	if len(qrs) != 1 || qrs[0].Kind != domain.PayQRAlipay || !qrs[0].Native || qrs[0].Content != "https://qr.alipay.com/bax_usvps24_ok" {
		t.Fatalf("unexpected auto qrs: %+v", qrs)
	}

	// 2. 显式切换微信支付
	wxQRs, err := p.ResolvePayQRs(context.Background(), env, provider.PayQRRequest{
		Result:  domain.OrderResult{InvoiceID: "13999"},
		Gateway: "qianjimiao.wechat",
	})
	if err != nil {
		t.Fatalf("ResolvePayQRs wechat failed: %v", err)
	}
	if len(wxQRs) != 1 || wxQRs[0].Kind != domain.PayQRWechat || !wxQRs[0].Native || wxQRs[0].Content != "weixin://wxpay/bizpayurl?pr=wxUsVps24Ok" {
		t.Fatalf("unexpected wechat qrs: %+v", wxQRs)
	}
	if externalGotCookie {
		t.Fatal("usvps24 cookie must not leak to external cashier")
	}
	if len(requestedGateways) != 2 || requestedGateways[0] != "qianjimiao.alipay" || requestedGateways[1] != "qianjimiao.wechat" {
		t.Fatalf("unexpected gateways requested: %v", requestedGateways)
	}
}
