// Command spike is the Phase 2 protocol spike: it plays a real game by writing
// real records to two real repositories, then reads the chain back with
// listRecords and replays it through the rules engine. It exists to make the
// schema assumptions fail here, against a PDS, rather than three layers up in
// the indexer.
//
// It uses app passwords from a credentials file, which is for this spike only:
// the shipped client uses OAuth with per-collection scopes.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
	"github.com/radiant-ware/uttt-atproto/internal/pds"
	"github.com/radiant-ware/uttt-atproto/internal/rules"
)

func main() {
	var (
		credsPath = flag.String("creds", "secrets/pds-test-accounts.env", "credentials file (KEY=VALUE)")
		seed      = flag.Int64("seed", 1, "seed for the deterministic move choice")
		maxMoves  = flag.Int("moves", 0, "stop after this many moves (0 = play to the end)")
		cleanup   = flag.Bool("delete", false, "delete the records afterwards")
	)
	flag.Parse()

	creds, err := loadCreds(*credsPath)
	if err != nil {
		die("%v", err)
	}
	x, o := accounts(creds)
	c := pds.New(creds["PDS"])
	if c.Base == "" {
		die("credentials file has no PDS")
	}
	if err := c.Login(x); err != nil {
		die("%v", err)
	}
	if err := c.Login(o); err != nil {
		die("%v", err)
	}
	fmt.Printf("players: X %s (%s), O %s (%s)\n", x.Handle, x.DID, o.Handle, o.DID)

	now := func() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

	gameRec, err := c.CreateRecord(x, lexicon.NSIDGame, lexicon.Game{
		Type: lexicon.NSIDGame, Opponent: o.DID, CreatedAt: now(),
	})
	if err != nil {
		die("%v", err)
	}
	fmt.Printf("game: %s %s\n", gameRec.URI, gameRec.CID)

	// Play the game: choose a legal move, write it to its author's repository,
	// and carry the new record's {uri, cid} into the next move's prev.
	rng := rand.New(rand.NewSource(*seed))
	state := rules.New()
	var prev *lexicon.StrongRef
	var written []pds.Ref
	for turn := 0; !state.Over(); turn++ {
		if *maxMoves > 0 && turn >= *maxMoves {
			break
		}
		legal := rules.Legal(state)
		if len(legal) == 0 {
			die("engine says ongoing but offers no moves")
		}
		pick := legal[rng.Intn(len(legal))]
		author := x
		if state.Turn == rules.O {
			author = o
		}
		ref, err := c.CreateRecord(author, lexicon.NSIDMove, lexicon.Move{
			Type: lexicon.NSIDMove, Game: gameRec.URI, Turn: turn,
			Board: pick.Board, Cell: pick.Cell, Prev: prev, CreatedAt: now(),
		})
		if err != nil {
			die("move %d: %v", turn, err)
		}
		written = append(written, ref)
		prev = &lexicon.StrongRef{URI: ref.URI, CID: ref.CID}
		next, err := state.Play(pick)
		if err != nil {
			die("move %d rejected by our own engine: %v", turn, err)
		}
		state = next
	}
	played := rules.Fingerprint(state)
	fmt.Printf("wrote %d moves; engine state %s (result %v)\n", len(written), played, state.Result)

	// Read the chain back from the two repositories, by prev link, not by turn.
	entries := map[string]pds.Entry{}
	for _, a := range []*pds.Account{x, o} {
		recs, err := c.ListRecords(a.DID, lexicon.NSIDMove)
		if err != nil {
			die("%v", err)
		}
		for _, r := range recs {
			entries[r.URI] = r
		}
	}
	chain, err := rebuild(entries, gameRec.URI)
	if err != nil {
		die("chain: %v", err)
	}
	if err := checkAuthors(chain, x.DID, o.DID); err != nil {
		die("chain: %v", err)
	}

	positions := make([]rules.Pos, 0, len(chain))
	for i, l := range chain {
		positions = append(positions, rules.Pos{Board: l.move.Board, Cell: l.move.Cell})
		if l.move.Turn != i {
			die("chain: move %d says turn %d", i, l.move.Turn)
		}
	}
	replayed, err := rules.Replay(positions)
	if err != nil {
		die("replay: %v", err)
	}
	got := rules.Fingerprint(replayed)
	fmt.Printf("replayed %d moves; state %s (result %v)\n", len(positions), got, replayed.Result)

	fail := false
	if got != played {
		fmt.Printf("MISMATCH: live %s != replayed %s\n", played, got)
		fail = true
	}
	if *maxMoves == 0 && !replayed.Over() {
		fmt.Printf("MISMATCH: a finished game replayed as ongoing\n")
		fail = true
	}
	fmt.Println("chain:")
	for i, l := range chain {
		prev := "-"
		if l.move.Prev != nil {
			prev = l.move.Prev.CID
		}
		fmt.Printf("  %2d %s (%d,%d) %s prev=%s\n", i, short(pds.AuthorOf(l.uri)),
			l.move.Board, l.move.Cell, l.cid, prev)
	}
	fmt.Println("board:")
	fmt.Print(render(replayed))

	if *cleanup {
		for _, ref := range written {
			a := x
			if pds.AuthorOf(ref.URI) == o.DID {
				a = o
			}
			if err := c.DeleteRecord(a, ref.URI); err != nil {
				fmt.Fprintf(os.Stderr, "spike: %v\n", err)
				fail = true
			}
		}
		if err := c.DeleteRecord(x, gameRec.URI); err != nil {
			fmt.Fprintf(os.Stderr, "spike: %v\n", err)
			fail = true
		}
		fmt.Printf("deleted %d records and the game record\n", len(written))
	}
	if fail {
		os.Exit(1)
	}
}

