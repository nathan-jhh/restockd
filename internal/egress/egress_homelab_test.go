package egress

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/genguzzz/restockd/internal/fetch"
)

type homelabStubClient struct {
	closedIdle int
	fn         func(ctx context.Context, session *fetch.Session, req *fetch.Request) (*fetch.Response, error)
}

func (s *homelabStubClient) Do(ctx context.Context, session *fetch.Session, req *fetch.Request) (*fetch.Response, error) {
	if s.fn != nil {
		return s.fn(ctx, session, req)
	}
	return &fetch.Response{StatusCode: http.StatusOK}, nil
}

func (s *homelabStubClient) CloseIdleConnections() { s.closedIdle++ }

func TestDisableDirectBlocksFallbackAndExplicitDirect(t *testing.T) {
	reg := NewRegistry(&homelabStubClient{}, 5*time.Second, NewHealth())
	reg.SetAllowDirect(false)

	if _, err := reg.Routes("site1", nil); !errors.Is(err, ErrDirectDisabled) {
		t.Fatalf("empty default should fail with ErrDirectDisabled, got %v", err)
	}
	if _, err := reg.Routes("site1", []string{Direct}); !errors.Is(err, ErrDirectDisabled) {
		t.Fatalf("explicit direct should fail with ErrDirectDisabled, got %v", err)
	}
	if _, err := reg.Route(Direct); !errors.Is(err, ErrDirectDisabled) {
		t.Fatalf("Route(direct) should fail with ErrDirectDisabled, got %v", err)
	}

	reg.Apply(Settings{
		Proxies: []Proxy{{ID: "tag", Name: "TAG", URL: "http://127.0.0.1:7910", Enabled: true}},
		Default: []string{"tag", Direct},
	})
	routes, err := reg.Routes("site1", nil)
	if err != nil {
		t.Fatalf("expected proxy route, got %v", err)
	}
	if len(routes) != 1 || routes[0].ID != "tag" {
		t.Fatalf("expected only [tag], got %+v", routes)
	}
}

func TestRegistryApplyClosesRemovedIdleConnections(t *testing.T) {
	reg := NewRegistry(&homelabStubClient{}, 5*time.Second, NewHealth())
	c1 := &homelabStubClient{}
	c2 := &homelabStubClient{}
	reg.mu.Lock()
	reg.clients["http://127.0.0.1:7910"] = c1
	reg.chromeClients["http://127.0.0.1:7910"] = c2
	reg.mu.Unlock()

	reg.Apply(Settings{})
	if c1.closedIdle != 1 || c2.closedIdle != 1 {
		t.Fatalf("expected CloseIdleConnections called on both clients, got %d/%d", c1.closedIdle, c2.closedIdle)
	}
}
