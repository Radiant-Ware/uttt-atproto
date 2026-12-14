// Package appview serves the XRPC queries over derived state. Two kinds of record are
// read: the retired move chain, which internal/game still resolves for the old queries, and
// the result receipts, whose standing comes from internal/rating. Nothing a caller sees is a
// row this service maintains — it is a fold over what the players wrote.
package appview

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/game"
	"github.com/radiant-ware/uttt-atproto/internal/pds"
	"github.com/radiant-ware/uttt-atproto/internal/rating"
	"github.com/radiant-ware/uttt-atproto/internal/receipt"
	"github.com/radiant-ware/uttt-atproto/internal/rules"
	"github.com/radiant-ware/uttt-atproto/internal/store"
	"github.com/radiant-ware/uttt-atproto/internal/throttle"
)

// Source is the part of the store the queries need. It is an interface so the handlers
// can be tested without a database.
type Source interface {
	Game(ctx context.Context, uri string) (game.Game, error)
	MovesForGame(ctx context.Context, gameURI string) ([]game.Record, error)
	GamesForActor(ctx context.Context, did string, limit int) ([]game.Game, error)
	ResultsForActor(ctx context.Context, did string, limit int) ([]rating.Receipt, error)
	AllResults(ctx context.Context) ([]rating.Receipt, error)
}

// Scopes this client asks for. The game writes no records, so it needs no repo scope; what it
// does need is the right to ask its PDS for a service token aimed at this service, which is the
// `rpc` permission and nothing else. Without it the PDS answers 403 to getServiceAuth.
const Scopes = "atproto rpc:net.radiantware.uttt.match?aud=did:web:uttt.wickd.xyz%23uttt_game"

// ScopesV2 adds the one repository write the game makes: a result receipt, in the player's own
// repository, at the record key the match id names. Nothing else in a player's repo is
// readable or writable with it, and there is no wildcard.
const ScopesV2 = Scopes + " repo:net.radiantware.uttt.result"

// Rivet is how the appview reaches the game runtime. The admin credential stays here; the
// browser gets a short-lived token that can only create and reach actors in one namespace.
type Rivet struct {
	// API is the control plane's base URL, reachable only from this service.
	API string
	// AdminToken is the control plane's admin credential. Never sent to a client.
	AdminToken string
	// Namespace defaults to "default".
	Namespace string
	// Duration is how long an issued token lasts, in seconds.
	Duration int
	// PublicURL is what the browser should connect to, e.g. https://rivet.wickd.xyz.
	PublicURL string
	// HTTP client for the control plane; nil means a default one.
	HTTP *http.Client
}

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
	// Rivet is optional; without it the page is served but cannot start a game.
	Rivet *Rivet
	// ReceiptKeys verify the match actor's signatures on result receipts, by key id. Empty
	// means nothing can be verified, so nothing is rated: better than rating an assertion.
	ReceiptKeys receipt.KeySet
	// Tokens and Reads limit the two endpoints worth abusing: minting a game token costs an
	// actor and a socket, and a public query folds the whole receipt table. Nil allows
	// everything, which is what the tests and the tools want.
	Tokens *throttle.Limiter
	Reads  *throttle.Limiter
}

// New returns a server over src.
func New(src Source) *Server {
	return &Server{
		src:    src,
		now:    time.Now,
		Tokens: throttle.New(6, 3),    // a player reloads a page or three; a script waits
		Reads:  throttle.New(120, 40), // a page asks for three; a loop gets a hundred
	}
}

// clientIP is who to count a request against. The appview listens on loopback behind Caddy, so
// the only peer that can reach it is the proxy: the client is the last address Caddy appended
// to X-Forwarded-For. Taking the *first* value would let a client choose its own bucket by
// sending a header, which is the classic way to defeat a per-caller limit.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if host != "127.0.0.1" && host != "::1" {
		return host
	}
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		parts := strings.Split(forwarded, ",")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	return host
}

