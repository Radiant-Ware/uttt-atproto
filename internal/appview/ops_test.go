package appview

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/store"
)

func get(t *testing.T, srv *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthzChecksTheIndex(t *testing.T) {
	fresh := server(t, newStub(t, func(s *stubSource) {
		s.counts = store.Counts{Results: 7, Players: 2, CursorSeq: 99,
			CursorUpdated: time.Date(2026, 12, 31, 23, 59, 30, 0, time.UTC)}
	}))
	rec := get(t, fresh, "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("fresh index: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "results=7") {
		t.Errorf("health body %q", rec.Body.String())
	}

	stale := server(t, newStub(t, func(s *stubSource) {
		s.counts = store.Counts{Results: 7, CursorSeq: 99,
			CursorUpdated: time.Date(2026, 12, 31, 23, 50, 0, 0, time.UTC)}
	}))
	rec = get(t, stale, "/healthz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stalled tailer: %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "indexer") {
		t.Errorf("a 503 must say why: %q", rec.Body.String())
	}

	broken := server(t, newStub(t, func(s *stubSource) { s.err = context.DeadlineExceeded }))
	rec = get(t, broken, "/healthz")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "database") {
		t.Fatalf("unreadable database: %d %q", rec.Code, rec.Body.String())
	}
}

func TestMetricsReportCountersAndGauges(t *testing.T) {
	srv := server(t, newStub(t, func(s *stubSource) {
		s.counts = store.Counts{Results: 5, Players: 2, CursorSeq: 42,
			CursorUpdated: time.Date(2026, 12, 31, 23, 59, 30, 0, time.UTC)}
	}))
	get(t, srv, "/xrpc/net.radiantware.uttt.getLeaderboard")
	get(t, srv, "/healthz")
	rec := get(t, srv, "/metrics")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Errorf("content type %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`uttt_requests_total{route="xrpc"} 1`,
		`uttt_requests_total{route="health"} 1`,
		`uttt_responses_total{code="200"} 2`,
		"uttt_results 5",
		"uttt_players 2",
		"uttt_indexer_cursor_seq 42",
		"uttt_receipt_keys 1",
		"uttt_up 1",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("%q missing from metrics:\n%s", want, body)
		}
	}
	// A scrape is itself a request, counted afterwards; the line must not be a DID or a path.
	if strings.Contains(body, "did:plc:") {
		t.Error("a player's DID leaked into a metric label")
	}
}

func TestMetricsOmitGaugesRatherThanReportZeroWhenTheDatabaseIsDown(t *testing.T) {
	srv := server(t, newStub(t, func(s *stubSource) { s.err = context.DeadlineExceeded }))
	body := get(t, srv, "/metrics").Body.String()
	if strings.Contains(body, "uttt_results 0") {
		t.Error("an unreadable index was reported as an empty one")
	}
	if !strings.Contains(body, "index gauges unavailable") {
		t.Errorf("no explanation in metrics:\n%s", body)
	}
	if !strings.Contains(body, "uttt_up 1") {
		t.Error("the process is up and says otherwise")
	}
}

func TestTheDIDDocumentNamesTheGameAndTheReceiptKey(t *testing.T) {
	srv := server(t, newStub(t, nil))
	srv.PublicURL = "https://uttt.wickd.xyz"
	srv.Rivet = &Rivet{PublicURL: "https://rivet.wickd.xyz"}
	rec := get(t, srv, "/.well-known/did.json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if doc["id"] != "did:web:uttt.wickd.xyz" {
		t.Fatalf("id %v", doc["id"])
	}
	services := doc["service"].([]any)
	if len(services) != 1 {
		t.Fatalf("services %v", services)
	}
	svc := services[0].(map[string]any)
	if svc["id"] != "#uttt_game" || svc["serviceEndpoint"] != "https://rivet.wickd.xyz" {
		t.Errorf("service %v", svc)
	}
	methods := doc["verificationMethod"].([]any)
	if len(methods) != 1 {
		t.Fatalf("methods %v", methods)
	}
	m := methods[0].(map[string]any)
	if m["id"] != "#k1" || m["type"] != "Multikey" {
		t.Errorf("verification method %v", m)
	}
	if !strings.HasPrefix(m["publicKeyMultibase"].(string), "z6Mk") {
		t.Errorf("key %v is not an ed25519 multikey", m["publicKeyMultibase"])
	}
	// The document's key and the endpoint's key must be the same key.
	keyDoc := get(t, srv, "/receipt-key.json").Body.String()
	var published map[string]any
	if err := json.Unmarshal([]byte(keyDoc), &published); err != nil {
		t.Fatal(err)
	}
	if published["keys"].([]any)[0].(map[string]any)["id"] != "k1" {
		t.Errorf("receipt key document %v does not match the DID document", published)
	}
}

func TestTheDIDDocumentWithoutAKeyOrRuntime(t *testing.T) {
	bare := New(newStub(t, nil))
	bare.PublicURL = "https://example.test"
	rec := httptest.NewRecorder()
	bare.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/did.json", nil))
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["service"]; ok {
		t.Error("a service was advertised without a runtime configured")
	}
	if _, ok := doc["verificationMethod"]; ok {
		t.Error("a key was advertised without one configured")
	}
	if doc["id"] != "did:web:example.test" {
		t.Errorf("id %v", doc["id"])
	}
}

var _ = ed25519.PublicKeySize
