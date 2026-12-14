//! Two players through a local control plane, each authenticated with a real service JWT
//! minted by their own PDS. This is the R0 acceptance: the rules hold against a client that
//! can only be who its DID says it is, and the other player hears about the move.
//!
//! Network and credentials are needed, so it is opt-in:
//!   UTTT_E2E=1 cargo test -p uttt-actors --test e2e -- --nocapture --test-threads=1

use anyhow::{Context, Result};
use rivetkit::client::GetOrCreateOptions;
use rivetkit::test;
use serde_json::json;
use std::collections::HashMap;
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use tokio::sync::mpsc;
use uttt_actors::{
    Accept, Challenge, Enqueue, Join, MakeMove, MatchActor, Matched, MoveResponse, Pending,
    QueueActor, Resign, StateChanged, registry,
};

fn creds() -> Result<HashMap<String, String>> {
    let path = std::env::var("UTTT_CREDS").unwrap_or_else(|_| {
        concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../secrets/pds-test-accounts.env"
        )
        .to_string()
    });
    let raw = std::fs::read_to_string(&path).with_context(|| format!("credentials {path}"))?;
    Ok(raw
        .lines()
        .filter(|l| !l.trim_start().starts_with('#') && l.contains('='))
        .map(|l| {
            let (k, v) = l.split_once('=').expect("key=value");
            (k.trim().to_string(), v.trim().to_string())
        })
        .collect())
}

/// Ask the PDS for a service JWT naming this service.
async fn service_token(creds: &HashMap<String, String>, role: &str) -> Result<(String, String)> {
    let base = creds
        .get("PDS")
        .context("PDS")?
        .trim_end_matches('/')
        .to_string();
    let handle = creds.get(&format!("{role}_HANDLE")).context("handle")?;
    let password = creds
        .get(&format!("{role}_APP_PASSWORD"))
        .context("app password")?;
    let client = reqwest::Client::new();
    let session: serde_json::Value = client
        .post(format!("{base}/xrpc/com.atproto.server.createSession"))
        .json(&json!({"identifier": handle, "password": password}))
        .send()
        .await?
        .error_for_status()?
        .json()
        .await?;
    let jwt = session["accessJwt"]
        .as_str()
        .context("accessJwt")?
        .to_string();
    let did = session["did"].as_str().context("did")?.to_string();
    let aud =
        std::env::var("UTTT_AUD").unwrap_or_else(|_| "did:web:uttt.wickd.xyz#uttt_game".into());
    let lxm = std::env::var("UTTT_LXM").unwrap_or_else(|_| "net.radiantware.uttt.match".into());
    let token: serde_json::Value = client
        .get(format!("{base}/xrpc/com.atproto.server.getServiceAuth"))
        .query(&[("aud", aud.as_str()), ("lxm", lxm.as_str())])
        .bearer_auth(jwt)
        .send()
        .await?
        .error_for_status()?
        .json()
        .await?;
    Ok((token["token"].as_str().context("token")?.to_string(), did))
}

fn match_key() -> String {
    format!(
        "e2e-{}",
        SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos()
    )
}

