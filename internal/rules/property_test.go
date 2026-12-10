package rules

import (
	"math/rand"
	"testing"
	"testing/quick"
)

// randomMoves plays a random legal game and returns its moves. It is the
// generator both the determinism test and the fixture tests use, so a failure
// in either can be reproduced from (seed, length).
func randomMoves(t *testing.T, seed int64, maxMoves int) []Pos {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	s := New()
	var moves []Pos
	for len(moves) < maxMoves && !s.Over() {
		legal := Legal(s)
		if len(legal) == 0 {
			t.Fatalf("ongoing game with no legal moves at move %d", len(moves))
		}
		p := legal[rng.Intn(len(legal))]
		s = mustPlay(t, s, p)
		moves = append(moves, p)
	}
	return moves
}

// openBoard and playableCells recompute, from scratch, what Legal should
// return: the empty cells of the boards the mover is allowed into. They do not
// call the engine's helpers, so the totality property is a cross-check rather
// than a tautology.
func openBoard(s State, b int) bool {
	if s.Won[b] != Empty {
		return false
	}
	for _, m := range s.Sub[b] {
		if m == Empty {
			return true
		}
	}
	return false
}

func playableCells(s State) int {
	f, forced := s.Next.(Forced)
	forcedOpen := forced && openBoard(s, f.Board)
	n := 0
	for b := 0; b < 9; b++ {
		if !openBoard(s, b) {
			continue
		}
		if forcedOpen && b != f.Board {
			continue
		}
		for _, m := range s.Sub[b] {
			if m == Empty {
				n++
			}
		}
	}
	return n
}

func TestReplayDeterminism(t *testing.T) {
	f := func(seed int64) bool {
		moves := randomMoves(t, seed, 81)
		a, errA := Replay(moves)
		b, errB := Replay(moves)
		if errA != nil || errB != nil {
			t.Logf("seed %d: replay error %v / %v", seed, errA, errB)
			return false
		}
		if Fingerprint(a) != Fingerprint(b) {
			t.Logf("seed %d: two replays of %d moves disagree", seed, len(moves))
			return false
		}
		// Play-by-play must agree with the fold as well.
		s := New()
		for _, m := range moves {
			var err error
			if s, err = s.Play(m); err != nil {
				t.Logf("seed %d: %v", seed, err)
				return false
			}
		}
		if Fingerprint(s) != Fingerprint(a) {
			t.Logf("seed %d: fold and incremental play disagree", seed)
			return false
		}
		return true
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 100, Rand: rand.New(rand.NewSource(1))}); err != nil {
		t.Fatal(err)
	}
}

func TestLegalIsTotal(t *testing.T) {
	f := func(seed int64) bool {
		rng := rand.New(rand.NewSource(seed))
		s := New()
		for !s.Over() {
			legal := Legal(s)
			if want := playableCells(s); len(legal) != want {
				t.Logf("seed %d: %d legal moves, %d playable cells", seed, len(legal), want)
				return false
			}
			for _, p := range legal {
				if s.Sub[p.Board][p.Cell] != Empty {
					t.Logf("seed %d: Legal offered an occupied cell %v", seed, p)
					return false
				}
				if !openBoard(s, p.Board) {
					t.Logf("seed %d: Legal offered a closed board %v", seed, p)
					return false
				}
				if _, err := s.Play(p); err != nil {
					t.Logf("seed %d: Legal offered an illegal move %v: %v", seed, p, err)
					return false
				}
			}
			s = mustPlay(t, s, legal[rng.Intn(len(legal))])
		}
		return len(Legal(s)) == 0
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 100, Rand: rand.New(rand.NewSource(2))}); err != nil {
		t.Fatal(err)
	}
}

func TestGamesTerminate(t *testing.T) {
	f := func(seed int64) bool {
		moves := randomMoves(t, seed, 81)
		s, err := Replay(moves)
		if err != nil {
			t.Logf("seed %d: %v", seed, err)
			return false
		}
		if !s.Over() {
			t.Logf("seed %d: game of %d moves is not over", seed, len(moves))
			return false
		}
		filled := 0
		for b := 0; b < 9; b++ {
			for c := 0; c < 9; c++ {
				if s.Sub[b][c] != Empty {
					filled++
				}
			}
		}
		if filled != len(moves) {
			t.Logf("seed %d: %d cells filled by %d moves", seed, filled, len(moves))
			return false
		}
		return s.Result != Ongoing
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 100, Rand: rand.New(rand.NewSource(3))}); err != nil {
		t.Fatal(err)
	}
}
