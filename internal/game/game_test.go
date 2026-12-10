package game

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
	"github.com/radiant-ware/uttt-atproto/internal/rules"
)

type fixture struct {
	Game struct {
		URI   string       `json:"uri"`
		CID   string       `json:"cid"`
		Value lexicon.Game `json:"value"`
	} `json:"game"`
	Moves []struct {
		URI   string       `json:"uri"`
		CID   string       `json:"cid"`
		Value lexicon.Move `json:"value"`
	} `json:"moves"`
}

func load(t *testing.T) (Game, []Record, fixture) {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/spike-game.json")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	created, err := time.Parse(time.RFC3339Nano, f.Game.Value.CreatedAt)
	if err != nil {
		t.Fatalf("game createdAt: %v", err)
	}
	g := Game{URI: f.Game.URI, Challenger: "did:plc:jsnc76lyzlz7n6xi5ycywqe7",
		Opponent: "did:plc:ssv5o47s5g3ghfr6arnrna7n", CreatedAt: created}
	var recs []Record
	for _, m := range f.Moves {
		recs = append(recs, Record{URI: m.URI, CID: m.CID, Value: m.Value})
	}
	return g, recs, f
}

func TestResolveRealGame(t *testing.T) {
	g, recs, _ := load(t)
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) // later than the game, so not abandoned
	v, err := Resolve(g, recs, now)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if v.MoveCount != 57 || len(v.Chain) != 57 {
		t.Fatalf("chain has %d moves, want 57", v.MoveCount)
	}
	if v.State.Result != rules.Draw {
		t.Errorf("result is %v, want Draw", v.State.Result)
	}
	if v.Status != Finished {
		t.Errorf("status is %q, want finished", v.Status)
	}
	if len(v.Legal) != 0 {
		t.Errorf("a finished game offers %d legal moves", len(v.Legal))
	}
	const want = "2cad93b729928516a9b07b2274630fa09dcdfbe1661e99b02613313195c2ee67"
	if got := rules.Fingerprint(v.State); got != want {
		t.Errorf("fingerprint %s, want %s (the state the spike computed while writing)", got, want)
	}
	if !v.LastMove.After(g.CreatedAt) {
		t.Errorf("last move %v is not after the game record %v", v.LastMove, g.CreatedAt)
	}
}

func TestResolveIgnoresOtherGamesMoves(t *testing.T) {
	g, recs, _ := load(t)
	other := append([]Record{}, recs...)
	for i := range other {
		other[i].Value.Game = "at://did:plc:x/net.radiantware.uttt.game/other"
	}
	v, err := Resolve(g, other, time.Now())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if v.MoveCount != 0 || v.Status != Open {
		t.Fatalf("got %d moves, status %q; want an empty open game", v.MoveCount, v.Status)
	}
	if len(v.Legal) != 81 {
		t.Fatalf("an empty game offers %d moves, want 81", len(v.Legal))
	}
}

