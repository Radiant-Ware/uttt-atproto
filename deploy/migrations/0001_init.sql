-- 0001: games, moves, forks, cursor.
--
-- Two deliberate choices, both from docs/DECISIONS.md:
--   * no status column. open | finished | abandoned | disputed is derived on read from the
--     move chain and last_move_at, so one player cannot assert a result the other did not
--     reach, and a replay can disagree with the database without anything being ambiguous.
--   * no foreign key from moves to games. With a live tail and with backfill, a move can
--     legitimately arrive before its game record; the indexer inserts a stub and reconciles.

create table if not exists games (
  at_uri        text primary key,
  challenger    text not null,
  opponent      text not null,
  created_at    timestamptz not null,
  last_move_at  timestamptz,
  move_count    int not null default 0
);

create index if not exists games_challenger_idx on games (challenger);
create index if not exists games_opponent_idx   on games (opponent);

create table if not exists moves (
  at_uri      text primary key,
  game_uri    text not null,
  author      text not null,
  turn        int  not null check (turn between 0 and 80),
  board       int  not null check (board between 0 and 8),
  cell        int  not null check (cell between 0 and 8),
  prev_uri    text,
  prev_cid    text,
  cid         text not null,
  indexed_at  timestamptz not null default now()
);

create index if not exists moves_game_turn_idx on moves (game_uri, turn);
create index if not exists moves_game_prev_idx on moves (game_uri, prev_uri);

-- One row per conflict: a fork (one author, two records for the same turn) or a rewrite
-- (a move whose prev no longer matches the record it names). Both branches are kept.
create table if not exists game_forks (
  id           bigserial primary key,
  game_uri     text not null,
  turn         int  not null,
  prev_uri     text,
  prev_cid     text,
  branch_a     text not null,
  branch_b     text not null,
  detected_at  timestamptz not null default now()
);

create index if not exists game_forks_game_idx on game_forks (game_uri);

-- The Jetstream cursor: at-least-once delivery means the cursor must be stored with the
-- writes it describes, in the same transaction.
create table if not exists indexer_cursor (
  id          text primary key,
  seq         bigint not null,
  updated_at  timestamptz not null default now()
);
