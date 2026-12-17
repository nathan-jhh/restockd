package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/payqr"
)

func TestTelegramSendSinglePhotoAndFallback(t *testing.T) {
	png, err := payqr.EncodePNG("https://qr.alipay.com/bax_tg_test", 256)
	if err != nil {
		t.Fatalf("EncodePNG: %v", err)
	}

	var gotPath string
	var gotContentType string
	var gotCaption string
	var gotMarkup string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
		}
		gotCaption = r.FormValue("caption")
		gotMarkup = r.FormValue("reply_markup")
		f, _, err := r.FormFile("photo")
		if err != nil {
			t.Errorf("FormFile photo: %v", err)
		} else {
			data, _ := io.ReadAll(f)
			f.Close()
			if len(data) != len(png) {
				t.Errorf("photo size mismatch: %d vs %d", len(data), len(png))
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	tg := &Telegram{Config: TelegramConfig{Enabled: true, BotToken: "SECRET_BOT_TOKEN", ChatID: "12345", APIBase: srv.URL}, Client: srv.Client()}
	msg := Message{
		Title: "DMIT 锁单成功: LAX.Pro.WEE",
		Body:  "应付 36.90 USD",
		URL:   "https://www.dmit.io/viewinvoice.php?id=123",
		Event: "order",
		QRs:   []QRCode{{Kind: domain.PayQRAlipay, Label: "支付宝扫码", Content: "https://qr.alipay.com/bax_tg_test", DeepLink: "alipays://test", Native: true, Note: "扫码直付", PNG: png}},
	}
	if err := tg.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if !strings.HasSuffix(gotPath, "/sendPhoto") {
		t.Fatalf("expected /sendPhoto, got %q", gotPath)
	}
	if !strings.HasPrefix(gotContentType, "multipart/form-data") {
		t.Fatalf("expected multipart, got %q", gotContentType)
	}
	if !strings.Contains(gotCaption, "支付宝扫码") {
		t.Fatalf("caption missing label: %q", gotCaption)
	}
	if !strings.Contains(gotMarkup, "https://www.dmit.io/viewinvoice.php?id=123") || strings.Contains(gotMarkup, "alipays://") {
		t.Fatalf("unexpected reply_markup: %q", gotMarkup)
	}

	// 验证 sendPhoto 失败时自动回退 sendMessage
	var paths []string
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer fallbackSrv.Close()
	tg.Config.APIBase = fallbackSrv.URL
	tg.Client = fallbackSrv.Client()
	if err := tg.Send(context.Background(), msg); err != nil {
		t.Fatalf("fallback send failed: %v", err)
	}
	if len(paths) != 2 || !strings.HasSuffix(paths[0], "/sendPhoto") || !strings.HasSuffix(paths[1], "/sendMessage") {
		t.Fatalf("expected sendPhoto -> sendMessage fallback, got %v", paths)
	}
}

func TestTelegramSendMediaGroup(t *testing.T) {
	png1, _ := payqr.EncodePNG("https://qr.alipay.com/bax_1", 256)
	png2, _ := payqr.EncodePNG("weixin://wxpay/bizpayurl?pr=wx2", 256)
	var gotPath, gotMedia string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = r.ParseMultipartForm(4 << 20)
		gotMedia = r.FormValue("media")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	tg := &Telegram{Config: TelegramConfig{Enabled: true, BotToken: "TOK", ChatID: "123", APIBase: srv.URL}, Client: srv.Client()}
	err := tg.Send(context.Background(), Message{
		Title: "USVPS24 锁单成功",
		Body:  "应付 70.00 CNY",
		URL:   "https://usvps24.com/invoices/1",
		QRs: []QRCode{
			{Kind: domain.PayQRAlipay, Label: "支付宝扫码", PNG: png1},
			{Kind: domain.PayQRWechat, Label: "微信扫码", PNG: png2},
		},
	})
	if err != nil {
		t.Fatalf("Send media group failed: %v", err)
	}
	if !strings.HasSuffix(gotPath, "/sendMediaGroup") {
		t.Fatalf("expected /sendMediaGroup, got %q", gotPath)
	}
	if !strings.Contains(gotMedia, "attach://qr0") || !strings.Contains(gotMedia, "attach://qr1") {
		t.Fatalf("unexpected media json: %q", gotMedia)
	}
}

func TestBuildMIMEWithEmbeddedQR(t *testing.T) {
	png, _ := payqr.EncodePNG("https://qr.alipay.com/bax_mail", 256)
	raw := string(BuildMIME("bot@example.com", []string{"me@example.com"}, Message{
		Title: "DMIT 锁单成功: LAX.Pro.WEE",
		Body:  "应付 36.90 USD",
		URL:   "https://www.dmit.io/viewinvoice.php?id=999",
		QRs:   []QRCode{{Kind: domain.PayQRAlipay, Label: "支付宝扫码", Native: true, Note: "扫码直付", PNG: png}},
	}))
	for _, want := range []string{"multipart/alternative", "multipart/related", "Content-Type: text/html", "cid:payqr-0@restockd", "Content-Type: image/png", "Content-Transfer-Encoding: base64", "支付宝扫码"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("MIME missing %q", want)
		}
	}

	// 无二维码时保持纯文本兼容
	plain := string(BuildMIME("bot@example.com", []string{"me@example.com"}, Message{Title: "测试", Body: "hello"}))
	if !strings.Contains(plain, "Content-Type: text/plain") || strings.Contains(plain, "multipart/related") {
		t.Fatalf("plain MIME regression: %s", plain)
	}
}
