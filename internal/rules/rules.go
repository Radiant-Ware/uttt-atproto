// Package rules implements the rules of ultimate tic-tac-toe as a pure
// function of its inputs: no I/O, no globals, no clock, no randomness.
//
// The engine is RULESET-1 (see docs/DECISIONS.md): the canonical ruleset, in
// which a sub-board is closed once it is won or full, being sent to a closed
// sub-board grants a free move in any open sub-board, and playing inside a
// closed sub-board is illegal.
package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
)

// Mark is a cell's content and, once a sub-board is won, its owner.
type Mark uint8

const (
	Empty Mark = iota
	X
	O
)

// Cell has the value set of Mark. The plan names the cell type separately;
// an alias keeps [9][9]Cell signatures readable without a second set of
// constants.
type Cell = Mark

func (m Mark) other() Mark {
	switch m {
	case X:
		return O
	case O:
		return X
	}
	return Empty
}

func (m Mark) String() string {
	switch m {
	case X:
		return "X"
	case O:
		return "O"
	}
	return "."
}

// Outcome is the result of a finished game.
type Outcome uint8

const (
	Ongoing Outcome = iota
	XWins
	OWins
	Draw
)

func (o Outcome) String() string {
	switch o {
	case XWins:
		return "X wins"
	case OWins:
		return "O wins"
	case Draw:
		return "draw"
	}
	return "ongoing"
}

// Pos addresses one cell: sub-board Board and cell Cell, both 0..8 row-major.
type Pos struct{ Board, Cell int }

func (p Pos) String() string {
	return "(" + strconv.Itoa(p.Board) + "," + strconv.Itoa(p.Cell) + ")"
}

// BoardConstraint says which sub-board the player to move may play in.
type BoardConstraint interface{ boardConstraint() }

// Any is a free move: any open sub-board.
type Any struct{}

// Forced restricts the player to sub-board Board.
type Forced struct{ Board int }

func (Any) boardConstraint()    {}
func (Forced) boardConstraint() {}

// State is one position. It is a value: every method returns a new State and
// leaves the receiver untouched, so callers can keep history cheaply.
type State struct {
	Sub    [9][9]Cell      // cells of each sub-board, row-major
	Won    [9]Mark         // owner of each won sub-board, Empty if not won
	Turn   Mark            // player to move: X or O; X moves first
	Next   BoardConstraint // Any, or Forced{Board}
	Result Outcome         // Ongoing until the game is decided
}

// Errors the engine returns. They are sentinels: the appview maps them to
// XRPC error codes, so callers should test with errors.Is.
var (
	ErrGameOver     = errors.New("rules: game is already over")
	ErrWrongBoard   = errors.New("rules: sub-board is not open to the player to move")
	ErrCellOccupied = errors.New("rules: cell is already occupied")
	ErrNotYourTurn  = errors.New("rules: mover is not the player to move")
	ErrOutOfRange   = errors.New("rules: board or cell is outside 0..8")
)

// lines are the eight winning triples of a 3x3 grid, in row-major order.
var lines = [8][3]int{
	{0, 1, 2}, {3, 4, 5}, {6, 7, 8},
	{0, 3, 6}, {1, 4, 7}, {2, 5, 8},
	{0, 4, 8}, {2, 4, 6},
}

// New returns the starting position: empty boards, X to move, free choice of
// sub-board.
func New() State {
	return State{Turn: X, Next: Any{}}
}

// Over reports whether the game has been decided. It is derived from Result;
// there is deliberately no second flag that could disagree with it.
func (s State) Over() bool {
	return s.Result != Ongoing
}

// Play validates p for the player to move and returns the resulting position.
// On error the receiver is returned unchanged.
func (s State) Play(p Pos) (State, error) {
	if s.Over() {
		return s, ErrGameOver
	}
	if !inRange(p.Board) || !inRange(p.Cell) {
		return s, ErrOutOfRange
	}
	if !s.allows(p.Board) {
		return s, ErrWrongBoard
	}
	if s.Sub[p.Board][p.Cell] != Empty {
		return s, ErrCellOccupied
	}

	next := s
	next.Sub[p.Board][p.Cell] = s.Turn

	// A sub-board can only be won by the player who just placed in it, and a
	// closed sub-board is unreachable, so checking this one board is enough.
	if next.Won[p.Board] == Empty && hasLine(next.Sub[p.Board], s.Turn) {
		next.Won[p.Board] = s.Turn
	}

	switch {
	case hasLine(next.Won, s.Turn):
		next.Result = outcomeFor(s.Turn)
	case !next.anyOpenBoard():
		next.Result = Draw
	}

	next.Turn = s.Turn.other()

	// The cell you play becomes the sub-board your opponent must play in;
	// if that sub-board is closed, they get a free move. Normalising here
	// keeps one representation per position, which is what Fingerprint hashes.
	if next.isOpen(p.Cell) {
		next.Next = Forced{Board: p.Cell}
	} else {
		next.Next = Any{}
	}

	return next, nil
}

