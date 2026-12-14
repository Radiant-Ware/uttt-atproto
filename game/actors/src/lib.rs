//! The `match` actor: one actor per game, keyed by match id.
//!
//! It owns the position, decides who may move, writes each accepted move to its own SQLite
//! database before broadcasting it, and hands out DIDs instead of session tokens — the
//! caller's identity comes from a verified atproto service JWT, checked on connect.

pub mod auth;
pub mod queue;
pub mod state;

use std::collections::HashMap;
use std::sync::{Arc, Mutex, OnceLock};

use anyhow::{Result, anyhow, bail};
use rivetkit::BindParam;
use rivetkit::prelude::*;
use serde::{Deserialize, Serialize};
use uttt_atproto_auth::{Multikey, signing_key_from_did_doc, verify_service_jwt};
use uttt_rules as rules;

use crate::state::Match as MatchState;

pub use crate::queue::{
    Accept, Challenge, ChallengeStatus, Challenged, Declined, Enqueue, Invitation, Leave, Matched,
    Pending, QueueActor, Status,
};

/// Create input: the match id and the two DIDs. Known before the first connection, so the
/// actor can refuse anyone who is not in the match, and so a receipt can be signed over the
/// match it belongs to.
#[derive(Serialize, Deserialize, Debug, Default, Clone)]
pub struct MatchInput {
    pub match_id: String,
    pub x: String,
    pub o: String,
}

/// What a client sends when it connects: a short-lived service JWT from its PDS.
#[derive(Serialize, Deserialize, Debug, Default, Clone)]
pub struct ConnParams {
    pub token: String,
}

/// Everything a client needs to draw the board and know whether it is their move.
#[derive(Serialize, Deserialize, Debug, Clone, PartialEq, Eq)]
pub struct Snapshot {
    pub x: String,
    pub o: String,
    /// "X", "O", or "" for a spectator.
    pub you: String,
    pub cells: String,
    pub won: String,
    pub turn: String,
    pub result: String,
    pub moves: usize,
    /// RULESET-1 fingerprint of the position: the transcript a result receipt names, so both
    /// players' receipts carry the same hash without either trusting the other's copy.
    pub transcript: String,
    /// The actor's signature over this match's receipt, once the match is over. A receipt
    /// without a valid one is not evidence: anyone can write a record claiming anything.
    pub receipt: Option<String>,
    /// The sub-board the player to move must play in; absent means a free move.
    pub next_board: Option<u8>,
    /// Whether each player currently has a connection. A game waits for one who left.
    pub x_online: bool,
    pub o_online: bool,
}

impl Snapshot {
    pub fn of(m: &MatchState, did: &str, x_online: bool, o_online: bool) -> Snapshot {
        Self::with_match(m, "", did, x_online, o_online)
    }

    /// The snapshot a client sees, including the receipt signature when the match is over.
    pub fn with_match(
        m: &MatchState,
        match_id: &str,
        did: &str,
        x_online: bool,
        o_online: bool,
    ) -> Snapshot {
        Snapshot {
            x: m.x.clone(),
            o: m.o.clone(),
            you: match m.mark_of(did) {
                Some(rules::Mark::X) => "X".into(),
                Some(rules::Mark::O) => "O".into(),
                _ => String::new(),
            },
            cells: cells_of(&m.state),
            won: won_of(&m.state),
            turn: m.state.turn.as_char().to_string(),
            result: result_of(&m.state.result),
            moves: m.moves.len(),
            transcript: rules::fingerprint(&m.state),
            receipt: signature_for(match_id, m),
            next_board: match m.state.next {
                rules::Next::Forced(b) if m.state.is_open(b) => Some(b as u8),
                _ => None,
            },
            x_online,
            o_online,
        }
    }
}

/// Snapshot from an already-locked state, so presence and position come from one read.
fn snapshot_locked(inner: &Inner, did: &str) -> Snapshot {
    let (x_online, o_online) = presence(inner);
    Snapshot::with_match(&inner.game, &inner.match_id, did, x_online, o_online)
}

/// Who has a live connection right now.
fn presence(inner: &Inner) -> (bool, bool) {
    let mut x = false;
    let mut o = false;
    for did in inner.conns.values() {
        if did == &inner.game.x {
            x = true;
        } else if did == &inner.game.o {
            o = true;
        }
    }
    (x, o)
}

/// Pushed when a player connects or leaves, so the other one is never left guessing.
#[derive(Serialize, Deserialize, Debug, Clone)]
pub struct Presence {
    pub x_online: bool,
    pub o_online: bool,
}

