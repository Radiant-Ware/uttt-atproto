//! Matchmaking: players wait here until there are two of them, then both are handed a match
//! id and told which mark they play. A player may also challenge somebody specific, which is
//! the same handoff with a chosen opponent instead of a first-come one.
//!
//! The match actor itself is created by whichever player asks for it first, always with both
//! DIDs as create input, so the match knows its players before anyone connects — a stranger
//! cannot join by being first.

use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use anyhow::{Result, bail};
use rivetkit::prelude::*;
use serde::{Deserialize, Serialize};

use crate::auth;

/// How long an unanswered invitation sits before it is forgotten. The challenger keeps their
/// browser open while they wait; an invitation nobody answered is not worth keeping.
const CHALLENGE_TTL_MS: u128 = 10 * 60 * 1000;

#[derive(Serialize, Deserialize, Debug, Default, Clone)]
pub struct QueueParams {
    pub token: String,
}

/// What a client is told when it enqueues or challenges: either "wait" or "you are in".
#[derive(Serialize, Deserialize, Debug, Clone, PartialEq, Eq)]
pub struct QueueResponse {
    pub waiting: bool,
    pub match_id: Option<String>,
    pub role: Option<String>,
}

/// Pushed to both players: where the match is, which mark they play, and who the two
/// players are — so either of them can create the match with the same input if it is the
/// first to ask for it.
#[derive(Serialize, Deserialize, Debug, Clone)]
pub struct Matched {
    pub match_id: String,
    pub role: String,
    pub x: String,
    pub o: String,
}

impl Event for Matched {
    const NAME: &'static str = "matched";
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Enqueue;

impl Action for Enqueue {
    type Output = QueueResponse;
    const NAME: &'static str = "enqueue";
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Leave;

impl Action for Leave {
    type Output = QueueResponse;
    const NAME: &'static str = "leave";
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Challenge {
    /// The DID being challenged.
    pub to: String,
}

impl Action for Challenge {
    type Output = ChallengeResponse;
    const NAME: &'static str = "challenge";
}

/// A challenge is either waiting to be accepted, or already a match (when the other player had
/// challenged back, or was already looking for a game).
#[derive(Serialize, Deserialize, Debug, Clone, PartialEq, Eq)]
pub struct ChallengeResponse {
    pub id: Option<String>,
    pub waiting: bool,
    pub match_id: Option<String>,
    pub role: Option<String>,
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Accept {
    pub id: String,
}

impl Action for Accept {
    type Output = QueueResponse;
    const NAME: &'static str = "accept";
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Decline {
    pub id: String,
}

/// Answering a decline: nothing to say beyond that it was one.
#[derive(Serialize, Deserialize, Debug, Clone, PartialEq, Eq)]
pub struct Declined {
    pub removed: bool,
}

impl Action for Decline {
    type Output = Declined;
    const NAME: &'static str = "decline";
}

/// Asking after one's own invitation. This is how the *challenger* learns the answer: their
/// socket may have been asleep, or replaced by a reload, when it was decided.
#[derive(Serialize, Deserialize, Debug)]
pub struct Status {
    pub id: String,
}

#[derive(Serialize, Deserialize, Debug, Clone, PartialEq, Eq)]
pub struct ChallengeStatus {
    /// Still waiting for an answer. False means answered (see `match_id`) or expired.
    pub open: bool,
    /// Set once somebody accepted it: the match to open, and who is in it — a challenger who
    /// happens to ask first must create the actor with the same input as the acceptor.
    pub match_id: Option<String>,
    pub x: Option<String>,
    pub o: Option<String>,
}

impl Action for Status {
    type Output = ChallengeStatus;
    const NAME: &'static str = "status";
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Pending;

impl Action for Pending {
    type Output = Vec<Invitation>;
    const NAME: &'static str = "pending";
}

/// One unanswered invitation, as the challenged player sees it in their lobby.
#[derive(Serialize, Deserialize, Debug, Clone, PartialEq, Eq)]
pub struct Invitation {
    pub id: String,
    pub from: String,
}

/// Pushed to the challenged player if they happen to be connected, so the lobby can show the
/// invitation without polling.
#[derive(Serialize, Deserialize, Debug, Clone)]
pub struct Challenged {
    pub id: String,
    pub from: String,
}

impl Event for Challenged {
    const NAME: &'static str = "challenged";
}

#[derive(Clone)]
/// One invitation. It lives in the actor's SQLite, because an actor that sleeps and wakes must
/// remember what it was holding — a challenge that only exists in memory is a challenge that
/// disappears the moment nobody is looking.
struct Open {
    id: String,
    from: String,
    to: String,
    created_ms: u128,
    /// Set when the invitation was answered: the challenger polls for it.
    match_id: Option<String>,
}

struct Inner {
    /// DIDs waiting for a partner, oldest first, with the connection to notify.
    waiting: Vec<(String, String)>,
    challenges: Vec<Open>,
    conns: HashMap<String, String>,
}

pub struct QueueActor {
    inner: Mutex<Inner>,
}

impl Inner {
    /// Forget invitations nobody answered, and answered ones nobody collected.
    fn prune(&mut self, now_ms: u128) -> Vec<String> {
        let mut gone = Vec::new();
        self.challenges.retain(|c| {
            let keep = now_ms.saturating_sub(c.created_ms) < CHALLENGE_TTL_MS;
            if !keep {
                gone.push(c.id.clone());
            }
            keep
        });
        gone
    }

