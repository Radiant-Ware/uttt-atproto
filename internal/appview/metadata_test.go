package appview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClientMetadata(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	srv.PublicURL = "https://uttt.wickd.xyz"
	rec, body := call(t, srv, "/client-metadata.json", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "json") {
		t.Errorf("content type %q", got)
	}
	if body["client_id"] != "https://uttt.wickd.xyz/oauth/client-metadata.json" {
		t.Fatalf("client_id %v must be the URL it is served at", body["client_id"])
	}
	scope := body["scope"].(string)
	for _, want := range []string{"atproto", "rpc:net.radiantware.uttt.match?aud=did:web:uttt.wickd.xyz%23uttt_game"} {
		if !strings.Contains(scope, want) {
			t.Errorf("scope %q lacks %q", scope, want)
		}
	}
	if strings.Contains(scope, "repo:") {
		t.Errorf("the client asks for repo writes it no longer makes: %q", scope)
	}
	if strings.Contains(scope, "repo:*") {
		t.Error("a wildcard repo scope is present")
	}
	if body["dpop_bound_access_tokens"] != true {
		t.Error("dpop_bound_access_tokens must be true")
	}
	if body["token_endpoint_auth_method"] != "none" {
		t.Errorf("token_endpoint_auth_method %v: a public client must not claim to authenticate", body["token_endpoint_auth_method"])
	}
	if uris := body["redirect_uris"].([]any); len(uris) != 1 || uris[0] != "https://uttt.wickd.xyz/oauth/callback" {
		t.Errorf("redirect_uris %v", uris)
	}
}

func TestClientMetadataV2AddsOnlyTheReceiptScope(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	srv.PublicURL = "https://uttt.wickd.xyz"
	rec, body := call(t, srv, "/oauth/v2/client-metadata.json", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if body["client_id"] != "https://uttt.wickd.xyz/oauth/v2/client-metadata.json" {
		t.Fatalf("client_id %v must be the URL it is served at", body["client_id"])
	}
	scope := body["scope"].(string)
	if !strings.Contains(scope, "rpc:net.radiantware.uttt.match?aud=did:web:uttt.wickd.xyz%23uttt_game") {
		t.Errorf("v2 dropped the service-token scope: %q", scope)
	}
	if !strings.Contains(scope, "repo:net.radiantware.uttt.result") {
		t.Errorf("v2 cannot write a receipt: %q", scope)
	}
	if strings.Contains(scope, "repo:*") {
		t.Error("a wildcard repo scope is present")
	}
	for _, other := range []string{"uttt.move", "uttt.game", "atproto.repo"} {
		if strings.Contains(scope, other) {
			t.Errorf("v2 asks for %q, which the client never writes", other)
		}
	}
	// The two documents must stay distinct: a client that signs in against one must not be
	// silently granted the other's scopes.
	if uris := body["redirect_uris"].([]any); len(uris) != 1 || uris[0] != "https://uttt.wickd.xyz/oauth/callback" {
		t.Errorf("redirect_uris %v", uris)
	}
}

func TestServeClientAndCallbackFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>app</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := server(t, newFixture(t, nil))
	srv.WebDir = dir

	for _, path := range []string{"/", "/app.js", "/oauth/callback", "/some/route"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if !strings.Contains(rec.Body.String(), "console.log") {
		t.Fatalf("app.js served %q", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /: %d", rec.Code)
	}
	// With no client built, the root is a 404 rather than an empty page.
	bare := server(t, newFixture(t, nil))
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("no web dir: %d", rec.Code)
	}
}

func TestMetadataIsValidJSONWithNoHTML(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	srv.PublicURL = "https://example.test"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/client-metadata.json", nil))
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if strings.Contains(rec.Body.String(), "<") {
		t.Error("HTML leaked into the metadata")
	}
}
