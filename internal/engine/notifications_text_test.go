package engine

import (
	"strings"
	"testing"
)

func TestOrderErrorText(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"人工取消", "solve turnstile: external: http 200: turnstile error code 300010\nmanual: challenge cancelled", "人工验证又被取消"},
		{"人工超时", "solve turnstile: external: http 200: turnstile error code 300010\nmanual: context deadline exceeded", "人工验证超时没人处理"},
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
