package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
)

// newTestStore needs TEST_DATABASE_URL — a database with the migrations applied, never the
// one the appview uses. Without it the test skips, so `go test ./...` stays green on a machine
// with no Postgres and in CI without a database service.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(s.Close)
	if _, err := s.pool.Exec(ctx, `truncate results, players, indexer_cursor`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}

const (
	resultXURI = "at://did:plc:x/net.radiantware.uttt.result/m-1"
	resultOURI = "at://did:plc:y/net.radiantware.uttt.result/m-1"
)

func aResult(match, opponent, role, outcome, transcript string, moves int, endedAt string) lexicon.Result {
	return lexicon.Result{Type: lexicon.NSIDResult, Match: match, Opponent: opponent, Role: role,
		Outcome: outcome, Moves: moves, Transcript: transcript, Signature: "k1.sig ",
		EndedAt: endedAt}
}

func TestCursorRoundTrips(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, ok, err := s.Cursor(ctx, "jetstream"); err != nil || ok {
		t.Fatalf("cursor before any save: ok=%v err=%v", ok, err)
	}
	if err := s.SaveCursor(ctx, "jetstream", 42); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Cursor(ctx, "jetstream")
	if err != nil || !ok || got != 42 {
		t.Fatalf("cursor %d ok=%v err=%v", got, ok, err)
	}
}

func TestPlayersAreListedOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := s.AddPlayer(ctx, "did:plc:x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddPlayer(ctx, "did:plc:y"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Players(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "did:plc:x" || got[1] != "did:plc:y" {
		t.Fatalf("players %v", got)
	}
}

func TestPutResultStoresBothSidesOfOneMatch(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	x := aResult("m-1", "did:plc:y", "X", "xWins", "h1", 7, "2026-12-13T12:00:00.000Z")
	o := aResult("m-1", "did:plc:x", "O", "xWins", "h1", 7, "2026-12-13T12:00:01.000Z")
	if _, err := s.PutResult(ctx, resultXURI, "bafy1", x); err != nil {
		t.Fatalf("put x: %v", err)
	}
	if _, err := s.PutResult(ctx, resultOURI, "bafy2", o); err != nil {
		t.Fatalf("put o: %v", err)
	}
	got, err := s.AllResults(ctx)
	if err != nil {
		t.Fatalf("all: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("%d receipts, want 2", len(got))
	}
	for _, r := range got {
		if r.Match != "m-1" || r.Transcript != "h1" || r.Moves != 7 || r.Signature == "" {
			t.Errorf("receipt %+v", r)
		}
		if r.Author != "did:plc:x" && r.Author != "did:plc:y" {
			t.Errorf("author must come from the record's URI, got %q", r.Author)
		}
	}
}

func TestPutResultRepublishedOverwritesTheSameReceipt(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	// The record key is the match id, so a client that fixes its receipt publishes at the
	// same key: one row, updated, not two.
	first := aResult("m-1", "did:plc:y", "X", "xWins", "wrong", 7, "2026-12-13T12:00:00.000Z")
	if _, err := s.PutResult(ctx, resultXURI, "bafy1", first); err != nil {
		t.Fatal(err)
	}
	second := aResult("m-1", "did:plc:y", "X", "xWins", "right", 7, "2026-12-13T12:00:05.000Z")
	if _, err := s.PutResult(ctx, resultXURI, "bafy2", second); err != nil {
		t.Fatal(err)
	}
	got, err := s.AllResults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("%d rows after a republish, want 1", len(got))
	}
	if got[0].Transcript != "right" || got[0].CID != "bafy2" {
		t.Errorf("the newer receipt should win: %+v", got[0])
	}
}

