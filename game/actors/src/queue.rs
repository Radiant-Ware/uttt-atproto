//! Matchmaking: players wait here until there are two of them, then both are handed a match
//! id and told which mark they play.
//!
//! The queue creates the match actor itself, with both DIDs as create input, so the match
//! knows its players before anyone connects — a stranger cannot join by being first.

use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use anyhow::Result;
use rivetkit::prelude::*;
use serde::{Deserialize, Serialize};

use crate::auth;

#[derive(Serialize, Deserialize, Debug, Default, Clone)]
pub struct QueueParams {
    pub token: String,
}

/// What a client is told when it enqueues: either "wait" or "you are in".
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

struct Inner {
    /// DIDs waiting for a partner, oldest first, with the connection to notify.
    waiting: Vec<(String, String)>,
    conns: HashMap<String, String>,
}

pub struct QueueActor {
    inner: Mutex<Inner>,
}

#[async_trait::async_trait]
impl Actor for QueueActor {
    type Input = ();
    type Actions = (Enqueue, Leave);
    type Events = (Matched,);
    type ConnParams = QueueParams;
    type Action = rivetkit::action::Raw;

    async fn create(_ctx: &Ctx<Self>) -> Result<Self> {
        Ok(Self {
            inner: Mutex::new(Inner {
                waiting: Vec::new(),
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
    }
}

impl Handler<Enqueue> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, _action: Enqueue) -> Result<QueueResponse> {
        let conn = ctx
            .conn()
            .ok_or_else(|| anyhow::anyhow!("no connection context"))?;
        let conn_id = conn.id().to_string();
        let did = {
            let inner = self.inner.lock().unwrap();
            auth::caller(&inner.conns, ctx.conn())?
        };

        // Pair under the lock and keep nothing held across the awaits below.
        let pair = {
            let mut inner = self.inner.lock().unwrap();
            if inner.waiting.iter().any(|(d, _)| d == &did) {
                return Ok(QueueResponse {
                    waiting: true,
                    match_id: None,
                    role: None,
                });
            }
            inner.waiting.push((did.clone(), conn_id));
            if inner.waiting.len() < 2 {
                return Ok(QueueResponse {
                    waiting: true,
                    match_id: None,
                    role: None,
                });
            }
            let first = inner.waiting.remove(0);
            let second = inner.waiting.remove(0);
            // X and O are assigned by DID order: arbitrary, but the same answer for everyone.
            if first.0 <= second.0 {
                (first.0, second.0, first.1, second.1)
            } else {
                (second.0, first.0, second.1, first.1)
            }
        };
        let (x, o, x_conn, o_conn) = pair;
        let match_id = format!("m-{}", now_nanos());

        // Tell both sides. The match actor itself is created by whichever player asks for
        // it first, always with both DIDs as input, so creation is idempotent and needs no
        // actor-to-actor call.
        for (conn, role) in [(x_conn, "X"), (o_conn, "O")] {
            let event = Matched {
                match_id: match_id.clone(),
                role: role.to_string(),
                x: x.clone(),
                o: o.clone(),
            };
            for c in ctx.conns() {
                if c.id() == conn {
                    c.send(Matched::NAME, &event)?;
                }
            }
        }

        Ok(QueueResponse {
            waiting: false,
            match_id: Some(match_id),
            role: Some(if did == x { "X".into() } else { "O".into() }),
        })
    }
}

impl Handler<Leave> for QueueActor {
    async fn handle(self: Arc<Self>, ctx: Ctx<Self>, _action: Leave) -> Result<QueueResponse> {
        if let Some(conn) = ctx.conn() {
            let mut inner = self.inner.lock().unwrap();
            inner.waiting.retain(|(_, id)| id != conn.id());
        }
        Ok(QueueResponse {
            waiting: false,
            match_id: None,
            role: None,
        })
    }
}

fn now_nanos() -> u128 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0)
}