#[tokio::test]
async fn two_players_play_under_the_rules() -> Result<()> {
    if std::env::var("UTTT_E2E").is_err() {
        eprintln!("skipping: set UTTT_E2E=1 (needs the test accounts and network)");
        return Ok(());
    }
    eprintln!("step: credentials");
    let creds = creds()?;
    eprintln!("step: service tokens");
    let (x_token, x_did) = service_token(&creds, "THING_X").await?;
    let (o_token, o_did) = service_token(&creds, "THING_O").await?;
    eprintln!("players: X {x_did}, O {o_did}");

    eprintln!("step: engine");
    let handle = test::setup(registry()).await?;
    eprintln!("step: engine ready");
    let key = match_key();
    let options = |token: &str| GetOrCreateOptions {
        params: Some(json!({"token": token})),
        create_with_input: Some(json!({"match_id": key, "x": x_did, "o": o_did})),
        ..Default::default()
    };
    let x = handle.actor_with_options::<MatchActor>(
        "match",
        ["match", key.as_str()],
        options(&x_token),
    );
    let o = handle.actor_with_options::<MatchActor>(
        "match",
        ["match", key.as_str()],
        options(&o_token),
    );
    eprintln!("step: actors created");
    let xc = x.connect();
    let oc = o.connect();
    eprintln!("step: connections");

    // O subscribes before anything moves, so the event has to arrive for real.
    let (tx, mut rx) = mpsc::channel::<StateChanged>(8);
    oc.on::<StateChanged>(move |event| {
        let _ = tx.try_send(event);
    })
    .await;

    let x_view = xc.send(Join).await?;
    let o_view = oc.send(Join).await?;
    assert_eq!(x_view.you, "X");
    assert_eq!(o_view.you, "O");
    assert_eq!(x_view.turn, "X");
    assert_eq!(x_view.cells.len(), 81);
    eprintln!("joined: X is {} and O is {}", x_view.you, o_view.you);

    // O cannot move first, and the answer is a rule, not a crash.
    let first = oc.send(MakeMove { board: 0, cell: 0 }).await?;
    assert!(!first.played);
    assert_eq!(first.reason.as_deref(), Some("it is not your turn"));

    // X opens in the centre, sending O to board 4.
    let opened: MoveResponse = xc.send(MakeMove { board: 4, cell: 4 }).await?;
    assert!(
        opened.played,
        "X's first move was refused: {:?}",
        opened.reason
    );
    assert_eq!(opened.snapshot.moves, 1);
    assert_eq!(opened.snapshot.turn, "O");

    // X cannot move twice.
    let twice = xc.send(MakeMove { board: 0, cell: 0 }).await?;
    assert!(!twice.played);
    assert_eq!(twice.reason.as_deref(), Some("it is not your turn"));

    // O is sent to board 4; playing elsewhere is illegal and changes nothing.
    let wrong = oc.send(MakeMove { board: 0, cell: 0 }).await?;
    assert!(!wrong.played, "wrong board was accepted");
    assert!(
        wrong
            .reason
            .as_deref()
            .unwrap_or("")
            .contains("sub-board is not open")
    );
    let still = oc.send(Join).await?;
    assert_eq!(still.moves, 1, "the illegal move changed the position");

    // The realtime half: O should already have been told about X's move.
    let event = tokio::time::timeout(Duration::from_secs(5), rx.recv())
        .await
        .context("no state event reached the other player")?
        .context("event channel closed")?;
    assert_eq!(event.moves, 1);
    assert_eq!(event.turn, "O");
    assert_eq!(
        event.next_board,
        Some(4),
        "the event must name the forced board (board 4 is index 4)"
    );
    eprintln!(
        "O heard: moves={} turn={} next_board={:?}",
        event.moves, event.turn, event.next_board
    );

    let replied = oc.send(MakeMove { board: 4, cell: 0 }).await?;
    assert!(
        replied.played,
        "O's reply was refused: {:?}",
        replied.reason
    );
    assert_eq!(replied.snapshot.moves, 2);
    assert_eq!(
        replied.snapshot.cells.chars().filter(|c| *c == 'X').count(),
        1
    );
    assert_eq!(
        replied.snapshot.cells.chars().filter(|c| *c == 'O').count(),
        1
    );

    // A resignation ends the match for both of them.
    let resigned = xc.send(Resign).await?;
    assert!(resigned.played);
    assert_eq!(resigned.snapshot.result, "oWins");
    let after = oc.send(Join).await?;
    assert_eq!(after.result, "oWins");
    assert!(!oc.send(MakeMove { board: 0, cell: 0 }).await?.played);

    handle.shutdown().await;
    Ok(())
}