impl Event for Presence {
    const NAME: &'static str = "presence";
}

fn cells_of(s: &rules::State) -> String {
    let mut out = String::with_capacity(81);
    for board in &s.sub {
        for m in board {
            out.push(m.as_char());
        }
    }
    out
}

fn won_of(s: &rules::State) -> String {
    (0..9).map(|b| s.won[b].as_char()).collect()
}

fn result_of(o: &rules::Outcome) -> String {
    match o {
        rules::Outcome::XWins => "xWins",
        rules::Outcome::OWins => "oWins",
        rules::Outcome::Draw => "draw",
        rules::Outcome::Ongoing => "ongoing",
    }
    .to_string()
}

/// Pushed to every connected client when the position changes.
#[derive(Serialize, Deserialize, Debug, Clone)]
pub struct StateChanged {
    pub cells: String,
    pub won: String,
    pub turn: String,
    pub result: String,
    pub moves: usize,
    /// The transcript for a result receipt; see `Snapshot::transcript`.
    pub transcript: String,
    /// The receipt signature; see `Snapshot::receipt`.
    pub receipt: Option<String>,
    /// Everything a client needs to redraw without asking again. Omitting the forced board
    /// here left the other player believing every board was playable until their next move
    /// was refused — the bug a play test found.
    pub next_board: Option<u8>,
    pub x_online: bool,
    pub o_online: bool,
}

/// The bytes an actor signs for a finished match. Fixed layout, newline separated, no field a
/// client can influence except by writing a different receipt — which then fails to verify.
pub fn receipt_statement(match_id: &str, outcome: &str, moves: usize, transcript: &str) -> String {
    format!("uttt.receipt/v1\n{match_id}\n{outcome}\n{moves}\n{transcript}")
}

/// The key id this actor signs under, from `UTTT_RECEIPT_KEY_ID`. Named in the signature so a
/// deployment can hold several keys at once: a new node signs with its own, and the verifier
/// keeps the old one until the receipts it signed have aged out.
fn signing_key_id() -> String {
    std::env::var("UTTT_RECEIPT_KEY_ID").unwrap_or_else(|_| "k1".into())
}

/// The signing key, from `UTTT_RECEIPT_KEY` (base64url, 32 bytes). Absent means the actor
/// plays but signs nothing: the receipts still reach the network and are not believed, which
/// is the honest outcome for a deployment that never configured a key.
fn signing_key() -> Option<ed25519_dalek::SigningKey> {
    use base64::Engine;
    use base64::engine::general_purpose::URL_SAFE_NO_PAD;
    let encoded = std::env::var("UTTT_RECEIPT_KEY").ok()?;
    let bytes = URL_SAFE_NO_PAD.decode(encoded.trim()).ok()?;
    let seed: [u8; 32] = bytes.try_into().ok()?;
    Some(ed25519_dalek::SigningKey::from_bytes(&seed))
}

/// The receipt signature for a finished match, or None while it is still in play.
fn signature_for(match_id: &str, m: &MatchState) -> Option<String> {
    if !m.state.over() || match_id.is_empty() {
        return None;
    }
    use base64::Engine;
    use base64::engine::general_purpose::URL_SAFE_NO_PAD;
    use ed25519_dalek::Signer;
    let key = signing_key()?;
    let statement = receipt_statement(
        match_id,
        &result_of(&m.state.result),
        m.moves.len(),
        &rules::fingerprint(&m.state),
    );
    // `<key id>.<base64url signature>`: the verifier needs to know which key to try before it
    // can check anything, and the id travels with the signature rather than in a second field.
    let signature = URL_SAFE_NO_PAD.encode(key.sign(statement.as_bytes()).to_bytes());
    Some(format!("{}.{signature}", signing_key_id()))
}

/// The event a change produces, from the same read as the snapshot so the two cannot disagree.
fn state_event(inner: &Inner) -> StateChanged {
    let (x_online, o_online) = presence(inner);
    StateChanged {
        cells: cells_of(&inner.game.state),
        won: won_of(&inner.game.state),
        turn: inner.game.state.turn.as_char().to_string(),
        result: result_of(&inner.game.state.result),
        moves: inner.game.moves.len(),
        transcript: rules::fingerprint(&inner.game.state),
        receipt: signature_for(&inner.match_id, &inner.game),
        next_board: match inner.game.state.next {
            rules::Next::Forced(b) if inner.game.state.is_open(b) => Some(b as u8),
            _ => None,
        },
        x_online,
        o_online,
    }
}