type link struct {
	uri  string
	cid  string
	move lexicon.Move
}

// rebuild walks the chain from the move that nothing cites, checking each
// prev.cid against the record it names. Following prev is the only direction
// the chain can be read: a move points at its predecessor, not its successor.
func rebuild(entries map[string]pds.Entry, gameURI string) ([]link, error) {
	byURI := map[string]link{}
	referenced := map[string]bool{}
	heads := 0
	for uri, e := range entries {
		var m lexicon.Move
		if err := json.Unmarshal(e.Value, &m); err != nil {
			return nil, fmt.Errorf("decode %s: %w", uri, err)
		}
		if m.Game != gameURI {
			continue // another game's move in the same repository
		}
		byURI[uri] = link{uri: uri, cid: e.CID, move: m}
		if m.Prev == nil {
			heads++
		} else {
			referenced[m.Prev.URI] = true
		}
	}
	if heads != 1 {
		return nil, fmt.Errorf("want exactly one move without prev, found %d", heads)
	}
	var tails []string
	for uri := range byURI {
		if !referenced[uri] {
			tails = append(tails, uri)
		}
	}
	if len(tails) != 1 {
		return nil, fmt.Errorf("want exactly one uncited move, found %d (a fork?)", len(tails))
	}
	var chain []link
	cur := byURI[tails[0]]
	for {
		chain = append(chain, cur)
		if cur.move.Prev == nil {
			break
		}
		next, ok := byURI[cur.move.Prev.URI]
		if !ok {
			return nil, fmt.Errorf("prev %s is not in either repository", cur.move.Prev.URI)
		}
		if next.cid != cur.move.Prev.CID {
			return nil, fmt.Errorf("prev %s says cid %s but the record has %s",
				cur.move.Prev.URI, cur.move.Prev.CID, next.cid)
		}
		cur = next
	}
	if len(chain) != len(byURI) {
		return nil, fmt.Errorf("%d moves in the chain, %d in the repositories", len(chain), len(byURI))
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain, nil
}

func checkAuthors(chain []link, xDID, oDID string) error {
	for i, l := range chain {
		want := xDID
		if i%2 == 1 {
			want = oDID
		}
		if got := pds.AuthorOf(l.uri); got != want {
			return fmt.Errorf("move %d written by %s, want %s", i, got, want)
		}
	}
	return nil
}

func accounts(creds map[string]string) (*pds.Account, *pds.Account) {
	x := &pds.Account{Handle: creds["THING_X_HANDLE"], Password: creds["THING_X_APP_PASSWORD"]}
	o := &pds.Account{Handle: creds["THING_O_HANDLE"], Password: creds["THING_O_APP_PASSWORD"]}
	if x.Handle == "" || o.Handle == "" || x.Password == "" || o.Password == "" {
		die("credentials file needs THING_X_* and THING_O_* handles and app passwords")
	}
	return x, o
}

func loadCreds(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	creds := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		creds[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return creds, nil
}

func short(did string) string {
	if len(did) > 14 {
		return did[:7] + "…" + did[len(did)-6:]
	}
	return did
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "spike: "+format+"\n", args...)
	os.Exit(1)
}

// render prints the nine sub-boards side by side, which is enough to eyeball a
// replayed game.
func render(s rules.State) string {
	var b strings.Builder
	for row := 0; row < 3; row++ {
		for line := 0; line < 3; line++ {
			b.WriteString("  ")
			for col := 0; col < 3; col++ {
				board := row*3 + col
				for cc := 0; cc < 3; cc++ {
					m := s.Sub[board][line*3+cc]
					switch m {
					case rules.X:
						b.WriteString("X")
					case rules.O:
						b.WriteString("O")
					default:
						b.WriteString(".")
					}
				}
				if col < 2 {
					b.WriteString(" | ")
				}
			}
			b.WriteString("\n")
		}
		if row < 2 {
			b.WriteString("  ------+-------+------\n")
		}
	}
	return b.String()
}
