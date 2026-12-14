package appview

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// handleSuggest answers the login page while somebody types a handle.
//
// It is a proxy rather than a direct call from the page: the browser would hit CORS, an
// unthrottled endpoint and no cache, and the search belongs next to the other rate-limited
// things this service does. Bluesky's public AppView serves `searchActorsTypeahead` without
// authentication — it is the only sensible source for "accounts like this one", since our own
// players table has two rows in it.
const (
	suggestMinRunes = 2
	suggestTTL      = time.Minute
	suggestEntries  = 256
)

type suggestion struct {
	DID         string `json:"did"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName,omitempty"`
}

type suggestCache struct {
	mu      sync.Mutex
	entries map[string]suggestEntry
}

type suggestEntry struct {
	actors []suggestion
	at     time.Time
}

func newSuggestCache() *suggestCache { return &suggestCache{entries: map[string]suggestEntry{}} }

func (c *suggestCache) get(key string, now time.Time) ([]suggestion, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) > suggestTTL {
		if ok {
			delete(c.entries, key)
		}
		return nil, false
	}
	return e.actors, true
}

func (c *suggestCache) put(key string, actors []suggestion, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A bounded map: a typeahead is a stream of near-miss prefixes and the cache must not grow
	// with every keystroke anyone ever typed.
	if len(c.entries) >= suggestEntries {
		for k := range c.entries {
			delete(c.entries, k)
			break
		}
	}
	c.entries[key] = suggestEntry{actors: actors, at: now}
}

// serveHandleSuggest looks up accounts by prefix. Suggestions are a convenience: every failure
// — no upstream, slow upstream, odd query — is answered with an empty list, never an error the
// page would have to explain.
func (s *Server) serveHandleSuggest(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) < suggestMinRunes || strings.HasPrefix(strings.ToLower(q), "did:") {
		writeJSON(w, map[string]any{"actors": []suggestion{}})
		return
	}
	now := s.now()
	if actors, ok := s.suggest.get(q, now); ok {
		writeJSON(w, map[string]any{"actors": actors})
		return
	}

	base := s.SearchBase
	if base == "" {
		base = "https://public.api.bsky.app"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(base, "/")+"/xrpc/app.bsky.actor.searchActorsTypeahead?q="+
			url.QueryEscape(q)+"&limit=8", nil)
	if err != nil {
		writeJSON(w, map[string]any{"actors": []suggestion{}})
		return
	}
	req.Header.Set("User-Agent", "uttt-on-atproto")
	resp, err := s.searchClient().Do(req)
	if err != nil {
		writeJSON(w, map[string]any{"actors": []suggestion{}})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeJSON(w, map[string]any{"actors": []suggestion{}})
		return
	}

	var body struct {
		Actors []struct {
			DID         string `json:"did"`
			Handle      string `json:"handle"`
			DisplayName string `json:"displayName"`
		} `json:"actors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		writeJSON(w, map[string]any{"actors": []suggestion{}})
		return
	}
	actors := make([]suggestion, 0, len(body.Actors))
	for _, a := range body.Actors {
		if a.DID == "" || a.Handle == "" {
			continue
		}
		actors = append(actors, suggestion{DID: a.DID, Handle: a.Handle, DisplayName: a.DisplayName})
	}
	s.suggest.put(q, actors, now)
	writeJSON(w, map[string]any{"actors": actors})
}

// searchClient is the HTTP client for the typeahead; tests inject one pointed at a stub.
func (s *Server) searchClient() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return http.DefaultClient
}