func TestResolveEmptyGame(t *testing.T) {
	g := Game{URI: "at://did:plc:a/net.radiantware.uttt.game/1", Challenger: "did:plc:a",
		Opponent: "did:plc:b", CreatedAt: time.Now()}
	v, err := Resolve(g, nil, time.Now())
	if err != nil || v.Status != Open || v.MoveCount != 0 {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	if !v.YourTurn("did:plc:a") || v.YourTurn("did:plc:b") {
		t.Error("X (the challenger) moves first, so only the challenger is on turn")
	}
}

func TestResolveAbandoned(t *testing.T) {
	g, recs, _ := load(t)
	// A game with no moves, created eight days ago.
	g2 := g
	g2.URI = "at://did:plc:a/net.radiantware.uttt.game/old"
	g2.CreatedAt = time.Now().Add(-8 * 24 * time.Hour)
	v, err := Resolve(g2, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != Abandoned {
		t.Fatalf("status %q, want abandoned", v.Status)
	}
	// An unfinished game whose last move is eight days old is abandoned too.
	partial := recs[:10]
	if v, err := Resolve(g, partial, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil || v.Status != Abandoned {
		t.Fatalf("stale unfinished game: status %q err %v", v.Status, err)
	}
}

func TestResolveIgnoresThirdPartyMoves(t *testing.T) {
	g, recs, _ := load(t)
	// A stranger writes a move citing this game, claiming to be turn 3.
	spam := Record{
		URI: "at://did:plc:intruder/net.radiantware.uttt.move/3spam",
		CID: "bafyreispam",
		Value: lexicon.Move{Type: lexicon.NSIDMove, Game: g.URI, Turn: 3,
			Board: 0, Cell: 0, CreatedAt: g.CreatedAt.Add(time.Hour).Format(time.RFC3339Nano)},
	}
	v, err := Resolve(g, append(append([]Record{}, recs...), spam), time.Now())
	if err != nil {
		t.Fatalf("a third party's move broke the game: %v", err)
	}
	if v.MoveCount != 57 {
		t.Fatalf("chain has %d moves, want the 57 real ones", v.MoveCount)
	}
}

func TestResolveBrokenChain(t *testing.T) {
	g, recs, _ := load(t)

	t.Run("missing middle move", func(t *testing.T) {
		short := append(append([]Record{}, recs[:10]...), recs[11:]...)
		if _, err := Resolve(g, short, time.Now()); !errors.Is(err, ErrBrokenChain) {
			t.Fatalf("got %v, want ErrBrokenChain", err)
		}
	})

	t.Run("cid that no longer matches", func(t *testing.T) {
		edited := append([]Record{}, recs...)
		edited[20].Value.Prev = &lexicon.StrongRef{URI: recs[19].URI, CID: "bafyreiwrong"}
		if _, err := Resolve(g, edited, time.Now()); !errors.Is(err, ErrBrokenChain) {
			t.Fatalf("got %v, want ErrBrokenChain", err)
		}
	})

	t.Run("turn out of order", func(t *testing.T) {
		edited := append([]Record{}, recs...)
		edited[5].Value.Turn = 9
		if _, err := Resolve(g, edited, time.Now()); !errors.Is(err, ErrBrokenChain) {
			t.Fatalf("got %v, want ErrBrokenChain", err)
		}
	})

	t.Run("move written by the wrong author", func(t *testing.T) {
		edited := append([]Record{}, recs...)
		edited[4].URI = strings.Replace(edited[4].URI, g.Challenger, g.Opponent, 1)
		if _, err := Resolve(g, edited, time.Now()); !errors.Is(err, ErrBrokenChain) {
			t.Fatalf("got %v, want ErrBrokenChain", err)
		}
	})

	t.Run("duplicate record uri", func(t *testing.T) {
		doubled := append(append([]Record{}, recs...), recs[0])
		if _, err := Resolve(g, doubled, time.Now()); !errors.Is(err, ErrBrokenChain) {
			t.Fatalf("got %v, want ErrBrokenChain", err)
		}
	})
}

func TestResolveForked(t *testing.T) {
	g, recs, _ := load(t)

	t.Run("two uncited moves", func(t *testing.T) {
		// A second move for the same turn, citing the same predecessor: one author
		// wrote twice, and nothing cites either copy.
		fork := append([]Record{}, recs...)
		extra := recs[len(recs)-1]
		extra.URI = extra.URI + "fork"
		extra.CID = "bafyreifork"
		extra.Value.Cell = (extra.Value.Cell + 1) % 9 // a different move, not a retry
		fork = append(fork, extra)
		if _, err := Resolve(g, fork, time.Now()); !errors.Is(err, ErrForked) {
			t.Fatalf("got %v, want ErrForked", err)
		}
	})

	t.Run("two first moves", func(t *testing.T) {
		fork := append([]Record{}, recs...)
		extra := recs[0]
		extra.URI = extra.URI + "second"
		extra.CID = "bafyreisecond"
		extra.Value.Cell = (extra.Value.Cell + 1) % 9 // a different move, not a retry
		fork = append(fork, extra)
		if _, err := Resolve(g, fork, time.Now()); !errors.Is(err, ErrForked) {
			t.Fatalf("got %v, want ErrForked", err)
		}
	})
}

func TestResolveDisputedStatus(t *testing.T) {
	g, recs, _ := load(t)
	fork := append([]Record{}, recs...)
	extra := recs[len(recs)-1]
	extra.URI += "fork"
	extra.Value.Cell = (extra.Value.Cell + 1) % 9 // a different move, not a retry
	fork = append(fork, extra)
	v, err := Resolve(g, fork, time.Now())
	if !errors.Is(err, ErrForked) {
		t.Fatalf("err %v", err)
	}
	if v.Status != Disputed {
		t.Fatalf("status %q, want disputed", v.Status)
	}
}
