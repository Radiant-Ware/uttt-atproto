// Package appview serves the three XRPC queries over derived state. It reads records
// from a Source (the database) and derives everything else with internal/game, so what a
// caller sees is a replay of what the players wrote, not a row this service maintains.
package appview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/game"
	"github.com/radiant-ware/uttt-atproto/internal/pds"
	"github.com/radiant-ware/uttt-atproto/internal/rules"
	"github.com/radiant-ware/uttt-atproto/internal/store"
)

// Source is the part of the store the queries need. It is an interface so the handlers
// can be tested without a database.
type Source interface {
	Game(ctx context.Context, uri string) (game.Game, error)
	MovesForGame(ctx context.Context, gameURI string) ([]game.Record, error)
	GamesForActor(ctx context.Context, did string, limit int) ([]game.Game, error)
}

// Scopes this client asks for: the minimum to write its own records, and the atproto
// scope the profile requires. Never a wildcard repo scope.
const Scopes = "atproto repo:net.radiantware.uttt.move?action=create repo:net.radiantware.uttt.game?action=create"

// Server answers XRPC queries, serves the client, and publishes the OAuth client
// metadata that the client_id points at. Now is injectable so status derivation is
// testable.
type Server struct {
	src Source
	now func() time.Time
	// PublicURL is the origin the client is served from, e.g. https://uttt.wickd.xyz.
	// It is the client_id's origin, so it cannot be guessed from the request: a proxy
	// in front may rewrite Host.
	PublicURL string
	// WebDir is the built client. Empty means no client is served.
	WebDir string
}

// New returns a server over src.
func New(src Source) *Server {
	return &Server{src: src, now: time.Now}
}

// ClientMetadata is the document the OAuth client_id resolves to. Every field here is
// load-bearing: the scope must be declared before it can be requested, and the redirect
// URI must match what the client actually sends.
type ClientMetadata struct {
	ClientID              string   `json:"client_id"`
	ClientName            string   `json:"client_name"`
	ClientURI             string   `json:"client_uri"`
	ApplicationType       string   `json:"application_type"`
	GrantTypes            []string `json:"grant_types"`
	Scope                 string   `json:"scope"`
	ResponseTypes         []string `json:"response_types"`
	RedirectURIs          []string `json:"redirect_uris"`
	DPoPBoundAccessTokens bool     `json:"dpop_bound_access_tokens"`
	// Public clients do not authenticate at the token endpoint. The field is optional in
	// the spec, but leaving it out makes some clients assume the OAuth default
	// (client_secret_basic) and refuse the metadata outright.
	TokenEndpointAuthMethod string `json:"token_endpoint_auth_method"`
}

// Metadata is the client metadata for this deployment.
func (s *Server) Metadata() ClientMetadata {
	return ClientMetadata{
		ClientID:                s.PublicURL + "/client-metadata.json",
		ClientName:              "uttt-on-atproto",
		ClientURI:               s.PublicURL + "/",
		ApplicationType:         "web",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		Scope:                   Scopes,
		ResponseTypes:           []string{"code"},
		RedirectURIs:            []string{s.PublicURL + "/oauth/callback"},
		DPoPBoundAccessTokens:   true,
		TokenEndpointAuthMethod: "none",
	}
}

// ServeHTTP routes the XRPC methods this service implements.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch {
	case r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	case r.URL.Path == "/client-metadata.json":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Metadata())
	case strings.HasPrefix(r.URL.Path, "/xrpc/"):
		s.xrpc(w, r)
	case s.WebDir != "":
		s.serveClient(w, r)
	default:
		http.NotFound(w, r)
	}
}

// serveClient serves the built browser client, falling back to index.html so the OAuth
// callback path (/oauth/callback) lands in the app rather than a 404.
func (s *Server) serveClient(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	clean := path.Clean("/" + r.URL.Path)
	file := filepath.Join(s.WebDir, clean)
	if info, err := os.Stat(file); err == nil && !info.IsDir() {
		http.ServeFile(w, r, file)
		return
	}
	index := filepath.Join(s.WebDir, "index.html")
	if _, err := os.Stat(index); err != nil {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, index)
}

