//! Signing and verifying with generated keys: the tests exercise the actual ECDSA paths,
//! including the curve check and every rejection this service cares about.

use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use k256::ecdsa::signature::Signer as _;
use uttt_atproto_auth::*;

fn b64(b: &[u8]) -> String {
    URL_SAFE_NO_PAD.encode(b)
}

fn jwt(alg: &str, claims: &serde_json::Value) -> (String, String) {
    let header = b64(serde_json::json!({"alg": alg, "typ": "JWT"})
        .to_string()
        .as_bytes());
    let payload = b64(claims.to_string().as_bytes());
    (header.clone(), payload)
}

fn claims(now: i64) -> serde_json::Value {
    serde_json::json!({
        "iss": "did:plc:player",
        "aud": "did:web:uttt.wickd.xyz#uttt_game",
        "lxm": "net.radiantware.uttt.match",
        "exp": now + 60,
        "iat": now
    })
}

fn sign_k256(header: &str, payload: &str) -> (String, Multikey) {
    let sk = k256::ecdsa::SigningKey::from_slice(&[7u8; 32]).expect("key");
    let vk = sk.verifying_key();
    let sig: k256::ecdsa::Signature = sk.sign(format!("{header}.{payload}").as_bytes());
    let key = Multikey {
        curve: Curve::Secp256k1,
        key: vk.to_encoded_point(true).as_bytes().to_vec(),
    };
    (b64(sig.to_bytes().as_slice()), key)
}

fn sign_p256(header: &str, payload: &str) -> (String, Multikey) {
    let sk = p256::ecdsa::SigningKey::from_slice(&[9u8; 32]).expect("key");
    let vk = sk.verifying_key();
    let sig: p256::ecdsa::Signature = sk.sign(format!("{header}.{payload}").as_bytes());
    let key = Multikey {
        curve: Curve::P256,
        key: vk.to_encoded_point(true).as_bytes().to_vec(),
    };
    (b64(sig.to_bytes().as_slice()), key)
}

const AUD: &str = "did:web:uttt.wickd.xyz#uttt_game";
const LXM: &str = "net.radiantware.uttt.match";

#[test]
fn accepts_a_correctly_signed_token() {
    let now = 1_800_000_000;
    let (h, p) = jwt("ES256K", &claims(now));
    let (sig, key) = sign_k256(&h, &p);
    let token = format!("{h}.{p}.{sig}");
    let got = verify_service_jwt(&token, &key, AUD, Some(LXM), now).expect("should verify");
    assert_eq!(got.iss, "did:plc:player");
    assert_eq!(got.aud, AUD);
}

#[test]
fn accepts_p256_too() {
    let now = 1_800_000_000;
    let (h, p) = jwt("ES256", &claims(now));
    let (sig, key) = sign_p256(&h, &p);
    let token = format!("{h}.{p}.{sig}");
    verify_service_jwt(&token, &key, AUD, Some(LXM), now).expect("p256 should verify");
}

#[test]
fn rejects_a_tampered_payload() {
    let now = 1_800_000_000;
    let (h, p) = jwt("ES256K", &claims(now));
    let (sig, key) = sign_k256(&h, &p);
    let mut other = claims(now);
    other["iss"] = serde_json::json!("did:plc:someone-else");
    let tampered = b64(other.to_string().as_bytes());
    let token = format!("{h}.{tampered}.{sig}");
    assert_eq!(
        verify_service_jwt(&token, &key, AUD, Some(LXM), now),
        Err(Reject::BadSignature)
    );
}

#[test]
fn rejects_the_wrong_audience_or_method() {
    let now = 1_800_000_000;
    let (h, p) = jwt("ES256K", &claims(now));
    let (sig, key) = sign_k256(&h, &p);
    let token = format!("{h}.{p}.{sig}");
    assert_eq!(
        verify_service_jwt(&token, &key, "did:web:someone-else", Some(LXM), now),
        Err(Reject::WrongAudience)
    );
    assert_eq!(
        verify_service_jwt(&token, &key, AUD, Some("net.radiantware.uttt.other"), now),
        Err(Reject::WrongMethod)
    );
    // A bare DID is a different audience from a DID with a fragment.
    assert_eq!(
        verify_service_jwt(&token, &key, "did:web:uttt.wickd.xyz", Some(LXM), now),
        Err(Reject::WrongAudience)
    );
}

#[test]
fn rejects_expired_tokens() {
    let now = 1_800_000_000;
    let (h, p) = jwt("ES256K", &claims(now));
    let (sig, key) = sign_k256(&h, &p);
    let token = format!("{h}.{p}.{sig}");
    assert_eq!(
        verify_service_jwt(&token, &key, AUD, Some(LXM), now + 120),
        Err(Reject::Expired)
    );
}

#[test]
fn rejects_a_curve_mismatch() {
    let now = 1_800_000_000;
    let (h, p) = jwt("ES256K", &claims(now));
    let (sig, _) = sign_k256(&h, &p);
    // Claim ES256K but hand it a P-256 key.
    let (_, p256key) = sign_p256(&h, &p);
    let token = format!("{h}.{p}.{sig}");
    match verify_service_jwt(&token, &p256key, AUD, Some(LXM), now) {
        Err(Reject::UnsupportedAlg(_)) => {}
        other => panic!("expected UnsupportedAlg, got {other:?}"),
    }
}

#[test]
fn rejects_garbage() {
    let key = sign_k256("a", "b").1;
    for token in ["", "one", "a.b", "a.b.c.d", "!!!.???.@@@"] {
        assert!(
            matches!(
                verify_service_jwt(token, &key, AUD, Some(LXM), 0),
                Err(Reject::Malformed(_))
            ),
            "token {token:?} was not rejected as malformed"
        );
    }
}

#[test]
fn multikey_round_trip() {
    for curve in [Curve::Secp256k1, Curve::P256] {
        let (_, key) = match curve {
            Curve::Secp256k1 => sign_k256("h", "p"),
            Curve::P256 => sign_p256("h", "p"),
        };
        let encoded = encode_multikey(curve, &key.key);
        assert!(encoded.starts_with('z'));
        let decoded = decode_multikey(&encoded).expect("decode");
        assert_eq!(decoded.curve, curve);
        assert_eq!(decoded.key, key.key);
    }
    assert!(decode_multikey("not-a-key").is_err());
    assert!(decode_multikey("z111111").is_err());
}

#[test]
fn reads_the_atproto_key_out_of_a_did_document() {
    let (_, key) = sign_k256("h", "p");
    let doc = serde_json::json!({
        "id": "did:plc:player",
        "verificationMethod": [
            {"id": "did:plc:player#atproto_kem", "type": "Multikey", "publicKeyMultibase": "zDnae-not-this-one"},
            {"id": "did:plc:player#atproto", "type": "Multikey", "publicKeyMultibase": encode_multikey(key.curve, &key.key)}
        ]
    });
    let got = signing_key_from_did_doc(&doc).expect("key");
    assert_eq!(got.key, key.key);
    assert!(signing_key_from_did_doc(&serde_json::json!({"id": "did:plc:x"})).is_err());
}
