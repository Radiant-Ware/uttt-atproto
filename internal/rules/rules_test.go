package rules

import (
	"errors"
	"strconv"
	"testing"
)

func at(b, c int) Pos { return Pos{Board: b, Cell: c} }

// boardFrom parses "XOX......" into a sub-board.
func boardFrom(t *testing.T, spec string) [9]Mark {
	t.Helper()
	if len(spec) != 9 {
		t.Fatalf("board spec %q: want 9 cells, got %d", spec, len(spec))
	}
	var g [9]Mark
	for i := 0; i < 9; i++ {
		switch spec[i] {
		case 'X':
			g[i] = X
		case 'O':
			g[i] = O
		case '.':
			g[i] = Empty
		default:
			t.Fatalf("board spec %q: bad cell %q", spec, spec[i])
		}
	}
	return g
}

// position builds a State from a compact description. Fixtures assert their own
// invariants (no stray line, board really closed) so a bad fixture fails loudly
// instead of testing nonsense.
func position(t *testing.T, subs map[int]string, won map[int]Mark, turn Mark, next BoardConstraint) State {
	t.Helper()
	s := State{Turn: turn, Next: next}
	for b, spec := range subs {
		s.Sub[b] = boardFrom(t, spec)
	}
	for b, m := range won {
		s.Won[b] = m
	}
	return s
}

func mustPlay(t *testing.T, s State, p Pos) State {
	t.Helper()
	next, err := s.Play(p)
	if err != nil {
		t.Fatalf("Play(%v): unexpected error %v", p, err)
	}
	return next
}

func TestFirstMove(t *testing.T) {
	for _, p := range []Pos{at(0, 0), at(4, 4), at(8, 8)} {
		t.Run(p.String(), func(t *testing.T) {
			s := mustPlay(t, New(), p)
			if s.Sub[p.Board][p.Cell] != X {
				t.Errorf("cell %v holds %v, want X", p, s.Sub[p.Board][p.Cell])
			}
			if s.Turn != O {
				t.Errorf("turn is %v, want O", s.Turn)
			}
			if s.Result != Ongoing {
				t.Errorf("result is %v, want Ongoing", s.Result)
			}
			f, ok := s.Next.(Forced)
			if !ok || f.Board != p.Cell {
				t.Errorf("next is %#v, want Forced{%d}", s.Next, p.Cell)
			}
		})
	}
}

