-- 0006: the record chain leaves the index.
--
-- games, moves and game_forks held the appview's view of the move chain, which the match actor
-- replaced: nothing writes those records any more and nothing reads these tables. The records
-- themselves are still in the players' repositories and still valid — the 57-move game is in
-- testdata/spike-game.json as well — so this drops a cache, not a record.
--
-- The retired query methods (getGame, getChain, listMyGames) are gone from the appview with the
-- same commit. Their Lexicon schema records cannot be withdrawn from the network; they are
-- annotated as retired instead.

drop table if exists game_forks;
drop table if exists moves;
drop table if exists games;