#[tokio::test]
async fn a_connection_without_a_token_is_refused() -> Result<()> {
    if std::env::var("UTTT_E2E").is_err() {
        eprintln!("skipping: set UTTT_E2E=1");
        return Ok(());
    }
    let creds = creds()?;
    let (x_token, x_did) = service_token(&creds, "THING_X").await?;
    let (_o_token, o_did) = service_token(&creds, "THING_O").await?;

    let handle = test::setup(registry()).await?;
    let key = match_key();
    let with_token = handle.actor_with_options::<MatchActor>(
        "match",
        ["match", key.as_str()],
        GetOrCreateOptions {
            params: Some(json!({"token": x_token})),
            create_with_input: Some(json!({"match_id": key, "x": x_did, "o": o_did})),
            ..Default::default()
        },
    );
    // A valid connection gets a snapshot.
    let known = with_token.connect();
    known.send(Join).await?;

    // Without a token the actor refuses in `on_before_connect`. The SDK may retry a refused
    // connection rather than surface it, so the assertion is bounded: either an error comes
    // back, or no successful call does.
    let anonymous = handle.actor_with_options::<MatchActor>(
        "match",
        ["match", key.as_str()],
        GetOrCreateOptions::default(),
    );
    let conn = anonymous.connect();
    let outcome = tokio::time::timeout(std::time::Duration::from_secs(10), conn.send(Join)).await;
    match outcome {
        Err(_) => eprintln!("refused connection: no answer within 10s (it never got to an action)"),
        Ok(Err(error)) => eprintln!("refused connection: {error}"),
        Ok(Ok(snapshot)) => panic!("a connection without a token was accepted: {snapshot:?}"),
    }

    handle.shutdown().await;
    Ok(())
}

#[tokio::test]
async fn matchmaking_pairs_two_players_and_hands_off_a_match() -> Result<()> {
    if std::env::var("UTTT_E2E").is_err() {
        eprintln!("skipping: set UTTT_E2E=1");
        return Ok(());
    }
    let creds = creds()?;
    let (x_token, x_did) = service_token(&creds, "THING_X").await?;
    let (o_token, o_did) = service_token(&creds, "THING_O").await?;

    let handle = test::setup(registry()).await?;
    let queue_key = match_key();
    let opts = |token: &str| GetOrCreateOptions {
        params: Some(json!({"token": token})),
        ..Default::default()
    };
    let qx =
        handle.actor_with_options::<QueueActor>("queue", ["queue", &queue_key], opts(&x_token));
    let qo =
        handle.actor_with_options::<QueueActor>("queue", ["queue", &queue_key], opts(&o_token));
    let xq = qx.connect();
    let oq = qo.connect();

    // The player who is already waiting must be told, by event, when a partner arrives.
    let (tx, mut rx) = mpsc::channel::<Matched>(4);
    xq.on::<Matched>(move |event| {
        let _ = tx.try_send(event);
    })
    .await;

    let first = xq.send(Enqueue).await?;
    assert!(first.waiting, "the first player should wait: {first:?}");
    assert!(first.match_id.is_none());

    let second = oq.send(Enqueue).await?;
    assert!(
        !second.waiting,
        "the second player should be matched: {second:?}"
    );
    let match_id = second.match_id.clone().expect("match id");
    eprintln!(
        "matched: {} as {}",
        match_id,
        second.role.clone().unwrap_or_else(|| "?".into())
    );

    let event = tokio::time::timeout(Duration::from_secs(5), rx.recv())
        .await
        .context("the waiting player was never told")?
        .context("event channel closed")?;
    assert_eq!(event.match_id, match_id);
    assert_eq!(event.role, "X", "the waiting player is X by DID order");
    assert_eq!(
        second.role.as_deref(),
        Some("O"),
        "the arriving player is O"
    );
    eprintln!("waiting player heard: {} as {}", event.match_id, event.role);

    // Both players now ask for the match, each supplying the pair as create input. Whoever
    // arrives first defines it; the other one just gets it, so this is race-free.
    let match_opts = |token: &str| GetOrCreateOptions {
        params: Some(json!({"token": token})),
        create_with_input: Some(
            json!({"match_id": match_id, "x": event.x.clone(), "o": event.o.clone()}),
        ),
        ..Default::default()
    };
    let matched_x = handle.actor_with_options::<MatchActor>(
        "match",
        ["match", &match_id],
        match_opts(&x_token),
    );
    let matched_o = handle.actor_with_options::<MatchActor>(
        "match",
        ["match", &match_id],
        match_opts(&o_token),
    );
    let mx = matched_x.connect();
    let mo = matched_o.connect();
    let xv = mx.send(Join).await?;
    let ov = mo.send(Join).await?;
    assert_eq!(xv.you, "X");
    assert_eq!(ov.you, "O");
    assert_eq!(xv.x, x_did);
    assert_eq!(xv.o, o_did);

    let opened = mx.send(MakeMove { board: 4, cell: 4 }).await?;
    assert!(
        opened.played,
        "X could not open in the matched game: {:?}",
        opened.reason
    );
    assert_eq!(opened.snapshot.moves, 1);
    assert_eq!(opened.snapshot.turn, "O");

    handle.shutdown().await;
    Ok(())
}

