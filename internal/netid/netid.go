// Package netid computes RE Engine network object ids used by Re:Verse:
// id = MurmurHash3_x86_32(UTF-16LE(prefix + name), seed 0xffffffff).
// Prefixes: RPC (rpc targets), RGO (game objects), RPF (RemotePrefab slots), RPA RPB RPQ RBF MPNP.
package netid

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"sync"
	"unicode/utf16"
)

// MM3 is MurmurHash3_x86_32.
func MM3(data []byte, seed uint32) uint32 {
	const c1, c2 = 0xcc9e2d51, 0x1b873593
	h := seed
	n := len(data) / 4
	for i := 0; i < n; i++ {
		k := binary.LittleEndian.Uint32(data[i*4:])
		k *= c1
		k = bits.RotateLeft32(k, 15)
		k *= c2
		h ^= k
		h = bits.RotateLeft32(h, 13)
		h = h*5 + 0xe6546b64
	}
	t := data[n*4:]
	var k uint32
	switch len(t) {
	case 3:
		k ^= uint32(t[2]) << 16
		fallthrough
	case 2:
		k ^= uint32(t[1]) << 8
		fallthrough
	case 1:
		k ^= uint32(t[0])
		k *= c1
		k = bits.RotateLeft32(k, 15)
		k *= c2
		h ^= k
	}
	h ^= uint32(len(data))
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	return h ^ (h >> 16)
}

// UTF16LE encodes s as UTF-16 little endian.
func UTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return b
}

// ID is the network object id of prefix+name.
func ID(prefix, name string) uint32 {
	return MM3(UTF16LE(prefix+name), 0xffffffff)
}

// Char describes a player body object 'obj_RemoteSlot_<slot><life>_<n>'.
type Char struct {
	Slot, Life, N int
	Name          string
}

var (
	tableOnce sync.Once
	table     map[uint32]Char
)

// BuildTable precomputes the body-name table (slot 00-05, life 00-23, n 0-399); call at startup.
func BuildTable() {
	tableOnce.Do(func() {
		table = make(map[uint32]Char, 6*24*400)
		for s := 0; s < 6; s++ {
			for v := 0; v < 24; v++ {
				for n := 0; n < 400; n++ {
					name := fmt.Sprintf("obj_RemoteSlot_%02d%02d_%d", s, v, n)
					table[ID("RGO", name)] = Char{s, v, n, name}
				}
			}
		}
	})
}

// CharOf resolves an RGO id to a player body, if it is one.
func CharOf(rgo uint32) (Char, bool) {
	BuildTable()
	c, ok := table[rgo]
	return c, ok
}

// PuppetID is the RGO id of the slot's player puppet 'RemoteSlot_0<slot>'.
func PuppetID(slot int) uint32 {
	return ID("RGO", fmt.Sprintf("RemoteSlot_%02d", slot))
}
