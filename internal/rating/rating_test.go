package rating

import (
	"math"
	"testing"
	"time"
)

const (
	x = "did:plc:x"
	o = "did:plc:o"
	z = "did:plc:z"
)

func at(min int) time.Time {
	return time.Date(2026, 12, 13, 12, min, 0, 0, time.UTC)
}

func receipt(author, match, opponent, role, outcome, transcript string, moves, min int) Receipt {
	return Receipt{
		URI: "at://" + author + "/net.radiantware.uttt.result/" + match, CID: "bafy",
		Author: author, Match: match, Opponent: opponent, Role: role, Outcome: outcome,
		Moves: moves, Transcript: transcript, Signature: "sig", Verified: true, EndedAt: at(min),
	}
}

// pair is the normal case: one receipt from each side, agreeing.
func pair(match, outcome, transcript string, moves, min int) []Receipt {
	return []Receipt{
		receipt(x, match, o, "X", outcome, transcript, moves, min),
		receipt(o, match, x, "O", outcome, transcript, moves, min+1),
	}
}

func TestTwoAgreeingReceiptsConfirmAMatch(t *testing.T) {
	ms := Matches(pair("m1", "xWins", "hash", 7, 10))
	if len(ms) != 1 {
		t.Fatalf("%d matches", len(ms))
	}
	m := ms[0]
	if m.Status != Confirmed {
		t.Fatalf("status %q", m.Status)
	}
	if m.X != x || m.O != o || m.Outcome != "xWins" || m.Moves != 7 {
		t.Fatalf("match %+v", m)
	}
	if !m.EndedAt.Equal(at(10)) {
		t.Errorf("a pair is dated by its earlier receipt, got %v", m.EndedAt)
	}
}

func TestOneReceiptIsUnconfirmedButStillCounts(t *testing.T) {
	ms := Matches([]Receipt{receipt(x, "m1", o, "X", "xWins", "hash", 7, 10)})
	if ms[0].Status != Unconfirmed {
		t.Fatalf("status %q", ms[0].Status)
	}
	table := Table(ms)
	if table[x].Games != 1 || table[o].Games != 1 {
		t.Fatalf("both players should have a game: %+v", table)
	}
	if table[x].Wins != 1 || table[o].Losses != 1 {
		t.Errorf("the claim should count: %+v", table)
	}
	if table[x].Unconfirmed != 1 {
		t.Errorf("the count should say it was unconfirmed: %+v", table[x])
	}
	if table[x].Rating <= Seed || table[o].Rating >= Seed {
		t.Errorf("a win must move both ratings: %v vs %v", table[x].Rating, table[o].Rating)
	}
}

func TestDisagreementFlagsAndRatingsDoNotMove(t *testing.T) {
	cases := map[string][]Receipt{
		"different outcome": {receipt(x, "m1", o, "X", "xWins", "hash", 7, 10), receipt(o, "m1", x, "O", "oWins", "hash", 7, 11)},
		"different hash":    {receipt(x, "m1", o, "X", "xWins", "hash", 7, 10), receipt(o, "m1", x, "O", "xWins", "other", 7, 11)},
		"different moves":   {receipt(x, "m1", o, "X", "xWins", "hash", 7, 10), receipt(o, "m1", x, "O", "xWins", "hash", 6, 11)},
		"same role":         {receipt(x, "m1", o, "X", "xWins", "hash", 7, 10), receipt(o, "m1", x, "X", "xWins", "hash", 7, 11)},
		"not the opponent":  {receipt(x, "m1", o, "X", "xWins", "hash", 7, 10), receipt(o, "m1", z, "O", "xWins", "hash", 7, 11)},
		"same author twice": {receipt(x, "m1", o, "X", "xWins", "hash", 7, 10), receipt(x, "m1", o, "O", "xWins", "hash", 7, 11)},
	}
	for name, rs := range cases {
		ms := Matches(rs)
		if ms[0].Status != Flagged {
			t.Errorf("%s: status %q, want flagged", name, ms[0].Status)
			continue
		}
		table := Table(ms)
		for did, s := range table {
			if s.Games != 0 || s.Rating != Seed {
				t.Errorf("%s: %s was rated from a disputed match: %+v", name, did, s)
			}
			if s.Flagged != 1 {
				t.Errorf("%s: %s flagged count %d", name, did, s.Flagged)
			}
		}
	}
}

