package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/solver"
)

func TestOrderErrorText(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"人工取消", "solve turnstile: external: http 200: turnstile error code 300010\nmanual: challenge cancelled", "等待处理时被取消"},
		{"人工超时", "solve turnstile: external: http 200: turnstile error code 300010\nmanual: context deadline exceeded", "等待时间已过"},
		{"没有转人工", "solve image: external: http 500: ocr failed", "验证码没有通过"},
	}
	for _, c := range cases {
		got := orderErrorText(c.raw)
		if !strings.Contains(got, c.want) || !strings.Contains(got, "没有生成账单") || !strings.Contains(got, c.raw) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
	// 与验证码无关的错误原样保留：不能误说「没有生成账单」。
	for _, raw := range []string{"", "context deadline exceeded", "out of stock"} {
		if got := orderErrorText(raw); got != raw {
			t.Errorf("raw %q changed to %q", raw, got)
		}
	}
}

func TestChallengeNotice(t *testing.T) {
	expires := time.Date(2026, 12, 17, 16, 39, 49, 0, time.Local)
	pending := solver.Pending{ExpiresAt: expires, Challenge: solver.Challenge{Kind: solver.KindTurnstile, PageURL: "https://usvps24.com/cart", Purpose: "USVPS24 锁单 pro-pool"}}
	_, message := challengeNotice(pending, "http://restockd.lan")
	if message.URL != "https://usvps24.com/" || !strings.Contains(message.Body, "16:39:49") || strings.Contains(message.Body, "token") {
		t.Fatalf("turnstile: %+v", message)
	}
	pending.Challenge.Kind = solver.KindImage
	if _, message = challengeNotice(pending, "http://restockd.lan"); message.URL != "http://restockd.lan/challenges" || !strings.Contains(message.Body, "照图输入") {
		t.Fatalf("image: %+v", message)
	}
}
