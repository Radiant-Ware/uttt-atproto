-- 0003: the accounts this indexer follows.
--
-- Backfill needs a list of repositories to read, and the live tail only mentions accounts
-- as they act. Recording every DID seen in a game or a move means a restart can rebuild
-- the index without waiting for the network to mention those accounts again.

create table if not exists players (
  did      text primary key,
  added_at timestamptz not null default now()
);
