package feed

import (
	"strings"
	"testing"
)

// The frame below is the shape the Jetstream documentation shows for a commit: a message
// envelope around a typed payload, with the record already decoded. This one is a receipt.
const commitFrame = `{"$type":"message","payload":{"$type":"network.bsky.jetstream.subscribeEvents#commit","did":"did:plc:7e6kocyzb77xkncplrkoojej","seq":24664288881,"time":"2026-12-14T01:27:10.000000Z","operation":"create","collection":"net.radiantware.uttt.result","rkey":"m-1797211626999786092","rev":"3msx2efqjtc27","cid":"bafyreigwnxqttkhzha2ig4io6wwht3qiugtor4ruglceyfdbnyq53a55fe","record":{"$type":"net.radiantware.uttt.result","match":"m-1797211626999786092","opponent":"did:plc:ssv5o47s5g3ghfr6arnrna7n","role":"X","outcome":"oWins","moves":2,"transcript":"817f37ba77a7e6defb80721814f806485d996b855fb526cfe366a148a0b41bb5","signature":"k1.abc","endedAt":"2026-12-14T01:27:09.068Z"}}}`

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
	if e.Seq != 24664288881 || e.Operation != "create" || e.Collection != CollectionResult {
		t.Fatalf("event %+v", e)
	}
	if got := e.Key(); got != "at://did:plc:7e6kocyzb77xkncplrkoojej/net.radiantware.uttt.result/m-1797211626999786092" {
		t.Fatalf("key %q", got)
	}
	var rec struct {
		Match      string `json:"match"`
		Transcript string `json:"transcript"`
		Signature  string `json:"signature"`
	}
	if err := jsonUnmarshal(e.Record, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Match == "" || len(rec.Transcript) != 64 || rec.Signature == "" {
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

func TestOnlyReceiptsAreWanted(t *testing.T) {
	if !Wanted(CollectionResult) {
		t.Error("our own collection is not wanted")
	}
	for _, other := range []string{
		"net.radiantware.uttt.move", // retired: the record chain
		"net.radiantware.uttt.game", // retired with it
		"app.bsky.feed.post",
	} {
		if Wanted(other) {
			t.Errorf("%s is wanted", other)
		}
	}
}

func TestSubscribeURL(t *testing.T) {
	u := SubscribeURL("wss://jetstream.us-east.bsky.network/", 42)
	for _, want := range []string{"network.bsky.jetstream.subscribeEvents",
		"collections=" + CollectionResult, "kinds=commit", "cursor=42"} {
		if !strings.Contains(u, want) {
			t.Errorf("%q missing from %s", want, u)
		}
	}
	if strings.Contains(SubscribeURL("wss://h", 0), "cursor=") {
		t.Error("cursor 0 should not be sent")
	}
	// One collection, not three: the tail should never ask Jetstream to wake it for the
	// retired records.
	if got := strings.Count(u, "collections="); got != 1 {
		t.Errorf("%d collection parameters in %s", got, u)
	}
}
