package appview

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIssueRivetToken(t *testing.T) {
	var gotAuth, gotBody string
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/tokens" {
			t.Errorf("path %q", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		_, _ = w.Write([]byte(`{"token":"scoped-token","issued_ts":1,"expires_ts":2}`))
	}))
	defer engine.Close()

	srv := server(t, newFixture(t, nil))
	srv.Rivet = &Rivet{API: engine.URL, AdminToken: "admin-secret", Namespace: "default", Duration: 900}

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rivet-token", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["token"] != "scoped-token" {
		t.Fatalf("token %v", out["token"])
	}
	if gotAuth != "Bearer admin-secret" {
		t.Errorf("the admin token did not reach the control plane: %q", gotAuth)
	}
	if strings.Contains(rec.Body.String(), "admin-secret") {
		t.Error("the admin token leaked into the response")
	}
	for _, want := range []string{`"resource":"actor"`, `"actor_gateway"`, `"namespace":"default"`, `"duration":900`,
		`"operations":["create","read","list"]`, `"operations":["read","create"]`} {
		if !strings.Contains(gotBody, want) {
			t.Errorf("request body missing %s: %s", want, gotBody)
		}
	}
	if strings.Contains(gotBody, "node") || strings.Contains(gotBody, "pool") {
		t.Errorf("the browser token grants more than games need: %s", gotBody)
	}
}

func TestIssueRivetTokenNotConfigured(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/rivet-token", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/rivet-token", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("delete: %d", rec.Code)
	}
}

func TestIssueRivetTokenSurfacesEngineRefusal(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden"}`))
	}))
	defer engine.Close()
	srv := server(t, newFixture(t, nil))
	srv.Rivet = &Rivet{API: engine.URL, AdminToken: "admin"}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/rivet-token", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "forbidden") {
		t.Errorf("the engine's refusal was lost: %s", rec.Body.String())
	}
}

func TestConfigIsScriptWithNoSecrets(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	srv.PublicURL = "https://uttt.wickd.xyz"
	srv.Rivet = &Rivet{PublicURL: "https://rivet.wickd.xyz", AdminToken: "admin-secret"}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/config.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("content type %q", ct)
	}
	body := strings.TrimSpace(rec.Body.String())
	body = strings.TrimPrefix(body, "window.__UTTT__ = ")
	body = strings.TrimSuffix(body, ";")
	var cfg map[string]string
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatalf("config is not JSON: %v (%s)", err, rec.Body.String())
	}
	if cfg["rivetUrl"] != "https://rivet.wickd.xyz" {
		t.Errorf("rivetUrl %q", cfg["rivetUrl"])
	}
	if cfg["aud"] != "did:web:uttt.wickd.xyz#uttt_game" {
		t.Errorf("aud %q", cfg["aud"])
	}
	if strings.Contains(rec.Body.String(), "admin-secret") {
		t.Error("the admin token is in the public config")
	}
	if !strings.Contains(rec.Body.String(), "uttt.match") {
		t.Errorf("lxm missing: %s", rec.Body.String())
	}
}
