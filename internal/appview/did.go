package appview

import (
	"crypto/ed25519"
	"net/http"
	"strings"

	"github.com/radiant-ware/uttt-atproto/internal/receipt"
)

// serveDID publishes did:web:uttt.wickd.xyz.
//
// The audience every service token names — did:web:uttt.wickd.xyz#uttt_game — is a fragment of
// this document, so the fragment means something: `#uttt_game` is the game runtime, and
// `#uttt_receipt` is the key that signs result receipts. A player's receipt can therefore be
// checked against an identity that resolves the way the rest of atproto does, instead of
// against a URL this service happens to serve.
func (s *Server) serveDID(w http.ResponseWriter) {
	host := strings.TrimPrefix(strings.TrimPrefix(s.PublicURL, "https://"), "http://")
	did := "did:web:" + host

	var methods []map[string]any
	// The current key, by id, as a multikey. A set with several keys publishes all of them,
	// which is what lets a rotation be visible before the old receipts age out.
	for _, id := range s.ReceiptKeys.IDs() {
		pub := s.ReceiptKeys[id]
		if len(pub) != ed25519.PublicKeySize {
			continue
		}
		multikey, err := receipt.Multikey(pub)
		if err != nil {
			continue
		}
		methods = append(methods, map[string]any{
			"id":                 "#" + id,
			"type":               "Multikey",
			"controller":         did,
			"publicKeyMultibase": multikey,
		})
	}

	services := []map[string]any{}
	if s.Rivet != nil && s.Rivet.PublicURL != "" {
		services = append(services, map[string]any{
			"id":              "#uttt_game",
			"type":            "UtttGameService",
			"serviceEndpoint": s.Rivet.PublicURL,
		})
	}

	doc := map[string]any{
		"@context": []string{
			"https://www.w3.org/ns/did/v1",
			"https://w3id.org/security/multikey/v1",
		},
		"id": did,
	}
	if len(services) > 0 {
		doc["service"] = services
	}
	if len(methods) > 0 {
		doc["verificationMethod"] = methods
		doc["assertionMethod"] = func() []string {
			ids := make([]string, 0, len(methods))
			for _, m := range methods {
				ids = append(ids, did+m["id"].(string))
			}
			return ids
		}()
	}
	writeJSON(w, doc)
}