func (s *Server) xrpc(w http.ResponseWriter, r *http.Request) {
	nsid := strings.TrimPrefix(r.URL.Path, "/xrpc/")
	q := r.URL.Query()
	ctx := r.Context()
	switch nsid {
	case "net.radiantware.uttt.getGame":
		s.getGame(ctx, w, q.Get("game"), q.Get("viewer"))
	case "net.radiantware.uttt.listMyGames":
		limit, _ := strconv.Atoi(q.Get("limit"))
		s.listMyGames(ctx, w, q.Get("actor"), limit)
	case "net.radiantware.uttt.getChain":
		s.getChain(ctx, w, q.Get("game"))
	default:
		writeError(w, http.StatusNotImplemented, "MethodNotImplemented", nsid+" is not implemented here")
	}
}

func (s *Server) getGame(ctx context.Context, w http.ResponseWriter, uri, viewer string) {
	v, err := s.view(ctx, uri)
	if err != nil {
		writeViewError(w, uri, err)
		return
	}
	out := getGameOutput{
		Game:  gameViewOf(v),
		State: stateOf(v.State),
		Legal: movesOf(v.Legal),
	}
	if viewer != "" {
		turn := v.YourTurn(viewer)
		out.YourTurn = &turn
	}
	writeJSON(w, out)
}

func (s *Server) listMyGames(ctx context.Context, w http.ResponseWriter, actor string, limit int) {
	if actor == "" {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "actor is required")
		return
	}
	games, err := s.src.GamesForActor(ctx, actor, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	out := listMyGamesOutput{Games: make([]listMyGamesEntry, 0, len(games))}
	for _, g := range games {
		v, err := s.view(ctx, g.URI)
		if err != nil {
			continue // a broken or forked game is reported by getGame, not listed here
		}
		turn := v.YourTurn(actor)
		out.Games = append(out.Games, listMyGamesEntry{Game: gameViewOf(v), YourTurn: &turn})
	}
	writeJSON(w, out)
}

func (s *Server) getChain(ctx context.Context, w http.ResponseWriter, uri string) {
	v, err := s.view(ctx, uri)
	if err != nil {
		writeViewError(w, uri, err)
		return
	}
	out := getChainOutput{Game: uri, Moves: make([]chainMove, 0, len(v.Chain))}
	for _, r := range v.Chain {
		m := chainMove{URI: r.URI, CID: r.CID, Author: pds.AuthorOf(r.URI), Turn: r.Value.Turn,
			Board: r.Value.Board, Cell: r.Value.Cell, CreatedAt: r.Value.CreatedAt}
		if r.Value.Prev != nil {
			m.Prev = &strongRef{URI: r.Value.Prev.URI, CID: r.Value.Prev.CID}
		}
		out.Moves = append(out.Moves, m)
	}
	writeJSON(w, out)
}

// view loads and derives one game. Derivation errors keep their meaning: a forked chain
// is disputed, a broken one is broken, and neither is reported as a server fault.
func (s *Server) view(ctx context.Context, uri string) (game.View, error) {
	if uri == "" {
		return game.View{}, errBadRequest
	}
	g, err := s.src.Game(ctx, uri)
	if err != nil {
		return game.View{}, err
	}
	records, err := s.src.MovesForGame(ctx, uri)
	if err != nil {
		return game.View{}, err
	}
	return game.Resolve(g, records, s.now())
}

var errBadRequest = errors.New("game parameter is required")

// --- wire types, matching the Lexicons in lexicons/net/radiantware/uttt/ ---

type gameView struct {
	URI        string  `json:"uri"`
	Challenger string  `json:"challenger"`
	Opponent   string  `json:"opponent"`
	CreatedAt  string  `json:"createdAt"`
	Status     string  `json:"status"`
	MoveCount  int     `json:"moveCount"`
	LastMoveAt *string `json:"lastMoveAt,omitempty"`
}

