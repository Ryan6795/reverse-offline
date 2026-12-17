package signaling

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
)

// Peer envelopes (family 4): 02 01 <sender nonce><dest nonce><u16 primary len><u16 secondary len><primary>
// [meta(2)] <secondary>. primary = XOR-chained bytes (seed 0x25); decoded[0:4] = CRC32 (no final xor) of the
// decoded bytes with those 4 bytes zeroed; decoded[4:] = body: 01 02 <ctl> | 02 01 / 03 01 streams | 04 02 data.

// PrimaryDecode undoes the XOR chain.
func PrimaryDecode(enc []byte) []byte {
	out := make([]byte, len(enc))
	prev := byte(0x25)
	for i, b := range enc {
		out[i] = b ^ prev
		prev = b
	}
	return out
}

// PrimaryEncode applies the XOR chain.
func PrimaryEncode(dec []byte) []byte {
	out := make([]byte, len(dec))
	prev := byte(0x25)
	for i, b := range dec {
		out[i] = b ^ prev
		prev = out[i]
	}
	return out
}

func primaryCRC(dec []byte) uint32 {
	buf := append([]byte{0, 0, 0, 0}, dec[4:]...)
	return crc32.ChecksumIEEE(buf) ^ 0xFFFFFFFF
}

// MakeBlock wraps a body into a peer envelope from sender to dest.
func MakeBlock(sender, dest uint32, body []byte) []byte {
	dec := append(make([]byte, 4), body...)
	binary.BigEndian.PutUint32(dec, primaryCRC(dec))
	prim := PrimaryEncode(dec)
	b := []byte{2, 1}
	b = binary.BigEndian.AppendUint32(b, sender)
	b = binary.BigEndian.AppendUint32(b, dest)
	b = binary.BigEndian.AppendUint16(b, uint16(len(prim)))
	b = binary.BigEndian.AppendUint16(b, 0)
	return append(b, prim...)
}

// BlockBody returns the decoded body of a peer envelope.
func BlockBody(block []byte) []byte {
	r := &reader{d: block}
	r.u8()
	r.u8()
	r.u32()
	r.u32()
	plen := r.u16()
	r.u16()
	p := r.bytes(plen)
	if r.err != nil {
		return nil
	}
	dec := PrimaryDecode(p)
	if len(dec) < 4 {
		return nil
	}
	return dec[4:]
}

// Kind names a body for logs.
func Kind(body []byte) string {
	switch {
	case len(body) >= 3 && body[0] == 1 && body[1] == 2:
		return "ctl" + string('0'+rune(body[2]))
	case len(body) >= 2 && body[0] == 2 && body[1] == 1:
		return "ctrl-stream"
	case len(body) >= 2 && body[0] == 3 && body[1] == 1:
		return "index-stream"
	case len(body) >= 2 && body[0] == 4 && body[1] == 2:
		return "data"
	}
	return "unknown"
}

// MirrorBlock reflects an envelope back to its sender as if the bot had sent it (ids swapped).
func MirrorBlock(block []byte, playerNonce, botNonce uint32, swaps [][2][]byte) ([]byte, string) {
	r := &reader{d: block}
	r.u8()
	r.u8()
	r.u32()
	r.u32()
	plen, slen := r.u16(), r.u16()
	primary := r.bytes(plen)
	var meta []byte
	if slen > 0 {
		meta = r.bytes(2)
	}
	secondary := r.bytes(slen)
	dec := PrimaryDecode(primary)
	if len(dec) < 4 {
		return nil, "unknown"
	}
	body := append([]byte(nil), dec[4:]...)
	swap := func(b []byte, pairs [][2][]byte) []byte {
		for i, s := range pairs {
			tmp := []byte{0xff, 0xfe, 0xfd, 0xfc, 0xfb, byte(i)}
			b = bytes.ReplaceAll(b, s[0], tmp)
			b = bytes.ReplaceAll(b, s[1], s[0])
			b = bytes.ReplaceAll(b, tmp, s[1])
		}
		return b
	}
	if swaps == nil {
		swaps = [][2][]byte{{be32(playerNonce), be32(botNonce)}}
	}
	if len(body) >= 10 && (bytes.HasPrefix(body, []byte{2, 1}) || bytes.HasPrefix(body, []byte{3, 1})) {
		hdr := append(append(append([]byte(nil), body[:2]...), body[6:10]...), body[2:6]...)
		var eight [][2][]byte
		for _, s := range swaps {
			if len(s[0]) == 8 {
				eight = append(eight, s)
			}
		}
		body = append(hdr, swap(body[10:], eight)...)
	} else {
		body = swap(body, swaps)
	}
	nd := append(make([]byte, 4), body...)
	binary.BigEndian.PutUint32(nd, primaryCRC(nd))
	np := PrimaryEncode(nd)
	out := []byte{2, 1}
	out = binary.BigEndian.AppendUint32(out, botNonce)
	out = binary.BigEndian.AppendUint32(out, playerNonce)
	out = binary.BigEndian.AppendUint16(out, uint16(len(np)))
	out = binary.BigEndian.AppendUint16(out, uint16(len(secondary)))
	out = append(out, np...)
	out = append(out, meta...)
	out = append(out, secondary...)
	return out, Kind(body)
}

func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

// BotContext describes one envelope a real player sent to a bot.
type BotContext struct {
	Block                     []byte
	PlayerNonce, BotNonce     uint32
	PlayerAccount, BotAccount string
	PlayerNumber, BotNumber   int
	// Schedule runs make() after delay on the signaling goroutine and sends its result (a 04 02 / stream
	// body) from the bot to the player. A nil result sends nothing.
	Schedule func(delay float64, make func() []byte)
}

// BotHandler answers envelopes sent to fake players. It returns envelopes (already wrapped from the bot to
// the player) to send immediately, and a description for the relay log.
type BotHandler interface {
	Replies(ctx *BotContext) ([][]byte, string)
	Warm()
}

// mirrorBot is the fallback handler: reflects everything.
type mirrorBot struct{}

func (mirrorBot) Replies(c *BotContext) ([][]byte, string) {
	out, kind := MirrorBlock(c.Block, c.PlayerNonce, c.BotNonce, nil)
	return [][]byte{out}, kind + " (mirrored)"
}
func (mirrorBot) Warm() {}
