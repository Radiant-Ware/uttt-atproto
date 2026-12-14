package appview

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/rating"
	"github.com/radiant-ware/uttt-atproto/internal/receipt"
)

// The key the test server verifies with, and its private half, which stands in for the match
// actor. Every receipt in these tests is signed with it, exactly as the actor would.
var testSeed = func() []byte {
	s, _ := base64.RawURLEncoding.DecodeString("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8")
	return s
}()

var testKey = ed25519.NewKeyFromSeed(testSeed)

func sign(match, outcome string, moves int, transcript string) string {
	return "k1." + base64.RawURLEncoding.EncodeToString(
		ed25519.Sign(testKey, receipt.Statement(match, outcome, moves, transcript)))
}

const (
	alice = "did:plc:alice"
	bob   = "did:plc:bob"
	carol = "did:plc:carol"
)

func aReceipt(author, match, opponent, role, outcome, transcript string, moves, min int) rating.Receipt {
	return rating.Receipt{
		URI: "at://" + author + "/net.radiantware.uttt.result/" + match,
		CID: "bafy" + match, Author: author, Match: match, Opponent: opponent,
		Role: role, Outcome: outcome, Moves: moves, Transcript: transcript,
		Signature: sign(match, outcome, moves, transcript),
		EndedAt:   time.Date(2026, 12, 13, 12, min, 0, 0, time.UTC),
	}
}

// withReceipts is the fixture plus a small history: one agreed match, one that only Alice
// published, and one the two sides disagree about.
func withReceipts(t *testing.T) *fixtureSource {
	t.Helper()
	return newFixture(t, func(s *fixtureSource) {
		s.receipts = []rating.Receipt{
			aReceipt(alice, "m1", bob, "X", "xWins", "h1", 7, 10),
			aReceipt(bob, "m1", alice, "O", "xWins", "h1", 7, 11),
			aReceipt(alice, "m2", carol, "O", "draw", "h2", 81, 20),
			aReceipt(alice, "m3", bob, "X", "xWins", "h3", 5, 30),
			aReceipt(bob, "m3", alice, "O", "xWins", "h4", 5, 31),
		}
	})
}

func TestGetResultsMarksEachReceiptWithWhatItAddsUpTo(t *testing.T) {
	rec, body := call(t, server(t, withReceipts(t)), "/xrpc/net.radiantware.uttt.getResults",
		map[string]string{"actor": alice})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %v", rec.Code, body)
	}
	results := body["results"].([]any)
	if len(results) != 3 {
		t.Fatalf("%d results, want 3: %v", len(results), results)
	}
	// Newest first: m3 (flagged) ended last.
	want := []struct {
		match, status, opponent string
	}{{"m3", "flagged", bob}, {"m2", "unconfirmed", carol}, {"m1", "confirmed", bob}}
	for i, w := range want {
		got := results[i].(map[string]any)
		if got["match"] != w.match || got["status"] != w.status || got["opponent"] != w.opponent {
			t.Errorf("result %d = %v, want %+v", i, got, w)
		}
	}
	if results[0].(map[string]any)["transcript"] != "h3" {
		t.Errorf("a receipt must carry its own transcript, got %v", results[0])
	}
}

func TestGetResultsIsOnlyTheActorsOwnReceipts(t *testing.T) {
	srv := server(t, withReceipts(t))
	// Carol played m2 but published nothing, so she has no receipts — and alice's receipt
	// of that match is still hers to show.
	_, body := call(t, srv, "/xrpc/net.radiantware.uttt.getResults", map[string]string{"actor": carol})
	if n := len(body["results"].([]any)); n != 0 {
		t.Fatalf("carol published nothing, got %d results", n)
	}
	_, body = call(t, srv, "/xrpc/net.radiantware.uttt.getResults", map[string]string{"actor": bob})
	results := body["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("bob published 2 receipts, got %d: %v", len(results), results)
	}
	for _, r := range results {
		got := r.(map[string]any)
		want := map[string]string{"m3": "flagged", "m1": "confirmed"}[got["match"].(string)]
		if want == "" || got["status"] != want {
			t.Errorf("bob's %v, want status %q", got, want)
		}
	}
}

