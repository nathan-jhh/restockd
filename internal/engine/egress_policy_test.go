package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/egress"
	"github.com/genguzzz/restockd/internal/notify"
	"github.com/genguzzz/restockd/internal/store"
)

func newPolicyEngine(t *testing.T, disableDirect bool) *Engine {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e, err := New(Options{Store: st, DisableDirect: disableDirect})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Stop)
	return e
}

func nodeSettings(e *Engine) Settings {
	s := e.Settings()
	s.Egress = egress.Settings{
		Proxies: []egress.Proxy{{ID: "r3s-n01", URL: "http://u:p@192.168.31.100:7920", Enabled: true}, {ID: "r3s-n02", URL: "http://u:p@192.168.31.100:7921", Enabled: true}},
		Default: []string{"r3s-n01", "r3s-n02"},
	}
	return s
}

func TestEgressPolicyProxyOnlySaveSettings(t *testing.T) {
	ctx := context.Background()
	e := newPolicyEngine(t, true)
	if !e.DirectDisabled() || e.EgressReady() {
		t.Fatalf("fresh proxy-only engine: disabled=%v ready=%v", e.DirectDisabled(), e.EgressReady())
	}
	bad := []func(s *Settings){
		func(s *Settings) { s.Egress.Default = []string{"r3s-n01", egress.Direct} },
		func(s *Settings) { s.Egress.Default = nil },
		func(s *Settings) { s.Egress.Proxies[0].Enabled, s.Egress.Proxies[1].Enabled = false, false },
		func(s *Settings) { s.Telegram = notify.TelegramConfig{Enabled: true, BotToken: "1:x", ChatID: "2"} },
		func(s *Settings) { s.NotifyEgress = "nope" },
	}
	for i, mutate := range bad {
		s := nodeSettings(e)
		mutate(&s)
		if err := e.SaveSettings(ctx, s); !errors.Is(err, ErrInvalid) {
			t.Fatalf("case %d: want ErrInvalid, got %v", i, err)
		}
	}
	s := nodeSettings(e)
	s.Telegram = notify.TelegramConfig{Enabled: true, BotToken: "1:x", ChatID: "2"}
	s.NotifyEgress = "r3s-n01"
	s.DirectDisabled = true // 只读字段，保存时忽略
	if err := e.SaveSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	if !e.EgressReady() || e.Settings().DirectDisabled {
		t.Fatalf("ready=%v persisted DirectDisabled=%v", e.EgressReady(), e.Settings().DirectDisabled)
	}
	if notifyClient(e.Settings()) == nil {
		t.Fatal("notify client should use r3s-n01")
	}
	if e.Hub().Channels()["telegram"] != notify.ChannelOK {
		t.Fatalf("telegram with notify egress: %v", e.Hub().Channels())
	}
}

func TestEgressPolicyProxyOnlySaveSite(t *testing.T) {
	ctx := context.Background()
	e := newPolicyEngine(t, true)
	if err := e.SaveSettings(ctx, nodeSettings(e)); err != nil {
		t.Fatal(err)
	}
	_, err := e.SaveSite(ctx, domain.Site{ID: "fk", Kind: "fake", Name: "Fake", BaseURL: "https://fake.test", Config: map[string]string{}, Egress: []string{egress.Direct}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("site with direct: want ErrInvalid, got %v", err)
	}
	if _, err := e.SaveSite(ctx, domain.Site{ID: "fk", Kind: "fake", Name: "Fake", BaseURL: "https://fake.test", Config: map[string]string{}, Egress: []string{"r3s-n02"}}); err != nil {
		t.Fatal(err)
	}
}

// 允许直连（上游默认）：行为不变，direct 照常可选，Telegram 不需要通知出口。
func TestEgressPolicyAllowDirectUnchanged(t *testing.T) {
	ctx := context.Background()
	e := newPolicyEngine(t, false)
	s := nodeSettings(e)
	s.Egress.Default = []string{egress.Direct}
	s.Telegram = notify.TelegramConfig{Enabled: true, BotToken: "1:x", ChatID: "2"}
	if err := e.SaveSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	if e.DirectDisabled() || !e.EgressReady() {
		t.Fatal("allow-direct engine")
	}
}

// homelab fork：数据库未填 bot_token 时从凭据文件读取，且不写回设置。
func TestTelegramTokenFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "telegram-token")
	if err := os.WriteFile(tokenFile, []byte("123:abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e, err := New(Options{Store: st, DisableDirect: true, TelegramTokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Stop)
	s := nodeSettings(e)
	s.Telegram = notify.TelegramConfig{Enabled: true, ChatID: "42"}
	s.NotifyEgress = "r3s-n01"
	if err := e.SaveSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	if got := e.Hub().Channels()["telegram"]; got != notify.ChannelOK {
		t.Fatalf("telegram channel = %q, want ok", got)
	}
	if got := e.Settings().Telegram.BotToken; got != "" {
		t.Fatalf("token leaked into settings: %q", got)
	}
	var stored Settings
	if err := st.GetSetting(ctx, SettingsKey, &stored); err != nil || stored.Telegram.BotToken != "" {
		t.Fatalf("stored token = %q err=%v", stored.Telegram.BotToken, err)
	}
	// 凭据文件缺失时通道为未配置，不报错。
	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	e.ApplySettings(e.Settings())
	if got := e.Hub().Channels()["telegram"]; got != notify.ChannelNotConfigured {
		t.Fatalf("missing file: telegram channel = %q", got)
	}
}