    /// Every connection that player currently has, oldest first. A reload leaves the previous
    /// socket listed for a moment, so notifying only the first one can shout into a dead pipe.
    fn conns_of(&self, did: &str) -> Vec<String> {
        let mut conns: Vec<String> = self
            .waiting
            .iter()
            .filter(|(d, _)| d == did)
            .map(|(_, conn)| conn.clone())
            .collect();
        conns.extend(
            self.conns
                .iter()
                .filter(|(_, d)| d.as_str() == did)
                .map(|(conn, _)| conn.clone()),
        );
        conns.dedup();
        conns
    }
}

#[async_trait::async_trait]
impl Actor for QueueActor {
    type Input = ();
    type Actions = (Enqueue, Leave, Challenge, Accept, Decline, Pending, Status);
    type Events = (Matched, Challenged);
    type ConnParams = QueueParams;
    type Action = rivetkit::action::Raw;

    async fn create(ctx: &Ctx<Self>) -> Result<Self> {
        ctx.sql()
            .exec(
                "CREATE TABLE IF NOT EXISTS challenges (
                    id         TEXT PRIMARY KEY,
                    from_did   TEXT NOT NULL,
                    to_did     TEXT NOT NULL,
                    created_ms INTEGER NOT NULL,
                    match_id   TEXT
                );",
            )
            .await?;
        let rows = ctx
            .sql()
            .query(
                "SELECT id, from_did, to_did, created_ms, match_id FROM challenges",
                None,
            )
            .await?;
        let mut challenges = Vec::new();
        for row in rows.rows {
            let text = |i: usize| match row.get(i) {
                Some(rivetkit::ColumnValue::Text(v)) => Some(v.clone()),
                _ => None,
            };
            let created = match row.get(3) {
                Some(rivetkit::ColumnValue::Integer(v)) => *v as u128,
                _ => continue,
            };
            if let (Some(id), Some(from), Some(to)) = (text(0), text(1), text(2)) {
                challenges.push(Open {
                    id,
                    from,
                    to,
                    created_ms: created,
                    match_id: text(4),
                });
            }
        }
        Ok(Self {
            inner: Mutex::new(Inner {
                waiting: Vec::new(),
                challenges,
                conns: HashMap::new(),
            }),
        })
    }

    async fn on_before_connect(
        self: Arc<Self>,
        _ctx: Ctx<Self>,
        params: &Self::ConnParams,
    ) -> Result<()> {
        auth::verify(&params.token).await.map(|_| ())
    }

