# A 90-second demo

Two windows (one normal, one private), two atproto accounts, everything live on
<https://uttt.wickd.xyz>. Nothing is staged; the leaderboard numbers are a fold over real
records.

**0:00 — the claim.** "Ultimate tic-tac-toe where your identity is your atproto account and
every finished match leaves a signed receipt in your own repository. No passwords, no user
table."

**0:10 — sign in.** Type the first few letters of a handle and pick from the suggestions —
they come from Bluesky's typeahead, proxied through this service so the search is rate limited
and cached in one place. A DID gets no suggestions: it is an identity, not a search term. Point
at the consent screen: *identity*, one `rpc` scope for the game socket, and one repository
collection. "That is the whole permission set — it cannot read your posts."

**0:25 — find a game.** Click it in both windows. The second click pairs with the first: two
DIDs, a match id, and both browsers on the same board. "The pairing is an actor on the server;
there is no lobby database."

Or skip the queue: in one window type the other player's handle under *Or challenge someone* and
press Challenge. The invitation appears in their lobby within a couple of seconds —
"*handle* challenged you · Play / Decline" — and Play opens the same board. Nothing is sent to
them outside the app, so the second window has to be open on the lobby; an invitation waits ten
minutes, and survives a reload on either side.

**0:35 — play.** Three or four moves. Point at the board highlight: "the sub-board you must play
in is lit; the actor refuses anything else, and it refuses the wrong player too — try moving
out of turn." Refresh the other window mid-game: "it comes back where it was; the actor holds
the moves, not the browser."

**0:55 — end it.** Resign (fastest) or play to a line. The result and two buttons sit right
under it: *Rematch* and *Back to the lobby*. Press Rematch in the other window too and one of
you gets an offer the other can accept — the same challenge machinery, pointed at the player you
just finished with. The status line reads the result and
`· result published`: each browser wrote a receipt into its own repository.

**1:05 — the evidence.** Scroll to *your standing* and *your matches*. "Rating 1184, one match,
confirmed — both receipts agree, and the actor's signature checked out." Open the receipt's
AT-URI if you like: `at://did:plc:…/net.radiantware.uttt.result/<match id>`.

**1:20 — the leaderboard.** Both accounts, ordered by rating. "Computed on read from the
receipts — there is no ranking table to go stale."

**1:30 — the receipt key.** `https://uttt.wickd.xyz/receipt-key.json` and
`/.well-known/did.json`. "The actor signs each result; the public key is published, so anyone
can check a receipt without asking this service whether to believe it."

## If something goes wrong

- **A match never appears.** Two windows signed in as the *same* account cannot pair. Use two.
- **The other player disconnected.** The board says so; `Resume the game you were in` comes back
  when they return.
- **A receipt is refused.** The status line says so and the receipt stays queued in the browser
  until it can be published. If it says "sign out and sign in again", the session predates the
  receipt scope.

## Without a browser

Two real accounts, a match, and both receipts in one command:

```sh
node client/scripts/receipt.mjs          # --forge writes one side wrong on purpose
node client/scripts/receipt.mjs --forge  # → the pair comes back "flagged", rated by nobody
```
