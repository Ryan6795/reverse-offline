package devtools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"reverse-offline/internal/netid"
)

// MCOLVersion is the resource version suffix of .mcol files in this build.
const MCOLVersion = 10019

// utf16Runs returns the printable-ASCII UTF-16LE runs of at least min characters (like the regex
// (?:[\x20-\x7e]\x00){4,260}, scanning non-overlapping from the left).
func utf16Runs(b []byte, minLen, maxLen int) []string {
	var out []string
	for i := 0; i+1 < len(b); {
		j := i
		for j+1 < len(b) && b[j] >= 0x20 && b[j] <= 0x7e && b[j+1] == 0 && (j-i)/2 < maxLen {
			j += 2
		}
		if n := (j - i) / 2; n >= minLen {
			u := make([]uint16, n)
			for k := 0; k < n; k++ {
				u[k] = uint16(b[i+2*k])
			}
			out = append(out, string(utf16.Decode(u)))
			i = j
		} else {
			i++
		}
	}
	return out
}

// MCOLPaths maps every .mcol path named in the game's scene files to its extracted file in mcolDir.
func MCOLPaths(p *Pak, mcolDir string) (map[string]*string, error) {
	have := map[uint32]string{}
	files, _ := filepath.Glob(filepath.Join(mcolDir, "*.mcol"))
	for _, f := range files {
		b := filepath.Base(f)
		if v, err := strconv.ParseUint(b[:8], 16, 32); err == nil {
			have[uint32(v)] = b
		}
	}
	paths := map[string]bool{}
	for _, e := range p.Entries {
		h, err := p.Read(e, 4)
		if err != nil || string(h) != "SCN\x00" {
			continue
		}
		data, err := p.Read(e, 0)
		if err != nil {
			continue
		}
		for _, s := range utf16Runs(data, 4, 260) {
			if strings.HasSuffix(strings.ToLower(s), ".mcol") {
				paths[s] = true
			}
		}
	}
	out := map[string]*string{}
	for path := range paths {
		key := strings.ToLower(fmt.Sprintf("natives/stm/%s.%d", path, MCOLVersion))
		if f, ok := have[netid.MM3(netid.UTF16LE(key), 0xffffffff)]; ok {
			ff := f
			out[path] = &ff
		} else {
			out[path] = nil
		}
	}
	return out, nil
}

// WriteMCOLPaths writes the table as JSON (sorted keys).
func WriteMCOLPaths(table map[string]*string, path string) error {
	keys := make([]string, 0, len(table))
	for k := range table {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b, err := json.MarshalIndent(table, "", "")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
