-- 0005: the signature on a result receipt.
--
-- Anyone can write a result record claiming anything; the match actor signs (match, outcome,
-- moves, transcript), so a receipt carrying a valid signature is evidence that a match was
-- actually decided that way. Empty means the record has none — every receipt written before
-- this migration, and every one a client wrote by hand. Those are not rated.
--
-- The signature is the actor's, not the player's: the browser never sees the key.

alter table results add column if not exists signature text not null default '';
