// Package rating turns result receipts into standings: which matches are agreed on, which
// are one side's claim, and what a player's rating is after folding their matches in the
// order they ended.
//
// It is pure — no database, no clock — so the leaderboard, one player's profile and the
// tests all compute the same numbers from the same receipts. Nothing here is stored: the
// receipts are the record and the rating is a fold over them.
package rating

import (
	"math"
	"sort"
	"time"
)

// Receipt is one player's claim about one match, as indexed from their repository.
type Receipt struct {
	URI        string
	CID        string
	Author     string
	Match      string
	Opponent   string
	Role       string
	Outcome    string
	Moves      int
	Transcript string
	// Signature is the actor's signature over the receipt, and Verified says whether it
	// checked out. A receipt that is not verified is not evidence, whatever it claims.
	Signature string
	Verified  bool
	EndedAt   time.Time
}

// Status is what two receipts of one match add up to.
type Status string

const (
	// Confirmed: both players published a receipt and they agree.
	Confirmed Status = "confirmed"
	// Unconfirmed: only one side published. The match still counts; a player who vanished
	// should not be able to hold their opponent's rating hostage.
	Unconfirmed Status = "unconfirmed"
	// Flagged: two receipts disagree about what happened, so neither is believed.
	Flagged Status = "flagged"
)

// Match is everything the index knows about one match id.
type Match struct {
	Match      string
	X, O       string
	Outcome    string
	Transcript string
	Moves      int
	EndedAt    time.Time
	Status     Status
	Receipts   []Receipt
}

// ReceiptFor returns the receipt a player published, if any.
func (m Match) ReceiptFor(did string) (Receipt, bool) {
	for _, r := range m.Receipts {
		if r.Author == did {
			return r, true
		}
	}
	return Receipt{}, false
}

// Matches groups receipts by match id, classifies each group and returns them in the order
// they ended, which is the order the ratings fold in.
func Matches(receipts []Receipt) []Match {
	byMatch := make(map[string][]Receipt, len(receipts))
	for _, r := range receipts {
		if r.Match == "" || r.Author == "" {
			continue
		}
		byMatch[r.Match] = append(byMatch[r.Match], r)
	}
	out := make([]Match, 0, len(byMatch))
	for id, rs := range byMatch {
		sort.Slice(rs, func(i, j int) bool {
			if rs[i].Author != rs[j].Author {
				return rs[i].Author < rs[j].Author
			}
			return rs[i].URI < rs[j].URI
		})
		out = append(out, classify(id, rs))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].EndedAt.Equal(out[j].EndedAt) {
			return out[i].EndedAt.Before(out[j].EndedAt)
		}
		return out[i].Match < out[j].Match
	})
	return out
}

// classify decides what one match's receipts add up to. Two receipts agree only if they
// describe the same game from the two sides: distinct authors, each naming the other as
// opponent, one X and one O, and the same outcome, move count and transcript.
func classify(id string, rs []Receipt) Match {
	m := Match{Match: id, Status: Unconfirmed, Receipts: rs, EndedAt: rs[0].EndedAt}
	for _, r := range rs {
		if r.EndedAt.Before(m.EndedAt) {
			m.EndedAt = r.EndedAt
		}
	}
	first := rs[0]
	if first.Role == "O" {
		m.X, m.O = first.Opponent, first.Author
	} else {
		m.X, m.O = first.Author, first.Opponent
	}
	m.Outcome, m.Moves, m.Transcript = first.Outcome, first.Moves, first.Transcript

	// A receipt nobody can verify is not evidence, so it cannot confirm anything — including
	// itself. This is the case a forgery lands in.
	for _, r := range rs {
		if !r.Verified {
			m.Status = Flagged
			return m
		}
	}
	if len(rs) != 2 {
		if len(rs) > 2 {
			m.Status = Flagged
		}
		return m
	}
	a, b := rs[0], rs[1]
	agrees := a.Author != b.Author &&
		a.Opponent == b.Author && b.Opponent == a.Author &&
		a.Match == b.Match &&
		a.Role != b.Role && (a.Role == "X" || a.Role == "O") && (b.Role == "X" || b.Role == "O") &&
		a.Outcome == b.Outcome &&
		a.Moves == b.Moves &&
		a.Transcript == b.Transcript
	if !agrees {
		m.Status = Flagged
		return m
	}
	m.Status = Confirmed
	// The later of the two clocks is the moment both receipts existed, but either is
	// honest; the earlier one is stable against a client whose clock is ahead.
	if b.EndedAt.Before(m.EndedAt) {
		m.EndedAt = b.EndedAt
	}
	return m
}

// Standing is one player's line in the table.
type Standing struct {
	Actor       string
	Rating      float64
	Games       int
	Wins        int
	Losses      int
	Draws       int
	Unconfirmed int
	Flagged     int
}

// Defaults for the fold: a round number to start from, and the usual club K.
const (
	Seed = 1200.0
	K    = 32.0
)

// Table folds the matches into standings. A match counts when it is confirmed or
// unconfirmed; a flagged match counts towards nothing but the flag, and an abandoned one
// has no result to rate.
func Table(matches []Match) map[string]*Standing {
	table := make(map[string]*Standing)
	at := func(did string) *Standing {
		s, ok := table[did]
		if !ok {
			s = &Standing{Actor: did, Rating: Seed}
			table[did] = s
		}
		return s
	}
	for _, m := range matches {
		if m.X == "" || m.O == "" || m.X == m.O {
			continue
		}
		if m.Status == Flagged {
			at(m.X).Flagged++
			at(m.O).Flagged++
			continue
		}
		if m.Outcome == "abandoned" || m.Outcome == "" {
			continue
		}
		x, o := at(m.X), at(m.O)
		if x.Actor != m.X || o.Actor != m.O {
			continue
		}
		var sx float64
		switch m.Outcome {
		case "xWins":
			sx = 1
		case "oWins":
			sx = 0
		case "draw":
			sx = 0.5
		default:
			continue
		}
		expected := 1 / (1 + math.Pow(10, (o.Rating-x.Rating)/400))
		delta := K * (sx - expected)
		x.Rating += delta
		o.Rating -= delta

		x.Games++
		o.Games++
		switch {
		case sx == 1:
			x.Wins++
			o.Losses++
		case sx == 0:
			x.Losses++
			o.Wins++
		default:
			x.Draws++
			o.Draws++
		}
		if m.Status == Unconfirmed {
			x.Unconfirmed++
			o.Unconfirmed++
		}
	}
	return table
}
