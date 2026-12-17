// Package bots answers peer traffic addressed to the fake players (bot-1..bot-N): the peer handshake, the
// index stream (slot assignment), and either host mode (the real game hosts, bots join and play; hostbot.go)
// or bot-hosts mode (a recorded host session is replayed to the joining game; replay.go).
package bots

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reverse-offline/internal/paths"
	"strings"
	"sync"
	"sync/atomic"

	"reverse-offline/internal/logx"
	"reverse-offline/internal/nav"
	"reverse-offline/internal/netid"
	"reverse-offline/internal/peerhash"
	"reverse-offline/internal/signaling"
	"reverse-offline/internal/wire"
)

const peerProto = 0x60 // protocol byte the game's ctl2 handler requires

// Handler implements signaling.BotHandler.
type Handler struct {
	Root      string
	Nick      func(account string) string
	Nav       *nav.Nav
	Positions func() *Positions

	timerGen   atomic.Int64 // counts round starts, so a delayed match-length message never hits a later round
	mu         sync.Mutex
	states     map[[2]uint32]*botState
	slots      map[[2]uint32]int
	assigned   map[string]int
	hostChar   int
	gameTokens map[[2]uint32]uint32
	indexSeq   map[[2]uint32]int
	replays    map[[2]uint32]*Replay
	lowestBot  map[uint32]int
	scriptMT   int64
	script     map[string]any
	keyOrder   map[string][]string // file order of the keys of top-level objects (rule tables)
}

// NewHandler creates the bot handler.
func NewHandler(root string, nick func(string) string, positions func() *Positions) *Handler {
	return &Handler{Root: root, Nick: nick, Positions: positions, states: map[[2]uint32]*botState{},
		slots: map[[2]uint32]int{}, assigned: map[string]int{}, gameTokens: map[[2]uint32]uint32{},
		indexSeq: map[[2]uint32]int{}, replays: map[[2]uint32]*Replay{}, lowestBot: map[uint32]int{}}
}

func (h *Handler) log(who, f string, a ...any) { logx.Log(who, f, a...) }

// Warm builds lookup tables and loads the navigation grids before any match.
func (h *Handler) Warm() {
	netid.BuildTable()
	h.log("signaling", "character name table ready")
	h.Nav = nav.Load(paths.Root(h.Root).Nav())
	var names []string
	for _, m := range h.Nav.Maps {
		names = append(names, m.Name)
	}
	h.log("signaling", "nav grids ready: %s", strings.Join(names, ", "))
}

// Script returns bot_script.json (re-read when it changes).
func (h *Handler) Script() map[string]any {
	p := paths.Root(h.Root).BotScript()
	st, err := os.Stat(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		return map[string]any{}
	}
	if st.ModTime().UnixNano() != h.scriptMT || h.script == nil {
		var m map[string]any
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &m) == nil {
			h.script, h.scriptMT = m, st.ModTime().UnixNano()
			h.keyOrder = keyOrders(b)
		}
	}
	if h.script == nil {
		return map[string]any{}
	}
	return h.script
}

// Ctx is one envelope from a player to a bot, with helpers.
type Ctx struct {
	*signaling.BotContext
	Game uint32 // the game's stream token (from its ctl2)
}

// Wrap makes a peer envelope from the bot to the player.
func (c *Ctx) Wrap(body []byte) []byte { return signaling.MakeBlock(c.BotNonce, c.PlayerNonce, body) }

func accountHash(a string) []byte {
	return binary.BigEndian.AppendUint64(nil, peerhash.Account(a))
}

