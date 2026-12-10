// Package game turns the records two players wrote into a game: the chain of moves,
// the position they add up to, and the status that follows from both. It is pure —
// no database, no network, no clock of its own — so the indexer, the appview and the
// tests all derive the same answer from the same records.
package game

import (
	"errors"
	"fmt"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
	"github.com/radiant-ware/uttt-atproto/internal/pds"
	"github.com/radiant-ware/uttt-atproto/internal/rules"
)

// Status is derived, never stored: one player cannot assert a result the other did
// not reach, and a replay can disagree with the database without ambiguity.
type Status string

const (
	Open      Status = "open"
	Finished  Status = "finished"
	Abandoned Status = "abandoned"
	Disputed  Status = "disputed"
)

// AbandonAfter is how long a game may sit without a move before it is abandoned.
const AbandonAfter = 7 * 24 * time.Hour

// Game is the challenge record plus the two DIDs, as the store knows them.
type Game struct {
	URI        string
	Challenger string
	Opponent   string
	CreatedAt  time.Time
}

// Record is one move record as a repository reports it: the record, and the CID the
// repository says it has. The CID is what prev links are checked against.
type Record struct {
	URI   string
	CID   string
	Value lexicon.Move
}

// View is everything derived about one game.
type View struct {
	Game      Game
	Chain     []Record
	State     rules.State
	Status    Status
	Legal     []rules.Pos
	MoveCount int
	LastMove  time.Time
}

// Errors a caller must distinguish, because they become different XRPC error codes.
var (
	// ErrForked means two records compete for the same position in the chain: either
	// one author wrote twice for a turn, or two moves cite the same predecessor.
	// The game is frozen rather than arbitrated (docs/DECISIONS.md, INDEX-2).
	ErrForked = errors.New("game: chain is forked")
	// ErrBrokenChain means the chain does not hold together: a prev that names a
	// missing record, a CID that no longer matches, or a turn or author out of order.
	ErrBrokenChain = errors.New("game: chain is broken")
)

// Resolve derives the view of one game from every move record that cites it. Records
// for other games are ignored, so a caller may hand over both players' repositories
// wholesale.
func Resolve(g Game, records []Record, now time.Time) (View, error) {
	byURI := map[string]Record{}
	for _, r := range records {
		if r.Value.Game != g.URI {
			continue
		}
		// Anyone can write a record citing any game. Only the two players are part of
		// this one, so a third party's move is ignored rather than allowed to break the
		// chain (docs/DECISIONS.md, INDEX-4).
		if author := pds.AuthorOf(r.URI); author != g.Challenger && author != g.Opponent {
			continue
		}
		if _, dup := byURI[r.URI]; dup {
			return View{}, fmt.Errorf("%w: %s appears twice", ErrBrokenChain, r.URI)
		}
		byURI[r.URI] = r
	}

	dedupe(byURI)
	chain, err := order(byURI, g)
	if err != nil {
		return View{Game: g, Status: Disputed}, err
	}

	positions := make([]rules.Pos, len(chain))
	for i, r := range chain {
		positions[i] = rules.Pos{Board: r.Value.Board, Cell: r.Value.Cell}
	}
	state, err := rules.Replay(positions)
	if err != nil {
		return View{Game: g, Chain: chain, Status: Disputed, MoveCount: len(chain)}, fmt.Errorf("%w: %v", ErrBrokenChain, err)
	}

	v := View{Game: g, Chain: chain, State: state, MoveCount: len(chain), Legal: rules.Legal(state)}
	if len(chain) > 0 {
		last, err := parseTime(chain[len(chain)-1].Value.CreatedAt)
		if err != nil {
			return v, fmt.Errorf("%w: last move createdAt: %v", ErrBrokenChain, err)
		}
		v.LastMove = last
	}
	v.Status = status(v, now)
	return v, nil
}

