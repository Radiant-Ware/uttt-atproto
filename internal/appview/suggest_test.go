package appview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// stubAppView stands in for public.api.bsky.app and counts what it was asked.
func stubAppView(t *testing.T, bodies map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/app.bsky.actor.searchActorsTypeahead") {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query().Get("q")
		asked = append(asked, q)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(bodies[q]))
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

func suggest(t *testing.T, srv *Server, q string) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"/api/handle-suggest?q="+url.QueryEscape(q), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Actors []map[string]any `json:"actors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	return body.Actors
}

func TestSuggestionsComeFromTheAppView(t *testing.T) {
	upstream, _ := stubAppView(t, map[string]string{
		"wick": `{"actors":[{"did":"did:plc:wicked","handle":"wicked.bsky.social","displayName":"Wicked"},
		                    {"did":"did:plc:w2","handle":"wicked2.bsky.social"}]}`,
	})
	srv := server(t, newStub(t, nil))
	srv.SearchBase = upstream.URL
	actors := suggest(t, srv, "wick")
	if len(actors) != 2 {
		t.Fatalf("%d suggestions", len(actors))
	}
	if actors[0]["handle"] != "wicked.bsky.social" || actors[0]["did"] != "did:plc:wicked" {
		t.Errorf("first suggestion %v", actors[0])
	}
}

func TestADIDIsNeverTypedAheadFor(t *testing.T) {
	upstream, asked := stubAppView(t, map[string]string{})
	srv := server(t, newStub(t, nil))
	srv.SearchBase = upstream.URL
	// A DID is already an identity; asking a search engine about it would leak it for nothing.
	for _, q := range []string{"did:plc:jsnc76lyzlz7n6xi5ycywqe7", "DID:web:example.com", "d"} {
		if actors := suggest(t, srv, q); len(actors) != 0 {
			t.Errorf("%q produced suggestions: %v", q, actors)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("upstream was asked about %v", *asked)
	}
}

func TestSuggestionsAreCachedAndBounded(t *testing.T) {
	upstream, asked := stubAppView(t, map[string]string{
		"wick": `{"actors":[{"did":"did:plc:wicked","handle":"wicked.bsky.social"}]}`,
	})
	srv := server(t, newStub(t, nil))
	srv.SearchBase = upstream.URL
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	srv.now = func() time.Time { return now }
	for i := 0; i < 4; i++ {
		suggest(t, srv, "wick")
	}
	if len(*asked) != 1 {
		t.Errorf("upstream asked %d times for one prefix", len(*asked))
	}
	// A minute later the cache is stale and the answer is fetched again.
	now = now.Add(2 * time.Minute)
	suggest(t, srv, "wick")
	if len(*asked) != 2 {
		t.Errorf("stale cache was reused: %d upstream calls", len(*asked))
	}
}

func TestAnUpstreamFailureIsAnEmptyList(t *testing.T) {
	srv := server(t, newStub(t, nil))
	srv.SearchBase = "http://127.0.0.1:1" // nothing listens there
	if actors := suggest(t, srv, "wick"); len(actors) != 0 {
		t.Fatalf("a dead upstream produced %v", actors)
	}
	broken, _ := stubAppView(t, map[string]string{"wick": "not json"})
	srv2 := server(t, newStub(t, nil))
	srv2.SearchBase = broken.URL
	if actors := suggest(t, srv2, "wick"); len(actors) != 0 {
		t.Fatalf("garbage produced %v", actors)
	}
}