impl Event for StateChanged {
    const NAME: &'static str = "state";
}

/// The outcome of a move or a resignation. A rule refusal is data the client can show —
/// "it is not your turn" — rather than a transport error it can only log.
#[derive(Serialize, Deserialize, Debug, Clone, PartialEq, Eq)]
pub struct MoveResponse {
    pub played: bool,
    pub reason: Option<String>,
    pub snapshot: Snapshot,
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Join;

impl Action for Join {
    type Output = Snapshot;
    const NAME: &'static str = "join";
}

#[derive(Serialize, Deserialize, Debug)]
pub struct MakeMove {
    pub board: u8,
    pub cell: u8,
}

impl Action for MakeMove {
    type Output = MoveResponse;
    const NAME: &'static str = "move";
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Resign;

impl Action for Resign {
    type Output = MoveResponse;
    const NAME: &'static str = "resign";
}

struct Inner {
    match_id: String,
    game: MatchState,
    /// conn id -> DID, filled in by `on_connect` after the token was verified.
    conns: HashMap<String, String>,
}

pub struct MatchActor {
    inner: Mutex<Inner>,
}

#[async_trait::async_trait]
impl Actor for MatchActor {
    type Input = MatchInput;
    type Actions = (Join, MakeMove, Resign);
    type Events = (StateChanged, Presence);
    type ConnParams = ConnParams;
    type Action = rivetkit::action::Raw;

    async fn create(ctx: &Ctx<Self>) -> Result<Self> {
        let input: MatchInput = ctx.input()?;
        if input.x.is_empty() || input.o.is_empty() || input.x == input.o {
            bail!("match needs two distinct players");
        }
        // The id the players were told when they were paired. A receipt is signed over it, so
        // it cannot be moved to another match later.
        if input.match_id.is_empty() {
            bail!("match needs an id");
        }

        ctx.sql()
            .exec(
                "CREATE TABLE IF NOT EXISTS moves (
                    turn INTEGER PRIMARY KEY,
                    board INTEGER NOT NULL,
                    cell  INTEGER NOT NULL
                );",
            )
            .await?;

        // A restarted actor rebuilds the position from the moves it committed. The moves
        // are the record; the in-memory state is a cache of them.
        let result = ctx
            .sql()
            .query("SELECT board, cell FROM moves ORDER BY turn", None)
            .await?;
        let mut moves = Vec::new();
        for row in result.rows {
            let board = match row.first() {
                Some(rivetkit::ColumnValue::Integer(v)) => *v as usize,
                other => bail!("unexpected board column: {other:?}"),
            };
            let cell = match row.get(1) {
                Some(rivetkit::ColumnValue::Integer(v)) => *v as usize,
                other => bail!("unexpected cell column: {other:?}"),
            };
            moves.push(rules::Pos::new(board, cell));
        }
        Ok(Self {
            inner: Mutex::new(Inner {
                match_id: input.match_id.clone(),
                game: MatchState::from_moves(input.x, input.o, moves),
                conns: HashMap::new(),
            }),
        })
    }

    /// Refuse the connection unless it carries a service JWT this service accepts.
    async fn on_before_connect(
        self: Arc<Self>,
        _ctx: Ctx<Self>,
        params: &Self::ConnParams,
    ) -> Result<()> {
        verify(&params.token).await.map(|_| ())
    }

    async fn on_connect(self: Arc<Self>, ctx: Ctx<Self>, conn: ConnCtx<Self>) -> Result<()> {
        let params = conn.params()?;
        let claims = verify(&params.token).await?;
        {
            let mut inner = self.inner.lock().unwrap();
            if !inner.game.is_player(&claims.iss) {
                bail!("{} is not in this match", claims.iss);
            }
            inner.conns.insert(conn.id().to_string(), claims.iss);
        }
        self.announce_presence(&ctx)
    }

