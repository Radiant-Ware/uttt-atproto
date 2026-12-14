package appview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/directory"
)

// stubDirectory serves DID documents for the PLC method and counts the asks.
func stubDirectory(t *testing.T, docs map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		did := strings.TrimPrefix(r.URL.Path, "/")
		asked = append(asked, did)
		doc, ok := docs[did]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

func profilesOf(t *testing.T, srv *Server, dids ...string) []map[string]any {
	t.Helper()
	q := url.Values{}
	for _, d := range dids {
		q.Add("actors", d)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/profiles?"+q.Encode(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Profiles []map[string]any `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	return body.Profiles
}

func TestNamesComeFromTheAppViewFirst(t *testing.T) {
	upstream, _ := stubAppView(t, map[string]string{})
	// getProfiles is a different path from the typeahead stub, so serve it here.
	appView := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "app.bsky.actor.getProfiles") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"profiles":[{"did":"did:plc:alice","handle":"alice.bsky.social","displayName":"Alice"}]}`))
	}))
	t.Cleanup(appView.Close)

	srv := server(t, newStub(t, nil))
	srv.SearchBase = appView.URL
	srv.Directory = &directory.Resolver{Base: upstream.URL}

	got := profilesOf(t, srv, "did:plc:alice")
	if len(got) != 1 || got[0]["handle"] != "alice.bsky.social" || got[0]["displayName"] != "Alice" {
		t.Fatalf("profile %v", got)
	}
}

func TestTheDidDocumentNamesWhoTheAppViewDoesNot(t *testing.T) {
	// A player on their own PDS is in no index; the DID document still has their handle.
	dir, asked := stubDirectory(t, map[string]string{
		"did:plc:thingx": `{"id":"did:plc:thingx","alsoKnownAs":["at://thing-x.pds.wickd.xyz"],
		  "service":[{"id":"#atproto_pds","type":"AtprotoPersonalDataServer","serviceEndpoint":"https://pds.wickd.xyz"}]}`,
	})
	appView := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"profiles":[]}`))
	}))
	t.Cleanup(appView.Close)

	srv := server(t, newStub(t, nil))
	srv.SearchBase = appView.URL
	srv.Directory = &directory.Resolver{Base: dir.URL}

	got := profilesOf(t, srv, "did:plc:thingx")
	if len(got) != 1 || got[0]["handle"] != "thing-x.pds.wickd.xyz" {
		t.Fatalf("profile %v", got)
	}
	if _, ok := got[0]["displayName"]; ok {
		t.Errorf("a display name was invented: %v", got[0])
	}

	// Second ask is served from the cache, so the directory is not hammered.
	profilesOf(t, srv, "did:plc:thingx")
	if len(*asked) != 1 {
		t.Errorf("directory asked %d times for one account", len(*asked))
	}
}

func TestAnUnknownAccountIsStillADID(t *testing.T) {
	dir, _ := stubDirectory(t, map[string]string{})
	appView := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"UnableToResolveHandle"}`, http.StatusBadRequest)
	}))
	t.Cleanup(appView.Close)

	srv := server(t, newStub(t, nil))
	srv.SearchBase = appView.URL
	srv.Directory = &directory.Resolver{Base: dir.URL}

	got := profilesOf(t, srv, "did:plc:nobody")
	if len(got) != 1 || got[0]["did"] != "did:plc:nobody" {
		t.Fatalf("profile %v", got)
	}
	if got[0]["handle"] != nil || got[0]["displayName"] != nil {
		t.Errorf("a name was invented for an unknown account: %v", got[0])
	}
}

func TestProfilesAreBatchedBoundedAndDeduped(t *testing.T) {
	var seen []string
	appView := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.Query()["actors"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"profiles":[]}`))
	}))
	t.Cleanup(appView.Close)
	dir, _ := stubDirectory(t, map[string]string{})

	srv := server(t, newStub(t, nil))
	srv.SearchBase = appView.URL
	srv.Directory = &directory.Resolver{Base: dir.URL}

	// Twelve DIDs in, two of them repeats, one of them not a DID at all.
	dids := []string{"did:plc:a", "did:plc:b", "did:plc:a", "not-a-did"}
	for i := 0; i < 10; i++ {
		dids = append(dids, "did:plc:extra"+string(rune('a'+i)))
	}
	got := profilesOf(t, srv, dids...)
	if len(got) > profilesMaxDIDs {
		t.Errorf("%d profiles returned, cap is %d", len(got), profilesMaxDIDs)
	}
	for _, d := range seen {
		if d == "not-a-did" {
			t.Error("a non-DID was sent upstream")
		}
	}
	counts := map[string]int{}
	for _, d := range seen {
		counts[d]++
	}
	for d, n := range counts {
		if n > 1 {
			t.Errorf("%s asked for %d times in one batch", d, n)
		}
	}
}

func TestProfilesAreCachedAndExpire(t *testing.T) {
	calls := 0
	appView := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"profiles":[{"did":"did:plc:alice","handle":"alice.test","displayName":"Alice"}]}`))
	}))
	t.Cleanup(appView.Close)

	srv := server(t, newStub(t, nil))
	srv.SearchBase = appView.URL
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	srv.now = func() time.Time { return now }

	profilesOf(t, srv, "did:plc:alice")
	profilesOf(t, srv, "did:plc:alice")
	if calls != 1 {
		t.Errorf("upstream asked %d times for a cached name", calls)
	}
	now = now.Add(2 * profilesTTL)
	profilesOf(t, srv, "did:plc:alice")
	if calls != 2 {
		t.Errorf("stale name was reused: %d calls", calls)
	}
}
