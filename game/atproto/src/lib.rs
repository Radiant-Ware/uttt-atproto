//! atproto service authentication, the receiving half.
//!
//! A client asks its PDS for a short-lived JWT naming our service (`aud`) and the method it
//! is for (`lxm`); the PDS signs it with the account's `#atproto` signing key. This crate
//! checks that signature against the key in the account's DID document and refuses anything
//! that does not line up: wrong audience, wrong method, expired, tampered, unknown key.
//!
//! That is the whole identity story for the game service — no accounts, no passwords, no
//! session store, just DIDs (`atproto.com/specs/xrpc`, "Service Authentication").

use anyhow::{Context, Result, anyhow, bail};
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use k256::ecdsa::signature::Verifier as _;
use serde::{Deserialize, Serialize};

/// The key type of a Multikey (`did:plc` uses these for `#atproto`).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Curve {
    Secp256k1,
    P256,
}

/// A decoded Multikey: a curve and a compressed public key.
#[derive(Clone, Debug)]
pub struct Multikey {
    pub curve: Curve,
    pub key: Vec<u8>,
}

// Multicodec codes for compressed public keys, as varints.
const SECP256K1_PUB: u64 = 0xe7;
const P256_PUB: u64 = 0x1200;

/// Decode a `did:key`-style Multikey string (`z…`, base58btc, multicodec prefix).
pub fn decode_multikey(s: &str) -> Result<Multikey> {
    let stripped = s
        .strip_prefix('z')
        .ok_or_else(|| anyhow!("multikey must be base58btc (z…)"))?;
    let bytes = bs58::decode(stripped).into_vec().context("base58 decode")?;
    let (code, used) =
        read_varint(&bytes).ok_or_else(|| anyhow!("multikey has no multicodec prefix"))?;
    let key = bytes[used..].to_vec();
    let curve = match code {
        SECP256K1_PUB => Curve::Secp256k1,
        P256_PUB => Curve::P256,
        other => bail!("unsupported multicodec 0x{other:x}"),
    };
    if key.len() != 33 {
        bail!("expected a 33-byte compressed key, got {}", key.len());
    }
    Ok(Multikey { curve, key })
}

/// Encode a compressed key back into a Multikey, which is what a test needs to make one.
pub fn encode_multikey(curve: Curve, key: &[u8]) -> String {
    let code = match curve {
        Curve::Secp256k1 => SECP256K1_PUB,
        Curve::P256 => P256_PUB,
    };
    let mut bytes = write_varint(code);
    bytes.extend_from_slice(key);
    format!("z{}", bs58::encode(bytes).into_string())
}

fn read_varint(b: &[u8]) -> Option<(u64, usize)> {
    let mut value = 0u64;
    let mut shift = 0;
    for (i, byte) in b.iter().enumerate() {
        value |= u64::from(byte & 0x7f) << shift;
        if byte & 0x80 == 0 {
            return Some((value, i + 1));
        }
        shift += 7;
        if shift > 63 {
            return None;
        }
    }
    None
}

fn write_varint(mut value: u64) -> Vec<u8> {
    let mut out = Vec::new();
    loop {
        let mut byte = (value & 0x7f) as u8;
        value >>= 7;
        if value != 0 {
            byte |= 0x80;
        }
        out.push(byte);
        if value == 0 {
            return out;
        }
    }
}

/// The claims this service cares about.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Claims {
    pub iss: String,
    pub aud: String,
    #[serde(default)]
    pub lxm: Option<String>,
    pub exp: i64,
    #[serde(default)]
    pub iat: Option<i64>,
    #[serde(default)]
    pub jti: Option<String>,
}

#[derive(Debug, PartialEq, Eq)]
pub enum Reject {
    Malformed(&'static str),
    UnsupportedAlg(String),
    WrongAudience,
    WrongMethod,
    Expired,
    BadSignature,
}

impl std::fmt::Display for Reject {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Reject::Malformed(why) => write!(f, "malformed token: {why}"),
            Reject::UnsupportedAlg(alg) => write!(f, "unsupported alg {alg}"),
            Reject::WrongAudience => write!(f, "token is for another audience"),
            Reject::WrongMethod => write!(f, "token is for another method"),
            Reject::Expired => write!(f, "token has expired"),
            Reject::BadSignature => write!(f, "signature does not verify"),
        }
    }
}

