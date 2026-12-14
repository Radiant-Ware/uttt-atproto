// Package lexicon holds the Go types for this project's Lexicons, which live in lexicons/ and
// are the source of truth. The types are written by hand rather than generated: the generated
// code imports indigo (and, through it, a newer Go), which would put a large dependency tree in
// a module that otherwise has none. See docs/DECISIONS.md, PROTOCOL-5.
//
// Only `result` remains of the original five records. The game and move records that carried
// the record chain are retired — the actor decides matches now — and their records are still on
// the network, unread.
package lexicon

// NSID of the record and of the queries this service defines.
const (
	NSIDResult         = "net.radiantware.uttt.result"
	NSIDGetResults     = "net.radiantware.uttt.getResults"
	NSIDGetProfile     = "net.radiantware.uttt.getProfile"
	NSIDGetLeaderboard = "net.radiantware.uttt.getLeaderboard"
)

// Result is the net.radiantware.uttt.result record: one player's receipt for one finished
// match, written into that player's own repository. The record key is the match id, so a
// retry overwrites this player's receipt instead of publishing a second one.
//
// A receipt is evidence, not authority: the match actor decided the game, and it signs
// (match, outcome, moves, transcript) so the claim can be checked — see internal/receipt.
// Two receipts of one match must agree, and internal/rating is what decides whether they do.
type Result struct {
	Type       string `json:"$type,omitempty" cbor:"$type,omitempty"`
	Match      string `json:"match" cbor:"match"`
	Opponent   string `json:"opponent" cbor:"opponent"`
	Role       string `json:"role" cbor:"role"`
	Outcome    string `json:"outcome" cbor:"outcome"`
	Moves      int    `json:"moves" cbor:"moves"`
	Transcript string `json:"transcript" cbor:"transcript"`
	// Signature is the match actor's signature over the receipt's statement, `<key id>.<base64url>`.
	Signature string `json:"signature,omitempty" cbor:"signature,omitempty"`
	EndedAt   string `json:"endedAt" cbor:"endedAt"`
}