    async fn on_connect(self: Arc<Self>, _ctx: Ctx<Self>, conn: ConnCtx<Self>) -> Result<()> {
        let params = conn.params()?;
        let claims = auth::verify(&params.token).await?;
        self.inner
            .lock()
            .unwrap()
            .conns
            .insert(conn.id().to_string(), claims.iss);
        Ok(())
    }

    async fn on_disconnect(self: Arc<Self>, _ctx: Ctx<Self>, conn: ConnCtx<Self>) {
        let mut inner = self.inner.lock().unwrap();
        inner.conns.remove(conn.id());
        inner.waiting.retain(|(_, id)| id != conn.id());
        // An invitation outlives the connection that sent it: the challenger's page can
        // reconnect, and the actor can sleep and wake. Expiry is by age, not by socket.
    }
}

/// Hand both players the same match. Called with the lock held, so it is a plan rather than an
/// effect: the events go out after the lock is dropped.
struct Pairing {
    x: String,
    o: String,
    x_conn: String,
    o_conn: String,
    match_id: String,
}

impl Pairing {
    fn new(a: (String, String), b: (String, String)) -> Pairing {
        // X and O are assigned by DID order: arbitrary, but the same answer for everyone.
        let (first, second) = if a.0 <= b.0 { (a, b) } else { (b, a) };
        Pairing {
            x: first.0,
            o: second.0,
            x_conn: first.1,
            o_conn: second.1,
            match_id: format!("m-{}", now_nanos()),
        }
    }
}

/// Send `Matched` to both connections. Called without the lock held.
fn announce(ctx: &Ctx<QueueActor>, p: &Pairing) -> Result<()> {
    for (conn, role) in [(&p.x_conn, "X"), (&p.o_conn, "O")] {
        let event = Matched {
            match_id: p.match_id.clone(),
            role: role.to_string(),
            x: p.x.clone(),
            o: p.o.clone(),
        };
        for c in ctx.conns() {
            if c.id() == conn {
                // A player who closed the tab has a socket that may still be listed. That is
                // their problem, not the pairing's: the match exists and the other player is
                // about to hear about it.
                if let Err(err) = c.send(Matched::NAME, &event) {
                    eprintln!("pairing: could not tell {conn}: {err}");
                }
            }
        }
    }
    Ok(())
}

impl Handler<Enqueue> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, _action: Enqueue) -> Result<QueueResponse> {
        let conn_id = ctx
            .conn()
            .ok_or_else(|| anyhow::anyhow!("no connection context"))?
            .id()
            .to_string();
        let (did, pairing) = {
            let mut inner = self.inner.lock().unwrap();
            let did = auth::caller(&inner.conns, ctx.conn())?;
            if inner.waiting.iter().any(|(d, _)| d == &did) {
                return Ok(QueueResponse {
                    waiting: true,
                    match_id: None,
                    role: None,
                });
            }
            inner.waiting.push((did.clone(), conn_id.clone()));
            if inner.waiting.len() < 2 {
                return Ok(QueueResponse {
                    waiting: true,
                    match_id: None,
                    role: None,
                });
            }
            let first = inner.waiting.remove(0);
            let second = inner.waiting.remove(0);
            (did.clone(), Pairing::new(first, second))
        };
        announce(&ctx, &pairing)?;
        Ok(QueueResponse {
            waiting: false,
            match_id: Some(pairing.match_id.clone()),
            role: Some(if did == pairing.x {
                "X".into()
            } else {
                "O".into()
            }),
        })
    }
}

impl Handler<Leave> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, _action: Leave) -> Result<QueueResponse> {
        if let Some(conn) = ctx.conn() {
            let mut inner = self.inner.lock().unwrap();
            let conn_id = conn.id().to_string();
            inner.waiting.retain(|(_, id)| id != &conn_id);
            // Invitations are not withdrawn here: they are dated, and the other player may
            // answer one after this player's socket has gone.
        }
        Ok(QueueResponse {
            waiting: false,
            match_id: None,
            role: None,
        })
    }
}

impl Handler<Challenge> for QueueActor {
    async fn handle(
        self: Arc<Self>,
        ctx: Ctx<Self>,
        action: Challenge,
    ) -> Result<ChallengeResponse> {
        let conn_id = ctx
            .conn()
            .ok_or_else(|| anyhow::anyhow!("no connection context"))?
            .id()
            .to_string();
        let to = action.to.trim().to_string();
        let now = now_ms();

        let (from, response, pairing, store, notify, forget) = {
            let mut inner = self.inner.lock().unwrap();
            let from = auth::caller(&inner.conns, ctx.conn())?;
            if !to.starts_with("did:") {
                bail!("a challenge needs a DID to send it to");
            }
            if to == from {
                bail!("you cannot challenge yourself");
            }
            let forget = inner.prune(now);

            // Challenged back: two people who each want the other have agreed.
            if let Some(pos) = inner
                .challenges
                .iter()
                .position(|c| c.from == to && c.to == from && c.match_id.is_none())
            {
                let open = inner.challenges.remove(pos);
                let their_conn = inner
                    .conns_of(&open.to)
                    .into_iter()
                    .next()
                    .unwrap_or_default();
                let pairing = Pairing::new((open.to, their_conn), (from.clone(), conn_id.clone()));
                (
                    from.clone(),
                    ChallengeResponse {
                        id: None,
                        waiting: false,
                        match_id: Some(pairing.match_id.clone()),
                        role: None,
                    },
                    Some(pairing),
                    None,
                    None,
                    forget,
                )
            } else if let Some(pos) = inner.waiting.iter().position(|(d, _)| d == &to) {
                // They are already looking for a game; the invitation is answered by being here.
                let them = inner.waiting.remove(pos);
                let pairing = Pairing::new(them, (from.clone(), conn_id.clone()));
                (
                    from.clone(),
                    ChallengeResponse {
                        id: None,
                        waiting: false,
                        match_id: Some(pairing.match_id.clone()),
                        role: None,
                    },
                    Some(pairing),
                    None,
                    None,
                    forget,
                )
            } else {
                let id = format!("c-{}", now_nanos());
                let open = Open {
                    id: id.clone(),
                    from: from.clone(),
                    to: to.clone(),
                    created_ms: now,
                    match_id: None,
                };
                inner.challenges.push(open.clone());
                let notify = inner.conns_of(&to);
                (
                    from.clone(),
                    ChallengeResponse {
                        id: Some(id),
                        waiting: true,
                        match_id: None,
                        role: None,
                    },
                    None,
                    Some(open),
                    if notify.is_empty() {
                        None
                    } else {
                        Some(notify)
                    },
                    forget,
                )
            }
        };

        for id in forget {
            let _ = ctx
                .sql()
                .execute(
                    "DELETE FROM challenges WHERE id = ?",
                    Some(vec![rivetkit::BindParam::Text(id)]),
                )
                .await;
        }
        if let Some(open) = store {
            let _ = ctx
                .sql()
                .execute(
                    "INSERT INTO challenges (id, from_did, to_did, created_ms, match_id) VALUES (?, ?, ?, ?, NULL)",
                    Some(vec![
                        rivetkit::BindParam::Text(open.id.clone()),
                        rivetkit::BindParam::Text(open.from.clone()),
                        rivetkit::BindParam::Text(open.to.clone()),
                        rivetkit::BindParam::Integer(open.created_ms as i64),
                    ]),
                )
                .await;
        }
        if let Some(p) = pairing {
            announce(&ctx, &p)?;
            let role = if from == p.x { "X" } else { "O" };
            return Ok(ChallengeResponse {
                role: Some(role.to_string()),
                ..response
            });
        }
        if let Some(conns) = notify {
            for c in ctx.conns() {
                if !conns.iter().any(|conn| conn == c.id()) {
                    continue;
                }
                if let Err(err) = c.send(
                    Challenged::NAME,
                    &Challenged {
                        id: response.id.clone().unwrap_or_default(),
                        from: from.clone(),
                    },
                ) {
                    eprintln!("challenge: could not tell {}: {err}", c.id());
                }
            }
        }
        Ok(response)
    }
}

impl Handler<Accept> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, action: Accept) -> Result<QueueResponse> {
        let conn_id = ctx
            .conn()
            .ok_or_else(|| anyhow::anyhow!("no connection context"))?
            .id()
            .to_string();
        let (did, pairing, open) = {
            let mut inner = self.inner.lock().unwrap();
            let did = auth::caller(&inner.conns, ctx.conn())?;
            inner.prune(now_ms());
            let pos = inner
                .challenges
                .iter()
                .position(|c| c.id == action.id && c.match_id.is_none())
                .ok_or_else(|| anyhow::anyhow!("that challenge is no longer open"))?;
            if inner.challenges[pos].to != did {
                bail!("that challenge is not addressed to you");
            }
            let mut open = inner.challenges[pos].clone();
            let their_conn = inner
                .conns_of(&open.from)
                .into_iter()
                .next()
                .unwrap_or_default();
            let pairing = Pairing::new((open.from.clone(), their_conn), (did.clone(), conn_id));
            open.match_id = Some(pairing.match_id.clone());
            inner.challenges[pos] = open.clone();
            (did, pairing, open)
        };
        // The row keeps the match id so the challenger can collect it, even after a sleep.
        ctx.sql()
            .execute(
                "UPDATE challenges SET match_id = ? WHERE id = ?",
                Some(vec![
                    rivetkit::BindParam::Text(pairing.match_id.clone()),
                    rivetkit::BindParam::Text(open.id.clone()),
                ]),
            )
            .await?;
        announce(&ctx, &pairing)?;
        Ok(QueueResponse {
            waiting: false,
            match_id: Some(pairing.match_id.clone()),
            role: Some(if did == pairing.x {
                "X".into()
            } else {
                "O".into()
            }),
        })
    }
}

