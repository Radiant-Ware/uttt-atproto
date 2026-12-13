//! Verify a service-auth JWT the way the actor will: with the account's published key.
//!
//!   verify-token --token /tmp/token.txt --did-doc /tmp/did.json \
//!       --aud did:web:uttt.wickd.xyz#uttt_game --lxm net.radiantware.uttt.match

use anyhow::{Context, Result, bail};
use std::time::{SystemTime, UNIX_EPOCH};
use uttt_atproto_auth::*;

fn main() -> Result<()> {
    let mut token = None;
    let mut doc = None;
    let mut aud = None;
    let mut lxm = None;
    let mut now_flag = None;
    let mut args = std::env::args().skip(1);
    while let Some(flag) = args.next() {
        let value = args
            .next()
            .with_context(|| format!("{flag} needs a value"))?;
        match flag.as_str() {
            "--token" => token = Some(value),
            "--did-doc" => doc = Some(value),
            "--aud" => aud = Some(value),
            "--lxm" => lxm = Some(value),
            "--now" => now_flag = Some(value.parse::<i64>().context("--now must be unix seconds")?),
            other => bail!("unknown flag {other}"),
        }
    }
    let token = std::fs::read_to_string(token.context("--token is required")?)?;
    let doc: serde_json::Value = serde_json::from_str(&std::fs::read_to_string(
        doc.context("--did-doc is required")?,
    )?)?;
    let aud = aud.context("--aud is required")?;
    let key = signing_key_from_did_doc(&doc)?;
    let now = match now_flag {
        Some(n) => n,
        None => SystemTime::now().duration_since(UNIX_EPOCH)?.as_secs() as i64,
    };
    let claims = verify_service_jwt(token.trim(), &key, &aud, lxm.as_deref(), now)?;
    println!(
        "verified: iss={} aud={} lxm={:?} exp={}",
        claims.iss, claims.aud, claims.lxm, claims.exp
    );
    Ok(())
}