func TestGetResultsRequiresAnActor(t *testing.T) {
	rec, body := call(t, server(t, withReceipts(t)), "/xrpc/net.radiantware.uttt.getResults", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
	if body["error"] != "InvalidRequest" {
		t.Errorf("error %v", body["error"])
	}
}

func TestGetProfileCountsOnlyWhatItBelieves(t *testing.T) {
	_, body := call(t, server(t, withReceipts(t)), "/xrpc/net.radiantware.uttt.getProfile",
		map[string]string{"actor": alice})
	if body["actor"] != alice {
		t.Fatalf("actor %v", body["actor"])
	}
	// m1 confirmed win, m2 unconfirmed draw, m3 flagged and therefore not rated.
	if body["games"] != float64(2) {
		t.Errorf("games %v, want 2", body["games"])
	}
	if body["wins"] != float64(1) || body["draws"] != float64(1) || body["losses"] != float64(0) {
		t.Errorf("record %v", body)
	}
	if body["flagged"] != float64(1) {
		t.Errorf("flagged %v", body["flagged"])
	}
	if body["unconfirmed"] != float64(1) {
		t.Errorf("unconfirmed %v", body["unconfirmed"])
	}
	if body["rating"].(float64) <= 1200 {
		t.Errorf("a win at equal ratings must raise the rating, got %v", body["rating"])
	}
}

func TestGetProfileOfAPlayerWithNoReceipts(t *testing.T) {
	rec, body := call(t, server(t, newFixture(t, nil)), "/xrpc/net.radiantware.uttt.getProfile",
		map[string]string{"actor": alice})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if body["rating"] != float64(1200) || body["games"] != float64(0) {
		t.Errorf("an unrated player should come back at the seed with no games: %v", body)
	}
}

func TestGetLeaderboardOrdersByRatingThenGames(t *testing.T) {
	_, body := call(t, server(t, withReceipts(t)), "/xrpc/net.radiantware.uttt.getLeaderboard", nil)
	players := body["players"].([]any)
	if len(players) != 3 {
		t.Fatalf("%d players: %v", len(players), players)
	}
	first := players[0].(map[string]any)
	if first["actor"] != alice {
		t.Errorf("alice won and drew, so she leads: %v", players)
	}
	// Ratings must be non-increasing down the table.
	last := 1 << 30
	for _, p := range players {
		r := p.(map[string]any)["rating"].(float64)
		if int(r) > last {
			t.Errorf("table is not sorted: %v", players)
		}
		last = int(r)
	}
}

func TestGetLeaderboardHonoursLimit(t *testing.T) {
	_, body := call(t, server(t, withReceipts(t)), "/xrpc/net.radiantware.uttt.getLeaderboard",
		map[string]string{"limit": "1"})
	if n := len(body["players"].([]any)); n != 1 {
		t.Fatalf("%d players with limit 1", n)
	}
}

// The fixture's old chain queries and the new receipt queries share one source; a server
// whose source has no receipts must still answer, not panic.
func TestReceiptQueriesOnAnEmptyIndex(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	for _, path := range []string{
		"/xrpc/net.radiantware.uttt.getResults?actor=" + alice,
		"/xrpc/net.radiantware.uttt.getLeaderboard",
	} {
		rec, _ := call(t, srv, path[:len(path)], nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

var _ = context.Background

func TestAnUnsignedReceiptIsFlaggedAndRatedByNobody(t *testing.T) {
	// Exactly the forgery: a hand-written record claiming a win against a player who never
	// played. No signature means no evidence, so it cannot confirm itself.
	srv := server(t, newFixture(t, func(s *fixtureSource) {
		s.receipts = []rating.Receipt{{
			URI: "at://" + alice + "/net.radiantware.uttt.result/m-fake", CID: "bafyfake",
			Author: alice, Match: "m-fake", Opponent: bob, Role: "X", Outcome: "xWins",
			Moves: 41, Transcript: "0000000000000000000000000000000000000000000000000000000000000000",
			EndedAt: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
		}}
	}))
	_, body := call(t, srv, "/xrpc/net.radiantware.uttt.getResults", map[string]string{"actor": alice})
	results := body["results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["status"] != "flagged" {
		t.Fatalf("an unsigned receipt must come back flagged: %v", results)
	}
	_, profile := call(t, srv, "/xrpc/net.radiantware.uttt.getProfile", map[string]string{"actor": alice})
	if profile["rating"] != float64(1200) || profile["games"] != float64(0) {
		t.Fatalf("an unsigned receipt moved the rating: %v", profile)
	}
	_, board := call(t, srv, "/xrpc/net.radiantware.uttt.getLeaderboard", nil)
	if players := board["players"].([]any); len(players) != 0 {
		t.Fatalf("the leaderboard listed a forged match: %v", players)
	}
}

func TestTheReceiptKeyIsPublished(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	rec, body := call(t, srv, "/receipt-key.json", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if body["algorithm"] != "ed25519" || body["statement"] != "uttt.receipt/v1" {
		t.Fatalf("key document %v", body)
	}
	keys := body["keys"].([]any)
	if len(keys) != 1 {
		t.Fatalf("keys %v", keys)
	}
	first := keys[0].(map[string]any)
	if first["id"] != "k1" || first["publicKey"] != base64.RawURLEncoding.EncodeToString(testKey.Public().(ed25519.PublicKey)) {
		t.Errorf("published key %v does not match the key the server verifies with", first)
	}
	// With no key configured the endpoint says so rather than publishing an empty one.
	bare := newFixture(t, nil)
	s := New(bare)
	s.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	rec, _ = call(t, s, "/receipt-key.json", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unconfigured key: status %d", rec.Code)
	}
}
