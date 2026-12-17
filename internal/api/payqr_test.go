package api

import (
	"bytes"
	"context"
	"image/png"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/domain"
)

func TestOrderPayQRPNGAndAuth(t *testing.T) {
	ts := newTestServer(t)
	ctx := context.Background()
	order := domain.Order{
		ID:          "ord-qr-1",
		SiteID:      "dmit",
		ProductID:   "183",
		ProductName: "LAX.Pro.WEE",
		Status:      domain.OrderPlaced,
		CreatedAt:   time.Now().UTC(),
		Result: domain.OrderResult{
			InvoiceID: "12909856",
			PayURL:    "https://www.dmit.io/viewinvoice.php?id=12909856",
			PayQRs: []domain.PayQR{{
				Kind:    domain.PayQRAlipay,
				Label:   "支付宝扫码",
				Content: "https://qr.alipay.com/bax_api_test",
				Native:  true,
			}},
		},
	}
	if err := ts.store.SaveOrder(ctx, order); err != nil {
		t.Fatal(err)
	}

	// 1. 未登录必须返回 401
	resp, err := ts.client.Get(ts.http.URL + "/api/orders/ord-qr-1/pay-qr.png")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated png, got %d", resp.StatusCode)
	}

	// 2. 登录后返回有效 PNG
	loginResp, _, _ := ts.do(http.MethodPost, "/api/login", `{"password":"pw"}`)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %d", loginResp.StatusCode)
	}
	for _, c := range loginResp.Cookies() {
		if c.Name == sessionCookie {
			ts.cookie = c
		}
	}

	req, _ := http.NewRequest(http.MethodGet, ts.http.URL+"/api/orders/ord-qr-1/pay-qr.png?index=0", nil)
	req.AddCookie(ts.cookie)
	pngResp, err := ts.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(pngResp.Body)
	pngResp.Body.Close()
	if pngResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", pngResp.StatusCode, string(raw))
	}
	if ct := pngResp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("expected image/png, got %q", ct)
	}
	if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
		t.Fatalf("invalid png response: %v", err)
	}

	// 3. 越界 index 返回 404
	req404, _ := http.NewRequest(http.MethodGet, ts.http.URL+"/api/orders/ord-qr-1/pay-qr.png?index=9", nil)
	req404.AddCookie(ts.cookie)
	resp404, err := ts.client.Do(req404)
	if err != nil {
		t.Fatal(err)
	}
	resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for out-of-range index, got %d", resp404.StatusCode)
	}
}