impl Handler<Decline> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, action: Decline) -> Result<Declined> {
        let removed = {
            let mut inner = self.inner.lock().unwrap();
            let did = auth::caller(&inner.conns, ctx.conn())?;
            let before = inner.challenges.len();
            inner
                .challenges
                .retain(|c| !(c.id == action.id && (c.to == did || c.from == did)));
            inner.challenges.len() != before
        };
        let _ = ctx
            .sql()
            .execute(
                "DELETE FROM challenges WHERE id = ?",
                Some(vec![rivetkit::BindParam::Text(action.id)]),
            )
            .await;
        Ok(Declined { removed })
    }
}

impl Handler<Pending> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, _action: Pending) -> Result<Vec<Invitation>> {
        let mut inner = self.inner.lock().unwrap();
        let did = auth::caller(&inner.conns, ctx.conn())?;
        inner.prune(now_ms());
        Ok(inner
            .challenges
            .iter()
            .filter(|c| c.to == did && c.match_id.is_none())
            .map(|c| Invitation {
                id: c.id.clone(),
                from: c.from.clone(),
            })
            .collect())
    }
}

impl Handler<Status> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, action: Status) -> Result<ChallengeStatus> {
        let mut inner = self.inner.lock().unwrap();
        let did = auth::caller(&inner.conns, ctx.conn())?;
        inner.prune(now_ms());
        match inner
            .challenges
            .iter()
            .find(|c| c.id == action.id && c.from == did)
        {
            Some(open) => {
                let (x, o) = if open.from <= open.to {
                    (open.from.clone(), open.to.clone())
                } else {
                    (open.to.clone(), open.from.clone())
                };
                Ok(ChallengeStatus {
                    // Answered challenges stay readable for a while — the challenger may be
                    // reconnecting — but they are no longer *open*.
                    open: open.match_id.is_none(),
                    match_id: open.match_id.clone(),
                    x: Some(x),
                    o: Some(o),
                })
            }
            None => Ok(ChallengeStatus {
                open: false,
                match_id: None,
                x: None,
                o: None,
            }),
        }
    }
}

fn now_ms() -> u128 {
    now_nanos() / 1_000_000
}

fn now_nanos() -> u128 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0)
}
