package receipt

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"testing"
)

// The seed and signature come from game/actors/src/lib.rs, test `signs_a_receipt_with_a_known_key`:
// the same bytes the actor signs with the same key, under key id k1. If either side changes the
// statement layout or the signature format, this test fails, which is the only reason to have it.
var (
	testSeed, _ = base64.RawURLEncoding.DecodeString("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8")
	testPublic  = ed25519.NewKeyFromSeed(testSeed).Public().(ed25519.PublicKey)
	testPubB64  = base64.RawURLEncoding.EncodeToString(testPublic)
	testMatch   = "m-1797208669891028209"
	testOutcome = "oWins"
	testMoves   = 2
	testHash    = "817f37ba77a7e6defb80721814f806485d996b855fb526cfe366a148a0b41bb5"
	testSig     = "k1.VLdE1EX20i4OwNSp5CNK0s7haMrdRO-nViNf9ZKpsMavdYL5yorj17sM7Vf2VpESazegzp2Q0x-wKUnHgQv-Cg"
)

func aSet() KeySet { return KeySet{"k1": testPublic} }

func TestTheActorsSignatureVerifiesHere(t *testing.T) {
	if err := aSet().Verify(testMatch, testOutcome, testMoves, testHash, testSig); err != nil {
		t.Fatalf("rust-signed receipt did not verify: %v", err)
	}
}

func TestTheStatementIsTheLayoutBothSidesUse(t *testing.T) {
	got := string(Statement("m-1", "draw", 81, "ab"))
	if want := "uttt.receipt/v1\nm-1\ndraw\n81\nab"; got != want {
		t.Fatalf("statement %q, want %q", got, want)
	}
}

func TestTamperingBreaksVerification(t *testing.T) {
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32)).Public().(ed25519.PublicKey)
	payload := testSig[len("k1."):]
	cases := map[string]func() error{
		"another match":      func() error { return aSet().Verify("m-2", testOutcome, testMoves, testHash, testSig) },
		"another outcome":    func() error { return aSet().Verify(testMatch, "xWins", testMoves, testHash, testSig) },
		"another move count": func() error { return aSet().Verify(testMatch, testOutcome, 3, testHash, testSig) },
		"another transcript": func() error { return aSet().Verify(testMatch, testOutcome, testMoves, testHash[:63]+"0", testSig) },
		"no signature":       func() error { return aSet().Verify(testMatch, testOutcome, testMoves, testHash, "") },
		"no key id":          func() error { return aSet().Verify(testMatch, testOutcome, testMoves, testHash, payload) },
		"unknown key id":     func() error { return aSet().Verify(testMatch, testOutcome, testMoves, testHash, "k9."+payload) },
		"bad base64":         func() error { return aSet().Verify(testMatch, testOutcome, testMoves, testHash, "k1.!!!!") },
		"wrong length":       func() error { return aSet().Verify(testMatch, testOutcome, testMoves, testHash, "k1.AAAA") },
		"another key":        func() error { return KeySet{"k1": other}.Verify(testMatch, testOutcome, testMoves, testHash, testSig) },
		"no keys configured": func() error { return KeySet{}.Verify(testMatch, testOutcome, testMoves, testHash, testSig) },
	}
	for name, run := range cases {
		if err := run(); err == nil {
			t.Errorf("%s: verified when it must not", name)
			continue
		} else if name != "no keys configured" && !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: %v should be ErrBadSignature", name, err)
		}
	}
}

func TestAKeySetHoldsMoreThanOneKey(t *testing.T) {
	// Rotation: the old key keeps verifying its receipts while a new one signs fresh ones.
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32)).Public().(ed25519.PublicKey)
	set := KeySet{"k0": other, "k1": testPublic}
	if err := set.Verify(testMatch, testOutcome, testMoves, testHash, testSig); err != nil {
		t.Fatalf("an older key must keep verifying: %v", err)
	}
	if got := set.IDs(); len(got) != 2 || got[0] != "k0" || got[1] != "k1" {
		t.Errorf("ids %v", got)
	}
	// The same signature relabelled must not verify: the id chooses the key, and only one of
	// them made this signature.
	if err := set.Verify(testMatch, testOutcome, testMoves, testHash, "k0."+testSig[len("k1."):]); err == nil {
		t.Error("a signature was accepted under the wrong key id")
	}
}

func TestParseKeySet(t *testing.T) {
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32)).Public().(ed25519.PublicKey)
	spec := " k1=" + testPubB64 + " , k0=" + base64.RawURLEncoding.EncodeToString(other) + ","
	set, err := ParseKeySet(spec)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(set) != 2 {
		t.Fatalf("%d keys", len(set))
	}
	for _, bad := range []string{"", "k1", "k1=not-base64!", "=abc"} {
		if _, err := ParseKeySet(bad); err == nil {
			t.Errorf("%q parsed as a key set", bad)
		}
	}
}

func TestPublicKeyRejectsNonsense(t *testing.T) {
	if _, err := PublicKey("not base64!"); err == nil {
		t.Error("garbage decoded as a key")
	}
	short := base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	if _, err := PublicKey(short); err == nil {
		t.Error("a 16-byte key was accepted")
	}
}