impl std::error::Error for Reject {}

#[derive(Deserialize)]
struct Header {
    alg: String,
    #[serde(default)]
    kid: Option<String>,
}

/// Verify a service JWT against the account's key and the expectations of this service.
///
/// `aud` may be a bare DID or include a service fragment; it must match exactly. `lxm`, when
/// given, must match exactly. `now` is Unix seconds.
pub fn verify_service_jwt(
    token: &str,
    key: &Multikey,
    aud: &str,
    lxm: Option<&str>,
    now: i64,
) -> Result<Claims, Reject> {
    let mut parts = token.split('.');
    let (header_b64, payload_b64, sig_b64) =
        match (parts.next(), parts.next(), parts.next(), parts.next()) {
            (Some(h), Some(p), Some(s), None) => (h, p, s),
            _ => return Err(Reject::Malformed("expected three segments")),
        };

    let header: Header = serde_json::from_slice(
        &URL_SAFE_NO_PAD
            .decode(header_b64)
            .map_err(|_| Reject::Malformed("header base64"))?,
    )
    .map_err(|_| Reject::Malformed("header json"))?;

    match header.alg.as_str() {
        "ES256K" if key.curve == Curve::Secp256k1 => {}
        "ES256" if key.curve == Curve::P256 => {}
        "ES256K" | "ES256" => {
            return Err(Reject::UnsupportedAlg(format!(
                "{} against a {:?} key",
                header.alg, key.curve
            )));
        }
        other => return Err(Reject::UnsupportedAlg(other.to_string())),
    }
    if header.kid.as_deref().is_some_and(|kid| kid != "#atproto") {
        return Err(Reject::Malformed("only the #atproto key is accepted"));
    }

    let claims: Claims = serde_json::from_slice(
        &URL_SAFE_NO_PAD
            .decode(payload_b64)
            .map_err(|_| Reject::Malformed("payload base64"))?,
    )
    .map_err(|_| Reject::Malformed("payload json"))?;

    if claims.aud != aud {
        return Err(Reject::WrongAudience);
    }
    if let Some(want) = lxm
        && claims.lxm.as_deref() != Some(want)
    {
        return Err(Reject::WrongMethod);
    }
    if claims.exp <= now {
        return Err(Reject::Expired);
    }

    let signature = k256::ecdsa::Signature::from_slice(
        &URL_SAFE_NO_PAD
            .decode(sig_b64)
            .map_err(|_| Reject::Malformed("signature base64"))?,
    )
    .map_err(|_| Reject::Malformed("signature length"))?;
    let signing_input = format!("{header_b64}.{payload_b64}");
    let verified = match key.curve {
        Curve::Secp256k1 => k256::ecdsa::VerifyingKey::from_sec1_bytes(&key.key)
            .map_err(|_| Reject::Malformed("secp256k1 key"))?
            .verify(signing_input.as_bytes(), &signature)
            .is_ok(),
        Curve::P256 => {
            let sig = p256::ecdsa::Signature::from_slice(
                &URL_SAFE_NO_PAD
                    .decode(sig_b64)
                    .map_err(|_| Reject::Malformed("signature base64"))?,
            )
            .map_err(|_| Reject::Malformed("signature length"))?;
            p256::ecdsa::VerifyingKey::from_sec1_bytes(&key.key)
                .map_err(|_| Reject::Malformed("p256 key"))?
                .verify(signing_input.as_bytes(), &sig)
                .is_ok()
        }
    };
    if !verified {
        return Err(Reject::BadSignature);
    }
    Ok(claims)
}

/// Pull the `#atproto` verification method out of a DID document.
pub fn signing_key_from_did_doc(doc: &serde_json::Value) -> Result<Multikey> {
    let methods = doc
        .get("verificationMethod")
        .and_then(|v| v.as_array())
        .ok_or_else(|| anyhow!("did document has no verificationMethod"))?;
    for m in methods {
        let id = m.get("id").and_then(|v| v.as_str()).unwrap_or_default();
        if id.ends_with("#atproto") {
            let key = m
                .get("publicKeyMultibase")
                .and_then(|v| v.as_str())
                .ok_or_else(|| anyhow!("#atproto key is not a multikey"))?;
            return decode_multikey(key);
        }
    }
    bail!("did document has no #atproto key")
}
