// Package store is the database behind the index. It holds records and a cursor, never
// derived state: a match's rating is a fold over the receipts (internal/rating), so a lost or
// stale database cannot invent a result.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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

// ErrNotFound is returned when a record is not in the index.
var ErrNotFound = errors.New("store: not found")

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

// PurgeAccount removes what an account contributed, for an account-deletion event. Its
// receipts go; the opponent's receipt of the same match stays, because that one is theirs.
func (s *Store) PurgeAccount(ctx context.Context, did string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{
		`delete from results where author = $1`,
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

// Counts is what /metrics and /healthz report: how much the index holds and whether the tail
// is still moving. One round trip, so a scrape cannot be slower than the slowest of them.
type Counts struct {
	Results       int64
	Players       int64
	CursorSeq     int64
	CursorUpdated time.Time
}

// TouchHeartbeat records that the indexer is alive. The cursor alone cannot say that: it
// advances when an event arrives, so on a quiet network it looks dead while the tail is
// perfectly healthy.
func (s *Store) TouchHeartbeat(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `
		insert into indexer_cursor (id, seq, updated_at) values ('indexer', 0, now())
		on conflict (id) do update set updated_at = now()`); err != nil {
		return fmt.Errorf("store: heartbeat: %w", err)
	}
	return nil
}

// Counts reads the index's size and the tail's position.
func (s *Store) Counts(ctx context.Context) (Counts, error) {
	var c Counts
	err := s.pool.QueryRow(ctx, `
		select
			(select count(*) from results),
			(select count(*) from players),
			coalesce((select seq from indexer_cursor where id = 'jetstream'), 0),
			-- Liveness comes from the heartbeat, not the cursor: a quiet network would make
			-- a healthy tailer look dead.
			coalesce(
				(select updated_at from indexer_cursor where id = 'indexer'),
				(select updated_at from indexer_cursor where id = 'jetstream'),
				to_timestamp(0))`,
	).Scan(&c.Results, &c.Players, &c.CursorSeq, &c.CursorUpdated)
	if err != nil {
		return Counts{}, fmt.Errorf("store: counts: %w", err)
	}
	return c, nil
}