func TestAnUnverifiedReceiptIsNotEvidence(t *testing.T) {
	// One side of a match, unsigned: it claims a win and must be believed by nobody, not even
	// as an unconfirmed result. This is what a hand-written record looks like.
	unsigned := receipt(x, "m1", o, "X", "xWins", "hash", 7, 10)
	unsigned.Verified = false
	unsigned.Signature = ""
	ms := Matches([]Receipt{unsigned})
	if ms[0].Status != Flagged {
		t.Fatalf("status %q, want flagged", ms[0].Status)
	}
	if table := Table(ms); table[x].Games != 0 || table[o].Games != 0 || table[x].Rating != Seed {
		t.Fatalf("an unsigned receipt was rated: %+v", table)
	}

	// And when the other side is honest, the pair is still not a confirmed result: the
	// unsigned half cannot be checked.
	honest := receipt(o, "m1", x, "O", "xWins", "hash", 7, 11)
	ms = Matches([]Receipt{unsigned, honest})
	if ms[0].Status != Flagged {
		t.Fatalf("status %q, want flagged", ms[0].Status)
	}
}

func TestThreeReceiptsAreFlagged(t *testing.T) {
	rs := append(pair("m1", "xWins", "hash", 7, 10), receipt(z, "m1", x, "O", "xWins", "hash", 7, 12))
	if ms := Matches(rs); ms[0].Status != Flagged {
		t.Fatalf("status %q", ms[0].Status)
	}
}

func TestDrawsAndAbandoned(t *testing.T) {
	ms := Matches(append(pair("m1", "draw", "hash", 81, 10), pair("m2", "abandoned", "hash2", 3, 20)...))
	table := Table(ms)
	if table[x].Draws != 1 || table[o].Draws != 1 {
		t.Errorf("draw not counted: %+v %+v", table[x], table[o])
	}
	if math.Abs(table[x].Rating-Seed) > 1e-9 {
		t.Errorf("a draw between equal ratings must not move them: %v", table[x].Rating)
	}
	if table[x].Games != 1 {
		t.Errorf("an abandoned match has no result and must not be rated: %+v", table[x])
	}
}

func TestElOfAWinIsTwentyPercentOfKAtEqualRatings(t *testing.T) {
	table := Table(Matches(pair("m1", "xWins", "hash", 7, 10)))
	if got, want := table[x].Rating-Seed, K/2; math.Abs(got-want) > 1e-9 {
		t.Errorf("winner gained %v, want %v", got, want)
	}
	if got, want := Seed-table[o].Rating, K/2; math.Abs(got-want) > 1e-9 {
		t.Errorf("loser lost %v, want %v", got, want)
	}
}

func TestTheFoldIsOrderedByWhenMatchesEnded(t *testing.T) {
	// x beats o, then o beats x. Reversing the input order must not change the outcome.
	one := pair("m1", "xWins", "hash", 7, 10)
	two := pair("m2", "oWins", "hash2", 9, 20)
	forward := Table(Matches(append(append([]Receipt{}, one...), two...)))
	backward := Table(Matches(append(append([]Receipt{}, two...), one...)))
	if forward[x].Rating != backward[x].Rating || forward[o].Rating != backward[o].Rating {
		t.Fatalf("order changed the table: %v vs %v", forward[x].Rating, backward[x].Rating)
	}
	if forward[x].Wins != 1 || forward[x].Losses != 1 {
		t.Errorf("x should be one and one: %+v", forward[x])
	}
}

func TestReceiptForFindsEachSide(t *testing.T) {
	m := Matches(pair("m1", "xWins", "hash", 7, 10))[0]
	if r, ok := m.ReceiptFor(x); !ok || r.Role != "X" {
		t.Errorf("X receipt: %+v %v", r, ok)
	}
	if _, ok := m.ReceiptFor(z); ok {
		t.Error("a stranger has no receipt")
	}
}
