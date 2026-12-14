// Package lexicon holds the Go types for this project's Lexicons, which live in
// lexicons/ and are the source of truth. The types are written by hand rather
// than generated: the generated code imports indigo (and, through it, Go 1.27),
// which would put a large dependency tree in a module that otherwise has none.
// See docs/DECISIONS.md, PROTOCOL-5. `lexicons/build.json` is the input
// lexgen needs if that trade is ever revisited.
package lexicon

// NSIDs of the records and query methods this service defines.
const (
	NSIDGame        = "net.radiantware.uttt.game"
	NSIDMove        = "net.radiantware.uttt.move"
	NSIDGetGame     = "net.radiantware.uttt.getGame"
	NSIDListMyGames = "net.radiantware.uttt.listMyGames"
	NSIDGetChain    = "net.radiantware.uttt.getChain"
	NSIDResult      = "net.radiantware.uttt.result"
)

// StrongRef is com.atproto.repo.strongRef: a record's AT-URI together with the
// CID it had when it was referenced. `prev` is one of these rather than a bare
// CID, because a CID does not say where the record lives.
type StrongRef struct {
	URI string `json:"uri" cbor:"uri"`
	CID string `json:"cid" cbor:"cid"`
}

// Game is the net.radiantware.uttt.game record: written once by the challenger,
// never updated. There is no status field; a game's status is derived from its
// move chain, so it cannot be asserted by one player about the other.
type Game struct {
	Type      string `json:"$type,omitempty" cbor:"$type,omitempty"`
	Opponent  string `json:"opponent" cbor:"opponent"`
	CreatedAt string `json:"createdAt" cbor:"createdAt"`
}

// Move is the net.radiantware.uttt.move record: one move, written by its author
// into that author's own repository, citing the previous move.
type Move struct {
	Type      string     `json:"$type,omitempty" cbor:"$type,omitempty"`
	Game      string     `json:"game" cbor:"game"`
	Turn      int        `json:"turn" cbor:"turn"`
	Board     int        `json:"board" cbor:"board"`
	Cell      int        `json:"cell" cbor:"cell"`
	Prev      *StrongRef `json:"prev,omitempty" cbor:"prev,omitempty"`
	CreatedAt string     `json:"createdAt" cbor:"createdAt"`
}

// Result is the net.radiantware.uttt.result record: one player's receipt for one finished
// match, written into that player's own repository. The record key is the match id, so a
// retry overwrites this player's receipt instead of publishing a second one.
//
// A receipt is evidence, not authority: the match actor decided the game. Two receipts of
// one match must agree — mirrored opponents and roles, the same outcome, move count and
// transcript — and `internal/rating` is what decides whether they do.
type Result struct {
	Type       string `json:"$type,omitempty" cbor:"$type,omitempty"`
	Match      string `json:"match" cbor:"match"`
	Opponent   string `json:"opponent" cbor:"opponent"`
	Role       string `json:"role" cbor:"role"`
	Outcome    string `json:"outcome" cbor:"outcome"`
	Moves      int    `json:"moves" cbor:"moves"`
	Transcript string `json:"transcript" cbor:"transcript"`
	// Signature is the match actor's signature over the receipt's statement. Optional in the
	// schema because records written before it existed cannot gain one, and required in
	// practice because a receipt without a valid one is not believed.
	Signature string `json:"signature,omitempty" cbor:"signature,omitempty"`
	EndedAt   string `json:"endedAt" cbor:"endedAt"`
}
