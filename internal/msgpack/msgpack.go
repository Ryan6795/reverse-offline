// Package msgpack is the small msgpack subset the game uses (encoder shapes match the Python mp_encode).
package msgpack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// U32 / U16 force a fixed-width unsigned encoding (ce / cd), as the game writes ids and serials.
type U32 uint32
type U16 uint16

// Bin is a msgpack bin8 value.
type Bin []byte

// Encode appends v. Supported: int, int64, uint32 (as int), U32, U16, bool, Bin, []byte, string, []any.
func Encode(dst []byte, v any) []byte {
	switch x := v.(type) {
	case U32:
		return binary.BigEndian.AppendUint32(append(dst, 0xce), uint32(x))
	case U16:
		return binary.BigEndian.AppendUint16(append(dst, 0xcd), uint16(x))
	case bool:
		if x {
			return append(dst, 0xc3)
		}
		return append(dst, 0xc2)
	case int:
		return encInt(dst, int64(x))
	case int64:
		return encInt(dst, x)
	case uint32:
		return encInt(dst, int64(x))
	case Bin:
		return append(append(dst, 0xc4, byte(len(x))), x...)
	case []byte:
		return append(append(dst, 0xc4, byte(len(x))), x...)
	case string:
		return append(append(dst, 0xa0|byte(len(x))), x...)
	case []any:
		dst = append(dst, 0x90|byte(len(x)))
		for _, e := range x {
			dst = Encode(dst, e)
		}
		return dst
	}
	panic(fmt.Sprintf("msgpack: unsupported %T", v))
}

func encInt(dst []byte, v int64) []byte {
	switch {
	case v >= 0 && v < 0x80:
		return append(dst, byte(v))
	case v >= 0 && v < 0x100:
		return append(dst, 0xcc, byte(v))
	case v >= 0 && v < 0x10000:
		return binary.BigEndian.AppendUint16(append(dst, 0xcd), uint16(v))
	case v >= -32 && v < 0:
		return append(dst, byte(v))
	}
	return binary.BigEndian.AppendUint32(append(dst, 0xce), uint32(v))
}

// Marshal encodes one value.
func Marshal(v any) []byte { return Encode(nil, v) }

var ErrShort = errors.New("msgpack: short buffer")

// Skip returns the index after the value starting at i.
func Skip(b []byte, i int) (int, error) {
	_, j, err := Decode(b, i)
	return j, err
}

// Decode reads one value at i: ints -> int64, uint64 values > MaxInt64 -> uint64, str -> string,
// bin -> Bin, arrays -> []any, maps -> map[string]any, nil, bool, float32/64.
func Decode(b []byte, i int) (any, int, error) {
	if i >= len(b) {
		return nil, i, ErrShort
	}
	t := b[i]
	i++
	need := func(n int) error {
		if i+n > len(b) {
			return ErrShort
		}
		return nil
	}
	be := func(w int) uint64 {
		var v uint64
		for k := 0; k < w; k++ {
			v = v<<8 | uint64(b[i+k])
		}
		return v
	}
	switch {
	case t <= 0x7f:
		return int64(t), i, nil
	case t >= 0xe0:
		return int64(int8(t)), i, nil
	case t >= 0x80 && t <= 0x8f:
		return decMap(b, i, int(t&15))
	case t >= 0x90 && t <= 0x9f:
		return decArr(b, i, int(t&15))
	case t >= 0xa0 && t <= 0xbf:
		n := int(t & 31)
		if err := need(n); err != nil {
			return nil, i, err
		}
		return string(b[i : i+n]), i + n, nil
	}
	switch t {
	case 0xc0:
		return nil, i, nil
	case 0xc2, 0xc3:
		return t == 0xc3, i, nil
	case 0xc4, 0xc5, 0xc6, 0xd9, 0xda, 0xdb:
		w := map[byte]int{0xc4: 1, 0xc5: 2, 0xc6: 4, 0xd9: 1, 0xda: 2, 0xdb: 4}[t]
		if err := need(w); err != nil {
			return nil, i, err
		}
		n := int(be(w))
		i += w
		if err := need(n); err != nil {
			return nil, i, err
		}
		if t >= 0xd9 {
			return string(b[i : i+n]), i + n, nil
		}
		return Bin(b[i : i+n]), i + n, nil
	case 0xcc, 0xcd, 0xce, 0xcf:
		w := 1 << (t - 0xcc)
		if err := need(w); err != nil {
			return nil, i, err
		}
		v := be(w)
		if v > math.MaxInt64 {
			return v, i + w, nil
		}
		return int64(v), i + w, nil
	case 0xd0, 0xd1, 0xd2, 0xd3:
		w := 1 << (t - 0xd0)
		if err := need(w); err != nil {
			return nil, i, err
		}
		v := be(w)
		shift := uint(64 - 8*w)
		return int64(v<<shift) >> shift, i + w, nil
	case 0xca:
		if err := need(4); err != nil {
			return nil, i, err
		}
		return math.Float32frombits(uint32(be(4))), i + 4, nil
	case 0xcb:
		if err := need(8); err != nil {
			return nil, i, err
		}
		return math.Float64frombits(be(8)), i + 8, nil
	case 0xdc, 0xdd, 0xde, 0xdf:
		w := 2
		if t == 0xdd || t == 0xdf {
			w = 4
		}
		if err := need(w); err != nil {
			return nil, i, err
		}
		n := int(be(w))
		if t <= 0xdd {
			return decArr(b, i+w, n)
		}
		return decMap(b, i+w, n)
	}
	return nil, i, fmt.Errorf("msgpack: type %#x", t)
}

func decArr(b []byte, i, n int) (any, int, error) {
	r := make([]any, 0, n)
	for k := 0; k < n; k++ {
		v, j, err := Decode(b, i)
		if err != nil {
			return nil, j, err
		}
		r = append(r, v)
		i = j
	}
	return r, i, nil
}

func decMap(b []byte, i, n int) (any, int, error) {
	r := make(map[string]any, n)
	for k := 0; k < n; k++ {
		kv, j, err := Decode(b, i)
		if err != nil {
			return nil, j, err
		}
		v, j2, err := Decode(b, j)
		if err != nil {
			return nil, j2, err
		}
		r[fmt.Sprint(kv)] = v
		i = j2
	}
	return r, i, nil
}
