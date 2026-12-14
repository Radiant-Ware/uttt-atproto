package receipt

import (
	"strings"
	"testing"
)

// The published key, as the deployment serves it: the DID document has to carry the same key
// its /receipt-key.json publishes, in the encoding the atproto specs use.
func TestTheMultikeyOfTheDeployedKey(t *testing.T) {
	pub, err := PublicKey("SzIaPszvKa7WiILb4EXlaYl7F5Whr3CfplH31VqUNKQ")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Multikey(pub)
	if err != nil {
		t.Fatal(err)
	}
	// 0xed01 + 32 bytes is 34 bytes, which is 46-47 base58 characters; with the 'z' prefix
	// the string is 47 or 48 long and starts with z6Mk for an ed25519 key.
	if len(got) < 47 || len(got) > 48 || !strings.HasPrefix(got, "z6Mk") {
		t.Fatalf("multikey %q does not look like an ed25519 multikey", got)
	}
	// Round trip through the base58 decoder this test carries, so an encoding mistake cannot
	// pass by looking plausible.
	back := b58decode(t, got[1:])
	if len(back) != 34 || back[0] != 0xed || back[1] != 0x01 {
		t.Fatalf("decoded prefix %x", back[:2])
	}
	if string(back[2:]) != string(pub) {
		t.Fatal("decoded key differs from the one encoded")
	}
}

func TestMultikeyRejectsAShortKey(t *testing.T) {
	if _, err := Multikey(make([]byte, 16)); err == nil {
		t.Fatal("a 16-byte key was encoded")
	}
}

func TestBase58RoundTripsLeadingZeros(t *testing.T) {
	for _, in := range [][]byte{{0}, {0, 0, 1}, {255, 0, 255}, {0, 0, 0}} {
		enc := b58(in)
		dec := b58decode(t, enc)
		if string(dec) != string(in) {
			t.Errorf("%x -> %q -> %x", in, enc, dec)
		}
	}
}

// b58decode is the test's own decoder: the package only needs to encode.
func b58decode(t *testing.T, s string) []byte {
	t.Helper()
	zeros := 0
	for zeros < len(s) && s[zeros] == base58[0] {
		zeros++
	}
	out := []byte{}
	for _, c := range []byte(s[zeros:]) {
		idx := strings.IndexByte(base58, c)
		if idx < 0 {
			t.Fatalf("bad base58 character %q", c)
		}
		carry := idx
		for i := 0; i < len(out); i++ {
			carry += int(out[i]) * 58
			out[i] = byte(carry & 0xff)
			carry >>= 8
		}
		for carry > 0 {
			out = append(out, byte(carry&0xff))
			carry >>= 8
		}
	}
	res := make([]byte, 0, zeros+len(out))
	for i := 0; i < zeros; i++ {
		res = append(res, 0)
	}
	for i := len(out) - 1; i >= 0; i-- {
		res = append(res, out[i])
	}
	return res
}
