// Package store is the database behind the index. It holds records and a cursor, never
// derived state: the position, the status and the legal moves all come from replaying
// what is here (internal/game), so a lost or stale database cannot invent a game.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/radiant-ware/uttt-atproto/internal/game"
	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
	"github.com/radiant-ware/uttt-atproto/internal/pds"
	"github.com/radiant-ware/uttt-atproto/internal/rating"
)

// Store wraps a connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects and verifies the database answers.
func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("store: parse database url: %w", err)
	}
	cfg.MaxConns = 4 // two processes, two pools, well under any free-tier limit
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Ping reports whether the database still answers, for a health endpoint.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// ErrNotFound is returned when a record or game is not in the index.
var ErrNotFound = errors.New("store: not found")

// PutGame records a challenge. The challenger is the repository the record lives in;
// writing the same record twice is a no-op, because the index is fed by an at-least-once
// stream.
func (s *Store) PutGame(ctx context.Context, uri, cid string, value lexicon.Game) (bool, error) {
	created, err := time.Parse(time.RFC3339Nano, value.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("store: game %s createdAt %q: %w", uri, value.CreatedAt, err)
	}
	tag, err := s.pool.Exec(ctx, `
		insert into games (at_uri, challenger, opponent, created_at)
		values ($1, $2, $3, $4)
		on conflict (at_uri) do update set opponent = excluded.opponent
		where games.opponent = '' or games.opponent = excluded.opponent`,
		uri, pds.AuthorOf(uri), value.Opponent, created)
	if err != nil {
		return false, fmt.Errorf("store: put game %s: %w", uri, err)
	}
	return tag.RowsAffected() > 0, nil
}

// PutMove records one move. It returns false when the move was already there, which is
// how at-least-once delivery stays harmless: the at_uri is the key, so a redelivered
// event changes nothing and does not double-count.
func (s *Store) PutMove(ctx context.Context, uri, cid string, value lexicon.Move) (bool, error) {
	var prevURI, prevCID *string
	if value.Prev != nil {
		prevURI, prevCID = &value.Prev.URI, &value.Prev.CID
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback(ctx)

	created, err := time.Parse(time.RFC3339Nano, value.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("store: move %s createdAt %q: %w", uri, value.CreatedAt, err)
	}

	var inserted bool
	err = tx.QueryRow(ctx, `
		insert into moves (at_uri, game_uri, author, turn, board, cell, prev_uri, prev_cid, cid, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (at_uri) do nothing
		returning true`,
		uri, value.Game, pds.AuthorOf(uri), value.Turn, value.Board, value.Cell, prevURI, prevCID, cid, created).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // already indexed
	}
	if err != nil {
		return false, fmt.Errorf("store: put move %s: %w", uri, err)
	}

	if _, err := tx.Exec(ctx, `
		update games set move_count = move_count + 1,
		                 last_move_at = greatest(coalesce(last_move_at, to_timestamp(0)), $2)
		where at_uri = $1`, value.Game, created); err != nil {
		return false, fmt.Errorf("store: count move: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: commit move %s: %w", uri, err)
	}
	return true, nil
}

