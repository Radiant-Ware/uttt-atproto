-- 0004: result receipts.
--
-- One row per receipt record, keyed by its AT-URI like every other record here, plus a
-- uniqueness rule on (author, match): the record key is the match id, so a client that
-- republishes its own receipt updates the row rather than adding a second one. Two players,
-- two rows, one match — and internal/rating is what decides whether they agree.
--
-- The check constraints are the lexicon's own bounds. A record that fails one is not stored,
-- so a malformed receipt cannot reach the leaderboard.

create table if not exists results (
  at_uri      text primary key,
  cid         text not null,
  author      text not null,
  match       text not null,
  opponent    text not null,
  role        text not null check (role in ('X', 'O')),
  outcome     text not null check (outcome in ('xWins', 'oWins', 'draw', 'abandoned')),
  moves       int  not null check (moves between 0 and 81),
  transcript  text not null,
  ended_at    timestamptz not null,
  indexed_at  timestamptz not null default now(),
  unique (author, match)
);

create index if not exists results_author_idx on results (author, ended_at desc);
create index if not exists results_match_idx  on results (match);
create index if not exists results_ended_idx  on results (ended_at);
