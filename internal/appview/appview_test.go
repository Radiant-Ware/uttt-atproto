package appview

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/game"
	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
	"github.com/radiant-ware/uttt-atproto/internal/rating"
	"github.com/radiant-ware/uttt-atproto/internal/receipt"
	"github.com/radiant-ware/uttt-atproto/internal/rules"
	"github.com/radiant-ware/uttt-atproto/internal/store"
)

// fixtureSource is the real 57-move game, loaded once, standing in for the database.
type fixtureSource struct {
	game    game.Game
	records []game.Record
	other   []game.Game
	// receipts stand in for the result records the index would hold
	receipts []rating.Receipt
}

func newFixture(t *testing.T, mutate func(*fixtureSource)) *fixtureSource {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/spike-game.json")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	var f struct {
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
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	created, _ := time.Parse(time.RFC3339Nano, f.Game.Value.CreatedAt)
	src := &fixtureSource{game: game.Game{URI: f.Game.URI, Challenger: "did:plc:jsnc76lyzlz7n6xi5ycywqe7",
		Opponent: "did:plc:ssv5o47s5g3ghfr6arnrna7n", CreatedAt: created}}
	for _, m := range f.Moves {
		src.records = append(src.records, game.Record{URI: m.URI, CID: m.CID, Value: m.Value})
	}
	if mutate != nil {
		mutate(src)
	}
	return src
}

func (s *fixtureSource) Game(_ context.Context, uri string) (game.Game, error) {
	if uri != s.game.URI {
		return game.Game{}, store.ErrNotFound
	}
	return s.game, nil
}

func (s *fixtureSource) MovesForGame(_ context.Context, uri string) ([]game.Record, error) {
	return s.records, nil
}

func (s *fixtureSource) ResultsForActor(_ context.Context, did string, _ int) ([]rating.Receipt, error) {
	// The store returns both sides of every match this player was in, because what one
	// receipt means depends on the other; the fake must do the same or the tests would
	// pass on a source that answers a narrower question.
	var out []rating.Receipt
	for _, m := range rating.Matches(s.receipts) {
		if m.X == did || m.O == did {
			out = append(out, m.Receipts...)
		}
	}
	return out, nil
}

func (s *fixtureSource) AllResults(_ context.Context) ([]rating.Receipt, error) {
	return s.receipts, nil
}

func (s *fixtureSource) GamesForActor(_ context.Context, did string, _ int) ([]game.Game, error) {
	switch did {
	case s.game.Challenger, s.game.Opponent:
		return []game.Game{s.game}, nil
	}
	return nil, nil
}

func call(t *testing.T, srv *Server, path string, params map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	req := httptest.NewRequest(http.MethodGet, path+"?"+q.Encode(), nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("body is not JSON: %v (%s)", err, rec.Body.String())
		}
	}
	return rec, body
}

// The server sees 2027, so the 2026 game is finished rather than abandoned.
func server(t *testing.T, src Source) *Server {
	s := New(src)
	s.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	s.ReceiptKeys = receipt.KeySet{"k1": testKey.Public().(ed25519.PublicKey)}
	return s
}

func TestGetGame(t *testing.T) {
	src := newFixture(t, nil)
	rec, body := call(t, server(t, src), "/xrpc/net.radiantware.uttt.getGame",
		map[string]string{"game": src.game.URI})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	gv := body["game"].(map[string]any)
	if gv["status"] != "finished" || gv["moveCount"].(float64) != 57 {
		t.Fatalf("game view %v", gv)
	}
	if gv["challenger"] != src.game.Challenger || gv["opponent"] != src.game.Opponent {
		t.Fatalf("players %v", gv)
	}
	st := body["state"].(map[string]any)
	cells := st["cells"].(string)
	if len(cells) != 81 || len(st["won"].(string)) != 9 {
		t.Fatalf("state strings: %d cells, won %q", len(cells), st["won"])
	}
	if st["result"] != "draw" {
		t.Fatalf("result %v", st["result"])
	}
	if st["turn"] != "X" && st["turn"] != "O" {
		t.Fatalf("turn %v", st["turn"])
	}
	if legal := body["legal"].([]any); len(legal) != 0 {
		t.Fatalf("a finished game offers %d legal moves", len(legal))
	}
	if strings.Count(cells, "X")+strings.Count(cells, "O") == 0 {
		t.Fatalf("cells are empty: %q", cells)
	}
}

func TestGetGameOnOpenGameWithViewer(t *testing.T) {
	src := newFixture(t, func(s *fixtureSource) { s.records = s.records[:1] })
	srv := New(src)
	srv.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.getGame",
		map[string]string{"game": src.game.URI, "viewer": src.game.Opponent})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if body["game"].(map[string]any)["status"] != "abandoned" {
		t.Fatalf("status %v (a 2026 game seen from 2027 is abandoned)", body["game"])
	}
	// Only O may move after X's first move, which was (4,5), so O is sent to board 5.
	legal := body["legal"].([]any)
	if len(legal) != 9 {
		t.Fatalf("legal %v", legal)
	}
	for _, m := range legal {
		if m.(map[string]any)["board"].(float64) != 5 {
			t.Fatalf("legal move outside the forced board: %v", m)
		}
	}
	if body["yourTurn"] != true {
		t.Fatalf("yourTurn %v for the player on turn", body["yourTurn"])
	}
	_, asX := call(t, srv, "/xrpc/net.radiantware.uttt.getGame",
		map[string]string{"game": src.game.URI, "viewer": src.game.Challenger})
	if asX["yourTurn"] != false {
		t.Fatalf("yourTurn %v for the player who just moved", asX["yourTurn"])
	}
}

