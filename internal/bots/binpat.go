package bots

import "bytes"

// binPat is a byte-exact pattern: literal byte runs with 4-byte wildcard captures between them.
// (Go's regexp works on UTF-8 runes, so `.{4}` over binary data can span more or fewer than 4 bytes.)
type binPat [][]byte // nil entry = capture 4 bytes

var capture4 []byte = nil

// findAll returns non-overlapping matches like regexp.FindAllSubmatch: [0] whole match, then the captures.
func (p binPat) findAll(data []byte) [][][]byte {
	var out [][][]byte
	first := p[0]
	for i := 0; i < len(data); {
		j := i
		if first != nil {
			k := bytes.Index(data[i:], first)
			if k < 0 {
				break
			}
			j = i + k
		}
		if m, end := p.matchAt(data, j); m != nil {
			out = append(out, m)
			i = end
		} else {
			i = j + 1
		}
	}
	return out
}

func (p binPat) matchAt(data []byte, at int) ([][]byte, int) {
	m := [][]byte{nil}
	pos := at
	for _, part := range p {
		if part == nil {
			if pos+4 > len(data) {
				return nil, 0
			}
			m = append(m, data[pos:pos+4])
			pos += 4
		} else {
			if !bytes.HasPrefix(data[pos:], part) {
				return nil, 0
			}
			pos += len(part)
		}
	}
	m[0] = data[at:pos]
	return m, pos
}
