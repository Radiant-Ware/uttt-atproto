package lexicon

import (
	"encoding/json"
	"testing"
)

// The fixture is a receipt this project really wrote to a PDS; if the struct and the Lexicon
// drift, this fails.
func TestResultRoundTrip(t *testing.T) {
	const raw = `{"$type":"net.radiantware.uttt.result","match":"m-1797211626999786092",
	"opponent":"did:plc:ssv5o47s5g3ghfr6arnrna7n","role":"X","outcome":"oWins","moves":2,
	"transcript":"817f37ba77a7e6defb80721814f806485d996b855fb526cfe366a148a0b41bb5",
	"signature":"k1.VLdE1EX20i4OwNSp5CNK0s7haMrdRO-nViNf9ZKpsMavdYL5yorj17sM7Vf2VpESazegzp2Q0x-wKUnHgQv-Cg",
	"endedAt":"2026-12-14T01:27:09.068Z"}`
	var r Result
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if r.Type != NSIDResult || r.Match != "m-1797211626999786092" || r.Role != "X" {
		t.Fatalf("decoded %+v", r)
	}
	if r.Moves != 2 || len(r.Transcript) != 64 || r.Signature == "" {
		t.Fatalf("decoded %+v", r)
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	for _, k := range []string{"$type", "match", "opponent", "role", "outcome", "moves",
		"transcript", "signature", "endedAt"} {
		if _, ok := back[k]; !ok {
			t.Errorf("round trip lost %q: %s", k, out)
		}
	}
}

func TestAnUnsignedReceiptOmitsTheSignature(t *testing.T) {
	// Records written before signing existed have no signature, and a round trip must not
	// invent one — an empty signature is exactly what makes them unverifiable.
	r := Result{Type: NSIDResult, Match: "m-1", Opponent: "did:plc:o", Role: "O",
		Outcome: "draw", Moves: 81, Transcript: "ab", EndedAt: "2026-12-14T00:00:00.000Z"}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if _, ok := back["signature"]; ok {
		t.Errorf("an empty signature was serialised: %s", out)
	}
}
