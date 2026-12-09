package provider

import (
	"context"
	"errors"
	"testing"

	"github.com/genguzzz/restockd/internal/domain"
	"github.com/genguzzz/restockd/internal/fetch"
	"github.com/genguzzz/restockd/internal/solver"
)

// routerClient 能报告出口、也能报错的假 Client（对应 egress.Client.ProxyRoute）。
type routerClient struct {
	proxy string
	err   error
	calls int
}

func (c *routerClient) Do(context.Context, *fetch.Session, *fetch.Request) (*fetch.Response, error) {
	return nil, errors.New("unused")
}
func (c *routerClient) ProxyFor(string) string { return "" }
func (c *routerClient) ProxyRoute(string) (string, error) {
	c.calls++
	return c.proxy, c.err
}

// 拿不到出口（全部冷却等）：不调用求解服务，错误原样带出（调用方按限流稍后重试）。
func TestEnvSolveNoRouteDoesNotSolve(t *testing.T) {
	slv := &stubSolver{solution: solver.Solution{Token: "T"}}
	cooling := errors.New("all egress routes cooling down")
	env := Env{Site: domain.Site{ID: "s1"}, Client: &routerClient{err: cooling}, Solver: slv}
	_, err := env.Solve(context.Background(), solver.Challenge{Kind: solver.KindTurnstile, PageURL: "https://shop.test/cart"})
	if !errors.Is(err, cooling) {
		t.Fatalf("want cooling error, got %v", err)
	}
	if slv.challenge.Kind != "" {
		t.Fatalf("solver must not be called: %+v", slv.challenge)
	}
}

// 有出口：求解请求带上该出口代理。
func TestEnvSolveUsesProxyRoute(t *testing.T) {
	slv := &stubSolver{solution: solver.Solution{Token: "T"}}
	env := Env{Site: domain.Site{ID: "s1"}, Client: &routerClient{proxy: "http://u:p@r3s:7920"}, Solver: slv}
	if _, err := env.Solve(context.Background(), solver.Challenge{Kind: solver.KindRecaptchaV2, PageURL: "https://shop.test/login"}); err != nil {
		t.Fatal(err)
	}
	if slv.challenge.Proxy != "http://u:p@r3s:7920" {
		t.Fatalf("proxy not passed: %+v", slv.challenge)
	}
}

// 图片验证码在求解服务本地识别，不挑出口：出口全部冷却也照常识别。
func TestEnvSolveImageSkipsRoute(t *testing.T) {
	slv := &stubSolver{solution: solver.Solution{Token: "AB12"}}
	client := &routerClient{err: errors.New("cooling")}
	env := Env{Site: domain.Site{ID: "s1"}, Client: client, Solver: slv}
	if sol, err := env.Solve(context.Background(), solver.Challenge{Kind: solver.KindImage, Image: []byte{1}}); err != nil || sol.Token != "AB12" {
		t.Fatalf("image solve: %v %+v", err, sol)
	}
	if client.calls != 0 || slv.challenge.Proxy != "" {
		t.Fatalf("image challenge must not pick a route: calls=%d proxy=%q", client.calls, slv.challenge.Proxy)
	}
}