    async fn on_disconnect(self: Arc<Self>, ctx: Ctx<Self>, conn: ConnCtx<Self>) {
        self.inner.lock().unwrap().conns.remove(conn.id());
        // The player who stayed should learn they are alone, not discover it by waiting.
        let _ = self.announce_presence(&ctx);
    }
}

/// Resolve the caller's DID, or refuse. The key comes from the DID document, so a token
/// signed by anyone else cannot pass.
async fn verify(token: &str) -> Result<uttt_atproto_auth::Claims> {
    let claims = peek_claims(token)?;
    let key = key_for(&claims.iss).await?;
    let aud =
        std::env::var("UTTT_AUD").unwrap_or_else(|_| "did:web:uttt.wickd.xyz#uttt_game".into());
    let lxm = std::env::var("UTTT_LXM").unwrap_or_else(|_| "net.radiantware.uttt.match".into());
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0);
    verify_service_jwt(token, &key, &aud, Some(&lxm), now).map_err(|e| anyhow!("{e}"))
}

/// The issuer, decoded but *not* trusted — it only decides whose key to fetch. The
/// signature check afterwards is what makes the claim real.
fn peek_claims(token: &str) -> Result<uttt_atproto_auth::Claims> {
    use base64::Engine;
    use base64::engine::general_purpose::URL_SAFE_NO_PAD;
    let payload = token
        .split('.')
        .nth(1)
        .ok_or_else(|| anyhow!("token has no payload"))?;
    let bytes = URL_SAFE_NO_PAD
        .decode(payload)
        .map_err(|_| anyhow!("payload is not base64url"))?;
    Ok(serde_json::from_slice(&bytes)?)
}

static KEYS: OnceLock<Mutex<HashMap<String, Multikey>>> = OnceLock::new();

async fn key_for(did: &str) -> Result<Multikey> {
    let cache = KEYS.get_or_init(|| Mutex::new(HashMap::new()));
    if let Some(key) = cache.lock().unwrap().get(did) {
        return Ok(key.clone());
    }
    let url = match did {
        d if d.starts_with("did:plc:") => format!("https://plc.directory/{d}"),
        d if d.starts_with("did:web:") => {
            let host = d.trim_start_matches("did:web:").replace(':', "/");
            format!("https://{host}/.well-known/did.json")
        }
        other => bail!("unsupported DID method: {other}"),
    };
    let doc: serde_json::Value = reqwest::get(&url).await?.error_for_status()?.json().await?;
    let key = signing_key_from_did_doc(&doc)?;
    cache.lock().unwrap().insert(did.to_string(), key.clone());
    Ok(key)
}

/// Who is asking. Actions run on the actor, so this is the connection's verified DID.
fn caller_did(actor: &MatchActor, ctx: &Ctx<MatchActor>) -> Result<String> {
    let conn = ctx.conn().ok_or_else(|| anyhow!("no connection context"))?;
    let inner = actor.inner.lock().unwrap();
    inner
        .conns
        .get(conn.id())
        .cloned()
        .ok_or_else(|| anyhow!("connection is not authenticated"))
}

impl MatchActor {
    fn announce_presence(&self, ctx: &Ctx<Self>) -> Result<()> {
        let (x_online, o_online) = {
            let inner = self.inner.lock().unwrap();
            presence(&inner)
        };
        ctx.emit(Presence { x_online, o_online })
    }

    fn snapshot_of(&self, did: &str) -> Snapshot {
        let inner = self.inner.lock().unwrap();
        snapshot_locked(&inner, did)
    }
}

impl Handler<Join> for MatchActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, _action: Join) -> Result<Snapshot> {
        let did = caller_did(&self, &ctx)?;
        Ok(self.snapshot_of(&did))
    }
}

impl Handler<MakeMove> for MatchActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, action: MakeMove) -> Result<MoveResponse> {
        let did = caller_did(&self, &ctx)?;
        if action.board > 8 || action.cell > 8 {
            bail!("board and cell are 0..8");
        }
        let pos = rules::Pos::new(action.board as usize, action.cell as usize);

        // Validate under the lock, then persist, then broadcast. If the write fails the
        // move never happened, and a restart replays exactly what was committed.
        let turn: i64 = {
            let mut inner = self.inner.lock().unwrap();
            let turn = inner.game.moves.len() as i64;
            match inner.game.play(&did, pos) {
                Ok(()) => turn,
                Err(reason) => {
                    let snapshot = snapshot_locked(&inner, &did);
                    return Ok(MoveResponse {
                        played: false,
                        reason: Some(reason.to_string()),
                        snapshot,
                    });
                }
            }
        };

        ctx.sql()
            .execute(
                "INSERT INTO moves (turn, board, cell) VALUES (?, ?, ?)",
                Some(vec![
                    BindParam::Integer(turn),
                    BindParam::Integer(action.board as i64),
                    BindParam::Integer(action.cell as i64),
                ]),
            )
            .await?;