func TestResultsForActorReturnsBothSidesOfTheirMatches(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.PutResult(ctx, resultXURI, "b1", aResult("m-1", "did:plc:y", "X", "xWins", "h1", 7, "2026-12-13T12:00:00.000Z")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutResult(ctx, resultOURI, "b2", aResult("m-1", "did:plc:x", "O", "xWins", "h1", 7, "2026-12-13T12:00:01.000Z")); err != nil {
		t.Fatal(err)
	}
	// An unrelated match, which must not leak into either player's view.
	other := "at://did:plc:z/net.radiantware.uttt.result/m-2"
	if _, err := s.PutResult(ctx, other, "b3", aResult("m-2", "did:plc:w", "X", "draw", "h2", 81, "2026-12-13T13:00:00.000Z")); err != nil {
		t.Fatal(err)
	}
	for _, did := range []string{"did:plc:x", "did:plc:y"} {
		got, err := s.ResultsForActor(ctx, did, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("%s sees %d receipts, want 2", did, len(got))
		}
		for _, r := range got {
			if r.Match != "m-1" {
				t.Errorf("%s sees another match: %+v", did, r)
			}
		}
	}
	if got, _ := s.ResultsForActor(ctx, "did:plc:nobody", 10); len(got) != 0 {
		t.Errorf("a stranger sees %d receipts", len(got))
	}
}

func TestDeleteResultLeavesTheOtherSide(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.PutResult(ctx, resultXURI, "b1", aResult("m-1", "did:plc:y", "X", "xWins", "h1", 7, "2026-12-13T12:00:00.000Z")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutResult(ctx, resultOURI, "b2", aResult("m-1", "did:plc:x", "O", "xWins", "h1", 7, "2026-12-13T12:00:01.000Z")); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteResult(ctx, resultXURI); err != nil {
		t.Fatal(err)
	}
	got, err := s.AllResults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Author != "did:plc:y" {
		t.Fatalf("deleting one side should leave the other: %+v", got)
	}
}

func TestPutResultRejectsAMalformedReceipt(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	bad := aResult("m-1", "did:plc:y", "Q", "xWins", "h1", 7, "2026-12-13T12:00:00.000Z")
	if _, err := s.PutResult(ctx, resultXURI, "b1", bad); err == nil {
		t.Fatal("a role outside X and O must not be stored")
	}
	if _, err := s.PutResult(ctx, resultXURI, "b1", aResult("m-1", "did:plc:y", "X", "xWins", "h1", 82, "2026-12-13T12:00:00.000Z")); err == nil {
		t.Fatal("more than 81 moves must not be stored")
	}
	if _, err := s.PutResult(ctx, resultXURI, "b1", aResult("m-1", "did:plc:y", "X", "xWins", "h1", 7, "not a time")); err == nil {
		t.Fatal("an unparsable endedAt must not be stored")
	}
}

func TestPurgeAccountTakesItsReceiptsAndLeavesTheOpponents(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.PutResult(ctx, resultXURI, "b1", aResult("m-1", "did:plc:y", "X", "xWins", "h1", 7, "2026-12-13T12:00:00.000Z")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutResult(ctx, resultOURI, "b2", aResult("m-1", "did:plc:x", "O", "xWins", "h1", 7, "2026-12-13T12:00:01.000Z")); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPlayer(ctx, "did:plc:x"); err != nil {
		t.Fatal(err)
	}
	if err := s.PurgeAccount(ctx, "did:plc:x"); err != nil {
		t.Fatal(err)
	}
	got, err := s.AllResults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Author != "did:plc:y" {
		t.Fatalf("purging x should leave y's receipt alone: %+v", got)
	}
	players, err := s.Players(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(players) != 0 {
		t.Errorf("purged player still listed: %v", players)
	}
}

func TestTheHeartbeatIsSeparateFromTheCursor(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	// An idle indexer has a heartbeat and no cursor movement at all; the health check has to
	// be able to tell that apart from a dead one.
	if err := s.TouchHeartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := s.Counts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.CursorSeq != 0 {
		t.Errorf("cursor moved without an event: %+v", c)
	}
	if c.CursorUpdated.IsZero() || time.Since(c.CursorUpdated) > time.Minute {
		t.Errorf("heartbeat did not record a fresh time: %+v", c)
	}
}
