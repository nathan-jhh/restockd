package engine

// homelab fork：2026-12-09 代码审查修复的回归测试。

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/genguzzz/restockd/internal/egress"
	"github.com/genguzzz/restockd/internal/provider"
	"github.com/genguzzz/restockd/internal/solver"
)

// 口令含小写百分号编码也必须打码，且打码值能被 mergeProxyURL 还原。
func TestRedactProxyURLPercentEncoded(t *testing.T) {
	raw := "http://restockd:a%2fb%3dc@192.168.31.100:7920"
	got := redactProxyURL(raw)
	if strings.Contains(got, "a%2f") || strings.Contains(strings.ToLower(got), "a%2fb") {
		t.Fatalf("password leaked: %q", got)
	}
	if want := "http://restockd:" + SecretMask + "@192.168.31.100:7920"; got != want {
		t.Fatalf("redact = %q, want %q", got, want)
	}
	merged, err := url.Parse(mergeProxyURL(got, raw))
	if err != nil {
		t.Fatal(err)
	}
	if pw, _ := merged.User.Password(); pw != "a/b=c" || merged.Host != "192.168.31.100:7920" {
		t.Fatalf("merge restored password %q host %q", pw, merged.Host)
	}
}

// 代理地址格式校验，且报错不回显地址。
func TestValidateProxyURL(t *testing.T) {
	cases := []string{"http://", "bad-url", "ftp://u:secretpw@h:1", "http://u:secretpw@host", " http://u:secretpw@h:1"}
	for _, raw := range cases {
		s := Settings{Egress: egress.Settings{Proxies: []egress.Proxy{{ID: "p", URL: raw, Enabled: true}}}}
		err := s.Validate()
		if err == nil {
			t.Fatalf("%q accepted", raw)
		}
		if strings.Contains(err.Error(), "secretpw") {
			t.Fatalf("error leaks password: %v", err)
		}
	}
	for _, raw := range []string{"http://u:p@192.168.31.100:7920", "socks5h://h:1080", ""} {
		s := Settings{Egress: egress.Settings{Proxies: []egress.Proxy{{ID: "p", URL: raw, Enabled: true}}}}
		if err := s.Validate(); err != nil {
			t.Fatalf("%q rejected: %v", raw, err)
		}
	}
}

// 没有可用出口时，验证码求解直接失败，不带空代理去求解、不进人工收件箱。
func TestErrClientSolveFailsFast(t *testing.T) {
	boom := errors.New("no egress")
	called := false
	env := provider.Env{Client: errClient{err: boom}, Solver: solverFunc(func() { called = true })}
	_, err := env.Solve(context.Background(), solver.Challenge{Kind: solver.KindTurnstile, PageURL: "https://example.test/"})
	if !errors.Is(err, boom) || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

type solverFunc func()

func (f solverFunc) Name() string              { return "f" }
func (f solverFunc) Supports(solver.Kind) bool { return true }
func (f solverFunc) Solve(context.Context, solver.Challenge) (solver.Solution, error) {
	f()
	return solver.Solution{}, nil
}

// FlareSolverr 地址不变时保存设置沿用原客户端（并发闸门不被重置）。
func TestApplySettingsKeepsFlareClient(t *testing.T) {
	engine, _, _ := newOrderEngine(t)
	s := engine.Settings()
	s.Solver.FlareSolverrURL = "http://127.0.0.1:8191"
	engine.ApplySettings(s)
	first := engine.flare
	s.Polling.IdleIntervalSec++
	engine.ApplySettings(s)
	if engine.flare != first || first == nil {
		t.Fatal("flare client replaced although URL unchanged")
	}
	s.Solver.FlareSolverrURL = "http://127.0.0.1:8192"
	engine.ApplySettings(s)
	if engine.flare == first {
		t.Fatal("flare client kept although URL changed")
	}
}
