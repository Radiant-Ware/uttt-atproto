# uttt — ultimate tic-tac-toe on atproto

A two-player game of [ultimate tic-tac-toe](https://en.wikipedia.org/wiki/Ultimate_tic-tac-toe)
where **your identity is your atproto account**, the game is decided by a server you can check,
and every finished match leaves a signed receipt in your own repository.

Live at **<https://uttt.wickd.xyz>** — sign in with an atproto handle, ask for a game, play.

```
browser ──OAuth──▶ your PDS ──service token──▶ match actor (Rust) ──state events──▶ browser
    │                                              │
    └── receipt record ──▶ your repository ──Jetstream──▶ indexer ──▶ Postgres ──▶ appview
                                                                                   │
                                          getResults · getProfile · getLeaderboard ◀┘
```

## What is on the network, and what is not

| | where |
|---|---|
| who you are | your atproto DID. No accounts, no passwords, no user table. |
| who you play | a stranger from the queue, somebody you **challenge** by handle, or a **rematch** against the last opponent |
| who wins | the **match actor**, a Rivet actor in Rust that referees every move |
| the evidence | a **result receipt** you write into your own repository when a match ends |
| ratings and leaderboard | a fold over those receipts, computed on read — nothing is stored |

The browser signs in with OAuth and asks its own PDS for a short-lived service token aimed at
this service; the actor verifies it against your DID document and only then knows who is
connected. A move is an action on the actor, not a repository write, so a turn cannot be
double-spent and a game does not wait for an index to catch up.

## The receipt

When a match ends the actor signs

```
uttt.receipt/v1
<match id>
<outcome>
<move count>
<transcript>          ← the RULESET-1 fingerprint of the final position
```

with an Ed25519 key the browser never sees, and both players receive that signature in the
state event. Each writes it into a `net.radiantware.uttt.result` record — the record key is the
match id, so a retry overwrites rather than appends. The appview verifies the signature before
anything is rated:

- two receipts that agree → **confirmed**
- one side published → **unconfirmed** (it still counts; a player who vanishes should not be
  able to freeze the other's rating)
- the two disagree, or either cannot be verified → **flagged**, and rated by nobody

A result record is a claim anyone can write. The signature is what turns it into evidence, and
`https://uttt.wickd.xyz/receipt-key.json` publishes the key so a third party can check a
receipt without asking this service. The transcript lets anyone holding the move list replay it
and confirm the position; the fingerprint is shared with a Go port of the same engine, pinned by
a test vector.

## Playing against yourself, locally

```sh
nix develop                       # go, rust, node, postgres
go test ./...                     # the atproto side
(cd game && cargo test)           # rules, conformance, actor, JWT verification
(cd client && npm ci && npm run build)

# the page, with a dev token and real queries, no OAuth round trip per change
(cd client && node scripts/dev.mjs did:plc:… )      # http://127.0.0.1:8787/

# two real accounts playing a match through a local engine, then writing receipts
(cd client && node scripts/receipt.mjs)
```

Store tests need a database with the migrations applied: `TEST_DATABASE_URL=… go test ./...`
skips rather than fails when it is unset.

## Performance

`cargo bench -p uttt-rules` measures the operations the server actually performs, not the API
surface: `fingerprint` (computed on every move, because it is the transcript in the state
event), `replay` (per move — the conformance suite and any reindex), `legal`, `play`, and `new`.
Each case is warmed up, has its iteration count calibrated, is sampled nine times, and reports
the best sample with its spread; `-- --json` prints the same numbers as one object, which is
what a diff between two commits should compare.

```
case               best ns/unit  spread        units/s
fingerprint             1270.14    15.5%         787,317
legal                     56.22    10.1%      17,786,547
play                     138.17     7.1%       7,237,613
replay (per move)         37.34     3.6%      26,783,983
new                        2.92    15.5%     342,733,274
```

Two things that table says, and one it does not: `fingerprint` is the expensive call by an
order of magnitude — a SHA-256 over the position plus a hex `String` — and it runs once per
move, which is affordable for a two-player board game and would not be for a search; `replay`
is cheaper per move than `play` because it never calls `legal`, and the `play` case jumps
across 2,000 positions where `replay` walks one game's memory. It does **not** measure the
actor, the store, or the network.

## The rules

RULESET-1, the canonical ruleset: a sub-board is **closed** once it is won or full; being sent
to a closed sub-board grants a free move in any open one; playing in a closed sub-board is
refused. A game ends on a macro line, or when all nine boards close without one.

`game/rules` is the engine the actor uses. It was ported from Go, and the port is checked
against the original by replaying a real 57-move game from the network to the byte-identical
fingerprint (`testdata/spike-game.json`). The Go engine is gone; the fixture is the oracle.

## Running it

`/healthz` answers 503 if the database cannot be read or the Jetstream tail has been silent for
a minute; `/metrics` is the Prometheus text format — request and response counters by route,
token and throttle counters, and gauges for receipts, players, cursor position and cursor age.
Neither reports a number it could not read: an unreadable index is an error line, not a zero.

`/.well-known/did.json` publishes `did:web:uttt.wickd.xyz`: the `#uttt_game` service every
service token names, and the `#k1` receipt key as a multikey. A receipt can be checked against
an identity that resolves the way the rest of atproto does.

A 90-second demo script is in **[DEMO.md](DEMO.md)**.

## Deploying

One VPS: Postgres, a Rivet control plane, an actor node, the appview and the indexer, behind
Caddy. `deploy/README.md` has the loop, the two environment traps (a single engine needs a
topology file naming itself leader, and the storage settings the SDK normally sets), and how to
rotate the receipt key.

## Known limits, stated rather than hidden

- **One engine instance.** Rivet's docs call one instance "to try it". Actor state lives in
  Cloudflare R2, so a lost disk is a lost cache rather than a lost game — verified by
  restarting the node mid-match and reading the position back (a match's moves survive the
  process that held them). The rule for choosing that store was learned the hard way: a
  provider is only usable if an *engine* boots against it, not if a client can write to it.
  bunny.net's S3 preview passed every client test and failed its cluster bootstrap with
  `SignatureDoesNotMatch`; R2 passed in a two-minute throwaway. Actor state was lost once,
  deliberately, when the bucket was cleared for the fresh depot — in-flight matches from the
  previous backend do not migrate, because the depot carries a worker identity that a copied
  tree cannot satisfy.
- **Ratings trust the ledger.** A confirmed pair of signed receipts is believed; there is no
  proof the two players did not collude, and a match whose receipts are never published counts
  as unconfirmed.
- **Rate limits are per address**, not a global budget: `/api/rivet-token` at 6/min and the
  public queries at 120/min. A distributed caller gets a fresh bucket each.
- **The retired record chain is still on the network.** `game` and `move` schemas remain
  published, annotated as retired, and the records players wrote under them stay valid. The
  appview no longer serves them, and `getGame`/`getChain`/`listMyGames` answer
  `MethodNotImplemented`.

## Layout

```
cmd/appview        the service: OAuth client metadata, game tokens, the queries, the client
cmd/indexer        Jetstream tail + repository backfill into Postgres
cmd/lexicons       publish and resolve the schemas (the DNS half is _lexicon.uttt.radiantware.net)
internal/appview   handlers, metadata, token issuing, rate limits
internal/store     the Postgres index (receipts, players, cursor)
internal/rating    pair the two receipts of a match, classify, fold Elo
internal/receipt   the signature on a receipt, and the statement both sides sign
internal/feed      Jetstream v2 envelope and commit parsing
internal/throttle  the token buckets on the two endpoints worth abusing
internal/pds       the subset of the PDS XRPC API this service uses
game/rules         RULESET-1, pure Rust
game/atproto       verify an atproto service JWT against a DID document
game/actors        the `queue` and `match` actors
client             the browser client (TypeScript, esbuild) and the acceptance scripts
deploy             compose, migrations, the engine config
```
