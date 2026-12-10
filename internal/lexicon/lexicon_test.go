package lexicon

import (
	"encoding/json"
	"testing"
)

// The fixtures are records this project really wrote to a PDS; if the structs
// and the Lexicons drift, these fail.
func TestMoveRoundTrip(t *testing.T) {
	const raw = `{"$type":"net.radiantware.uttt.move","game":"at://did:plc:x/net.radiantware.uttt.game/3k",
	"turn":1,"board":4,"cell":0,
	"prev":{"uri":"at://did:plc:x/net.radiantware.uttt.move/3a","cid":"bafyreib"},
	"createdAt":"2026-12-10T01:42:02.000Z"}`
	var m Move
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m.Type != NSIDMove || m.Turn != 1 || m.Board != 4 || m.Cell != 0 {
		t.Fatalf("decoded %+v", m)
	}
	if m.Prev == nil || m.Prev.CID != "bafyreib" {
		t.Fatalf("prev decoded as %+v", m.Prev)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	for _, k := range []string{"$type", "game", "turn", "board", "cell", "prev", "createdAt"} {
		if _, ok := back[k]; !ok {
			t.Errorf("round trip lost %q: %s", k, out)
		}
	}
}

func TestMoveWithoutPrevOmitsIt(t *testing.T) {
	m := Move{Game: "at://g", Turn: 0, Board: 4, Cell: 4, CreatedAt: "2026-12-10T00:00:00Z"}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if _, present := back["prev"]; present {
		t.Errorf("turn 0 must not carry prev: %s", b)
	}
}

func TestGameRoundTrip(t *testing.T) {
	const raw = `{"$type":"net.radiantware.uttt.game","opponent":"did:plc:y","createdAt":"2026-12-10T01:42:00.000Z"}`
	var g Game
	if err := json.Unmarshal([]byte(raw), &g); err != nil {
		t.Fatal(err)
	}
	if g.Opponent != "did:plc:y" || g.Type != NSIDGame {
		t.Fatalf("decoded %+v", g)
	}
	if _, err := json.Marshal(g); err != nil {
		t.Fatal(err)
	}
}