type freeMove struct {
	Type string `json:"$type"`
	Any  bool   `json:"any"`
}

type forcedMove struct {
	Type  string `json:"$type"`
	Board int    `json:"board"`
}

type stateView struct {
	Cells  string `json:"cells"`
	Won    string `json:"won"`
	Turn   string `json:"turn"`
	Next   any    `json:"next"`
	Result string `json:"result"`
}

type moveView struct {
	Board int `json:"board"`
	Cell  int `json:"cell"`
}

type getGameOutput struct {
	Game     gameView   `json:"game"`
	State    stateView  `json:"state"`
	Legal    []moveView `json:"legal"`
	YourTurn *bool      `json:"yourTurn,omitempty"`
}

type listMyGamesEntry struct {
	Game     gameView `json:"game"`
	YourTurn *bool    `json:"yourTurn,omitempty"`
}

type listMyGamesOutput struct {
	Games []listMyGamesEntry `json:"games"`
}

type strongRef struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

type chainMove struct {
	URI       string     `json:"uri"`
	CID       string     `json:"cid"`
	Prev      *strongRef `json:"prev,omitempty"`
	Author    string     `json:"author"`
	Turn      int        `json:"turn"`
	Board     int        `json:"board"`
	Cell      int        `json:"cell"`
	CreatedAt string     `json:"createdAt"`
}

type getChainOutput struct {
	Game  string      `json:"game"`
	Moves []chainMove `json:"moves"`
}

func gameViewOf(v game.View) gameView {
	g := gameView{URI: v.Game.URI, Challenger: v.Game.Challenger, Opponent: v.Game.Opponent,
		CreatedAt: formatTime(v.Game.CreatedAt), Status: string(v.Status), MoveCount: v.MoveCount}
	if !v.LastMove.IsZero() {
		last := formatTime(v.LastMove)
		g.LastMoveAt = &last
	}
	return g
}

func stateOf(s rules.State) stateView {
	cells := make([]byte, 0, 81)
	for b := 0; b < 9; b++ {
		for c := 0; c < 9; c++ {
			cells = append(cells, markByte(s.Sub[b][c]))
		}
	}
	won := make([]byte, 0, 9)
	for b := 0; b < 9; b++ {
		won = append(won, markByte(s.Won[b]))
	}
	next := any(freeMove{Type: "net.radiantware.uttt.getGame#freeMove", Any: true})
	if f, ok := s.Next.(rules.Forced); ok {
		next = forcedMove{Type: "net.radiantware.uttt.getGame#forcedMove", Board: f.Board}
	}
	return stateView{Cells: string(cells), Won: string(won), Turn: s.Turn.String(),
		Next: next, Result: resultString(s.Result)}
}

func movesOf(ps []rules.Pos) []moveView {
	out := make([]moveView, len(ps))
	for i, p := range ps {
		out[i] = moveView{Board: p.Board, Cell: p.Cell}
	}
	return out
}

func markByte(m rules.Mark) byte {
	switch m {
	case rules.X:
		return 'X'
	case rules.O:
		return 'O'
	}
	return '.'
}

func resultString(o rules.Outcome) string {
	switch o {
	case rules.XWins:
		return "xWins"
	case rules.OWins:
		return "oWins"
	case rules.Draw:
		return "draw"
	}
	return "ongoing"
}

func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func writeViewError(w http.ResponseWriter, uri string, err error) {
	switch {
	case errors.Is(err, errBadRequest):
		writeError(w, http.StatusBadRequest, "InvalidRequest", "game parameter is required")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusBadRequest, "GameNotFound", "no game at "+uri)
	case errors.Is(err, game.ErrForked):
		writeError(w, http.StatusBadRequest, "ChainDisputed", err.Error())
	case errors.Is(err, game.ErrBrokenChain):
		writeError(w, http.StatusBadRequest, "ChainBroken", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": message})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		fmt.Fprintf(w, `{"error":"InternalServerError"}`)
	}
}
