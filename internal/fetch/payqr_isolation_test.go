package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPClientNilSessionDoesNotPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != DefaultUserAgent {
			t.Errorf("expected DefaultUserAgent, got %q", r.Header.Get("User-Agent"))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client, err := NewHTTPClient(0, "")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(context.Background(), nil, &Request{Method: http.MethodGet, URL: srv.URL})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("nil session request failed: %v %+v", err, resp)
	}
}

func TestFilterCookiesForURLBlocksCrossDomainContamination(t *testing.T) {
	in := []*http.Cookie{
		{Name: "dmit_sid", Value: "1", Domain: ".dmit.io"},
		{Name: "antom_sid", Value: "2", Domain: ".antom.com"},
		{Name: "host_only", Value: "3"},
	}
	filtered := filterCookiesForURL(in, "https://www.dmit.io/viewinvoice.php?id=1")
	if len(filtered) != 2 {
		t.Fatalf("expected 2 cookies for dmit.io, got %d: %+v", len(filtered), filtered)
	}
	for _, c := range filtered {
		if c.Name == "antom_sid" {
			t.Fatal("third-party antom cookie must be filtered out")
		}
	}
}