        let (snapshot, event) = {
            let inner = self.inner.lock().unwrap();
            (snapshot_locked(&inner, &did), state_event(&inner))
        };
        ctx.emit(event)?;
        Ok(MoveResponse {
            played: true,
            reason: None,
            snapshot,
        })
    }
}

impl Handler<Resign> for MatchActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, _action: Resign) -> Result<MoveResponse> {
        let did = caller_did(&self, &ctx)?;
        let (response, event) = {
            let mut inner = self.inner.lock().unwrap();
            match inner.game.resign(&did) {
                Ok(()) => {}
                Err(reason) => {
                    let snapshot = snapshot_locked(&inner, &did);
                    return Ok(MoveResponse {
                        played: false,
                        reason: Some(reason.to_string()),
                        snapshot,
                    });
                }
            }
            let snapshot = snapshot_locked(&inner, &did);
            let event = state_event(&inner);
            (
                MoveResponse {
                    played: true,
                    reason: None,
                    snapshot,
                },
                event,
            )
        };
        ctx.emit(event)?;
        Ok(response)
    }
}

/// The registry this binary serves.
pub fn registry() -> Registry {
    let mut registry = Registry::new();
    registry.register_actor::<MatchActor>("match");
    registry.register_actor::<QueueActor>("queue");
    registry
}

#[cfg(test)]
mod tests {
    use super::*;

    const X: &str = "did:plc:x";
    const O: &str = "did:plc:o";

    #[test]
    fn the_snapshot_carries_the_final_fingerprint() {
        let mut m = MatchState::new(X, O);
        m.play(X, rules::Pos::new(4, 4)).unwrap();
        m.play(O, rules::Pos::new(4, 0)).unwrap();
        let snap = Snapshot::of(&m, X, true, true);
        assert_eq!(snap.transcript, rules::fingerprint(&m.state));
        assert_eq!(snap.transcript.len(), 64, "lowercase sha256 hex");
        assert!(
            snap.transcript
                .chars()
                .all(|c| c.is_ascii_hexdigit() && !c.is_uppercase())
        );
        assert_eq!(snap.moves, 2);
    }

    #[test]
    fn the_state_event_carries_the_same_fingerprint_as_the_snapshot() {
        // The two are built from one read so that a client that takes the event's word for
        // the transcript and the one that asks for a snapshot write the same receipt.
        let mut m = MatchState::new(X, O);
        m.play(X, rules::Pos::new(0, 0)).unwrap();
        let inner = Inner {
            match_id: "m-1".into(),
            game: m,
            conns: HashMap::new(),
        };
        assert_eq!(
            state_event(&inner).transcript,
            snapshot_locked(&inner, X).transcript
        );
        assert_eq!(state_event(&inner).moves, 1);
    }

    #[test]
    fn signs_a_receipt_with_a_known_key() {
        use base64::Engine;
        use base64::engine::general_purpose::URL_SAFE_NO_PAD;
        use ed25519_dalek::Signer;
        let seed: [u8; 32] = core::array::from_fn(|i| i as u8);
        let key = ed25519_dalek::SigningKey::from_bytes(&seed);
        let statement = receipt_statement(
            "m-1797208669891028209",
            "oWins",
            2,
            "817f37ba77a7e6defb80721814f806485d996b855fb526cfe366a148a0b41bb5",
        );
        let signature = URL_SAFE_NO_PAD.encode(key.sign(statement.as_bytes()).to_bytes());
        println!("SIGNATURE=k1.{signature}");
        assert_eq!(signature.len(), 86, "64 bytes is 86 base64url characters");
        assert_eq!(
            statement,
            "uttt.receipt/v1\nm-1797208669891028209\noWins\n2\n817f37ba77a7e6defb80721814f806485d996b855fb526cfe366a148a0b41bb5"
        );
    }

    #[test]
    fn a_replayed_match_hashes_to_the_same_transcript() {
        let mut m = MatchState::new(X, O);
        m.play(X, rules::Pos::new(4, 4)).unwrap();
        m.play(O, rules::Pos::new(4, 0)).unwrap();
        m.play(X, rules::Pos::new(0, 8)).unwrap();
        let restarted = MatchState::from_moves(X, O, m.moves.clone());
        assert_eq!(
            Snapshot::of(&restarted, X, false, false).transcript,
            Snapshot::of(&m, X, false, false).transcript,
            "a restarted actor must hand out the same receipt hash"
        );
    }
}