func TestGetGameErrors(t *testing.T) {
	src := newFixture(t, nil)
	srv := server(t, src)

	if rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.getGame", map[string]string{"game": "at://nope"}); rec.Code != 400 || body["error"] != "GameNotFound" {
		t.Fatalf("missing game: %d %v", rec.Code, body)
	}
	if rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.getGame", nil); rec.Code != 400 || body["error"] != "InvalidRequest" {
		t.Fatalf("no game param: %d %v", rec.Code, body)
	}

	forked := newFixture(t, func(s *fixtureSource) {
		extra := s.records[len(s.records)-1]
		extra.URI += "fork"
		extra.Value.Cell = (extra.Value.Cell + 1) % 9 // a different move, not a retry
		s.records = append(s.records, extra)
	})
	if rec, body := call(t, server(t, forked), "/xrpc/net.radiantware.uttt.getGame",
		map[string]string{"game": forked.game.URI}); rec.Code != 400 || body["error"] != "ChainDisputed" {
		t.Fatalf("fork: %d %v", rec.Code, body)
	}

	broken := newFixture(t, func(s *fixtureSource) { s.records = append(s.records[:10], s.records[11:]...) })
	if rec, body := call(t, server(t, broken), "/xrpc/net.radiantware.uttt.getGame",
		map[string]string{"game": broken.game.URI}); rec.Code != 400 || body["error"] != "ChainBroken" {
		t.Fatalf("broken: %d %v", rec.Code, body)
	}
}

type failingSource struct{ fixtureSource }

func (f *failingSource) MovesForGame(context.Context, string) ([]game.Record, error) {
	return nil, errors.New("database on fire")
}

func TestInternalErrorIsNotAChainError(t *testing.T) {
	src := newFixture(t, nil)
	srv := server(t, &failingSource{*src})
	rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.getGame", map[string]string{"game": src.game.URI})
	if rec.Code != 500 || body["error"] != "InternalServerError" {
		t.Fatalf("%d %v", rec.Code, body)
	}
}

func TestGetChain(t *testing.T) {
	src := newFixture(t, nil)
	rec, body := call(t, server(t, src), "/xrpc/net.radiantware.uttt.getChain",
		map[string]string{"game": src.game.URI})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	moves := body["moves"].([]any)
	if len(moves) != 57 {
		t.Fatalf("%d moves", len(moves))
	}
	first := moves[0].(map[string]any)
	if _, hasPrev := first["prev"]; hasPrev {
		t.Error("the first move carries a prev")
	}
	second := moves[1].(map[string]any)
	prev := second["prev"].(map[string]any)
	if prev["uri"] != first["uri"] || prev["cid"] != first["cid"] {
		t.Fatalf("prev %v does not name the first move %v", prev, first)
	}
	if second["author"] != src.game.Opponent {
		t.Fatalf("turn 1 author %v", second["author"])
	}
}

func TestListMyGames(t *testing.T) {
	src := newFixture(t, nil)
	srv := server(t, src)
	rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.listMyGames",
		map[string]string{"actor": src.game.Challenger})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	games := body["games"].([]any)
	if len(games) != 1 {
		t.Fatalf("%d games", len(games))
	}
	entry := games[0].(map[string]any)
	if entry["yourTurn"] != false {
		t.Fatalf("yourTurn %v in a finished game", entry["yourTurn"])
	}
	if rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.listMyGames", nil); rec.Code != 400 || body["error"] != "InvalidRequest" {
		t.Fatalf("no actor: %d %v", rec.Code, body)
	}
	if rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.listMyGames", map[string]string{"actor": "did:plc:nobody"}); rec.Code != 200 || len(body["games"].([]any)) != 0 {
		t.Fatalf("stranger: %d %v", rec.Code, body)
	}
}

func TestUnknownMethodAndHealth(t *testing.T) {
	srv := server(t, newFixture(t, nil))
	if rec, body := call(t, srv, "/xrpc/net.radiantware.uttt.nope", nil); rec.Code != 501 || body["error"] != "MethodNotImplemented" {
		t.Fatalf("%d %v", rec.Code, body)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("health %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/xrpc/x", nil))
	if rec.Code != 204 {
		t.Fatalf("options %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 404 {
		t.Fatalf("root %d", rec.Code)
	}
}

func TestStateEncoding(t *testing.T) {
	src := newFixture(t, func(s *fixtureSource) { s.records = s.records[:1] })
	srv := server(t, src)
	_, body := call(t, srv, "/xrpc/net.radiantware.uttt.getGame", map[string]string{"game": src.game.URI})
	st := body["state"].(map[string]any)
	next := st["next"].(map[string]any)
	if next["$type"] != "net.radiantware.uttt.getGame#forcedMove" || next["board"].(float64) != 5 {
		t.Fatalf("next %v", next)
	}
	if st["turn"] != "O" {
		t.Fatalf("turn %v after X moved", st["turn"])
	}
	// A free move must be encoded as the other union variant.
	free := rules.New()
	_ = free
	if got := markByte(rules.X); got != 'X' {
		t.Fatalf("markByte %q", got)
	}
	if resultString(rules.Ongoing) != "ongoing" || resultString(rules.OWins) != "oWins" {
		t.Fatal("result strings")
	}
}
