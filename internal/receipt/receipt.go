// Package receipt is the signature on a result receipt.
//
// A receipt is a record any client can write, so without a signature it is an assertion, not
// evidence: a player can claim a win against anyone for a match that never happened. The match
// actor signs (match, outcome, moves, transcript) with a key the browser never sees, and this
// package is what the appview checks that signature with.
//
// Ed25519 rather than the secp256k1 the atproto identity uses, because the verifier is Go and
// crypto/ed25519 is the standard library. The statement layout is fixed and shared with the
// actor (game/actors/src/lib.rs) — the two are pinned to each other by a test vector.
package receipt

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
)

// Version is the first line of the statement: a receipt signed for a different scheme must
// not verify here, even if the signature is otherwise well formed.
const Version = "uttt.receipt/v1"

// ErrBadSignature is returned when a signature is well formed but does not verify.
var ErrBadSignature = errors.New("receipt: signature does not verify")

// Statement is the exact byte string the actor signs.
func Statement(match, outcome string, moves int, transcript string) []byte {
	return []byte(fmt.Sprintf("%s\n%s\n%s\n%d\n%s", Version, match, outcome, moves, transcript))
}

// PublicKey decodes a base64url (no padding) Ed25519 public key.
func PublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("receipt: public key is not base64url: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("receipt: public key is %d bytes, want %d", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

// Verify checks one receipt's signature. An empty signature, a malformed one and a wrong one
// are all failures: there is no "unsigned but fine" path, because that is exactly what a
// forgery looks like.
func Verify(pub ed25519.PublicKey, match, outcome string, moves int, transcript, signature string) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("receipt: no verification key configured")
	}
	if signature == "" {
		return ErrBadSignature
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return fmt.Errorf("%w: not base64url", ErrBadSignature)
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("%w: %d bytes, want %d", ErrBadSignature, len(sig), ed25519.SignatureSize)
	}
	if !ed25519.Verify(pub, Statement(match, outcome, moves, transcript), sig) {
		return ErrBadSignature
	}
	return nil
}
