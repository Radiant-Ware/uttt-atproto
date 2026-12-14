package receipt

import (
	"crypto/ed25519"
	"fmt"
)

// multibase is the base58btc alphabet, with 'z' as its multibase prefix. The atproto specs
// write keys as multibase strings (`z6Mk…`), so the DID document does too, rather than
// inventing a field for base64url.
const base58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// Multikey renders an Ed25519 public key as a multikey: the multibase (z + base58btc)
// encoding of the ed25519-pub multicodec prefix (0xed 0x01) followed by the key.
func Multikey(pub ed25519.PublicKey) (string, error) {
	if len(pub) != ed25519.PublicKeySize {
		return "", fmt.Errorf("receipt: public key is %d bytes, want %d", len(pub), ed25519.PublicKeySize)
	}
	raw := make([]byte, 0, 2+len(pub))
	raw = append(raw, 0xed, 0x01)
	raw = append(raw, pub...)
	return "z" + b58(raw), nil
}

// b58 encodes base58btc, leading zero bytes becoming '1's.
func b58(in []byte) string {
	zeros := 0
	for zeros < len(in) && in[zeros] == 0 {
		zeros++
	}
	// Repeated division by 58 over the whole number, in place.
	digits := []byte{}
	for _, b := range in[zeros:] {
		carry := int(b)
		for i := 0; i < len(digits); i++ {
			carry += int(digits[i]) << 8
			digits[i] = byte(carry % 58)
			carry /= 58
		}
		for carry > 0 {
			digits = append(digits, byte(carry%58))
			carry /= 58
		}
	}
	out := make([]byte, 0, zeros+len(digits))
	for i := 0; i < zeros; i++ {
		out = append(out, base58[0])
	}
	for i := len(digits) - 1; i >= 0; i-- {
		out = append(out, base58[digits[i]])
	}
	return string(out)
}
