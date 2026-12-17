// Package wire implements the game's peer wire format: the LZ/rANS codec (Reverse.exe 0x142257520),
// 04 02 data packets, the channel 0x20 header and the reliable message stream.
package wire

import (
	"errors"
	"fmt"
)

// State is a codec history: a 4 KiB window and a 64-byte dictionary, write position starting at 4.
// Channel-level compression uses a fresh State per packet; message-level (flag 0x10) keeps one per direction.
type State struct {
	pos int
	win [0x1000]byte
	h64 [64]byte
}

// NewState returns a fresh codec state.
func NewState() *State { return &State{pos: 4} }

// Clone copies the state (unreliable messages decode against a copy).
func (s *State) Clone() *State { c := *s; return &c }

func (s *State) put(b byte) {
	s.h64[s.pos&0x3f] = b
	s.win[s.pos&0xfff] = b
	s.pos++
}

// Decode decompresses one buffer, advancing st. First byte 0 = entropy-coded (rANS) mode, else plain LZ:
// 01-3f literal run n | 40-7f literal run ((t-0x40)<<8)+next | 80-bf 4 bytes from the 64-byte dictionary
// at t-0x80 | c0-ff + b: copy ((t>>4)&3)*2+4 bytes from the window at ((t&15)<<8)+b.
func Decode(data []byte, st *State) ([]byte, error) {
	if st == nil {
		st = NewState()
	}
	if len(data) == 0 {
		return nil, errors.New("wire: empty")
	}
	if data[0] == 0 {
		return decodeRANS(data, st)
	}
	var out []byte
	i := 0
	for i < len(data) {
		t := data[i]
		i++
		switch {
		case t == 0:
			return nil, fmt.Errorf("wire: token 0 at %d", i-1)
		case t >= 0xc0:
			if i >= len(data) {
				return nil, errors.New("wire: truncated ref")
			}
			b := data[i]
			i++
			n := int((t>>4)&3)*2 + 4
			off := (int(t&15)<<8 + int(b)) & 0xfff
			var chunk [10]byte
			for k := 0; k < n; k++ {
				chunk[k] = st.win[(off+k)&0xfff]
			}
			for k := 0; k < n; k++ {
				out = append(out, chunk[k])
				st.put(chunk[k])
			}
		case t >= 0x80:
			k := int(t - 0x80)
			var chunk [4]byte
			for j := 0; j < 4; j++ {
				chunk[j] = st.h64[(k+j)&0x3f]
			}
			for _, c := range chunk {
				out = append(out, c)
				st.put(c)
			}
		default:
			n := int(t)
			if t >= 0x40 {
				if i >= len(data) {
					return nil, errors.New("wire: truncated literal length")
				}
				n = int(t-0x40)<<8 + int(data[i])
				i++
			}
			if i+n > len(data) {
				return nil, fmt.Errorf("wire: literal overrun need %d have %d", n, len(data)-i)
			}
			for _, c := range data[i : i+n] {
				out = append(out, c)
				st.put(c)
			}
			i += n
		}
	}
	return out, nil
}

// ransTable builds the frequency table from the Elias-gamma run list (Reverse.exe 0x142258720).
func ransTable(tb []byte) (freq, cum [256]int) {
	nbits := len(tb) * 8
	bit := func(k int) int { return int(tb[k>>3]>>(7-uint(k&7))) & 1 }
	var vals []int
	pos := 0
	for pos < nbits {
		z := 1
		for pos < nbits && bit(pos) == 0 {
			pos++
			z++
		}
		if pos >= nbits {
			break
		}
		v := 0
		for k := 0; k < z; k++ {
			b := 0
			if pos+k < nbits {
				b = bit(pos + k)
			}
			v = v<<1 | b
		}
		pos += z
		if v == 0 {
			break
		}
		vals = append(vals, v&0xff)
	}
	n := len(vals)
	q, rem := 0x700/(n+1), 0x700%(n+1)
	take := 0
	if rem != 0 {
		take = 1
	}
	pool := rem - take
	freq[0] = 1 + take
	left := 0x800 - freq[0]
	cur := 0
	for _, v := range vals {
		a, b := q/v, q%v
		freq[cur] += a
		pool += b
		left -= a
		for d := 1; d < v; d++ {
			t := 0
			if pool != 0 {
				t = 1
			}
			pool -= t
			f := a + 1 + t
			left -= f
			freq[cur+d] = f
		}
		cur = cur - 1 + v
	}
	a := q / (256 - cur)
	freq[cur] += a
	left -= a
	cur++
	for j := cur; j < 256; j++ {
		t := 0
		if pool != 0 {
			t = 1
		}
		pool -= t
		f := a + 1 + t
		left -= f
		freq[j] = f
	}
	freq[0] += left
	c := 0
	for k := 0; k < 256; k++ {
		cum[k] = c
		c += freq[k]
	}
	return
}

func decodeRANS(data []byte, st *State) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("wire: rans: %v", r)
		}
	}()
	L := int(data[len(data)-1])
	tend := len(data) - 1 - L
	if tend < 4 {
		return nil, errors.New("wire: rans: short")
	}
	freq, cum := ransTable(data[tend : len(data)-1])
	slot := make([]byte, 0, 0x800)
	for sym := 0; sym < 256; sym++ {
		for k := 0; k < freq[sym]; k++ {
			slot = append(slot, byte(sym))
		}
	}
	if len(slot) != 0x800 {
		return nil, fmt.Errorf("wire: rans: bad table total %d", len(slot))
	}
	x := int(data[tend-1])<<16 | int(data[tend-2])<<8 | int(data[tend-3])
	r := tend - 3
	const lo = 1
	get := func() byte {
		c := x & 0x7ff
		s := slot[c]
		x = freq[s]*(x>>11) - cum[s] + c
		for r > 0 && x < 0x4000 {
			r--
			x = x<<8 | int(data[r])
		}
		return s
	}
	emit := func(c byte) { out = append(out, c); st.put(c) }
	for !(r == lo && x <= 0x4000) {
		if r < lo {
			return nil, errors.New("wire: rans overrun")
		}
		t := get()
		switch {
		case t == 0:
			return nil, errors.New("wire: rans token 0")
		case t >= 0xc0:
			b := get()
			n := int((t>>4)&3)*2 + 4
			off := (int(t&0xf)<<8 + int(b)) & 0xfff
			var chunk [10]byte
			for k := 0; k < n; k++ {
				chunk[k] = st.win[(off+k)&0xfff]
			}
			for k := 0; k < n; k++ {
				emit(chunk[k])
			}
		case t >= 0x80:
			k := int(t - 0x80)
			var chunk [4]byte
			for j := 0; j < 4; j++ {
				chunk[j] = st.h64[(k+j)&0x3f]
			}
			for _, c := range chunk {
				emit(c)
			}
		default:
			n := int(t)
			if t >= 0x40 {
				n = int(t-0x40)<<8 + int(get())
			}
			for k := 0; k < n; k++ {
				emit(get())
			}
		}
	}
	return out, nil
}

// LZLiteral encodes plain as literal runs only (valid for any codec state).
func LZLiteral(plain []byte) []byte {
	var out []byte
	for k := 0; k < len(plain); k += 0x3fff {
		end := k + 0x3fff
		if end > len(plain) {
			end = len(plain)
		}
		part := plain[k:end]
		if len(part) >= 0x40 {
			out = append(out, byte(0x40+(len(part)>>8)), byte(len(part)))
		} else {
			out = append(out, byte(len(part)))
		}
		out = append(out, part...)
	}
	return out
}
