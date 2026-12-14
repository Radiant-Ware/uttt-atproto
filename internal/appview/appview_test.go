package appview

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/rating"
	"github.com/radiant-ware/uttt-atproto/internal/receipt"
	"github.com/radiant-ware/uttt-atproto/internal/store"
)

// stubSource stands in for the database. The index itself is tested against Postgres in
// internal/store; what the handlers need is a Source that answers the two questions they ask.
type stubSource struct {
	receipts []rating.Receipt
	counts   store.Counts
	err      error
}

func newStub(t *testing.T, mutate func(*stubSource)) *stubSource {
	t.Helper()
	src := &stubSource{}
	if mutate != nil {
		mutate(src)
	}
	return src
}

func (s *stubSource) ResultsForActor(_ context.Context, did string, _ int) ([]rating.Receipt, error) {
	if s.err != nil {
		return nil, s.err
	}
	// Both sides of every match this player was in, because what one receipt means depends on
	// the other; the real store does the same.
	var out []rating.Receipt
	for _, m := range rating.Matches(s.receipts) {
		if m.X == did || m.O == did {
			out = append(out, m.Receipts...)
		}
	}
	return out, nil
}

func (s *stubSource) Counts(_ context.Context) (store.Counts, error) {
	if s.err != nil {
		return store.Counts{}, s.err
	}
	return s.counts, nil
}

func (s *stubSource) AllResults(_ context.Context) ([]rating.Receipt, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.receipts, nil
}

func call(t *testing.T, srv *Server, path string, params map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	req := httptest.NewRequest(http.MethodGet, path+"?"+q.Encode(), nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("body is not JSON: %v (%s)", err, rec.Body.String())
		}
	}
	return rec, body
}

func server(t *testing.T, src Source) *Server {
	s := New(src)
	s.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	s.ReceiptKeys = receipt.KeySet{"k1": testKey.Public().(ed25519.PublicKey)}
	return s
}

func TestUnknownMethodAndHealth(t *testing.T) {
	srv := server(t, newStub(t, nil))
	rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.nonsense", nil)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("unknown method: %d", rec.Code)
	}
	if body["error"] != "MethodNotImplemented" {
		t.Errorf("error %v", body["error"])
	}

	// The retired chain queries are gone, and say so rather than serving a half-answer.
	for _, nsid := range []string{
		"net.radiantware.uttt.getGame",
		"net.radiantware.uttt.getChain",
		"net.radiantware.uttt.listMyGames",
	} {
		rec, _ := call(t, srv, "/xrpc/"+nsid, nil)
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s: status %d, want 501", nsid, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ok") {
		t.Fatalf("healthz: %d %q", rec.Code, rec.Body.String())
	}
}

func TestASourceFailureIsAnInternalError(t *testing.T) {
	srv := server(t, newStub(t, func(s *stubSource) {
		s.err = context.DeadlineExceeded
	}))
	rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.getProfile",
		map[string]string{"actor": "did:plc:alice"})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
	if body["error"] != "InternalServerError" {
		t.Errorf("error %v", body["error"])
	}
}
