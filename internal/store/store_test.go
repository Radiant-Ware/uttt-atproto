package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/game"
	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
	"github.com/radiant-ware/uttt-atproto/internal/rules"
)

// newTestStore needs TEST_DATABASE_URL — a database with migrations/0001 applied, never
// the one the appview uses. Without it the test skips, so `go test ./...` stays green on
// a machine with no Postgres and in CI without a database service.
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
	if _, err := s.pool.Exec(ctx, `truncate games, moves, game_forks, indexer_cursor`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}

const (
	gameURI   = "at://did:plc:x/net.radiantware.uttt.game/3k"
	moveURI   = "at://did:plc:x/net.radiantware.uttt.move/3m"
	secondURI = "at://did:plc:y/net.radiantware.uttt.move/3n"
)

func aGame() lexicon.Game {
	return lexicon.Game{Type: lexicon.NSIDGame, Opponent: "did:plc:y",
		CreatedAt: "2026-12-10T00:00:00.000Z"}
}

func aMove(turn, board, cell int, prev *lexicon.StrongRef) lexicon.Move {
	return lexicon.Move{Type: lexicon.NSIDMove, Game: gameURI, Turn: turn, Board: board,
		Cell: cell, Prev: prev, CreatedAt: "2026-12-10T00:01:00.000Z"}
}

func TestPutGameIsIdempotent(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		inserted, err := s.PutGame(ctx, gameURI, "bafy1", aGame())
		if err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
		if i == 0 && !inserted {
			t.Error("first put reported no insert")
		}
	}
	g, err := s.Game(ctx, gameURI)
	if err != nil {
		t.Fatalf("game: %v", err)
	}
	if g.Challenger != "did:plc:x" || g.Opponent != "did:plc:y" {
		t.Fatalf("game %+v", g)
	}
	if got := g.CreatedAt.UTC().Format(time.RFC3339); got != "2026-12-10T00:00:00Z" {
		t.Fatalf("createdAt %s", got)
	}
}

func TestGameNotFound(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Game(context.Background(), gameURI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestPutMoveIsIdempotentAndCountsOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.PutGame(ctx, gameURI, "bafy1", aGame()); err != nil {
		t.Fatal(err)
	}
	prev, _ := s.PutMove(ctx, moveURI, "bafy2", aMove(0, 4, 4, nil))
	if !prev {
		t.Fatal("first move reported as already indexed")
	}
	again, err := s.PutMove(ctx, moveURI, "bafy2", aMove(0, 4, 4, nil))
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Error("a redelivered move was counted twice")
	}
	moves, err := s.MovesForGame(ctx, gameURI)
	if err != nil || len(moves) != 1 {
		t.Fatalf("moves: %d, %v", len(moves), err)
	}
	if moves[0].Value.Prev != nil || moves[0].CID != "bafy2" {
		t.Fatalf("move %+v", moves[0])
	}
	var count int
	if err := s.pool.QueryRow(ctx, `select move_count from games where at_uri = $1`, gameURI).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("move_count %d, want 1", count)
	}
}

func TestPutMoveKeepsPrev(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.PutGame(ctx, gameURI, "bafy1", aGame()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutMove(ctx, moveURI, "bafy2", aMove(0, 4, 4, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutMove(ctx, secondURI, "bafy3",
		aMove(1, 4, 0, &lexicon.StrongRef{URI: moveURI, CID: "bafy2"})); err != nil {
		t.Fatal(err)
	}
	moves, err := s.MovesForGame(ctx, gameURI)
	if err != nil || len(moves) != 2 {
		t.Fatalf("moves: %d, %v", len(moves), err)
	}
	var found bool
	for _, m := range moves {
		if m.URI == secondURI {
			found = true
			if m.Value.Prev == nil || m.Value.Prev.CID != "bafy2" || m.Value.Prev.URI != moveURI {
				t.Fatalf("prev round trip failed: %+v", m.Value.Prev)
			}
		}
	}
	if !found {
		t.Fatal("second move missing")
	}
}

func TestEnsureGameThenReconcile(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	created := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	if err := s.EnsureGame(ctx, gameURI, created); err != nil {
		t.Fatal(err)
	}
	g, err := s.Game(ctx, gameURI)
	if err != nil {
		t.Fatal(err)
	}
	if g.Challenger != "did:plc:x" || g.Opponent != "" {
		t.Fatalf("stub %+v", g)
	}
	if _, err := s.PutGame(ctx, gameURI, "bafy1", aGame()); err != nil {
		t.Fatal(err)
	}
	g, err = s.Game(ctx, gameURI)
	if err != nil || g.Opponent != "did:plc:y" {
		t.Fatalf("reconciled %+v, %v", g, err)
	}
}

func TestGamesForActor(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.PutGame(ctx, gameURI, "bafy1", aGame()); err != nil {
		t.Fatal(err)
	}
	other := "at://did:plc:z/net.radiantware.uttt.game/3o"
	if _, err := s.PutGame(ctx, other, "bafy9", lexicon.Game{Opponent: "did:plc:x",
		CreatedAt: "2026-12-10T02:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	// x is challenger of the first game and opponent of the second; y and z are each in
	// exactly one.
	for did, want := range map[string]int{"did:plc:x": 2, "did:plc:y": 1, "did:plc:z": 1} {
		games, err := s.GamesForActor(ctx, did, 0)
		if err != nil {
			t.Fatalf("%s: %v", did, err)
		}
		if len(games) != want {
			t.Errorf("%s sees %d games, want %d", did, len(games), want)
		}
	}
	none, err := s.GamesForActor(ctx, "did:plc:nobody", 0)
	if err != nil || len(none) != 0 {
		t.Fatalf("stranger sees %d games, %v", len(none), err)
	}
}

func TestCursor(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, ok, err := s.Cursor(ctx, "jetstream"); err != nil || ok {
		t.Fatalf("empty cursor: ok=%v err=%v", ok, err)
	}
	if err := s.SaveCursor(ctx, "jetstream", 42); err != nil {
		t.Fatal(err)
	}
	seq, ok, err := s.Cursor(ctx, "jetstream")
	if err != nil || !ok || seq != 42 {
		t.Fatalf("seq=%d ok=%v err=%v", seq, ok, err)
	}
	if err := s.SaveCursor(ctx, "jetstream", 99); err != nil {
		t.Fatal(err)
	}
	if seq, _, _ := s.Cursor(ctx, "jetstream"); seq != 99 {
		t.Fatalf("cursor did not advance: %d", seq)
	}
}

func TestStoreFeedsResolve(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.PutGame(ctx, gameURI, "bafy1", aGame()); err != nil {
		t.Fatal(err)
	}
	first, err := s.PutMove(ctx, moveURI, "bafy2", aMove(0, 4, 4, nil))
	if err != nil || !first {
		t.Fatalf("put move: %v %v", first, err)
	}
	g, _ := s.Game(ctx, gameURI)
	moves, err := s.MovesForGame(ctx, gameURI)
	if err != nil {
		t.Fatal(err)
	}
	v, err := game.Resolve(g, moves, time.Now())
	if err != nil {
		t.Fatalf("resolve from the store: %v", err)
	}
	if v.MoveCount != 1 {
		t.Fatalf("view %+v", v)
	}
	if v.State.Turn != rules.O {
		t.Fatalf("turn is %v after X's move, want O", v.State.Turn)
	}
	if !v.YourTurn("did:plc:y") || v.YourTurn("did:plc:x") {
		t.Fatalf("yourTurn is wrong for %+v", v.Game)
	}
}
