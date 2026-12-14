package receipt

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"testing"
)

// The seed and signature come from game/actors/src/lib.rs, test `signs_a_receipt_with_a_known_key`:
// the same bytes the actor signs with the same key. If either side changes the statement
// layout, this test fails, which is the only reason to have it.
var (
	testSeed, _ = base64.RawURLEncoding.DecodeString("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8")
	testPublic  = ed25519.NewKeyFromSeed(testSeed).Public().(ed25519.PublicKey)
	testPubB64  = base64.RawURLEncoding.EncodeToString(testPublic)
	testMatch   = "m-1797208669891028209"
	testOutcome = "oWins"
	testMoves   = 2
	testHash    = "817f37ba77a7e6defb80721814f806485d996b855fb526cfe366a148a0b41bb5"
	testSig     = "VLdE1EX20i4OwNSp5CNK0s7haMrdRO-nViNf9ZKpsMavdYL5yorj17sM7Vf2VpESazegzp2Q0x-wKUnHgQv-Cg"
)

func TestTheActorsSignatureVerifiesHere(t *testing.T) {
	pub, err := PublicKey(testPubB64)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	if err := Verify(pub, testMatch, testOutcome, testMoves, testHash, testSig); err != nil {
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
	pub, _ := PublicKey(testPubB64)
	cases := map[string]func() error{
		"another match": func() error { return Verify(pub, "m-2", testOutcome, testMoves, testHash, testSig) },
		"another outcome": func() error {
			return Verify(pub, testMatch, "xWins", testMoves, testHash, testSig)
		},
		"another move count": func() error { return Verify(pub, testMatch, testOutcome, 3, testHash, testSig) },
		"another transcript": func() error {
			return Verify(pub, testMatch, testOutcome, testMoves, testHash[:63]+"0", testSig)
		},
		"no signature": func() error { return Verify(pub, testMatch, testOutcome, testMoves, testHash, "") },
		"bad base64":   func() error { return Verify(pub, testMatch, testOutcome, testMoves, testHash, "!!!!") },
		"wrong length": func() error { return Verify(pub, testMatch, testOutcome, testMoves, testHash, "AAAA") },
		"another key": func() error {
			other := ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey)
			return Verify(other, testMatch, testOutcome, testMoves, testHash, testSig)
		},
		"no key": func() error { return Verify(nil, testMatch, testOutcome, testMoves, testHash, testSig) },
	}
	for name, run := range cases {
		err := run()
		if err == nil {
			t.Errorf("%s: verified when it must not", name)
			continue
		}
		if name != "no key" && name != "no signature" && !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: %v should be ErrBadSignature", name, err)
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