// EnsureGame inserts a stub for a game referenced by a move but not yet indexed, so the
// move has somewhere to point; the game record reconciles it later.
func (s *Store) EnsureGame(ctx context.Context, uri string, createdAt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		insert into games (at_uri, challenger, opponent, created_at)
		values ($1, $2, '', $3)
		on conflict (at_uri) do nothing`, uri, pds.AuthorOf(uri), createdAt)
	if err != nil {
		return fmt.Errorf("store: ensure game %s: %w", uri, err)
	}
	return nil
}

// Game returns one game, or ErrNotFound.
func (s *Store) Game(ctx context.Context, uri string) (game.Game, error) {
	var g game.Game
	err := s.pool.QueryRow(ctx, `
		select at_uri, challenger, opponent, created_at from games where at_uri = $1`, uri).
		Scan(&g.URI, &g.Challenger, &g.Opponent, &g.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, ErrNotFound
	}
	if err != nil {
		return g, fmt.Errorf("store: game %s: %w", uri, err)
	}
	return g, nil
}

// MovesForGame returns every move indexed for a game, in no particular order: the caller
// resolves the chain from the records themselves.
func (s *Store) MovesForGame(ctx context.Context, gameURI string) ([]game.Record, error) {
	rows, err := s.pool.Query(ctx, `
		select at_uri, cid, turn, board, cell, prev_uri, prev_cid, created_at
		from moves where game_uri = $1`, gameURI)
	if err != nil {
		return nil, fmt.Errorf("store: moves for %s: %w", gameURI, err)
	}
	defer rows.Close()
	var out []game.Record
	for rows.Next() {
		var (
			uri, cid          string
			createdAt         time.Time
			turn, board, cell int
			prevURI, prevCID  *string
		)
		if err := rows.Scan(&uri, &cid, &turn, &board, &cell, &prevURI, &prevCID, &createdAt); err != nil {
			return nil, fmt.Errorf("store: scan move: %w", err)
		}
		m := lexicon.Move{Type: lexicon.NSIDMove, Game: gameURI, Turn: turn, Board: board,
			Cell: cell, CreatedAt: createdAt.UTC().Format("2006-01-02T15:04:05.000Z")}
		if prevURI != nil && prevCID != nil {
			m.Prev = &lexicon.StrongRef{URI: *prevURI, CID: *prevCID}
		}
		out = append(out, game.Record{URI: uri, CID: cid, Value: m})
	}
	return out, rows.Err()
}

// GamesForActor returns the games a DID is party to, most recent activity first.
func (s *Store) GamesForActor(ctx context.Context, did string, limit int) ([]game.Game, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		select at_uri, challenger, opponent, created_at from games
		where challenger = $1 or opponent = $1
		order by coalesce(last_move_at, created_at) desc
		limit $2`, did, limit)
	if err != nil {
		return nil, fmt.Errorf("store: games for %s: %w", did, err)
	}
	defer rows.Close()
	var out []game.Game
	for rows.Next() {
		var g game.Game
		if err := rows.Scan(&g.URI, &g.Challenger, &g.Opponent, &g.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan game: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Cursor is where the indexer got to in the event stream.
func (s *Store) Cursor(ctx context.Context, id string) (int64, bool, error) {
	var seq int64
	err := s.pool.QueryRow(ctx, `select seq from indexer_cursor where id = $1`, id).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: cursor: %w", err)
	}
	return seq, true, nil
}

// SaveCursor stores the last processed sequence number.
func (s *Store) SaveCursor(ctx context.Context, id string, seq int64) error {
	_, err := s.pool.Exec(ctx, `
		insert into indexer_cursor (id, seq, updated_at) values ($1, $2, now())
		on conflict (id) do update set seq = excluded.seq, updated_at = now()`, id, seq)
	if err != nil {
		return fmt.Errorf("store: save cursor: %w", err)
	}
	return nil
}

// AddPlayer records an account this indexer follows, so backfill knows where to look
// after a restart.
func (s *Store) AddPlayer(ctx context.Context, did string) error {
	if did == "" {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `insert into players (did) values ($1) on conflict do nothing`, did); err != nil {
		return fmt.Errorf("store: add player %s: %w", did, err)
	}
	return nil
}

// Players lists the accounts to backfill.
func (s *Store) Players(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `select did from players order by did`)
	if err != nil {
		return nil, fmt.Errorf("store: players: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var did string
		if err := rows.Scan(&did); err != nil {
			return nil, err
		}
		out = append(out, did)
	}
	return out, rows.Err()
}

// DeleteMove removes an indexed move. The repository is authoritative: if a record is
// gone, the chain no longer holds together, and derivation will say so (disputed) rather
// than silently splicing the neighbours.
func (s *Store) DeleteMove(ctx context.Context, uri string) error {
	_, err := s.pool.Exec(ctx, `delete from moves where at_uri = $1`, uri)
	if err != nil {
		return fmt.Errorf("store: delete move %s: %w", uri, err)
	}
	return nil
}

// DeleteGame removes an indexed game and its moves.
func (s *Store) DeleteGame(ctx context.Context, uri string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from moves where game_uri = $1`, uri); err != nil {
		return fmt.Errorf("store: delete moves for %s: %w", uri, err)
	}
	if _, err := tx.Exec(ctx, `delete from games where at_uri = $1`, uri); err != nil {
		return fmt.Errorf("store: delete game %s: %w", uri, err)
	}
	return tx.Commit(ctx)
}

// PurgeAccount removes everything an account contributed, for an account-deletion event.
func (s *Store) PurgeAccount(ctx context.Context, did string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{
		`delete from moves where author = $1`,
		// A deleted account's receipts go with it. The opponent's receipt of the same
		// match stays: it is theirs, and its match becomes unconfirmed, which is true.
		`delete from results where author = $1`,
		`delete from games where challenger = $1 or opponent = $1`,
		`delete from players where did = $1`,
	} {
		if _, err := tx.Exec(ctx, q, did); err != nil {
			return fmt.Errorf("store: purge %s: %w", did, err)
		}
	}
	return tx.Commit(ctx)
}

// PutResult stores one receipt. It is idempotent in both directions: the record's AT-URI is
// the primary key (at-least-once delivery re-stores the same row) and (author, match) is
// unique (a client that republishes its own receipt overwrites it, because the record key
// is the match id). The bool reports that the row is stored, which on a conflict is an
// update rather than an insert.
func (s *Store) PutResult(ctx context.Context, uri, cid string, value lexicon.Result) (bool, error) {
	ended, err := time.Parse(time.RFC3339Nano, value.EndedAt)
	if err != nil {
		return false, fmt.Errorf("store: result %s endedAt %q: %w", uri, value.EndedAt, err)
	}
	if _, err := s.pool.Exec(ctx, `
		insert into results (at_uri, cid, author, match, opponent, role, outcome, moves, transcript, signature, ended_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (author, match) do update set
			at_uri     = excluded.at_uri,
			cid        = excluded.cid,
			opponent   = excluded.opponent,
			role       = excluded.role,
			outcome    = excluded.outcome,
			moves      = excluded.moves,
			transcript = excluded.transcript,
			signature  = excluded.signature,
			ended_at   = excluded.ended_at,
			indexed_at = now()`,
		uri, cid, pds.AuthorOf(uri), value.Match, value.Opponent, value.Role, value.Outcome,
		value.Moves, value.Transcript, value.Signature, ended); err != nil {
		return false, fmt.Errorf("store: put result %s: %w", uri, err)
	}
	return true, nil
}

// DeleteResult removes a receipt whose record is gone from its repository. The match it
// named keeps the other side's receipt, and what that adds up to is rating's decision.
func (s *Store) DeleteResult(ctx context.Context, uri string) error {
	if _, err := s.pool.Exec(ctx, `delete from results where at_uri = $1`, uri); err != nil {
		return fmt.Errorf("store: delete result %s: %w", uri, err)
	}
	return nil
}

const resultColumns = `at_uri, cid, author, match, opponent, role, outcome, moves, transcript, signature, ended_at`

func scanReceipts(rows pgx.Rows) ([]rating.Receipt, error) {
	defer rows.Close()
	var out []rating.Receipt
	for rows.Next() {
		var r rating.Receipt
		if err := rows.Scan(&r.URI, &r.CID, &r.Author, &r.Match, &r.Opponent, &r.Role,
			&r.Outcome, &r.Moves, &r.Transcript, &r.Signature, &r.EndedAt); err != nil {
			return nil, fmt.Errorf("store: scan result: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ResultsForActor returns every receipt of every match this player was in — their own and
// their opponents' — because what a receipt means depends on the other side of it.
func (s *Store) ResultsForActor(ctx context.Context, did string, limit int) ([]rating.Receipt, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `
		select `+resultColumns+` from results
		where match in (select match from results where author = $1 or opponent = $1)
		order by ended_at desc
		limit $2`, did, limit)
	if err != nil {
		return nil, fmt.Errorf("store: results for %s: %w", did, err)
	}
	return scanReceipts(rows)
}

// AllResults returns every receipt in the index, which is what the rating fold needs: a
// player's rating depends on each opponent's rating at the time, so it is a fold over the
// whole table rather than one player's slice of it.
func (s *Store) AllResults(ctx context.Context) ([]rating.Receipt, error) {
	rows, err := s.pool.Query(ctx, `select `+resultColumns+` from results order by ended_at, match`)
	if err != nil {
		return nil, fmt.Errorf("store: all results: %w", err)
	}
	return scanReceipts(rows)
}