// dedupe drops records that are the same move written twice: same author, turn, board and
// cell. A retried write or a double click on one cell changes only the timestamp and the
// CID, so keeping one of them loses nothing. Two *different* moves for the same turn are a
// fork and stay one (order reports it).
func dedupe(byURI map[string]Record) {
	type key struct {
		author string
		turn   int
		board  int
		cell   int
	}
	kept := map[key]string{}
	for uri, r := range byURI {
		k := key{pds.AuthorOf(uri), r.Value.Turn, r.Value.Board, r.Value.Cell}
		first, seen := kept[k]
		if !seen {
			kept[k] = uri
			continue
		}
		// Keep a deterministic one: the lexicographically smaller URI, so both players and
		// the index agree whichever record arrives first.
		if uri < first {
			delete(byURI, first)
			kept[k] = uri
			continue
		}
		delete(byURI, uri)
	}
}

// order walks the chain forward from the move that has no prev, one successor at a
// time. Walking forward rather than backward is what tells a gap apart from a fork: a
// fork gives a record two successors, a gap gives the walk a record with none while
// other records remain unreachable.
func order(byURI map[string]Record, g Game) ([]Record, error) {
	if len(byURI) == 0 {
		return nil, nil
	}
	var head string
	heads := 0
	succ := map[string][]string{}
	for uri, r := range byURI {
		if r.Value.Prev == nil {
			head = uri
			heads++
			continue
		}
		if _, ok := byURI[r.Value.Prev.URI]; !ok {
			return nil, fmt.Errorf("%w: %s cites %s, which is not in either repository",
				ErrBrokenChain, uri, r.Value.Prev.URI)
		}
		succ[r.Value.Prev.URI] = append(succ[r.Value.Prev.URI], uri)
	}
	switch heads {
	case 0:
		return nil, fmt.Errorf("%w: no move without a prev", ErrBrokenChain)
	case 1:
	default:
		return nil, fmt.Errorf("%w: %d moves claim to be the first", ErrForked, heads)
	}

	chain := make([]Record, 0, len(byURI))
	seen := make(map[string]bool, len(byURI))
	cur := byURI[head]
	for {
		chain = append(chain, cur)
		seen[cur.URI] = true
		nexts := succ[cur.URI]
		if len(nexts) > 1 {
			return nil, fmt.Errorf("%w: %d moves cite %s", ErrForked, len(nexts), cur.URI)
		}
		if len(nexts) == 0 {
			break
		}
		next, ok := byURI[nexts[0]]
		if !ok {
			return nil, fmt.Errorf("%w: %s is cited but missing", ErrBrokenChain, nexts[0])
		}
		if next.Value.Prev.CID != cur.CID {
			return nil, fmt.Errorf("%w: %s says cid %s but the record has %s",
				ErrBrokenChain, cur.URI, next.Value.Prev.CID, cur.CID)
		}
		if seen[next.URI] {
			return nil, fmt.Errorf("%w: %s appears twice in the chain", ErrBrokenChain, next.URI)
		}
		cur = next
	}
	if len(chain) != len(byURI) {
		return nil, fmt.Errorf("%w: %d moves reachable from the first, %d in the records",
			ErrBrokenChain, len(chain), len(byURI))
	}

	for i, r := range chain {
		if r.Value.Turn != i {
			return nil, fmt.Errorf("%w: move %d says turn %d", ErrBrokenChain, i, r.Value.Turn)
		}
		want := g.Challenger
		if i%2 == 1 {
			want = g.Opponent
		}
		if got := pds.AuthorOf(r.URI); got != want {
			return nil, fmt.Errorf("%w: move %d was written by %s, want %s", ErrBrokenChain, i, got, want)
		}
	}
	return chain, nil
}

func status(v View, now time.Time) Status {
	if v.State.Over() {
		return Finished
	}
	last := v.LastMove
	if last.IsZero() {
		last = v.Game.CreatedAt
	}
	if !last.IsZero() && now.Sub(last) > AbandonAfter {
		return Abandoned
	}
	return Open
}

// YourTurn reports whether did is the player to move.
func (v View) YourTurn(did string) bool {
	if v.State.Over() {
		return false
	}
	if v.State.Turn == rules.X {
		return did == v.Game.Challenger
	}
	return did == v.Game.Opponent
}

func parseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}
