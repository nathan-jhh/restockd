package engine

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/notify"
	"github.com/genguzzz/restockd/internal/provider"
	"github.com/genguzzz/restockd/internal/store"
)

type qrFakeProvider struct{}

var qrFakeState struct {
	mu      sync.Mutex
	qrs     []domain.PayQR
	err     error
	lastReq provider.PayQRRequest
}

func init() {
	provider.Register(provider.Meta{
		Kind: "fake_qr",
		Name: "FakeQR",
		Caps: provider.Capabilities{Catalog: true, Order: true, PayQR: true},
	}, func(site domain.Site) (provider.Provider, error) {
		return qrFakeProvider{}, nil
	})
}

func (qrFakeProvider) Meta() provider.Meta {
	return provider.Meta{Kind: "fake_qr", Name: "FakeQR", Caps: provider.Capabilities{Catalog: true, Order: true, PayQR: true}}
}

func (qrFakeProvider) Catalog(ctx context.Context, env provider.Env) (domain.Catalog, error) {
	return domain.Catalog{Products: []domain.Product{product("p1", domain.StockIn, 1190)}}, nil
}

func (qrFakeProvider) Quote(ctx context.Context, env provider.Env, spec domain.OrderSpec) (domain.Quote, error) {
	return domain.Quote{Total: domain.Money{Cents: 1190, Currency: "USD"}}, nil
}

func (qrFakeProvider) PlaceOrder(ctx context.Context, env provider.Env, spec domain.OrderSpec) (domain.OrderResult, error) {
	return domain.OrderResult{
		OrderID:   "ord-100",
		InvoiceID: "inv-200",
		PayURL:    "https://fakeqr.test/viewinvoice.php?id=200",
		Total:     domain.Money{Cents: 1190, Currency: "USD"},
	}, nil
}

func (qrFakeProvider) ResolvePayQRs(ctx context.Context, env provider.Env, req provider.PayQRRequest) ([]domain.PayQR, error) {
	qrFakeState.mu.Lock()
	defer qrFakeState.mu.Unlock()
	qrFakeState.lastReq = req
	if qrFakeState.err != nil {
		return nil, qrFakeState.err
	}
	return append([]domain.PayQR(nil), qrFakeState.qrs...), nil
}

type qrCaptureNotifier struct {
	mu   sync.Mutex
	msgs []notify.Message
	ch   chan notify.Message
}

func (c *qrCaptureNotifier) Name() string { return "capture" }
func (c *qrCaptureNotifier) Send(ctx context.Context, msg notify.Message) error {
	c.mu.Lock()
	c.msgs = append(c.msgs, msg)
	c.mu.Unlock()
	select {
	case c.ch <- msg:
	default:
	}
	return nil
}

func TestOrderEnrichPayQRAndNotifyPNG(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng, err := New(Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer eng.Stop()

	capNotif := &qrCaptureNotifier{ch: make(chan notify.Message, 8)}
	eng.Hub().SetNotifiers([]notify.Notifier{capNotif}, nil)

	site, err := eng.SaveSite(ctx, domain.Site{ID: "fqr", Kind: "fake_qr", Name: "FakeQR", BaseURL: "https://fakeqr.test", Enabled: true, Config: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	account, err := eng.SaveAccount(ctx, AccountInput{SiteID: site.ID, Label: "main", Cookies: []*http.Cookie{{Name: "sid", Value: "ok"}}})
	if err != nil {
		t.Fatal(err)
	}
	watch, err := eng.SaveWatch(ctx, domain.Watch{SiteID: site.ID, ProductID: "p1", AccountID: account.ID, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 原生支付宝二维码提取成功 → 落库并带 PNG 推送通知
	qrFakeState.mu.Lock()
	qrFakeState.err = nil
	qrFakeState.qrs = []domain.PayQR{{
		Kind:    domain.PayQRAlipay,
		Label:   "支付宝扫码",
		Gateway: "antom_alipay_cn",
		Content: "https://qr.alipay.com/bax_engine_test",
		Native:  true,
		Note:    "扫码直付",
	}}
	qrFakeState.mu.Unlock()

	placed, err := eng.OrderWatch(ctx, watch.ID, false, true)
	if err != nil || placed.Status != domain.OrderPlaced {
		t.Fatalf("order failed: %v %+v", err, placed)
	}
	if len(placed.Result.PayQRs) != 1 || placed.Result.PayQRs[0].Kind != domain.PayQRAlipay || !placed.Result.PayQRs[0].Native {
		t.Fatalf("expected native alipay qr on order, got %+v", placed.Result.PayQRs)
	}

	select {
	case msg := <-capNotif.ch:
		if len(msg.QRs) != 1 || len(msg.QRs[0].PNG) == 0 || msg.QRs[0].Kind != domain.PayQRAlipay {
			t.Fatalf("expected notification with PNG QR, got %+v", msg.QRs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for notification")
	}

	// 2. RefreshOrderPayQRs 按指定微信网关切换刷新
	qrFakeState.mu.Lock()
	qrFakeState.qrs = []domain.PayQR{{
		Kind:    domain.PayQRWechat,
		Label:   "微信扫码",
		Gateway: "qianjimiao.wechat",
		Content: "weixin://wxpay/bizpayurl?pr=wxRefresh",
		Native:  true,
	}}
	qrFakeState.mu.Unlock()

	refreshed, err := eng.RefreshOrderPayQRs(ctx, placed.ID, "qianjimiao.wechat")
	if err != nil {
		t.Fatalf("RefreshOrderPayQRs failed: %v", err)
	}
	if len(refreshed.Result.PayQRs) != 1 || refreshed.Result.PayQRs[0].Kind != domain.PayQRWechat {
		t.Fatalf("expected wechat qr after refresh, got %+v", refreshed.Result.PayQRs)
	}
	qrFakeState.mu.Lock()
	lastGW := qrFakeState.lastReq.Gateway
	qrFakeState.mu.Unlock()
	if lastGW != "qianjimiao.wechat" {
		t.Fatalf("expected gateway qianjimiao.wechat passed to resolver, got %q", lastGW)
	}

	// 3. 提码失败时绝不影响锁单成功，自动回落 PayURL 兜底二维码并照常通知
	qrFakeState.mu.Lock()
	qrFakeState.err = errors.New("cashier timeout")
	qrFakeState.qrs = nil
	qrFakeState.mu.Unlock()

	placed2, err := eng.OrderWatch(ctx, watch.ID, false, true)
	if err != nil || placed2.Status != domain.OrderPlaced {
		t.Fatalf("qr failure must not fail order: %v %+v", err, placed2)
	}
	if len(placed2.Result.PayQRs) != 1 || placed2.Result.PayQRs[0].Kind != domain.PayQRInvoice || placed2.Result.PayQRs[0].Content != placed2.Result.PayURL {
		t.Fatalf("expected fallback invoice qr, got %+v", placed2.Result.PayQRs)
	}
	select {
	case msg := <-capNotif.ch:
		if len(msg.QRs) != 1 || len(msg.QRs[0].PNG) == 0 || msg.QRs[0].Kind != domain.PayQRInvoice {
			t.Fatalf("expected fallback PNG QR in notification, got %+v", msg.QRs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fallback notification")
	}
}
