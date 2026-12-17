// Package devtools holds the offline developer tools (reverse-offline tools ...): the game archive reader,
// collision path finder, navigation grid builder and type database reader. Players never need them; their
// outputs live in data/.
package devtools

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// GameDir is the default install folder of Resident Evil Re:Verse.
func GameDir() string {
	if runtime.GOOS == "windows" {
		return `C:\Program Files (x86)\Steam\steamapps\common\Resident Evil ReVerse`
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "Steam", "steamapps", "common", "Resident Evil ReVerse")
}

// Entry is one KPKA table-of-contents entry.
type Entry struct {
	HashLower, HashUpper uint32
	Offset, CSize, Size  uint64
	Attr, Checksum       uint64
}

// Pak reads re_chunk_000.pak (KPKA v4, plain TOC; attributes&0xf: 0 stored, 1 raw deflate, 2 zstd).
type Pak struct {
	f       *os.File
	Entries []Entry
	zd      *zstd.Decoder
}

// OpenPak opens the archive.
func OpenPak(path string) (*Pak, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	var hdr [16]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, err
	}
	if string(hdr[:4]) != "KPKA" || hdr[4] != 4 || binary.LittleEndian.Uint16(hdr[6:]) != 0 {
		return nil, fmt.Errorf("not a plain KPKA v4 archive")
	}
	n := int(binary.LittleEndian.Uint32(hdr[8:]))
	raw := make([]byte, n*48)
	if _, err := io.ReadFull(f, raw); err != nil {
		return nil, err
	}
	p := &Pak{f: f}
	for i := 0; i < n; i++ {
		b := raw[i*48:]
		p.Entries = append(p.Entries, Entry{binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:]),
			binary.LittleEndian.Uint64(b[8:]), binary.LittleEndian.Uint64(b[16:]), binary.LittleEndian.Uint64(b[24:]),
			binary.LittleEndian.Uint64(b[32:]), binary.LittleEndian.Uint64(b[40:])})
	}
	p.zd, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	return p, nil
}

// Close closes the archive.
func (p *Pak) Close() { p.f.Close(); p.zd.Close() }

// Read returns an entry's contents (the first limit bytes if limit > 0).
func (p *Pak) Read(e Entry, limit int) ([]byte, error) {
	data := make([]byte, e.CSize)
	if _, err := p.f.ReadAt(data, int64(e.Offset)); err != nil {
		return nil, err
	}
	var r io.Reader
	switch e.Attr & 0xf {
	case 0:
		if limit > 0 && limit < len(data) {
			return data[:limit], nil
		}
		return data, nil
	case 1:
		r = flate.NewReader(bytes.NewReader(data))
	case 2:
		if err := p.zd.Reset(bytes.NewReader(data)); err != nil {
			return nil, err
		}
		r = p.zd
	default:
		return nil, fmt.Errorf("compression %d", e.Attr&0xf)
	}
	if limit > 0 {
		out := make([]byte, limit)
		n, err := io.ReadFull(r, out)
		if err != nil && n == 0 {
			return nil, err
		}
		return out[:n], nil
	}
	return io.ReadAll(r)
}

// Magics groups all entries by their first 4 bytes.
func (p *Pak) Magics(w io.Writer) {
	counts := map[string]int{}
	ex := map[string]Entry{}
	head := map[string][]byte{}
	for _, e := range p.Entries {
		h, err := p.Read(e, 16)
		key := "ERR"
		if err == nil && len(h) >= 4 {
			key = string(h[:4])
		}
		counts[key]++
		if _, ok := ex[key]; !ok {
			ex[key], head[key] = e, h
		}
	}
	type kv struct {
		k string
		n int
	}
	var list []kv
	for k, n := range counts {
		list = append(list, kv{k, n})
	}
	for i := range list {
		for j := i + 1; j < len(list); j++ {
			if list[j].n > list[i].n {
				list[i], list[j] = list[j], list[i]
			}
		}
	}
	for _, x := range list {
		fmt.Fprintf(w, "%6d  %-14q %x  size=%d\n", x.n, x.k, head[x.k], ex[x.k].Size)
	}
}

// Dump extracts every entry whose content starts with magic (a prefix of the first 4 bytes) to dir as <hash_lower>_<hash_upper>.<ext>.
func (p *Pak) Dump(magic, dir, ext string) (int, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	n := 0
	for _, e := range p.Entries {
		h, err := p.Read(e, 4)
		if err != nil || !strings.HasPrefix(string(h), magic) { // a prefix, so "USR" matches "USR\x00"
			continue
		}
		data, err := p.Read(e, 0)
		if err != nil {
			return n, err
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%08x_%08x.%s", e.HashLower, e.HashUpper, ext)), data, 0o644); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
