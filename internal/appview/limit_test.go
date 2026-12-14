package appview

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/radiant-ware/uttt-atproto/internal/throttle"
)

func hit(t *testing.T, srv *Server, path, remote, forwarded string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.RemoteAddr = remote
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestTheTokenEndpointStopsAfterItsBurst(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	var last *httptest.ResponseRecorder
	for i := 0; i < 4; i++ {
		last = hit(t, srv, "/api/rivet-token", "127.0.0.1:5000", "203.0.113.7")
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("fourth request: status %d, want 429", last.Code)
	}
	if last.Header().Get("Retry-After") == "" {
		t.Error("a 429 must say when to come back")
	}
	// Another caller is unaffected: the limit is per client, not global.
	if rec := hit(t, srv, "/api/rivet-token", "127.0.0.1:5000", "203.0.113.8"); rec.Code == http.StatusTooManyRequests {
		t.Error("one caller's limit hit another")
	}
}

func TestTheForwardedAddressIsTheClientNotTheFirstHeaderValue(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	// Caddy appends the real client to whatever the request carried. A client that sends its
	// own X-Forwarded-For must not get a fresh bucket by changing it.
	for i := 0; i < 3; i++ {
		hit(t, srv, "/api/rivet-token", "127.0.0.1:5000", "10.0.0.1, 203.0.113.9")
	}
	// Fourth request, first value changed to look like someone else: still the same client.
	rec := hit(t, srv, "/api/rivet-token", "127.0.0.1:5000", "10.9.9.9, 203.0.113.9")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d: a spoofed first hop gave a fresh allowance", rec.Code)
	}
	// A different last hop is a different client.
	if rec := hit(t, srv, "/api/rivet-token", "127.0.0.1:5000", "10.0.0.1, 203.0.113.10"); rec.Code == http.StatusTooManyRequests {
		t.Error("another client was refused")
	}
}

func TestTheReadQueriesAreLimitedToo(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	srv.Reads = throttle.New(60, 2)
	var last *httptest.ResponseRecorder
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodGet,
			"/xrpc/net.radiantware.uttt.getProfile?actor=did:plc:alice", nil)
		req.RemoteAddr = "127.0.0.1:5000"
		req.Header.Set("X-Forwarded-For", "203.0.113.7")
		last = httptest.NewRecorder()
		srv.ServeHTTP(last, req)
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429 on the third read", last.Code)
	}
}
