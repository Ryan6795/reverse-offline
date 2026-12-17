package signaling

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

// WireError rejects a packet or ends an association.
type WireError struct{ msg string }

func (e *WireError) Error() string { return e.msg }

func werr(f string, a ...any) error { return &WireError{fmt.Sprintf(f, a...)} }

var errTrunc = errors.New("truncated")

// reader is a bounds-checked cursor; the first error sticks.
type reader struct {
	d   []byte
	p   int
	err error
}

func (r *reader) remaining() int { return len(r.d) - r.p }

func (r *reader) bytes(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > r.remaining() {
		r.err = werr("truncated")
		return nil
	}
	b := r.d[r.p : r.p+n]
	r.p += n
	return b
}

func (r *reader) u8() byte {
	b := r.bytes(1)
	if b == nil {
		return 0
	}
	return b[0]
}

func (r *reader) u16() int {
	b := r.bytes(2)
	if b == nil {
		return 0
	}
	return int(binary.BigEndian.Uint16(b))
}

func (r *reader) u32() uint32 {
	b := r.bytes(4)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

func (r *reader) bytes16() []byte { return r.bytes(r.u16()) }

func (r *reader) compact() uint64 {
	first := r.u8()
	width := 1 << (first >> 6)
	v := uint64(first & 0x3f)
	for _, b := range r.bytes(width - 1) {
		v = v<<8 | uint64(b)
	}
	return v
}

func (r *reader) packedHex() string { return hex.EncodeToString(r.bytes(int(r.u8()))) }

func compactWidth(v uint64) int {
	switch {
	case v <= 63:
		return 1
	case v <= 16383:
		return 2
	case v <= 1073741823:
		return 4
	}
	return 8
}

func compact(v uint64) []byte {
	switch compactWidth(v) {
	case 1:
		return []byte{byte(v)}
	case 2:
		return binary.BigEndian.AppendUint16(nil, uint16(v)|0x4000)
	case 4:
		return binary.BigEndian.AppendUint32(nil, uint32(v)|0x80000000)
	}
	return binary.BigEndian.AppendUint64(nil, v|0xC000000000000000)
}

func bytes16(b []byte) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...)
}

func text(s string) []byte { return bytes16([]byte(s)) }

var controlCount = map[byte]int{1: 0, 3: 0, 4: 0, 5: 0, 0x12: 2, 0x13: 1, 0x14: 1, 0x15: 1}

type content struct {
	kind   string // pad frag ack settings close ctl
	t      byte   // frag type / ctl type
	desc   uint64
	off    uint64
	data   []byte
	ranges [][2]uint64 // ack ranges (lo, hi)
	kv     [][2]uint64 // settings
	vals   []uint64    // ctl values
}

func parsePacket(data []byte) (cls byte, first, second string, seq uint64, cs []content, err error) {
	r := &reader{d: data}
	cls = r.u8()
	ext := cls&0x80 != 0
	if !ext && cls&0x40 == 0 {
		return 0, "", "", 0, nil, werr("short header requires 0x40")
	}
	if ext && r.u32() != 1 {
		return 0, "", "", 0, nil, werr("bad extended version")
	}
	first = r.packedHex()
	if ext {
		second = r.packedHex()
	}
	seq = r.compact()
	for r.err == nil && r.remaining() > 0 {
		t := r.u8()
		switch {
		case t == 0:
			cs = append(cs, content{kind: "pad"})
		case t >= 8 && t <= 15:
			c := content{kind: "frag", t: t, desc: r.compact()}
			if t&4 != 0 {
				c.off = r.compact()
			}
			ln := r.remaining()
			if t&1 != 0 {
				ln = int(r.compact())
			}
			c.data = r.bytes(ln)
			cs = append(cs, c)
		case t == 2:
			high := r.compact()
			r.compact()
			extra := r.compact()
			ln := r.compact()
			ranges := [][2]uint64{{high - ln, high}}
			for k := uint64(0); k < extra && r.err == nil; k++ {
				gap := r.compact()
				ln := r.compact()
				high = ranges[len(ranges)-1][0] - gap - 2
				ranges = append(ranges, [2]uint64{high - ln, high})
			}
			cs = append(cs, content{kind: "ack", ranges: ranges})
		case t == 0x16:
			n := r.compact()
			c := content{kind: "settings"}
			for k := uint64(0); k < n && r.err == nil; k++ {
				key := r.compact()
				vr := &reader{d: r.bytes(int(r.compact()))}
				c.kv = append(c.kv, [2]uint64{key, vr.compact()})
			}
			cs = append(cs, c)
		case t == 0x11:
			cs = append(cs, content{kind: "close", data: r.bytes(r.remaining())})
			return cls, first, second, seq, cs, r.err
		default:
			n, ok := controlCount[t]
			if !ok {
				return 0, "", "", 0, nil, werr("unsupported content type 0x%02x", t)
			}
			c := content{kind: "ctl", t: t}
			for k := 0; k < n; k++ {
				c.vals = append(c.vals, r.compact())
			}
			cs = append(cs, c)
		}
	}
	return cls, first, second, seq, cs, r.err
}

func encodeContents(cs []content) []byte {
	var out []byte
	for _, c := range cs {
		switch c.kind {
		case "ack":
			rg := c.ranges
			out = append(out, 2)
			out = append(out, compact(rg[0][1])...)
			out = append(out, compact(0)...)
			out = append(out, compact(uint64(len(rg)-1))...)
			out = append(out, compact(rg[0][1]-rg[0][0])...)
			for j := 1; j < len(rg); j++ {
				out = append(out, compact(rg[j-1][0]-rg[j][1]-2)...)
				out = append(out, compact(rg[j][1]-rg[j][0])...)
			}
		case "settings":
			out = append(out, 0x16)
			out = append(out, compact(uint64(len(c.kv)))...)
			for _, kv := range c.kv {
				out = append(out, compact(kv[0])...)
				out = append(out, compact(uint64(compactWidth(kv[1])))...)
				out = append(out, compact(kv[1])...)
			}
		case "ctl":
			out = append(out, c.t)
			for _, v := range c.vals {
				out = append(out, compact(v)...)
			}
		case "frag":
			out = append(out, c.t)
			out = append(out, compact(c.desc)...)
			if c.t&4 != 0 {
				out = append(out, compact(c.off)...)
			}
			if c.t&1 != 0 {
				out = append(out, compact(uint64(len(c.data)))...)
			}
			out = append(out, c.data...)
		case "pad":
			out = append(out, 0)
		}
	}
	return out
}

func encodeApp(family, op, qual byte, body []byte) []byte {
	b := []byte{family, op, qual, 0, 0}
	b = binary.BigEndian.AppendUint16(b, uint16(len(body)))
	b = append(b, 0, 0, 0, 0)
	return append(b, body...)
}

type app struct {
	fam, op, qual byte
	body          []byte
}

func parseApps(data []byte) ([]app, error) {
	r := &reader{d: data}
	var out []app
	for r.err == nil && r.remaining() > 0 {
		f, o, q := r.u8(), r.u8(), r.u8()
		r.u16()
		ln := r.u16()
		r.u32()
		out = append(out, app{f, o, q, r.bytes(ln)})
	}
	return out, r.err
}
