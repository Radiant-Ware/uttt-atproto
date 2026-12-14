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

// A name for a DID, in the order a person expects: the display name they chose, their handle,
// and only then the DID. The client renders that order; this endpoint is what fills in the
// first two.
const (
	profilesTTL      = 10 * time.Minute
	profilesMaxDIDs  = 10
	profilesCacheCap = 1024
)

// Profile is one account as the interface shows it.
type Profile struct {
	DID         string `json:"did"`
	Handle      string `json:"handle,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

type profileCache struct {
	mu      sync.Mutex
	entries map[string]profileEntry
}

type profileEntry struct {
	profile Profile
	at      time.Time
}

func newProfileCache() *profileCache { return &profileCache{entries: map[string]profileEntry{}} }

func (c *profileCache) get(did string, now time.Time) (Profile, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[did]
	if !ok || now.Sub(e.at) > profilesTTL {
		if ok {
			delete(c.entries, did)
		}
		return Profile{}, false
	}
	return e.profile, true
}

func (c *profileCache) put(p Profile, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= profilesCacheCap {
		for k := range c.entries {
			delete(c.entries, k)
			break
		}
	}
	c.entries[p.DID] = profileEntry{profile: p, at: now}
}

// serveProfiles names a batch of DIDs. Two sources, in order:
//
//  1. Bluesky's AppView, which knows handles and display names for the accounts it indexes.
//  2. The DID document, for everyone else — a player on their own PDS is in nobody's index and
//     still has a handle in `alsoKnownAs`. That is the floor: a DID always resolves to at
//     least itself, and the interface falls back to it.
//
// Neither source is allowed to fail the request. A missing name is a DID on screen, which is
// what the page showed before any of this existed.
func (s *Server) serveProfiles(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()["actors"]
	seen := map[string]bool{}
	asked := make([]string, 0, len(query))
	for _, did := range query {
		did = strings.TrimSpace(did)
		if !strings.HasPrefix(did, "did:") || seen[did] || len(asked) >= profilesMaxDIDs {
			continue
		}
		seen[did] = true
		asked = append(asked, did)
	}
	if len(asked) == 0 {
		writeJSON(w, map[string]any{"profiles": []Profile{}})
		return
	}

	now := s.now()
	out := make([]Profile, 0, len(asked))
	var missing []string
	for _, did := range asked {
		if p, ok := s.profiles.get(did, now); ok {
			out = append(out, p)
		} else {
			missing = append(missing, did)
			out = append(out, Profile{DID: did})
		}
	}

	if len(missing) > 0 {
		named := s.namesFromAppView(r.Context(), missing)
		for i := range out {
			if p, ok := named[out[i].DID]; ok {
				out[i].Handle = p.Handle
				out[i].DisplayName = p.DisplayName
			}
		}
		// Whatever the AppView did not know, the DID document might.
		for i := range out {
			if out[i].Handle != "" {
				continue
			}
			info, err := s.Directory.Resolve(r.Context(), out[i].DID)
			if err != nil {
				continue
			}
			out[i].Handle = info.Handle
		}
		for _, p := range out {
			if p.Handle != "" || p.DisplayName != "" {
				s.profiles.put(p, now)
			}
		}
	}

	writeJSON(w, map[string]any{"profiles": out})
}

// namesFromAppView asks for the whole batch at once; a DID it does not know is simply absent.
func (s *Server) namesFromAppView(ctx context.Context, dids []string) map[string]Profile {
	found := map[string]Profile{}
	base := s.SearchBase
	if base == "" {
		base = "https://public.api.bsky.app"
	}
	q := url.Values{}
	for _, did := range dids {
		q.Add("actors", did)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(base, "/")+"/xrpc/app.bsky.actor.getProfiles?"+q.Encode(), nil)
	if err != nil {
		return found
	}
	req.Header.Set("User-Agent", "uttt-on-atproto")
	resp, err := s.searchClient().Do(req)
	if err != nil {
		return found
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return found
	}
	var body struct {
		Profiles []struct {
			DID         string `json:"did"`
			Handle      string `json:"handle"`
			DisplayName string `json:"displayName"`
		} `json:"profiles"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return found
	}
	for _, p := range body.Profiles {
		if p.DID == "" {
			continue
		}
		found[p.DID] = Profile{DID: p.DID, Handle: p.Handle, DisplayName: p.DisplayName}
	}
	return found
}
