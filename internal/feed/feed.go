// Package feed parses Jetstream v2 events and turns them into the two records this
// project indexes. It knows nothing about the store or the network, so the shape of an
// event can be tested against payloads captured from the real stream.
package feed

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Collections this indexer cares about.
const (
	CollectionGame   = "net.radiantware.uttt.game"
	CollectionMove   = "net.radiantware.uttt.move"
	CollectionResult = "net.radiantware.uttt.result"
)

// Event is one commit from Jetstream: a record being created, updated or deleted in a
// repository.
type Event struct {
	DID        string          `json:"did"`
	Seq        int64           `json:"seq"`
	Operation  string          `json:"operation"`
	Collection string          `json:"collection"`
	Rkey       string          `json:"rkey"`
	CID        string          `json:"cid"`
	Record     json.RawMessage `json:"record"`
	Time       string          `json:"time"`
}

// Key is the record's AT-URI, which is the idempotency key everywhere in this project.
func (e Event) Key() string {
	return "at://" + e.DID + "/" + e.Collection + "/" + e.Rkey
}

// Envelope is what actually arrives on the socket: a message wrapper around a payload
// that is itself typed.
type Envelope struct {
	Type    string          `json:"$type"`
	Payload json.RawMessage `json:"payload"`
}

// ParseEnvelope unwraps a socket frame. Frames that are not messages (errors, info) are
// reported so a caller can log them without treating them as records.
func ParseEnvelope(frame []byte) (Envelope, error) {
	var env Envelope
	if err := json.Unmarshal(frame, &env); err != nil {
		return env, fmt.Errorf("feed: frame: %w", err)
	}
	if env.Type != "message" {
		return env, nil
	}
	return env, nil
}

// ParseCommit reads a commit payload. Account and identity payloads are recognised and
// reported as not-a-commit, because Jetstream delivers them even to a filtered consumer.
func ParseCommit(payload []byte) (Event, bool, error) {
	var e Event
	var head struct {
		Type string `json:"$type"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return e, false, fmt.Errorf("feed: payload: %w", err)
	}
	if !strings.Contains(head.Type, "#commit") && !strings.Contains(head.Type, "commit") {
		return e, false, nil
	}
	if err := json.Unmarshal(payload, &e); err != nil {
		return e, false, fmt.Errorf("feed: commit: %w", err)
	}
	if e.DID == "" || e.Collection == "" || e.Rkey == "" {
		return e, false, fmt.Errorf("feed: commit is missing did, collection or rkey")
	}
	return e, true, nil
}

// Wanted reports whether this event is one of ours.
func Wanted(collection string) bool {
	return collection == CollectionGame || collection == CollectionMove || collection == CollectionResult
}

// SubscribeURL builds the v2 live-tail URL for two collections and an optional cursor.
// collections is the parameter name (not wantedCollections), repeated once per NSID.
func SubscribeURL(host string, cursor int64) string {
	host = strings.TrimSuffix(host, "/")
	u := host + "/xrpc/network.bsky.jetstream.subscribeEvents?collections=" + CollectionGame +
		"&collections=" + CollectionMove + "&collections=" + CollectionResult + "&kinds=commit"
	if cursor > 0 {
		u += fmt.Sprintf("&cursor=%d", cursor)
	}
	return u
}
