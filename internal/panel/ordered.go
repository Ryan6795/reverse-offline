package panel

import (
	"bytes"
	"encoding/json"
)

// orderedMerge writes cfg as JSON keeping the key order of the template (tb) for keys it has; new keys follow.
// Rule tables (rpc_replies, index_replies) are tried in file order, so their order must survive.
func orderedMerge(tb []byte, cfg map[string]any) []byte {
	var buf bytes.Buffer
	order := topKeys(tb)
	seen := map[string]bool{}
	buf.WriteString("{\n")
	first := true
	write := func(k string, raw []byte) {
		if !first {
			buf.WriteString(",\n")
		}
		first = false
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteString(": ")
		buf.Write(raw)
	}
	var tmpl map[string]json.RawMessage
	json.Unmarshal(tb, &tmpl)
	for _, k := range order {
		v, ok := cfg[k]
		if !ok {
			continue
		}
		seen[k] = true
		if k == "usercmd_synth" || k == "bot_characters" || k == "_panel" {
			raw, _ := json.Marshal(v)
			write(k, raw)
		} else {
			write(k, tmpl[k]) // untouched: keep its inner key order
		}
	}
	for k, v := range cfg {
		if !seen[k] {
			raw, _ := json.Marshal(v)
			write(k, raw)
		}
	}
	buf.WriteString("\n}\n")
	return buf.Bytes()
}

func topKeys(b []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(b))
	var keys []string
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return keys
		}
		ks, _ := k.(string)
		keys = append(keys, ks)
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}