// throttleReply answers 429 for a caller that has spent its allowance.
func throttleReply(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+0.5)))
	writeError(w, http.StatusTooManyRequests, "RateLimited", "too many requests; wait a moment")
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

// Metadata is the first client document: identity and the service token, no repository access.
// It stays served so a session that signed in against it keeps working.
func (s *Server) Metadata() ClientMetadata {
	return s.metadata("/oauth/client-metadata.json", Scopes)
}

// MetadataV2 is the client document the page signs in with now: the same identity and service
// token, plus permission to write its own result receipts.
func (s *Server) MetadataV2() ClientMetadata {
	return s.metadata("/oauth/v2/client-metadata.json", ScopesV2)
}

func (s *Server) metadata(path, scope string) ClientMetadata {
	return ClientMetadata{
		// A fresh path, not a cache-busting query: the PDS caches client metadata by
		// client_id, and an old copy keeps refusing a newly-requested scope. Moving the
		// document is the only lever we have on that cache — which is why v2 exists rather
		// than an edit to the document above.
		ClientID:                s.PublicURL + path,
		ClientName:              "uttt-on-atproto",
		ClientURI:               s.PublicURL + "/",
		ApplicationType:         "web",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		Scope:                   scope,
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
	case r.URL.Path == "/receipt-key.json":
		s.serveReceiptKey(w)
	case r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	case r.URL.Path == "/config.js":
		s.serveConfig(w)
	case r.URL.Path == "/api/rivet-token":
		if ok, wait := s.Tokens.Allow(clientIP(r)); !ok {
			throttleReply(w, wait)
			return
		}
		s.issueRivetToken(w, r)
	case r.URL.Path == "/client-metadata.json", r.URL.Path == "/oauth/client-metadata.json":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Metadata())
	case r.URL.Path == "/oauth/v2/client-metadata.json":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.MetadataV2())
	case strings.HasPrefix(r.URL.Path, "/xrpc/"):
		if ok, wait := s.Reads.Allow(clientIP(r)); !ok {
			throttleReply(w, wait)
			return
		}
		s.xrpc(w, r)
	case s.WebDir != "":
		s.serveClient(w, r)
	default:
		http.NotFound(w, r)
	}
}

// serveConfig hands the page the things that differ per deployment, none of them secret.
func (s *Server) serveConfig(w http.ResponseWriter) {
	cfg := map[string]string{
		"aud": "did:web:" + strings.TrimPrefix(strings.TrimPrefix(s.PublicURL, "https://"), "http://") + "#uttt_game",
		"lxm": "net.radiantware.uttt.match",
	}
	if s.Rivet != nil && s.Rivet.PublicURL != "" {
		cfg["rivetUrl"] = s.Rivet.PublicURL
	}
	blob, err := json.Marshal(cfg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = fmt.Fprintf(w, "window.__UTTT__ = %s;\n", blob)
}

// issueRivetToken mints a short-lived scoped token for the browser. Grants: create and read
// actors, and reach their gateways — enough to queue and play, nothing that registers nodes
// or manages pools.
func (s *Server) issueRivetToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.Rivet == nil || s.Rivet.API == "" || s.Rivet.AdminToken == "" {
		writeError(w, http.StatusServiceUnavailable, "RivetNotConfigured", "the game runtime is not configured")
		return
	}
	ns := s.Rivet.Namespace
	if ns == "" {
		ns = "default"
	}
	duration := s.Rivet.Duration
	if duration <= 0 {
		duration = 900
	}
	body, err := json.Marshal(map[string]any{
		"namespace": ns,
		"duration":  duration,
		// Measured, not guessed: actor create/read/list to find and start a match, and
		// gateway read/create to open the socket. `create` on the gateway is what a
		// WebSocket connection needs; without it the socket closes with
		// auth.insufficient_permissions.
		"grants": []map[string]any{
			{"resource": "actor", "target": "any", "operations": []string{"create", "read", "list"}},
			{"resource": "actor_gateway", "target": "any", "operations": []string{"read", "create"}},
		},
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	client := s.Rivet.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(s.Rivet.API, "/")+"/auth/tokens", bytes.NewReader(body))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.Rivet.AdminToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "RivetUnavailable", err.Error())
		return
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		writeError(w, http.StatusBadGateway, "RivetUnavailable", err.Error())
		return
	}
	if resp.StatusCode >= 300 {
		writeError(w, http.StatusBadGateway, "RivetRejected", strings.TrimSpace(string(payload)))
		return
	}
	var issued struct {
		Token     string `json:"token"`
		ExpiresTS int64  `json:"expires_ts"`
	}
	if err := json.Unmarshal(payload, &issued); err != nil || issued.Token == "" {
		writeError(w, http.StatusBadGateway, "RivetRejected", "no token in the control plane's answer")
		return
	}
	writeJSON(w, map[string]any{"token": issued.Token, "expiresTs": issued.ExpiresTS})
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
	case "net.radiantware.uttt.getResults":
		limit, _ := strconv.Atoi(q.Get("limit"))
		s.getResults(ctx, w, q.Get("actor"), limit)
	case "net.radiantware.uttt.getProfile":
		s.getProfile(ctx, w, q.Get("actor"))
	case "net.radiantware.uttt.getLeaderboard":
		limit, _ := strconv.Atoi(q.Get("limit"))
		s.getLeaderboard(ctx, w, limit)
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

