// Package directory resolves a DID to what the interface shows: a handle, and the PDS that
// serves the account.
//
// It reads DID documents rather than an index, which is the point: a player on their own PDS
// is not in any AppView's index, and still deserves a name. The Bluesky AppView is asked first
// where it works (it also carries display names); this is the floor beneath it.
package directory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Info is what a DID document says about an account.
type Info struct {
	DID    string `json:"did"`
	Handle string `json:"handle,omitempty"`
	PDS    string `json:"pds,omitempty"`
}

// Resolver reads DID documents and remembers them. Handles and PDS endpoints change rarely,
// so a miss is worth caching for much longer than a display name.
type Resolver struct {
	// Base is the PLC directory; empty means https://plc.directory.
	Base string
	// HTTP is the client used; nil means http.DefaultClient.
	HTTP *http.Client
	// TTL is how long a resolved document is reused; zero means one hour.
	TTL time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	entries map[string]entry
}

type entry struct {
	info Info
	at   time.Time
}

func (r *Resolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Resolve returns what the DID document says. An error means the document could not be read;
// callers fall back to the DID itself, which is always displayable.
func (r *Resolver) Resolve(ctx context.Context, did string) (Info, error) {
	if r.mu.Lock(); true {
		if e, ok := r.entries[did]; ok && r.now().Sub(e.at) < r.ttl() {
			r.mu.Unlock()
			return e.info, nil
		}
		r.mu.Unlock()
	}

	url, err := r.documentURL(did)
	if err != nil {
		return Info{DID: did}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Info{DID: did}, err
	}
	client := r.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return Info{DID: did}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Info{DID: did}, fmt.Errorf("directory: %s: %s", did, resp.Status)
	}
	var doc struct {
		ID          string   `json:"id"`
		AlsoKnownAs []string `json:"alsoKnownAs"`
		Service     []struct {
			ID              string `json:"id"`
			ServiceEndpoint string `json:"serviceEndpoint"`
		} `json:"service"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return Info{DID: did}, fmt.Errorf("directory: %s: %w", did, err)
	}

	info := Info{DID: did}
	for _, aka := range doc.AlsoKnownAs {
		if strings.HasPrefix(aka, "at://") {
			info.Handle = strings.TrimPrefix(aka, "at://")
			break
		}
	}
	for _, svc := range doc.Service {
		if strings.HasSuffix(svc.ID, "#atproto_pds") {
			info.PDS = svc.ServiceEndpoint
			break
		}
	}

	r.mu.Lock()
	if r.entries == nil {
		r.entries = map[string]entry{}
	}
	r.entries[did] = entry{info: info, at: r.now()}
	r.mu.Unlock()
	return info, nil
}

func (r *Resolver) ttl() time.Duration {
	if r.TTL > 0 {
		return r.TTL
	}
	return time.Hour
}

func (r *Resolver) documentURL(did string) (string, error) {
	switch {
	case strings.HasPrefix(did, "did:plc:"):
		base := r.Base
		if base == "" {
			base = "https://plc.directory"
		}
		return strings.TrimSuffix(base, "/") + "/" + did, nil
	case strings.HasPrefix(did, "did:web:"):
		host := strings.TrimPrefix(did, "did:web:")
		host = strings.ReplaceAll(host, ":", "/")
		return "https://" + host + "/.well-known/did.json", nil
	default:
		return "", fmt.Errorf("directory: unsupported DID method in %q", did)
	}
}