// PlayAs is Play for a known player, for callers that map a repository author
// to a mark. It rejects a move by the player who is not to move, which Play
// alone cannot see: Play only knows the turn, not who is writing.
func (s State) PlayAs(who Mark, p Pos) (State, error) {
	if !s.Over() && who != s.Turn {
		return s, ErrNotYourTurn
	}
	return s.Play(p)
}

// Legal returns every move the player to move may make.
func Legal(s State) []Pos {
	if s.Over() {
		return nil
	}
	out := make([]Pos, 0, 9)
	for b := 0; b < 9; b++ {
		if !s.allows(b) {
			continue
		}
		for c := 0; c < 9; c++ {
			if s.Sub[b][c] == Empty {
				out = append(out, Pos{Board: b, Cell: c})
			}
		}
	}
	return out
}

// Replay folds Play over moves. On error it returns the position before the
// offending move, with the move's index in the error, so a caller can report
// exactly where a chain diverged.
func Replay(moves []Pos) (State, error) {
	s := New()
	for i, m := range moves {
		next, err := s.Play(m)
		if err != nil {
			return s, fmt.Errorf("rules: move %d %v: %w", i, m, err)
		}
		s = next
	}
	return s, nil
}

// Fingerprint is a stable hash of the whole position: every cell, every won
// sub-board, the turn, the constraint and the result. Equal fingerprints mean
// equal positions, which is what the determinism test and divergence detection
// rely on.
func Fingerprint(s State) string {
	buf := make([]byte, 0, 128)
	buf = append(buf, "uttt.rules/v1"...)
	for b := 0; b < 9; b++ {
		buf = append(buf, '|')
		for c := 0; c < 9; c++ {
			buf = append(buf, markChar(s.Sub[b][c]))
		}
	}
	buf = append(buf, '|')
	for _, w := range s.Won {
		buf = append(buf, markChar(w))
	}
	buf = append(buf, '|', markChar(s.Turn), '|')
	switch n := s.Next.(type) {
	case Forced:
		buf = append(buf, 'F')
		buf = strconv.AppendInt(buf, int64(n.Board), 10)
	default:
		buf = append(buf, 'A')
	}
	buf = append(buf, '|', outcomeChar(s.Result))
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:])
}

func (s State) isOpen(b int) bool {
	if s.Won[b] != Empty {
		return false
	}
	return len(emptyCells(s.Sub[b])) > 0
}

func (s State) anyOpenBoard() bool {
	for b := 0; b < 9; b++ {
		if s.isOpen(b) {
			return true
		}
	}
	return false
}

// allows reports whether the player to move may play in sub-board b: it must
// be open, and either the constraint is Any or it names b. A constraint that
// names a closed sub-board is a free move (Play normalises that, but a
// hand-built or decoded State might not, so it is handled here too).
func (s State) allows(b int) bool {
	if !s.isOpen(b) {
		return false
	}
	if f, ok := s.Next.(Forced); ok && s.isOpen(f.Board) {
		return b == f.Board
	}
	return true
}

func hasLine(g [9]Mark, who Mark) bool {
	if who == Empty {
		return false
	}
	for _, l := range lines {
		if g[l[0]] == who && g[l[1]] == who && g[l[2]] == who {
			return true
		}
	}
	return false
}

func emptyCells(g [9]Mark) []int {
	var out []int
	for i, m := range g {
		if m == Empty {
			out = append(out, i)
		}
	}
	return out
}

func inRange(i int) bool { return i >= 0 && i < 9 }

func outcomeFor(m Mark) Outcome {
	if m == O {
		return OWins
	}
	return XWins
}

func markChar(m Mark) byte {
	switch m {
	case X:
		return 'X'
	case O:
		return 'O'
	}
	return '.'
}

func outcomeChar(o Outcome) byte {
	switch o {
	case XWins:
		return 'X'
	case OWins:
		return 'O'
	case Draw:
		return 'D'
	}
	return '.'
}
