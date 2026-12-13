// Copied from github.com/ente-io/ente cli/internal/crypto/utils.go @ e84bd5f5 (AGPL-3.0).
package crypto

import "encoding/base64"

func memZero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func xorBuf(out, in []byte) {
	for i := range out {
		out[i] ^= in[i]
	}
}

func bufInc(n []byte) {
	c := 1

	for i := range n {
		c += int(n[i])
		n[i] = byte(c)
		c >>= 8
	}
}

// mustB64 mirrors cli/utils/encoding.DecodeBase64 (panics on bad input).
func mustB64(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}