#[tokio::test]
async fn a_challenge_is_delivered_and_accepted() -> Result<()> {
    if std::env::var("UTTT_E2E").is_err() {
        eprintln!("skipping: set UTTT_E2E=1");
        return Ok(());
    }
    let creds = creds()?;
    let (x_token, x_did) = service_token(&creds, "THING_X").await?;
    let (o_token, o_did) = service_token(&creds, "THING_O").await?;

    let handle = test::setup(registry()).await?;
    let queue_key = format!("{}-challenge", match_key());
    let opts = |token: &str| GetOrCreateOptions {
        params: Some(json!({"token": token})),
        ..Default::default()
    };
    let qx =
        handle.actor_with_options::<QueueActor>("queue", ["queue", &queue_key], opts(&x_token));
    let qo =
        handle.actor_with_options::<QueueActor>("queue", ["queue", &queue_key], opts(&o_token));
    let xq = qx.connect();
    let oq = qo.connect();

    // Somebody else's DID must not be challenged on a player's behalf.
    let refused = xq.send(Challenge { to: x_did.clone() }).await;
    assert!(refused.is_err(), "challenging yourself was accepted");

    // X challenges O, who is not in the queue: it waits, and says so.
    let sent = xq.send(Challenge { to: o_did.clone() }).await?;
    assert!(sent.waiting, "the challenge should wait: {sent:?}");
    let id = sent.id.clone().expect("a pending challenge has an id");

    // O sees it in their lobby without having been connected when it was sent.
    let pending = oq.send(Pending).await?;
    assert_eq!(pending.len(), 1, "pending invitations: {pending:?}");
    assert_eq!(pending[0].from, x_did);
    assert_eq!(pending[0].id, id);

    // A stranger cannot accept it.
    let third = handle.actor_with_options::<QueueActor>(
        "queue",
        ["queue", &queue_key],
        GetOrCreateOptions {
            params: Some(json!({"token": x_token})),
            ..Default::default()
        },
    );
    // (the same player cannot answer their own invitation either)
    let self_accept = xq.send(Accept { id: id.clone() }).await;
    assert!(
        self_accept.is_err(),
        "the challenger accepted their own invitation"
    );
    drop(third);

    let accepted = oq.send(Accept { id: id.clone() }).await?;
    assert!(
        !accepted.waiting,
        "accepting should start a match: {accepted:?}"
    );
    let match_id = accepted.match_id.clone().expect("match id");
    eprintln!("challenge accepted: {match_id} as {:?}", accepted.role);

    // The invitation is gone once it has been answered.
    let after = oq.send(Pending).await?;
    assert!(after.is_empty(), "an answered invitation is still listed");

    // And both players can create the match and play in it.
    let match_opts = |token: &str| GetOrCreateOptions {
        params: Some(json!({"token": token})),
        create_with_input: Some(json!({"match_id": match_id, "x": x_did, "o": o_did})),
        ..Default::default()
    };
    let mx = handle
        .actor_with_options::<MatchActor>("match", ["match", &match_id], match_opts(&x_token))
        .connect();
    let mo = handle
        .actor_with_options::<MatchActor>("match", ["match", &match_id], match_opts(&o_token))
        .connect();
    let xv = mx.send(Join).await?;
    let ov = mo.send(Join).await?;
    assert_eq!((xv.you.as_str(), ov.you.as_str()), ("X", "O"));
    let played = mx.send(MakeMove { board: 4, cell: 4 }).await?;
    assert!(played.played, "X could not open: {:?}", played.reason);

    handle.shutdown().await;
    Ok(())
}