// --- result receipts -------------------------------------------------------------
//
// These three read the receipts players wrote into their own repositories. Nothing here is
// stored: a receipt's meaning (agreed, one-sided, disputed) and a player's rating are both
// folds over the records, so the database can be rebuilt from the network without changing
// an answer.

type getResultsOutput struct {
	Results []getResultsEntry `json:"results"`
}

type getResultsEntry struct {
	URI        string `json:"uri"`
	Match      string `json:"match"`
	Opponent   string `json:"opponent"`
	Role       string `json:"role"`
	Outcome    string `json:"outcome"`
	Moves      int    `json:"moves"`
	Transcript string `json:"transcript"`
	EndedAt    string `json:"endedAt"`
	Status     string `json:"status"`
}

type getProfileOutput struct {
	Actor       string `json:"actor"`
	Rating      int    `json:"rating"`
	Games       int    `json:"games"`
	Wins        int    `json:"wins"`
	Losses      int    `json:"losses"`
	Draws       int    `json:"draws"`
	Unconfirmed int    `json:"unconfirmed"`
	Flagged     int    `json:"flagged"`
}

type getLeaderboardOutput struct {
	Players []getLeaderboardPlayer `json:"players"`
}

type getLeaderboardPlayer struct {
	Actor  string `json:"actor"`
	Rating int    `json:"rating"`
	Games  int    `json:"games"`
}

// serveReceiptKey publishes the public half of the actor's signing key, so a third party can
// check a receipt without asking this service whether to believe it.
func (s *Server) serveReceiptKey(w http.ResponseWriter) {
	if len(s.ReceiptKeys) == 0 {
		writeError(w, http.StatusNotFound, "NotFound", "this deployment publishes no receipt keys")
		return
	}
	// A list, sorted by id, so the document is stable across requests and a rotating key can
	// be added without invalidating the old one.
	type key struct {
		ID        string `json:"id"`
		PublicKey string `json:"publicKey"`
	}
	keys := make([]key, 0, len(s.ReceiptKeys))
	for _, id := range s.ReceiptKeys.IDs() {
		keys = append(keys, key{ID: id, PublicKey: base64.RawURLEncoding.EncodeToString(s.ReceiptKeys[id])})
	}
	writeJSON(w, struct {
		Algorithm string `json:"algorithm"`
		Statement string `json:"statement"`
		Keys      []key  `json:"keys"`
	}{"ed25519", receipt.Version, keys})
}

