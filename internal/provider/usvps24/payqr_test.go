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

func TestUSVPS24ResolvePayQRsQianjimiaoSameOriginCheckoutAndDualChannels(t *testing.T) {
	var externalGotCookie bool
	var launched []string

	// 第三方收银台（支付宝直码页 + 微信两段跳转页）
	var cashier *httptest.Server
	cashier = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			externalGotCookie = true
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/pay/toPayFormSubmit.html":
			_, _ = w.Write([]byte(`<html><body><div id="QRCode"><img id="payQRImg" src="/wxcode.images?wxurl=http%3A%2F%2Fslb.qianjimiao.cn%2Fredirect.images%3Ft%3D11%26shortCode%3D202612170001" /></div></body></html>`))
		case "/pay/submit/wx1/":
			_, _ = w.Write([]byte(`<html><body><script>window.location.replace('` + cashier.URL + `/index/pay.waph5pay/pay/id/TY001.html');</script></body></html>`))
		case "/index/pay.waph5pay/pay/id/TY001.html":
			_, _ = w.Write([]byte(`<html><head><title>微信支付</title></head><body><script>var scanUrl = 'https://api.ac974.cn/index/pay.waph5pay/pay/id/TY001.html?go=1'; var remaining = parseInt('820', 10);</script></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer cashier.Close()

	var site *httptest.Server
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/invoices/14571":
			props, _ := json.Marshal(map[string]any{
				"invoice":  map[string]any{"id": 14571, "status": "unpaid", "total_cents": 18800, "currency": "CNY"},
				"gateways": []string{"qianjimiao.wechat", "qianjimiao.alipay", "stripe.card"},
			})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(inertiaHTML(pageData{Component: "Invoices/Show", URL: "/invoices/14571", Version: "v1", Props: props})))
		case r.Method == http.MethodPost && r.URL.Path == "/invoices/14571/pay":
			w.Header().Set("X-Inertia-Location", site.URL+"/payment/qianjimiao/checkout/14571?auto=alipay")
			w.WriteHeader(http.StatusConflict)
		case r.Method == http.MethodGet && r.URL.Path == "/payment/qianjimiao/checkout/14571":
			if r.Header.Get("Cookie") == "" {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body>
				<form method="post" action="` + site.URL + `/payment/qianjimiao/launch/14571" data-qjm-channel="微信支付" data-qjm-host="open.qianjimiao.cn/intf/wpay.html">
					<input type="hidden" name="_token" value="csrf123">
					<input type="hidden" name="channel" value="微信支付">
				</form>
				<form method="post" action="` + site.URL + `/payment/qianjimiao/launch/14571" data-qjm-channel="支付宝" data-qjm-host="open.qianjimiao.cn/intf/wapzpay.html">
					<input type="hidden" name="_token" value="csrf123">
					<input type="hidden" name="channel" value="支付宝">
				</form>
			</body></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/payment/qianjimiao/launch/14571":
			if r.Header.Get("Cookie") == "" {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			_ = r.ParseForm()
			ch := r.FormValue("channel")
			launched = append(launched, ch)
			if ch == "支付宝" {
				http.Redirect(w, r, cashier.URL+"/pay/toPayFormSubmit.html?paras=1", http.StatusFound)
				return
			}
			http.Redirect(w, r, cashier.URL+"/pay/submit/wx1/", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()

	inst, _ := New(domain.Site{ID: "usvps24", Kind: Kind, BaseURL: site.URL})
	p := inst.(*Provider)
	client, _ := fetch.NewHTTPClient(0, "")
	sess, _ := fetch.NewSession(site.URL, []*http.Cookie{
		{Name: "cloud_session", Value: "secret-session", Path: "/"},
		{Name: "XSRF-TOKEN", Value: "xsrf123", Path: "/"},
	}, "test-ua")
	env := provider.Env{Client: client, Session: sess}

	// 自动模式应同时提取支付宝 + 微信双码
	res, err := p.ResolvePayQRs(context.Background(), env, provider.PayQRRequest{
		Result: domain.OrderResult{InvoiceID: "14571"},
	})
	if err != nil {
		t.Fatalf("ResolvePayQRs auto dual failed: %v", err)
	}
	if len(res.QRs) != 2 {
		t.Fatalf("expected 2 qrs (alipay + wechat), got %d: %+v", len(res.QRs), res.QRs)
	}
	if res.QRs[0].Kind != domain.PayQRAlipay || !res.QRs[0].Native || res.QRs[0].Content != "http://slb.qianjimiao.cn/redirect.images?t=11&shortCode=202612170001" || res.QRs[0].DeepLink == "" {
		t.Fatalf("unexpected alipay qr: %+v", res.QRs[0])
	}
	if res.QRs[1].Kind != domain.PayQRWechat || !res.QRs[1].Native || res.QRs[1].Content != "https://api.ac974.cn/index/pay.waph5pay/pay/id/TY001.html?go=1" || res.QRs[1].ExpiresAt.IsZero() {
		t.Fatalf("unexpected wechat qr: %+v", res.QRs[1])
	}
	if externalGotCookie {
		t.Fatal("merchant cookie leaked to third-party cashier")
	}
	if len(launched) != 2 || launched[0] != "支付宝" || launched[1] != "微信支付" {
		t.Fatalf("expected alipay then wechat launch, got %v", launched)
	}

	// 显式只查微信时仅发起微信表单
	launched = nil
	wxOnly, err := p.ResolvePayQRs(context.Background(), env, provider.PayQRRequest{
		Result:  domain.OrderResult{InvoiceID: "14571"},
		Gateway: "qianjimiao.wechat",
	})
	if err != nil {
		t.Fatalf("ResolvePayQRs wechat-only failed: %v", err)
	}
	if len(wxOnly.QRs) != 1 || wxOnly.QRs[0].Kind != domain.PayQRWechat || len(launched) != 1 || launched[0] != "微信支付" {
		t.Fatalf("unexpected wechat-only result: qrs=%+v launched=%v", wxOnly.QRs, launched)
	}
}