// Replies implements signaling.BotHandler.
func (h *Handler) Replies(bc *signaling.BotContext) ([][]byte, string) {
	body := signaling.BlockBody(bc.Block)
	if body == nil {
		return nil, "undecodable"
	}
	key := [2]uint32{bc.PlayerNonce, bc.BotNonce}
	c := &Ctx{BotContext: bc}
	ph, bh := accountHash(bc.PlayerAccount), accountHash(bc.BotAccount)
	h.mu.Lock()
	gt, haveGT := h.gameTokens[key]
	h.mu.Unlock()
	c.Game = gt
	swaps := [][2][]byte{{bh, ph}}
	if haveGT && gt != bc.BotNonce {
		swaps = append(swaps, [2][]byte{be32(gt), be32(bc.BotNonce)})
	} else if !haveGT {
		swaps = append(swaps, [2][]byte{be32(bc.PlayerNonce), be32(bc.BotNonce)})
	}
	switch {
	case bytes.HasPrefix(body, []byte{1, 2, 1}):
		note := "hash ok"
		if len(body) < 11 || !bytes.Equal(body[3:11], bh) {
			note = "unexpected hash"
		}
		return [][]byte{c.Wrap(append([]byte{1, 2, 1}, ph...)),
				c.Wrap(append([]byte{1, 2, 2, peerProto}, be32(bc.BotNonce)...))},
			fmt.Sprintf("ctl1 %x (%s) -> bot ctl1+ctl2", body, note)
	case bytes.HasPrefix(body, []byte{1, 2, 2}):
		if len(body) >= 8 {
			h.mu.Lock()
			h.gameTokens[key] = binary.BigEndian.Uint32(body[4:8])
			h.mu.Unlock()
		}
		return nil, fmt.Sprintf("ctl2 %x (game accepted the bot)", body)
	case bytes.HasPrefix(body, []byte{1, 2, 3}) && len(body) >= 4:
		m, _ := signaling.MirrorBlock(bc.Block, bc.PlayerNonce, bc.BotNonce, swaps)
		return [][]byte{c.Wrap(append([]byte{1, 2, 4}, body[3])), m}, fmt.Sprintf("ctl3 %x -> ctl4 + mirrored ctl3", body)
	case bytes.HasPrefix(body, []byte{1, 2, 4}):
		return nil, fmt.Sprintf("ctl4 %x (pong)", body)
	}
	script := h.Script()
	if bytes.HasPrefix(body, []byte{3, 1}) && len(body) > 12 && truthy(script["reply_op1_with_op2"]) && haveGT {
		return h.indexStream(c, body, script)
	}
	if rp, ok := script["replay"].(string); ok && rp != "" && bytes.HasPrefix(body, []byte{4, 2}) && haveGT {
		return h.replayMode(c, body, rp)
	}
	if truthy(script["ack_only_data"]) && bytes.HasPrefix(body, []byte{4, 2}) && haveGT {
		if !wire.IsHeartbeat(body) {
			h.mu.Lock()
			low, ok := h.lowestBot[bc.PlayerNonce]
			if !ok || bc.BotNumber < low {
				h.lowestBot[bc.PlayerNonce] = bc.BotNumber
				low = bc.BotNumber
			}
			h.mu.Unlock()
			if bc.BotNumber == low {
				h.log("signaling", "HOST data to bot %d (%d bytes): %x", bc.BotNumber, len(body), body)
			}
		}
		return h.hostMode(c, body, script)
	}
	m, kind := signaling.MirrorBlock(bc.Block, bc.PlayerNonce, bc.BotNonce, swaps)
	out := [][]byte{m}
	desc := kind + " (mirrored)"
	if bytes.HasPrefix(body, []byte{2, 1}) && len(body) == 12 && body[10] == 0 && body[11] == 1 && haveGT {
		subs := strings.NewReplacer("{bt}", fmt.Sprintf("%08x", bc.BotNonce), "{gt}", fmt.Sprintf("%08x", gt), " ", "")
		after, _ := script["after_ready"].([]any)
		for _, x := range after {
			s, _ := x.(string)
			raw, err := hex.DecodeString(subs.Replace(s))
			if err != nil {
				continue
			}
			if bytes.HasPrefix(raw, []byte{3, 1}) && len(raw) > 12 {
				for i := 12; i+4 <= len(raw); {
					sq := int(binary.BigEndian.Uint16(raw[i:]))
					ln := int(binary.BigEndian.Uint16(raw[i+2:]))
					h.mu.Lock()
					h.indexSeq[[2]uint32{bc.PlayerNonce, bc.BotNonce}] = max(h.indexSeq[[2]uint32{bc.PlayerNonce, bc.BotNonce}], sq)
					h.mu.Unlock()
					i += 4 + ln
				}
			}
			out = append(out, c.Wrap(raw))
		}
		if len(after) > 0 {
			name, _ := script["name"].(string)
			desc += " + script " + name
		}
	}
	return out, desc
}

func truthy(v any) bool { b, _ := v.(bool); return b }

// keyOrders returns, for each top-level object field, its keys in file order (rules are tried in that order).
func keyOrders(b []byte) map[string][]string {
	out := map[string][]string{}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return out
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return out
		}
		name, _ := kt.(string)
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return out
		}
		inner := json.NewDecoder(bytes.NewReader(raw))
		if t, err := inner.Token(); err != nil || t != json.Delim('{') {
			continue
		}
		for inner.More() {
			k, err := inner.Token()
			if err != nil {
				break
			}
			ks, _ := k.(string)
			out[name] = append(out[name], ks)
			var skip json.RawMessage
			if inner.Decode(&skip) != nil {
				break
			}
		}
	}
	return out
}

// ordered returns the keys of script[field] in file order.
func (h *Handler) ordered(field string, m map[string]any) []string {
	h.mu.Lock()
	keys := h.keyOrder[field]
	h.mu.Unlock()
	if len(keys) != len(m) {
		keys = keys[:0:0]
		for k := range m {
			keys = append(keys, k)
		}
	}
	return keys
}

