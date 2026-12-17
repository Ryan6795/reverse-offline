package signaling

import (
	"crypto/cipher"
	"crypto/subtle"
	"errors"
)

// ccm is AES-CCM (RFC 3610) with a 12-byte nonce (L = 3) and a configurable tag length, as used by
// TLS_PSK_WITH_AES_128_CCM_8. Implements cipher.AEAD.
type ccm struct {
	b      cipher.Block
	tagLen int
}

func newCCM(b cipher.Block, tagLen int) cipher.AEAD { return &ccm{b, tagLen} }

func (c *ccm) NonceSize() int { return 12 }
func (c *ccm) Overhead() int  { return c.tagLen }

func (c *ccm) mac(nonce, plain, aad []byte) []byte {
	var b0 [16]byte
	flags := byte(((c.tagLen-2)/2)<<3) | 2 // L-1 = 2
	if len(aad) > 0 {
		flags |= 0x40
	}
	b0[0] = flags
	copy(b0[1:13], nonce)
	n := len(plain)
	b0[13], b0[14], b0[15] = byte(n>>16), byte(n>>8), byte(n)
	var x [16]byte
	c.b.Encrypt(x[:], b0[:])
	xorBlocks := func(data []byte) {
		for len(data) > 0 {
			var blk [16]byte
			k := copy(blk[:], data)
			data = data[k:]
			for i := range x {
				x[i] ^= blk[i]
			}
			c.b.Encrypt(x[:], x[:])
		}
	}
	if len(aad) > 0 {
		var enc []byte
		if len(aad) < 0xff00 {
			enc = []byte{byte(len(aad) >> 8), byte(len(aad))}
		} else {
			enc = []byte{0xff, 0xfe, byte(len(aad) >> 24), byte(len(aad) >> 16), byte(len(aad) >> 8), byte(len(aad))}
		}
		xorBlocks(append(enc, aad...))
	}
	xorBlocks(plain)
	return x[:c.tagLen]
}

func (c *ccm) ctr(nonce, dst, src []byte, start uint32) {
	var a, s [16]byte
	a[0] = 2
	copy(a[1:13], nonce)
	ctr := start
	for i := 0; i < len(src); i += 16 {
		a[13], a[14], a[15] = byte(ctr>>16), byte(ctr>>8), byte(ctr)
		c.b.Encrypt(s[:], a[:])
		for j := 0; j < 16 && i+j < len(src); j++ {
			dst[i+j] = src[i+j] ^ s[j]
		}
		ctr++
	}
}

func (c *ccm) Seal(dst, nonce, plain, aad []byte) []byte {
	tag := c.mac(nonce, plain, aad)
	out := make([]byte, len(plain)+c.tagLen)
	c.ctr(nonce, out, plain, 1)
	var s0 [16]byte
	c.ctr(nonce, s0[:], make([]byte, 16), 0)
	for i := 0; i < c.tagLen; i++ {
		out[len(plain)+i] = tag[i] ^ s0[i]
	}
	return append(dst, out...)
}

func (c *ccm) Open(dst, nonce, ct, aad []byte) ([]byte, error) {
	if len(ct) < c.tagLen {
		return nil, errors.New("ccm: short")
	}
	body, tagEnc := ct[:len(ct)-c.tagLen], ct[len(ct)-c.tagLen:]
	plain := make([]byte, len(body))
	c.ctr(nonce, plain, body, 1)
	var s0 [16]byte
	c.ctr(nonce, s0[:], make([]byte, 16), 0)
	want := c.mac(nonce, plain, aad)
	got := make([]byte, c.tagLen)
	for i := range got {
		got[i] = tagEnc[i] ^ s0[i]
	}
	if subtle.ConstantTimeCompare(want, got) != 1 {
		return nil, errors.New("ccm: authentication failed")
	}
	return append(dst, plain...), nil
}
