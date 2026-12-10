-- 0002: keep the move record's own createdAt.
--
-- indexed_at is when this service saw the move; created_at is what the player wrote.
-- last_move_at on games and the seven-day abandonment rule both read the latter, and a
-- replayed chain has to agree with what the client says about the game.

alter table moves add column if not exists created_at timestamptz not null default now();

create index if not exists moves_game_created_idx on moves (game_uri, created_at);