func TestForcedMove(t *testing.T) {
	// X plays the centre cell of the centre board, so O must play board 4.
	s := mustPlay(t, New(), at(4, 4))
	if legal := Legal(s); len(legal) != 8 {
		t.Fatalf("Legal after a forced move: got %d moves, want the 8 empty cells of board 4", len(legal))
	}
	for b := 0; b < 9; b++ {
		t.Run("board "+strconv.Itoa(b), func(t *testing.T) {
			_, err := s.Play(at(b, 0))
			if b == 4 {
				if err != nil {
					t.Fatalf("playing the forced board: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrWrongBoard) {
				t.Fatalf("playing board %d: got %v, want ErrWrongBoard", b, err)
			}
		})
	}
}

func TestFreeMoveAfterFullBoard(t *testing.T) {
	// Board 1 is full with no line: XOX / XOO / OXX.
	s := position(t, map[int]string{1: "XOXXOOOXX"}, nil, X, Forced{1})
	if hasLine(s.Sub[1], X) || hasLine(s.Sub[1], O) {
		t.Fatal("fixture sub-board 1 has a line; it must be a draw board")
	}
	if s.isOpen(1) {
		t.Fatal("fixture sub-board 1 should be full")
	}

	next := mustPlay(t, s, at(0, 0))
	if next.Turn != O {
		t.Errorf("turn is %v, want O", next.Turn)
	}
	if f, ok := next.Next.(Forced); !ok || f.Board != 0 {
		t.Errorf("next is %#v, want Forced{0}", next.Next)
	}

	if _, err := s.Play(at(1, 3)); !errors.Is(err, ErrWrongBoard) {
		t.Errorf("playing a full sub-board: got %v, want ErrWrongBoard", err)
	}
	legal := Legal(s)
	if len(legal) != 72 {
		t.Errorf("Legal: got %d moves, want 72 (nine cells of a full board excluded)", len(legal))
	}
	for _, p := range legal {
		if p.Board == 1 {
			t.Fatalf("Legal contains a move in the full sub-board: %v", p)
		}
	}
}

func TestFreeMoveAfterWonBoard(t *testing.T) {
	// Board 2 is won by X and still has six empty cells; being sent there is a
	// free move, and the won board itself stays unplayable.
	s := position(t, map[int]string{2: "XXX......"}, map[int]Mark{2: X}, O, Forced{2})
	if s.isOpen(2) {
		t.Fatalf("fixture sub-board 2 should be closed")
	}

	next := mustPlay(t, s, at(5, 0))
	if next.Won[2] != X {
		t.Errorf("Won[2] is %v after a free move elsewhere, want X", next.Won[2])
	}
	if next.Sub[2][3] != Empty {
		t.Errorf("free move wrote into the won sub-board")
	}
	if _, err := s.Play(at(2, 3)); !errors.Is(err, ErrWrongBoard) {
		t.Errorf("playing inside a won sub-board: got %v, want ErrWrongBoard", err)
	}
	for _, p := range Legal(s) {
		if p.Board == 2 {
			t.Fatalf("Legal contains a move in the won sub-board: %v", p)
		}
	}
}

func TestFreeMoveExcludesClosedBoards(t *testing.T) {
	// Eight boards closed, board 7 the only open one, and the constraint names a
	// closed board.
	full := "XOXXOOOXX" // full, no line
	s := position(t,
		map[int]string{5: full, 6: full, 7: "........."},
		map[int]Mark{0: X, 1: X, 2: O, 3: O, 4: O, 8: X},
		X, Forced{0})
	if hasLine(s.Won, X) || hasLine(s.Won, O) {
		t.Fatal("fixture has a macro line")
	}
	legal := Legal(s)
	if len(legal) != 9 {
		t.Fatalf("Legal: got %d moves, want the 9 cells of the one open board", len(legal))
	}
	for _, p := range legal {
		if p.Board != 7 {
			t.Fatalf("free move offered outside the only open board: %v", p)
		}
	}
	if _, err := s.Play(at(0, 0)); !errors.Is(err, ErrWrongBoard) {
		t.Errorf("free move into a closed board: got %v, want ErrWrongBoard", err)
	}
}

func TestPlayInsideWonBoardRejected(t *testing.T) {
	s := position(t, map[int]string{3: "OOO......"}, map[int]Mark{3: O}, X, Any{})
	if _, err := s.Play(at(3, 4)); !errors.Is(err, ErrWrongBoard) {
		t.Errorf("forced-free move into a won board: got %v, want ErrWrongBoard", err)
	}
	if _, err := s.Play(at(3, 0)); !errors.Is(err, ErrWrongBoard) {
		t.Errorf("occupied cell inside a won board: got %v, want ErrWrongBoard (board check first)", err)
	}
	for _, p := range Legal(s) {
		if p.Board == 3 {
			t.Fatalf("Legal contains a move in a won board: %v", p)
		}
	}
	if len(Legal(s)) != 72 {
		t.Errorf("Legal: got %d moves, want 72", len(Legal(s)))
	}
}

func TestNotYourTurn(t *testing.T) {
	if _, err := New().PlayAs(O, at(0, 0)); !errors.Is(err, ErrNotYourTurn) {
		t.Errorf("O moving first: got %v, want ErrNotYourTurn", err)
	}
	if _, err := New().PlayAs(X, at(0, 0)); err != nil {
		t.Fatalf("X moving first: %v", err)
	}
	// Now O is to move: X writing again is out of turn.
	afterX := mustPlay(t, New(), at(4, 4))
	if _, err := afterX.PlayAs(X, at(4, 0)); !errors.Is(err, ErrNotYourTurn) {
		t.Errorf("X moving twice: got %v, want ErrNotYourTurn", err)
	}
	if _, err := afterX.PlayAs(O, at(4, 0)); err != nil {
		t.Fatalf("O moving on turn: %v", err)
	}
}

func TestOccupiedCell(t *testing.T) {
	for name, s := range map[string]State{
		"forced": position(t, map[int]string{0: "X........"}, nil, O, Forced{0}),
		"free":   position(t, map[int]string{0: "X........"}, nil, O, Any{}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Play(at(0, 0)); !errors.Is(err, ErrCellOccupied) {
				t.Fatalf("got %v, want ErrCellOccupied", err)
			}
		})
	}
}

func TestSubBoardWinAllLines(t *testing.T) {
	for _, l := range lines {
		t.Run(posNames(l), func(t *testing.T) {
			var spec [9]byte
			for i := range spec {
				spec[i] = '.'
			}
			spec[l[0]] = 'X'
			spec[l[1]] = 'X'
			s := position(t, map[int]string{0: string(spec[:])}, nil, X, Forced{0})
			next := mustPlay(t, s, at(0, l[2]))
			if next.Won[0] != X {
				t.Fatalf("Won[0] is %v after completing the line, want X", next.Won[0])
			}
			if next.Result != Ongoing {
				t.Errorf("result is %v, want Ongoing (one sub-board is not a macro win)", next.Result)
			}
		})
	}
}

func TestMacroWinAllLines(t *testing.T) {
	for _, l := range lines {
		t.Run(posNames(l), func(t *testing.T) {
			s := position(t,
				map[int]string{l[2]: "XX......."},
				map[int]Mark{l[0]: X, l[1]: X},
				X, Forced{l[2]})
			if hasLine(s.Won, X) {
				t.Fatal("fixture already has a macro line")
			}
			next := mustPlay(t, s, at(l[2], 2))
			if next.Won[l[2]] != X {
				t.Fatalf("Won[%d] is %v, want X", l[2], next.Won[l[2]])
			}
			if next.Result != XWins {
				t.Fatalf("result is %v, want XWins", next.Result)
			}
		})
	}
	// The same for O, so outcomeFor is not only exercised one way.
	s := position(t, map[int]string{6: "OO......."}, map[int]Mark{0: O, 3: O}, O, Forced{6})
	if next := mustPlay(t, s, at(6, 2)); next.Result != OWins {
		t.Fatalf("O macro win: result is %v, want OWins", next.Result)
	}
}

func TestDrawWhenAllBoardsClose(t *testing.T) {
	// Boards 5 and 7 are full draws, 0-4 and 8 are won, 2/3/4 by O and 0/1/8 by X
	// with no line either way; board 6 has one empty cell left.
	full := "XOXXOOOXX"
	s := position(t,
		map[int]string{5: full, 6: "XOXXXOOO.", 7: full},
		map[int]Mark{0: X, 1: X, 2: O, 3: O, 4: O, 8: X},
		X, Forced{6})
	if hasLine(s.Won, X) || hasLine(s.Won, O) {
		t.Fatal("fixture has a macro line")
	}
	if len(Legal(s)) != 1 {
		t.Fatalf("Legal: got %d moves, want exactly the last cell", len(Legal(s)))
	}
	next := mustPlay(t, s, at(6, 8))
	if next.Result != Draw {
		t.Fatalf("result is %v, want Draw", next.Result)
	}
	if !next.Over() {
		t.Error("Over() is false on a drawn game")
	}
	if legal := Legal(next); legal != nil {
		t.Errorf("Legal on a finished game: got %v, want nil", legal)
	}
	if _, err := next.Play(at(7, 0)); !errors.Is(err, ErrGameOver) {
		t.Errorf("move after a draw: got %v, want ErrGameOver", err)
	}
}

func TestMoveAfterOver(t *testing.T) {
	for name, s := range map[string]State{
		"x wins": position(t, map[int]string{}, map[int]Mark{0: X, 1: X, 2: X}, X, Any{}),
		"drawn":  position(t, map[int]string{}, map[int]Mark{0: X, 1: O, 2: X, 3: O, 4: X, 5: O, 6: O, 7: X, 8: O}, X, Any{}),
	} {
		t.Run(name, func(t *testing.T) {
			switch name {
			case "x wins":
				s.Result = XWins
			case "drawn":
				s.Result = Draw
			}
			if _, err := s.Play(at(5, 0)); !errors.Is(err, ErrGameOver) {
				t.Fatalf("got %v, want ErrGameOver", err)
			}
			if _, err := s.PlayAs(s.Turn, at(5, 0)); !errors.Is(err, ErrGameOver) {
				t.Fatalf("PlayAs on a finished game: got %v, want ErrGameOver", err)
			}
			if legal := Legal(s); legal != nil {
				t.Errorf("Legal: got %v, want nil", legal)
			}
		})
	}
}

func TestLegalOnNewState(t *testing.T) {
	legal := Legal(New())
	if len(legal) != 81 {
		t.Fatalf("Legal(New()): got %d moves, want 81", len(legal))
	}
	if legal[0] != at(0, 0) || legal[len(legal)-1] != at(8, 8) {
		t.Errorf("Legal(New()) spans %v..%v, want (0,0)..(8,8)", legal[0], legal[len(legal)-1])
	}
	if len(Legal(position(t, map[int]string{2: "XXX......"}, map[int]Mark{2: X}, O, Any{}))) != 72 {
		t.Error("Legal does not exclude the won sub-board")
	}
}

func TestOutOfRange(t *testing.T) {
	for _, p := range []Pos{at(-1, 0), at(0, -1), at(9, 0), at(0, 9)} {
		t.Run(p.String(), func(t *testing.T) {
			if _, err := New().Play(p); !errors.Is(err, ErrOutOfRange) {
				t.Fatalf("got %v, want ErrOutOfRange", err)
			}
		})
	}
	// A finished game reports that first: the position matters more than the input.
	over := position(t, nil, map[int]Mark{0: X, 1: X, 2: X}, X, Any{})
	over.Result = XWins
	if _, err := over.Play(at(9, 9)); !errors.Is(err, ErrGameOver) {
		t.Errorf("got %v, want ErrGameOver", err)
	}
}

func TestReplayTruncatedChain(t *testing.T) {
	moves := randomMoves(t, 1, 40)
	full, err := Replay(moves)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	s := New()
	for k, m := range moves {
		s = mustPlay(t, s, m)
		prefix, err := Replay(moves[:k+1])
		if err != nil {
			t.Fatalf("Replay of %d moves: %v", k+1, err)
		}
		if Fingerprint(prefix) != Fingerprint(s) {
			t.Fatalf("prefix of %d moves diverges from play-by-play", k+1)
		}
	}
	if Fingerprint(s) != Fingerprint(full) {
		t.Fatal("incremental play and Replay disagree at the end")
	}
}

func TestReplayRejectsIllegalMove(t *testing.T) {
	// X plays the centre, so O's first move must be in board 4.
	_, err := Replay([]Pos{at(4, 4), at(0, 0)})
	if !errors.Is(err, ErrWrongBoard) {
		t.Fatalf("got %v, want ErrWrongBoard", err)
	}
	if _, err := Replay([]Pos{at(4, 4), at(4, 0)}); err != nil {
		t.Fatalf("legal chain rejected: %v", err)
	}
	// The returned position is the one before the offending move.
	s, _ := Replay([]Pos{at(4, 4), at(0, 0)})
	want, _ := Replay([]Pos{at(4, 4)})
	if Fingerprint(s) != Fingerprint(want) {
		t.Error("Replay did not return the position before the illegal move")
	}
}

func TestFingerprint(t *testing.T) {
	base := New()
	if Fingerprint(base) == "" || len(Fingerprint(base)) != 64 {
		t.Fatalf("Fingerprint: got %q, want 64 hex characters", Fingerprint(base))
	}
	if Fingerprint(base) != Fingerprint(New()) {
		t.Error("equal positions hash differently")
	}

	cases := map[string]State{
		"turn changed":   {Turn: O, Next: Any{}},
		"constraint":     {Turn: X, Next: Forced{0}},
		"cell":           {Turn: X, Next: Any{}, Sub: [9][9]Cell{{0: X}}},
		"won board":      {Turn: X, Next: Any{}, Won: [9]Mark{X}},
		"result":         {Turn: X, Next: Any{}, Result: Draw},
		"forced board 1": {Turn: X, Next: Forced{1}},
	}
	seen := map[string]string{Fingerprint(base): "starting position"}
	for name, s := range cases {
		f := Fingerprint(s)
		if other, dup := seen[f]; dup {
			t.Fatalf("%q and %q hash the same", name, other)
		}
		seen[f] = name
	}
}

func TestPlayDoesNotMutate(t *testing.T) {
	s := position(t, map[int]string{0: "XO......."}, map[int]Mark{4: O}, X, Forced{0})
	before := Fingerprint(s)
	mustPlay(t, s, at(0, 2))
	if after := Fingerprint(s); after != before {
		t.Fatalf("Play mutated its receiver: %s -> %s", before, after)
	}
}

func TestMarkAndOutcomeStrings(t *testing.T) {
	for m, want := range map[Mark]string{X: "X", O: "O", Empty: "."} {
		if got := m.String(); got != want {
			t.Errorf("Mark(%d).String() = %q, want %q", m, got, want)
		}
	}
	for o, want := range map[Outcome]string{Ongoing: "ongoing", XWins: "X wins", OWins: "O wins", Draw: "draw"} {
		if got := o.String(); got != want {
			t.Errorf("Outcome(%d).String() = %q, want %q", o, got, want)
		}
	}
}

func posNames(l [3]int) string {
	return "line " + strconv.Itoa(l[0]) + "-" + strconv.Itoa(l[1]) + "-" + strconv.Itoa(l[2])
}
