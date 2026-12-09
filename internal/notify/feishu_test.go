package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFeishuSendAndSign(t *testing.T) {
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer srv.Close()

	f := &Feishu{
		Config: FeishuConfig{Enabled: true, WebhookURL: srv.URL + "/hook/secret-token-123", Secret: "my-sign-secret"},
		Client: srv.Client(),
	}
	err := f.Send(context.Background(), Message{
		Title: "DMIT 补货",
		Body:  "LAX.Pro.WEE 有货",
		URL:   "https://www.dmit.io/cart.php",
		Event: "restock",
	})
	if err != nil {
		t.Fatalf("feishu send: %v", err)
	}
	if received["msg_type"] != "interactive" {
		t.Fatalf("expected interactive card, got %v", received["msg_type"])
	}
	ts, _ := received["timestamp"].(string)
	sign, _ := received["sign"].(string)
	if ts == "" || sign != feishuSign(ts, "my-sign-secret") {
		t.Fatalf("invalid signature: ts=%q sign=%q", ts, sign)
	}
}

func TestFeishuRedactsWebhookOnError(t *testing.T) {
	f := &Feishu{
		Config: FeishuConfig{Enabled: true, WebhookURL: "http://127.0.0.1:1/hook/super-secret-key"},
	}
	err := f.Send(context.Background(), Message{Title: "test"})
	if err == nil {
		t.Fatal("expected error for unreachable endpoint")
	}
	if strings.Contains(err.Error(), "super-secret-key") {
		t.Fatalf("webhook secret leaked in error: %v", err)
	}
}

func TestHubFeishuChannelStatus(t *testing.T) {
	hub := NewHub()
	hub.Apply(Settings{Feishu: FeishuConfig{Enabled: true, WebhookURL: ""}})
	if got := hub.Channels()["feishu"]; got != ChannelNotConfigured {
		t.Fatalf("want %s, got %s", ChannelNotConfigured, got)
	}
	hub.Apply(Settings{Feishu: FeishuConfig{Enabled: false}})
	if got := hub.Channels()["feishu"]; got != ChannelDisabled {
		t.Fatalf("want %s, got %s", ChannelDisabled, got)
	}
}
