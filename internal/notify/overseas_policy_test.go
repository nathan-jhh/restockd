package notify

import (
	"net/http"
	"testing"
)

// 仅代理且没有通知出口：Telegram / Bark 视为未配置（不发送），飞书照常。
func TestOverseasChannelsNeedProxyWhenProxyOnly(t *testing.T) {
	h := NewHub()
	base := Settings{
		Telegram: TelegramConfig{Enabled: true, BotToken: "1:x", ChatID: "2"},
		Bark:     BarkConfig{Enabled: true, DeviceURLs: "https://bark.test/key"},
		Feishu:   FeishuConfig{Enabled: true, WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/x"},
		RequireOverseasProxy: true,
	}
	h.Apply(base)
	ch := h.Channels()
	if ch["telegram"] != ChannelNotConfigured || ch["bark"] != ChannelNotConfigured || ch["feishu"] != ChannelOK {
		t.Fatalf("proxy-only without client: %v", ch)
	}
	base.OverseasClient = &http.Client{}
	h.Apply(base)
	ch = h.Channels()
	if ch["telegram"] != ChannelOK || ch["bark"] != ChannelOK {
		t.Fatalf("with overseas client: %v", ch)
	}
	base.OverseasClient, base.RequireOverseasProxy = nil, false
	h.Apply(base)
	if h.Channels()["telegram"] != ChannelOK {
		t.Fatal("allow-direct keeps upstream behaviour")
	}
}
