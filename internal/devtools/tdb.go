package devtools

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// TDB reads the RE Engine type database (v70) embedded in Reverse.exe. Offsets relative to the 'TDB\0' magic
// at file offset 0x6233aa0: types @0x300 (0x50 B), methods @0x50ab70 (16 B), fields @0xc33b50 (8 B),
// typeImpl @0xd11d80 (0x30 B), methodImpl @0xda5950 (12 B), fieldImpl @0xe37d20 (12 B), strings @0x10fa3a0.
type TDB struct {
	d                  []byte
	sp, ty, ti, fd, fi int
	byName             map[string][]int
	byHash             map[uint32][]int
	full               map[int]string
	runtime            []byte // data/game/tdb_methods_runtime.bin (method table with code addresses)
	methodsByType      map[int][]int
}

const (
	tdbOff = 0x6233aa0
	nTypes = 0x1021b
	nTI    = 0x313f
	nFI    = 0x13e69
	nMeth  = 0x728fe
)

// OpenTDB parses the type database in exe; runtimeBin (optional) adds method addresses.
func OpenTDB(exe, runtimeBin string) (*TDB, error) {
	d, err := os.ReadFile(exe)
	if err != nil {
		return nil, err
	}
	if len(d) < tdbOff+8 || string(d[tdbOff:tdbOff+4]) != "TDB\x00" || binary.LittleEndian.Uint32(d[tdbOff+4:]) != 0x46 {
		return nil, fmt.Errorf("no TDB v70 at %#x (different game build?)", tdbOff)
	}
	t := &TDB{d: d, sp: tdbOff + 0x10fa3a0, ty: tdbOff + 0x300, ti: tdbOff + 0xd11d80, fd: tdbOff + 0xc33b50,
		fi: tdbOff + 0xe37d20, byName: map[string][]int{}, byHash: map[uint32][]int{}, full: map[int]string{}}
	for i := 0; i < nTypes; i++ {
		n := t.Name(i)
		t.byName[n] = append(t.byName[n], i)
		t.byHash[t.Hash(i)] = append(t.byHash[t.Hash(i)], i)
	}
	if runtimeBin != "" {
		t.runtime, _ = os.ReadFile(runtimeBin)
	}
	return t, nil
}

func (t *TDB) str(o int) string {
	s := t.sp + o
	e := bytes.IndexByte(t.d[s:min(len(t.d), s+400)], 0)
	if e < 0 {
		e = 400
	}
	return string(t.d[s : s+e])
}

func (t *TDB) q(ty, i int) uint64 { return binary.LittleEndian.Uint64(t.d[t.ty+ty*0x50+i*8:]) }

// Hash is the type's wire hash.
func (t *TDB) Hash(ty int) uint32 { return binary.LittleEndian.Uint32(t.d[t.ty+ty*0x50+0x18:]) }

func (t *TDB) impl(ty int) int      { return int((t.q(ty, 1) >> 36) & 0x3ffff) }
func (t *TDB) parent(ty int) int    { return int((t.q(ty, 0) >> 18) & 0x3ffff) }
func (t *TDB) declaring(ty int) int { return int((t.q(ty, 0) >> 36) & 0x3ffff) }

func (t *TDB) short(ty int) (string, string) {
	i := t.impl(ty)
	if ty < 0 || ty >= nTypes || i >= nTI {
		return "", "?"
	}
	no := int(binary.LittleEndian.Uint32(t.d[t.ti+i*0x30:]))
	nso := int(binary.LittleEndian.Uint32(t.d[t.ti+i*0x30+4:]))
	return t.str(nso), t.str(no)
}

// Name is the full type name (nested types joined with '.').
func (t *TDB) Name(ty int) string { return t.name(ty, 0) }

func (t *TDB) name(ty, depth int) string {
	if depth == 0 {
		if n, ok := t.full[ty]; ok {
			return n
		}
	}
	ns, nm := t.short(ty)
	var r string
	if dt := t.declaring(ty); ns == "" && dt != 0 && dt != ty && depth < 8 {
		r = t.name(dt, depth+1) + "." + nm
	} else if ns != "" {
		r = ns + "." + nm
	} else {
		r = nm
	}
	if depth == 0 {
		t.full[ty] = r
	}
	return r
}

// Field is one field of a type.
type Field struct {
	Name, Type string
	Static     bool
}

// Fields lists a type's declared fields.
func (t *TDB) Fields(ty int) []Field {
	i := t.impl(ty)
	if i >= nTI {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(t.d[t.ti+i*0x30+20:]))
	f0 := int(t.q(ty, 5) >> 32)
	var out []Field
	for f := f0; f < f0+n; f++ {
		fq := binary.LittleEndian.Uint64(t.d[t.fd+f*8:])
		fi := int((fq >> 18) & 0x3ffff)
		if fi >= nFI {
			continue
		}
		flags := binary.LittleEndian.Uint32(t.d[t.fi+fi*12:])
		ftype := int(binary.LittleEndian.Uint32(t.d[t.fi+fi*12+4:]))
		name := int(binary.LittleEndian.Uint32(t.d[t.fi+fi*12+8:]))
		typ := fmt.Sprintf("%#x", ftype)
		if ftype&0x3ffff < nTypes {
			typ = t.Name(ftype & 0x3ffff)
		}
		out = append(out, Field{t.str(name), typ, flags&0x40000000 == 0})
	}
	return out
}

// Method is one method with its code address (0 without the runtime dump).
type Method struct {
	Index int
	Name  string
	Addr  uint64
}

// Methods lists a type's declared methods.
func (t *TDB) Methods(ty int) []Method {
	md, mi := tdbOff+0x50ab70, tdbOff+0xda5950
	if t.methodsByType == nil {
		t.methodsByType = map[int][]int{}
		for m := 0; m < nMeth; m++ {
			a := binary.LittleEndian.Uint64(t.d[md+m*16:])
			t.methodsByType[int(a&0x3ffff)] = append(t.methodsByType[int(a&0x3ffff)], m)
		}
	}
	var out []Method
	for _, m := range t.methodsByType[ty] {
		a := binary.LittleEndian.Uint64(t.d[md+m*16:])
		idx := int((a >> 18) & 0x3ffff)
		name := "?"
		if idx < 0xc2fc {
			name = t.str(int(binary.LittleEndian.Uint32(t.d[mi+idx*12+8:])))
		}
		var addr uint64
		if len(t.runtime) >= m*16+16 {
			addr = binary.LittleEndian.Uint64(t.runtime[m*16+8:])
		}
		out = append(out, Method{m, name, addr})
	}
	return out
}

// Find looks a type up by full name or 0xhash.
func (t *TDB) Find(key string) []int {
	if strings.HasPrefix(key, "0x") {
		v, err := strconv.ParseUint(key[2:], 16, 32)
		if err != nil {
			return nil
		}
		return t.byHash[uint32(v)]
	}
	return t.byName[key]
}

// Describe prints a type with its fields (and methods).
func (t *TDB) Describe(ty int, methods bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  (type %#x, hash 0x%08x, base %s)\n", t.Name(ty), ty, t.Hash(ty), t.Name(t.parent(ty)))
	for _, f := range t.Fields(ty) {
		st := ""
		if f.Static {
			st = "static "
		}
		fmt.Fprintf(&b, "    %s%s %s\n", st, f.Type, f.Name)
	}
	if methods {
		for _, m := range t.Methods(ty) {
			fmt.Fprintf(&b, "    method %s  %#x\n", m.Name, m.Addr)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
