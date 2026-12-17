// Package peerhash is the game's 63-bit peer-id hash (Reverse.exe 0x142157750): a reflected CRC-64 with the
// ECMA-182 polynomial over 63 bits, init all-ones, final xor 0x1976005101270630, masked to 63 bits.
// Input: the 37-byte zero-padded account id.
package peerhash

const poly = 0x42F0E1EBA9EA3693

var table [256]uint64

func init() {
	const mask = (uint64(1) << 63) - 1
	for i := 0; i < 256; i++ {
		var v uint64
		for bit := 7; bit >= 0; bit-- {
			if (i>>(7-bit))&1 != 0 {
				v ^= 1 << 62
			}
			if v&(1<<62) != 0 {
				v = ((v << 1) ^ poly) & mask
			} else {
				v = (v << 1) & mask
			}
		}
		var r uint64
		for k := 0; k < 63; k++ {
			if (v>>k)&1 != 0 {
				r |= 1 << (62 - k)
			}
		}
		table[i] = r
	}
}

// Hash returns the peer hash of data.
func Hash(data []byte) uint64 {
	crc := ^uint64(0)
	for _, b := range data {
		crc = table[byte(crc)^b] ^ (crc >> 8)
	}
	return (crc ^ 0x1976005101270630) & 0x7FFFFFFFFFFFFFFF
}

// Account hashes an account id zero-padded to 37 bytes.
func Account(id string) uint64 {
	b := make([]byte, 37)
	copy(b, id)
	return Hash(b)
}