// verified marks each receipt with whether its signature checks out. Everything downstream —
// pairing, ratings, the leaderboard — only believes what came back verified.
func (s *Server) verified(rs []rating.Receipt) []rating.Receipt {
	out := make([]rating.Receipt, len(rs))
	for i, r := range rs {
		r.Verified = s.ReceiptKeys.Verify(r.Match, r.Outcome, r.Moves, r.Transcript, r.Signature) == nil
		out[i] = r
	}
	return out
}

func (s *Server) getResults(ctx context.Context, w http.ResponseWriter, actor string, limit int) {
	if actor == "" {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "actor is required")
		return
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	receipts, err := s.src.ResultsForActor(ctx, actor, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	receipts = s.verified(receipts)
	// Matches come back oldest first, which is the order a rating folds in; the player's
	// history reads newest first.
	matches := rating.Matches(receipts)
	out := getResultsOutput{Results: make([]getResultsEntry, 0, len(matches))}
	for i := len(matches) - 1; i >= 0 && len(out.Results) < limit; i-- {
		m := matches[i]
		r, ok := m.ReceiptFor(actor)
		if !ok {
			continue
		}
		out.Results = append(out.Results, getResultsEntry{
			URI:        r.URI,
			Match:      m.Match,
			Opponent:   r.Opponent,
			Role:       r.Role,
			Outcome:    r.Outcome,
			Moves:      r.Moves,
			Transcript: r.Transcript,
			EndedAt:    r.EndedAt.UTC().Format(time.RFC3339Nano),
			Status:     string(m.Status),
		})
	}
	writeJSON(w, out)
}

// standing folds the whole table. One player's rating is not a property of their own
// receipts alone — each match is scored against the opponent's rating at that moment — so
// the fold has to see every match. The cost is one scan of the receipts per request, which
// is the right trade while the table fits in memory; a per-match rating table would be a
// cache, and a cache of a fold is a second source of truth.
func (s *Server) standing(ctx context.Context) (map[string]*rating.Standing, error) {
	receipts, err := s.src.AllResults(ctx)
	if err != nil {
		return nil, err
	}
	return rating.Table(rating.Matches(s.verified(receipts))), nil
}

func (s *Server) getProfile(ctx context.Context, w http.ResponseWriter, actor string) {
	if actor == "" {
		writeError(w, http.StatusBadRequest, "InvalidRequest", "actor is required")
		return
	}
	table, err := s.standing(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	st, ok := table[actor]
	if !ok {
		// A player with no receipts is unrated, not unknown: answer with the seed rather
		// than an error, so a client can show a profile for anyone.
		st = &rating.Standing{Actor: actor, Rating: rating.Seed}
	}
	writeJSON(w, getProfileOutput{
		Actor:       actor,
		Rating:      int(math.Round(st.Rating)),
		Games:       st.Games,
		Wins:        st.Wins,
		Losses:      st.Losses,
		Draws:       st.Draws,
		Unconfirmed: st.Unconfirmed,
		Flagged:     st.Flagged,
	})
}

func (s *Server) getLeaderboard(ctx context.Context, w http.ResponseWriter, limit int) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	table, err := s.standing(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	players := make([]getLeaderboardPlayer, 0, len(table))
	for _, st := range table {
		if st.Games == 0 {
			// Nothing rated. A flagged or abandoned-only history is visible on the profile,
			// but a leaderboard of people who have played nothing is noise — and it is what
			// a forged match would otherwise put there.
			continue
		}
		players = append(players, getLeaderboardPlayer{
			Actor: st.Actor, Rating: int(math.Round(st.Rating)), Games: st.Games,
		})
	}
	sort.Slice(players, func(i, j int) bool {
		if players[i].Rating != players[j].Rating {
			return players[i].Rating > players[j].Rating
		}
		if players[i].Games != players[j].Games {
			return players[i].Games > players[j].Games
		}
		return players[i].Actor < players[j].Actor
	})
	if len(players) > limit {
		players = players[:limit]
	}
	writeJSON(w, getLeaderboardOutput{Players: players})
}
