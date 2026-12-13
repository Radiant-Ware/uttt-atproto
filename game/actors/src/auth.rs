//! Who is talking to us: the atproto service JWT, the DID document, and the connection map
//! every actor keeps so an action can name its caller.

use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};

use anyhow::{Result, anyhow, bail};
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use rivetkit::ConnCtx;
use uttt_atproto_auth::{Claims, Multikey, signing_key_from_did_doc, verify_service_jwt};

/// Verify a service JWT against the issuer's published key and this service's audience.
pub async fn verify(token: &str) -> Result<Claims> {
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
fn peek_claims(token: &str) -> Result<Claims> {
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

/// The verified DID behind a connection, from an actor's connection map.
pub fn caller<A: rivetkit::Actor>(
    conns: &HashMap<String, String>,
    conn: Option<&ConnCtx<A>>,
) -> Result<String> {
    let conn = conn.ok_or_else(|| anyhow!("no connection context"))?;
    conns
        .get(conn.id())
        .cloned()
        .ok_or_else(|| anyhow!("connection is not authenticated"))
}