func (h *Handler) indexStream(c *Ctx, body []byte, script map[string]any) ([][]byte, string) {
	key := [2]uint32{c.PlayerNonce, c.BotNonce}
	type rec struct {
		seq  int
		data []byte
	}
	var recs []rec
	for i := 12; i+4 <= len(body); {
		sq := int(binary.BigEndian.Uint16(body[i:]))
		ln := int(binary.BigEndian.Uint16(body[i+2:]))
		if i+4+ln > len(body) {
			break
		}
		recs = append(recs, rec{sq, body[i+4 : i+4+ln]})
		i += 4 + ln
	}
	for _, r := range recs { // host game assigns the bot's slot: index op2 01 02 <slot>
		if len(r.data) >= 3 && r.data[0] == 1 && r.data[1] == 2 {
			h.mu.Lock()
			if old, ok := h.slots[key]; !ok || old != int(r.data[2]) {
				h.slots[key] = int(r.data[2])
				h.mu.Unlock()
				h.log("signaling", "game assigned bot %d slot %d", c.BotNumber, r.data[2])
			} else {
				h.mu.Unlock()
			}
		}
	}
	if len(recs) == 0 {
		return nil, fmt.Sprintf("index-stream %x", body)
	}
	last := 0
	for _, r := range recs {
		last = max(last, r.seq)
	}
	subs := strings.NewReplacer("{gameslot}", fmt.Sprintf("%02x", (c.PlayerNumber-1)&0xff),
		"{botslot}", fmt.Sprintf("%02x", (c.BotNumber-1)&0xff), "{bt}", fmt.Sprintf("%08x", c.BotNonce),
		"{gt}", fmt.Sprintf("%08x", c.Game), " ", "")
	rules, _ := script["index_replies"].(map[string]any)
	var replies, extra [][]byte
	for _, r := range recs {
		rh := hex.EncodeToString(r.data)
		for _, pre := range h.ordered("index_replies", rules) {
			tmpl := rules[pre]
			if !strings.HasPrefix(rh, pre) {
				continue
			}
			switch t := tmpl.(type) {
			case string:
				if b, err := hex.DecodeString(subs.Replace(t)); err == nil {
					replies = append(replies, b)
				}
			case map[string]any:
				if s, ok := t["index"].(string); ok && s != "" {
					if b, err := hex.DecodeString(subs.Replace(s)); err == nil {
						replies = append(replies, b)
					}
				}
				data, _ := t["data"].([]any)
				for _, d := range data {
					s, _ := d.(string)
					if pl, err := hex.DecodeString(subs.Replace(s)); err == nil {
						b := append([]byte{4, 2}, be32(c.BotNonce)...)
						b = append(b, be32(c.Game)...)
						b = binary.BigEndian.AppendUint16(b, uint16(len(pl)))
						extra = append(extra, append(b, pl...))
					}
				}
			}
			break
		}
	}
	hdr := append([]byte{3, 1}, be32(c.BotNonce)...)
	hdr = append(hdr, be32(c.Game)...)
	hdr = binary.BigEndian.AppendUint16(hdr, uint16(last))
	if len(extra) > 0 && len(replies) == 0 {
		out := [][]byte{c.Wrap(hdr)}
		for _, x := range extra {
			out = append(out, c.Wrap(x))
		}
		return out, fmt.Sprintf("index-stream %x -> ack + data", body)
	}
	if len(replies) > 0 {
		recsOut := hdr
		for _, r := range replies {
			h.mu.Lock()
			h.indexSeq[key]++
			n := h.indexSeq[key]
			h.mu.Unlock()
			recsOut = binary.BigEndian.AppendUint16(recsOut, uint16(n))
			recsOut = binary.BigEndian.AppendUint16(recsOut, uint16(len(r)))
			recsOut = append(recsOut, r...)
		}
		out := [][]byte{c.Wrap(recsOut)}
		for _, x := range extra {
			out = append(out, c.Wrap(x))
		}
		return out, fmt.Sprintf("index-stream %x -> %x", body, replies)
	}
	return [][]byte{c.Wrap(hdr)}, fmt.Sprintf("index-stream %x -> ack %d", body, last)
}

func (h *Handler) replayMode(c *Ctx, body []byte, path string) ([][]byte, string) {
	key := [2]uint32{c.PlayerNonce, c.BotNonce}
	h.mu.Lock()
	rp := h.replays[key]
	h.mu.Unlock()
	if rp == nil || rp.Game != c.Game {
		path = paths.Root(h.Root).Path(path)
		var err error
		if rp, err = LoadReplay(path, c.BotNonce, c.Game); err != nil {
			h.log("signaling", "replay capture %s: %v", path, err)
			return nil, "replay unavailable"
		}
		h.mu.Lock()
		h.replays[key] = rp
		h.mu.Unlock()
	}
	start := rp.OnGameData(body)
	if !wire.IsHeartbeat(body) {
		h.log("signaling", "JOINER data (%d bytes): %x", len(body), body)
	}
	if start {
		n := rp.Schedule(c.Schedule, func(f string, a ...any) { h.log("signaling", f, a...) })
		h.log("signaling", "REPLAY started (event-driven): %d captured host packets, ack %d", n, rp.Ack)
		return nil, fmt.Sprintf("data -> REPLAY started (%d packets)", n)
	}
	return nil, fmt.Sprintf("data %x (replay mode, ack %d)", body[:min(24, len(body))], rp.Ack)
}
