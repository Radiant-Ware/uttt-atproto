package feed

import (
	"strings"
	"testing"
)

// The frame below is the shape the Jetstream documentation shows for a commit: a message
// envelope around a typed payload, with the record already decoded.
const commitFrame = `{"$type":"message","payload":{"$type":"network.bsky.jetstream.subscribeEvents#commit","did":"did:plc:7e6kocyzb77xkncplrkoojej","seq":24664288881,"time":"2026-08-13T06:47:43.959305Z","operation":"create","collection":"net.radiantware.uttt.move","rkey":"3msx2efqdxs27","rev":"3msx2efqjtc27","cid":"bafyreigwnxqttkhzha2ig4io6wwht3qiugtor4ruglceyfdbnyq53a55fe","record":{"$type":"net.radiantware.uttt.move","game":"at://did:plc:jsnc76lyzlz7n6xi5ycywqe7/net.radiantware.uttt.game/3n4c4dv7a2227","turn":0,"board":4,"cell":4,"createdAt":"2026-12-10T01:42:01.000Z"}}}`

func TestParseCommit(t *testing.T) {
	env, err := ParseEnvelope([]byte(commitFrame))
	if err != nil {
		t.Fatalf("envelope: %v", err)
	}
	if env.Type != "message" {
		t.Fatalf("type %q", env.Type)
	}
	e, ok, err := ParseCommit(env.Payload)
	if err != nil || !ok {
		t.Fatalf("commit: ok=%v err=%v", ok, err)
	}
	if e.Seq != 24664288881 || e.Operation != "create" || e.Collection != CollectionMove {
		t.Fatalf("event %+v", e)
	}
	if got := e.Key(); got != "at://did:plc:7e6kocyzb77xkncplrkoojej/net.radiantware.uttt.move/3msx2efqdxs27" {
		t.Fatalf("key %q", got)
	}
	var rec struct {
		Turn  int `json:"turn"`
		Board int `json:"board"`
	}
	if err := jsonUnmarshal(e.Record, &rec); err != nil || rec.Turn != 0 || rec.Board != 4 {
		t.Fatalf("record %s", e.Record)
	}
}

func TestParseCommitRejectsOtherPayloads(t *testing.T) {
	account := `{"$type":"network.bsky.jetstream.subscribeEvents#account","did":"did:plc:x","seq":5,"active":false}`
	if _, ok, err := ParseCommit([]byte(account)); ok || err != nil {
		t.Fatalf("account payload: ok=%v err=%v", ok, err)
	}
	if _, ok, err := ParseCommit([]byte(`{"$type":"network.bsky.jetstream.subscribeEvents#commit","did":"did:plc:x"}`)); ok || err == nil {
		t.Fatalf("incomplete commit was accepted")
	}
	if _, _, err := ParseCommit([]byte(`not json`)); err == nil {
		t.Fatal("garbage accepted")
	}
	if _, err := ParseEnvelope([]byte(`not json`)); err == nil {
		t.Fatal("garbage envelope accepted")
	}
}

func TestWanted(t *testing.T) {
	if !Wanted(CollectionGame) || !Wanted(CollectionMove) {
		t.Error("our own collections are not wanted")
	}
	if Wanted("app.bsky.feed.post") {
		t.Error("a stranger's collection is wanted")
	}
}

func TestSubscribeURL(t *testing.T) {
	u := SubscribeURL("wss://jetstream.us-east.bsky.network/", 42)
	for _, want := range []string{"network.bsky.jetstream.subscribeEvents",
		"collections=" + CollectionMove, "collections=" + CollectionGame, "kinds=commit", "cursor=42"} {
		if !strings.Contains(u, want) {
			t.Errorf("%q missing from %s", want, u)
		}
	}
	if strings.Contains(SubscribeURL("wss://h", 0), "cursor=") {
		t.Error("cursor 0 should not be sent")
	}
}
