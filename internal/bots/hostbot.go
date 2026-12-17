package bots

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"reverse-offline/internal/paths"
	"strconv"
	"strings"
	"sync"
	"time"

	"reverse-offline/internal/brain"
	"reverse-offline/internal/msgpack"
	"reverse-offline/internal/nav"
	"reverse-offline/internal/netid"
	"reverse-offline/internal/usercmd"
	"reverse-offline/internal/wire"
)

// Host mode: the real game hosts, each bot joins as a scripted client (see docs/bots.md).

var (
	claimRx       = binPat{{0xce}, capture4, {0x02, 0x00, 0x00, 0x00, 0xce}, capture4}
	acceptGap     = 8 * time.Millisecond
	userCmdMethod = []byte{0xce, 0x25, 0x42, 0x30, 0xc3}                               // RemotePlayer.UserCmdMsg
	playerJoin    = []byte{0xce, 0xf7, 0xa3, 0x0b, 0xe3, 0xce, 0xe3, 0xba, 0xc0, 0x56} // GameFlowManager . PlayerJoin
	// PlayerJoin body as the host relays it (clean): target, method, machineType 1, platform 2, names,
	// masterUniqueId record, StartUpType 2 (Claire) .. TotalUsedTime, memberIndex.
	pjBody, _ = hex.DecodeString("cef7a30be3cee3bac0560102a8506c617965722031a8506c617965722031c42d0e2500000aa841c4706c617965722d3132372d302d30" +
		"2d310000000000000000000000000000000000000000000200009600000000000092000092cd0200cd6000cdfffecdfffecd03e8000001")
)

// Characters by StartUpType (CharacterDefine.CharacterType).
var Characters = map[int]string{1: "Leon", 2: "Claire", 3: "Hunk", 4: "Jill", 5: "Carlos", 6: "Ada", 7: "Chris",
	8: "Umber Eyes", 9: "Canine", 10: "Lobo", 11: "Night Howl", 12: "Tundra"}

// Positions is the tracker snapshot (host + every player body): what logs/host_pos.json holds.
type Positions struct {
	X, Y, Z, Yaw float64
	HasYaw       bool
	Slots        map[int]SlotPos
}

// SlotPos is one player body's position.
type SlotPos struct {
	X, Y, Z float64
	Name    string
}

type botState struct {
	ao            *wire.AckOnly
	slot          int
	stageSeen     bool
	timerSeen     bool
	hostSD        *wire.StreamDecoder
	accepted      map[string]bool
	rpcDone       map[string]bool
	serial        int
	puppetOK      bool
	char          *netid.Char
	charID        []byte
	kind          string
	hostChar      *netid.Char
	hostCharID    []byte
	survSent      bool
	survReadyFor  string // survivor body the survivor messages were last sent for (respawns need them again)
	streamStarted bool
	brain         *brain.Brain
	win           []usercmd.Cmd
	bowWin        []usercmd.BowCmd
	bowAtkUntil   float64 // creature attack: button held until / next press at (stream seconds)
	bowAtkNext    float64
	bowAtkCount   int
	bowGait       int     // creature movement phase as a real client reports it: gaitIdle..gaitStop
	bowGaitT0     float64 // when the phase began (stream seconds)
	bowFace       *float64
	winTarget     uint32
	combat        combat
	quietUntil    time.Time
	accNext       time.Time // next free slot for a paced ownership acceptance
	jrStarted     bool
	lastStats     wire.Stats
	statsSeen     bool
}

type combat struct {
	seq, ammo, spread, low, r, shots int
	v94                              uint32
	reloadT0                         float64 // <0 none
	reloadOff                        bool
}

func newBotState(bot, game uint32, slot int) *botState {
	return &botState{ao: wire.NewAckOnly(bot, game), slot: slot, hostSD: wire.NewStreamDecoder(),
		accepted: map[string]bool{}, rpcDone: map[string]bool{}, serial: 0x2ff,
		combat: combat{ammo: 50, spread: 8000, low: 39, r: 39, v94: 0x1f400027, reloadT0: -1}}
}

func (h *Handler) subst(s string, st *botState) string {
	return strings.NewReplacer("{slot}", fmt.Sprintf("%02x", st.slot&0xff),
		"{puppet}", fmt.Sprintf("%08x", netid.PuppetID(st.slot))).Replace(s)
}

// ---- characters: learned loadouts (StartUpType..basicWeaponGunBuddyID of a real PlayerJoin)

func loadoutSpan(pl []byte) (int, int, bool) {
	j := bytes.Index(pl, playerJoin)
	if j < 0 {
		return 0, 0, false
	}
	i := j + len(playerJoin)
	var err error
	for k := 0; k < 5; k++ {
		if i, err = msgpack.Skip(pl, i); err != nil {
			return 0, 0, false
		}
	}
	s0 := i
	for k := 0; k < 8; k++ {
		if i, err = msgpack.Skip(pl, i); err != nil {
			return 0, 0, false
		}
	}
	return s0, i, true
}

func (h *Handler) loadouts() map[int][]byte {
	out := map[int][]byte{}
	if a, b, ok := loadoutSpan(pjBody); ok {
		out[2] = pjBody[a:b]
	}
	var data map[string]string
	if b, err := os.ReadFile(paths.Root(h.Root).Game("loadouts.json")); err == nil {
		json.Unmarshal(b, &data)
	}
	for k, v := range data {
		n, err := strconv.Atoi(k)
		b, err2 := hex.DecodeString(v)
		if err == nil && err2 == nil && len(b) > 0 {
			out[n] = b
		}
	}
	return out
}

func (h *Handler) learnLoadout(pl []byte) {
	a, b, ok := loadoutSpan(pl)
	if !ok || b <= a {
		return
	}
	lo := pl[a:b]
	cid := int(lo[0])
	if _, known := Characters[cid]; !known {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if bytes.Contains(pl, []byte("player-127-0-0-1")) && h.hostChar != cid {
		h.hostChar = cid
		h.log("hostbot", "you are playing %s", Characters[cid])
	}
	if _, ok := h.loadouts()[cid]; ok {
		return
	}
	data := map[string]string{}
	p := paths.Root(h.Root).Game("loadouts.json")
	if b, err := os.ReadFile(p); err == nil {
		json.Unmarshal(b, &data)
	}
	data[strconv.Itoa(cid)] = hex.EncodeToString(lo)
	if b, err := json.MarshalIndent(data, "", " "); err == nil {
		os.WriteFile(p, b, 0o644)
	}
	h.log("hostbot", "learned loadout for %s: %x", Characters[cid], lo)
}

func (h *Handler) pickCharacter(account string, want string) int {
	known := h.loadouts()
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, n := range Characters {
		if strings.EqualFold(n, want) {
			if _, ok := known[id]; ok {
				return id
			}
		}
	}
	if c, ok := h.assigned[account]; ok {
		if _, ok := known[c]; ok {
			return c
		}
	}
	taken := map[int]bool{}
	for _, c := range h.assigned {
		taken[c] = true
	}
	var free, all []int
	for id := range known {
		all = append(all, id)
		if !taken[id] {
			free = append(free, id)
		}
	}
	if len(free) == 0 {
		free = all
	}
	c := free[rand.IntN(len(free))]
	h.assigned[account] = c
	return c
}

// playerJoinFor builds this bot's PlayerJoin: name, account, memberIndex = slot, character loadout.
func (h *Handler) playerJoinFor(slot int, account string, serial int, script map[string]any) []byte {
	pl := append([]byte{0xdd, 0, 0, 0, 0x14}, msgpack.Marshal([]any{0, msgpack.Bin{1}, 4, serial, 0})...)
	pl = append(pl, pjBody...)
	if pl[len(pl)-1] == 1 {
		pl[len(pl)-1] = byte(slot)
	}
	nick := fmt.Sprintf("Bot %d", slot)
	if account != "" && h.Nick != nil {
		nick = h.Nick(account)
	}
	if len(nick) > 31 {
		nick = nick[:31]
	}
	pl = bytes.ReplaceAll(pl, []byte("\xa8Player 1"), msgpack.Marshal(nick))
	want := ""
	if m, ok := script["bot_characters"].(map[string]any); ok {
		want, _ = m[account].(string)
	}
	acct := account
	if acct == "" {
		acct = fmt.Sprintf("bot-%d", slot)
	}
	if a, b, ok := loadoutSpan(pl); ok {
		cid := h.pickCharacter(acct, want)
		h.log("hostbot", "%s plays %s", acct, Characters[cid])
		if lo, ok := h.loadouts()[cid]; ok {
			pl = append(append(append([]byte(nil), pl[:a]...), lo...), pl[b:]...)
		}
	}
	if v, ok := script["player_join_account"].(bool); !ok || v {
		old := []byte("player-127-0-0-1")
		nw := make([]byte, len(old))
		copy(nw, acct)
		pl = bytes.ReplaceAll(pl, old, nw)
	}
	return pl
}

// ---- host-mode packet handling

var helloOnce sync.Once
var helloIDs [][]byte

func (h *Handler) organicJoin(c *Ctx, st *botState, script map[string]any) int {
	helloOnce.Do(func() {
		p := "data/game/static_hello_ids.json"
		if s, ok := script["hello_ids"].(string); ok {
			p = s
		}
		var ids []string
		if b, err := os.ReadFile(paths.Root(h.Root).Path(p)); err == nil {
			json.Unmarshal(b, &ids)
		}
		for _, s := range ids {
			b, _ := hex.DecodeString(s)
			helloIDs = append(helloIDs, b)
		}
	})
	ctrl := append(append([]byte{2}, be32(c.BotNonce)...), be32(c.Game)...)
	t, n := 0.05, 0
	for i := 0; i < len(helloIDs); i += 4 {
		ids := helloIDs[i:min(i+4, len(helloIDs))]
		c.Schedule(t, func() []byte {
			var msgs []wire.Msg
			for _, oid := range ids {
				st.serial = (st.serial + 1) & 0xffff
				hello := append([]byte{0xdd, 0, 0, 0, 7}, msgpack.Marshal([]any{0, msgpack.Bin{1}, 0x324, st.serial, 0})...)
				hello = append(append(append(hello, 0xce), oid...), 0x00, 0x0a, 0xcc, 0xff, 0xff, 0x00)
				msgs = append(msgs, wire.Msg{Flags: 0x43, Data: ctrl}, wire.Msg{Flags: 0x51, Data: wire.LZLiteral(hello)})
			}
			return st.ao.Packet(msgs)
		})
		t += 0.03
		n++
	}
	pj := h.playerJoinFor(st.slot, c.BotAccount, 0x2f0, script)
	c.Schedule(t+0.1, h.sendReliable(c, st, pj, 0x31, "PlayerJoin"))
	if stage := wantedStage(script); stage > 0 && st.slot == 1 {
		c.Schedule(t+0.15, h.sendReliable(c, st, stageMsg(stage, 0x2f1), 0x31, "PlayGroundMsg"))
	}
	st.quietUntil = time.Now().Add(time.Duration((t + 0.3) * float64(time.Second)))
	return n + 1
}

// ---- map picker (experimental). The host announces the stage it picked with RPCReadyToStartGameMsg
// (2f33dcc5, playGroundID = LobbyUI.StageID); private matches use RPCPlayGroundMsg (3ca5c326: PlayGroundID,
// PrivateMatchReadyBits), which PlayAction also handles. Script key "stage" makes the first bot (slot 1) send the latter to the host.

var readyToStart = []byte{0xce, 0x6e, 0x51, 0x8f, 0x98, 0xce, 0x2f, 0x33, 0xdc, 0xc5}

// Stages is app.village.gui.LobbyUI.StageID (6 = Test is left out). Matchmaking itself picks from 1-3.
var Stages = map[int]string{1: "RPD", 2: "BH", 3: "Village", 4: "Tutorial", 5: "Playground"}

func wantedStage(script map[string]any) int {
	v, _ := script["stage"].(float64)
	if _, ok := Stages[int(v)]; ok {
		return int(v)
	}
	return 0
}

func stageMsg(stage, serial int) []byte {
	m := append([]byte{0xdd, 0, 0, 0, 5}, msgpack.Marshal([]any{0, msgpack.Bin{1}, 4, serial, 0})...)
	return append(m, 0xce, 0x6e, 0x51, 0x8f, 0x98, 0xce, 0x3c, 0xa5, 0xc3, 0x26, byte(stage), 0)
}

// ---- match length (experimental). The round timer is the host's: GameTimeLimit 300 s (DeathGameModeLevleSetting).
// GameModeTimeManager (77b81150) switches it with SwitchTimerMsg (4c90fa8a: bIsOn) and ends the round with
// TimesUpMsg (94f6374b: dummy). Script key "match_seconds": shorter than 300 -> the first bot sends TimesUp at
// that time; longer -> it switches the timer off at the start and on again after the extra time.

const defaultMatchSeconds = 300

var timerOn = []byte{0xce, 0x77, 0xb8, 0x11, 0x50, 0xce, 0x4c, 0x90, 0xfa, 0x8a, 0xc3}

func timerMsg(method uint32, on bool, serial int) []byte {
	m := append([]byte{0xdd, 0, 0, 0, 4}, msgpack.Marshal([]any{0, msgpack.Bin{1}, 4, serial, 0})...)
	m = append(append(append(m, 0xce, 0x77, 0xb8, 0x11, 0x50, 0xce), be32(method)...), 0xc2)
	if on {
		m[len(m)-1] = 0xc3
	}
	return m
}

func (h *Handler) matchLength(c *Ctx, st *botState, script map[string]any) {
	gen := h.timerGen.Add(1)
	want, _ := script["match_seconds"].(float64)
	if want < 30 || want > 3600 || int(want) == defaultMatchSeconds {
		return
	}
	current := func() bool { return h.timerGen.Load() == gen }
	send := func(delay float64, msg []byte, what string) {
		f := h.sendReliable(c, st, msg, 0x31, what)
		c.Schedule(delay, func() []byte {
			if !current() {
				return nil // another round has started since
			}
			return f()
		})
	}
	if want < defaultMatchSeconds {
		h.log("hostbot", "match length %.0f s: time's up will be sent then", want)
		send(want, timerMsg(0x94f6374b, true, 0x2f5), "TimesUpMsg")
		return
	}
	h.log("hostbot", "match length %.0f s: holding the round timer for %.0f s", want, want-defaultMatchSeconds)
	send(0.5, timerMsg(0x4c90fa8a, false, 0x2f3), "SwitchTimerMsg off")
	send(0.5+want-defaultMatchSeconds, timerMsg(0x4c90fa8a, true, 0x2f4), "SwitchTimerMsg on")
}

func (h *Handler) sendReliable(c *Ctx, st *botState, plain []byte, fl byte, what string) func() []byte {
	return func() []byte {
		d := plain
		if fl&0x10 != 0 {
			d = wire.LZLiteral(plain)
		}
		seq, rel := st.ao.NextSeq, st.ao.Rel
		pkt := st.ao.Packet([]wire.Msg{{Flags: fl, Data: d}})
		s := hex.EncodeToString(plain)
		if len(s) > 72 {
			s = s[:72]
		}
		h.log("hostbot", "bot %d %s: seq %d rel %d fl %#02x %s", c.BotNumber, what, seq, rel, fl, s)
		return pkt
	}
}

func (h *Handler) hostMode(c *Ctx, body []byte, script map[string]any) ([][]byte, string) {
	key := [2]uint32{c.PlayerNonce, c.BotNonce}
	h.mu.Lock()
	st := h.states[key]
	slot, ok := h.slots[key]
	if !ok {
		slot = (c.BotNumber - 1) & 0xff
	}
	if st == nil || st.ao.Game != c.Game {
		st = newBotState(c.BotNonce, c.Game, slot)
		h.states[key] = st
		h.mu.Unlock()
		h.log("hostbot", "bot %d joined as slot %d", c.BotNumber, slot)
	} else {
		h.mu.Unlock()
	}
	st.slot = slot
	st.ao.QuietUntil = st.quietUntil
	hb := st.ao.OnHostData(body)
	var out [][]byte
	if hb != nil {
		out = append(out, c.Wrap(hb))
	}
	if v, _ := script["organic_join"].(bool); v && !wire.IsHeartbeat(body) && !st.jrStarted {
		st.jrStarted = true
		n := h.organicJoin(c, st, script)
		st.ao.QuietUntil = st.quietUntil
		h.log("hostbot", "bot %d (slot %d): generated join (%d packets)", c.BotNumber, slot, n)
	}
	msgs := st.hostSD.Feed(body)
	if st.hostSD.Stats != st.lastStats {
		if st.statsSeen {
			h.log("hostbot", "bot %d rx decoder: %+v", c.BotNumber, st.hostSD.Stats)
		}
		st.lastStats, st.statsSeen = st.hostSD.Stats, true
	}
	if !st.streamStarted && len(msgs) > 0 {
		h.logRx(c.BotNumber, msgs)
	}
	for _, m := range msgs {
		if bytes.Contains(m.Data, playerJoin) {
			h.learnLoadout(m.Data)
		}
	}
	delay0 := math.Max(0, time.Until(st.quietUntil).Seconds()) + 0.05
	for _, m := range msgs {
		h.handleMsg(c, st, m.Data, script, delay0)
	}
	ack := st.ao.Ack
	return out, fmt.Sprintf("data %x -> ack-only hb (ack %d)", body[:min(24, len(body))], ack)
}

func (h *Handler) logRx(botNumber int, msgs []wire.RxMsg) {
	f, err := os.OpenFile(paths.Root(h.Root).Logs("bot_rx.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	for _, m := range msgs {
		var ids []string
		for i := 0; i+5 <= len(m.Data) && len(ids) < 13; i++ {
			if m.Data[i] == 0xce {
				ids = append(ids, hex.EncodeToString(m.Data[i+1:i+5]))
				i += 4
			}
		}
		rel := "None"
		if m.HasRel {
			rel = strconv.Itoa(int(m.Rel))
		}
		fmt.Fprintf(f, "%s bot%d r=%s fl=%#02x len=%d %s\n", time.Now().Format("15:04:05"), botNumber, rel, m.Flags,
			len(m.Data), strings.Join(ids, " "))
	}
}

func (h *Handler) handleMsg(c *Ctx, st *botState, plain []byte, script map[string]any, delay0 float64) {
	// ownership claims: accept every one; track character bodies
	for _, mm := range claimRx.findAll(plain) {
		oid, ep := string(mm[1]), append([]byte(nil), mm[2]...)
		if st.accepted[oid] {
			continue
		}
		st.accepted[oid] = true
		if ch, ok := netid.CharOf(binary.BigEndian.Uint32([]byte(oid))); ok {
			if ch.Slot == st.slot && (st.char == nil || ch.N >= st.char.N) {
				// bodies alternate survivor -> creature -> survivor; the name's middle digits count lives
				if st.char == nil {
					st.kind = "creature"
					if ch.Life == 1 {
						st.kind = "survivor"
					}
				} else if st.char.Name != ch.Name {
					if st.kind == "survivor" {
						st.kind = "creature"
					} else {
						st.kind = "survivor"
					}
				}
				cc := ch
				st.char, st.charID = &cc, []byte(oid)
				h.log("hostbot", "bot %d body: %s (%s)", c.BotNumber, ch.Name, st.kind)
			} else if ch.Slot == 0 && (st.hostChar == nil || ch.N >= st.hostChar.N) {
				cc := ch
				st.hostChar, st.hostCharID = &cc, []byte(oid)
			}
		}
		o := []byte(oid)
		// pace acceptances: an instant burst of ~180 packets per bot gets dropped and nothing is retransmitted
		at := time.Now().Add(time.Duration(delay0 * float64(time.Second)))
		if at.Before(st.accNext) {
			at = st.accNext
		}
		st.accNext = at.Add(acceptGap)
		c.Schedule(time.Until(at).Seconds(), func() []byte {
			st.serial = (st.serial + 1) & 0xffff
			pl := append([]byte{0xdd, 0, 0, 0, 7}, msgpack.Marshal([]any{0, msgpack.Bin{1}, 0x204, st.serial, 0})...)
			pl = append(append(append(pl, 0xce), o...), 0x03, 0x0a, 0xcc, 0xff, 0x00, 0xce)
			pl = append(pl, ep...)
			return st.ao.Packet([]wire.Msg{{Flags: 0x11, Data: wire.LZLiteral(pl)}})
		})
	}
	if bytes.Contains(plain, append(append([]byte{0xce}, be32(netid.PuppetID(st.slot))...), 4, 0, 0xce)) {
		st.puppetOK = true
	}
	// survivor confirmed -> survivor messages + SurvivorReady, start the input stream
	// A survivor respawned after a creature life gets the same messages again (body ready etc.), all but the
	// loading-phase ReadyProgress: without them the host never arms the new body and its shots stop firing.
	if sv, ok := script["survivor_ready"].([]any); ok && st.puppetOK && st.char != nil && st.survReadyFor != st.char.Name &&
		st.kind == "survivor" && st.hostChar != nil &&
		bytes.Contains(plain, append(append([]byte{0xce}, st.charID...), 4, 0, 0xce)) {
		respawn := st.survSent
		st.survSent, st.survReadyFor = true, st.char.Name
		for k, it := range sv {
			s, _ := it.(string)
			if respawn && strings.Contains(strings.ReplaceAll(s, " ", ""), "cef7a30be3cedf018130") {
				continue
			}
			s = strings.NewReplacer("{A}", hex.EncodeToString(st.hostCharID), "{B}", hex.EncodeToString(st.charID)).
				Replace(h.subst(strings.ReplaceAll(s, " ", ""), st))
			fl, ph := splitRule(s)
			b, _ := hex.DecodeString(ph)
			c.Schedule(0.05+0.02*float64(k), h.sendReliable(c, st, b, fl, "survivor msg"))
		}
		if respawn {
			h.log("hostbot", "bot %d respawned survivor %s confirmed -> survivor messages", c.BotNumber, st.char.Name)
		} else {
			h.log("hostbot", "bot %d survivor %s confirmed -> SurvivorReady", c.BotNumber, st.char.Name)
		}
		if syn, ok := script["usercmd_synth"].(map[string]any); ok && !st.streamStarted {
			st.streamStarted = true
			h.startStream(c, st, syn)
		}
	}
	if i := bytes.Index(plain, readyToStart); i >= 0 && i+len(readyToStart) < len(plain) && !st.stageSeen {
		st.stageSeen = true
		got, want := int(plain[i+len(readyToStart)]), wantedStage(script)
		if st.slot == 1 {
			h.log("hostbot", "host announced stage %d (%s), wanted %d", got, Stages[got], want)
			if want > 0 && got != want {
				c.Schedule(0.02, h.sendReliable(c, st, stageMsg(want, 0x2f2), 0x31, "PlayGroundMsg"))
			}
		}
	}
	if st.slot == 1 && !st.timerSeen && bytes.Contains(plain, timerOn) {
		st.timerSeen = true
		h.matchLength(c, st, script)
	}
	// table-driven replies (loading phases, post-puppet messages, game-mode sync)
	if rules, ok := script["rpc_replies"].(map[string]any); ok {
		for _, pat := range h.ordered("rpc_replies", rules) {
			reply := rules[pat]
			ps := h.subst(pat, st)
			pb, err := hex.DecodeString(ps)
			if err != nil || st.rpcDone[ps] || !bytes.Contains(plain, pb) {
				continue
			}
			st.rpcDone[ps] = true
			items, isList := reply.([]any)
			if !isList {
				items = []any{reply}
			}
			for k, it := range items {
				s, _ := it.(string)
				fl, ph := splitRule(h.subst(strings.ReplaceAll(s, " ", ""), st))
				b, _ := hex.DecodeString(ph)
				c.Schedule(delay0+0.02*float64(k), h.sendReliable(c, st, b, fl, "reply to "+ps[:min(20, len(ps))]))
			}
		}
	}
}

func splitRule(s string) (byte, string) {
	if i := strings.LastIndex(s, ":"); i >= 0 {
		v, err := strconv.ParseUint(s[:i], 16, 8)
		if err == nil {
			return byte(v), s[i+1:]
		}
		return 0x31, s[i+1:]
	}
	return 0x31, s
}

// ---- input stream

func wrapAngle(a float64) float64 {
	a = math.Mod(a+math.Pi, 2*math.Pi)
	if a < 0 {
		a += 2 * math.Pi
	}
	return a - math.Pi
}

func (h *Handler) startStream(c *Ctx, st *botState, syn map[string]any) {
	hz := 80.0
	if v, ok := syn["hz"].(float64); ok && v > 0 {
		hz = v
	}
	dur := 3600.0
	if v, ok := syn["seconds"].(float64); ok {
		dur = v
	}
	cfg := brain.FromMap(syn)
	shootOn := true
	if v, ok := syn["shoot"].(bool); ok {
		shootOn = v
	}
	infiniteAmmo, _ := syn["infinite_ammo"].(bool)
	// petientBits while walking with the gun up (see usercmd.Petient*). An untested combination can crash the
	// host, so the script can fall back to the standing-aim value (272 = 0x0110) without a rebuild.
	holdWalk := usercmd.PetientHoldWalk | usercmd.PetientFocusHold
	if v, ok := syn["hold_walk_bits"].(float64); ok && v > 0 && v < 65536 {
		holdWalk = uint16(v)
	}
	creatureOn := true
	if v, ok := syn["creature"].(bool); ok {
		creatureOn = v
	}
	// creature attack: actionBits are EExecuteActionType flags (usercmd.BowAct*); every creature's control table
	// has NORMAL_ATTACK on R2. "creature_attack_bits": 0 switches the attack off without a rebuild.
	bowAtk, bowRange := uint16(usercmd.BowActNormalAttack), 1.9
	if v, ok := syn["creature_attack_bits"].(float64); ok && v >= 0 && v < 65536 {
		bowAtk = uint16(v)
	}
	if v, ok := syn["creature_attack_range"].(float64); ok && v > 0 {
		bowRange = v
	}
	// between attacks the creature trails the host at bowFollow m; every bowPause seconds it closes in for one hit
	bowSpeed, bowFollow, bowPause := 3.0, 4.5, [2]float64{3.5, 6}
	if v, ok := syn["creature_speed"].(float64); ok && v > 0 {
		bowSpeed = v
	}
	if v, ok := syn["creature_follow"].(float64); ok && v > 0 {
		bowFollow = v
	}
	if v, ok := syn["creature_attack_pause"].([]any); ok && len(v) == 2 {
		lo, ok1 := v[0].(float64)
		hi, ok2 := v[1].(float64)
		if ok1 && ok2 && lo >= 0.5 && hi >= lo {
			bowPause = [2]float64{lo, hi}
		}
	}
	t0 := time.Now().Add(300 * time.Millisecond)
	h.log("hostbot", "bot %d input stream %.0f Hz (brain: roam)", c.BotNumber, hz)
	var tick func(k int) func() []byte
	tick = func(k int) func() []byte {
		return func() []byte {
			if float64(k) >= dur*hz {
				return nil
			}
			next := t0.Add(time.Duration(float64(k+1) / hz * float64(time.Second)))
			c.Schedule(math.Max(0, time.Until(next).Seconds()), tick(k+1))
			hp := h.Positions()
			if hp == nil || st.char == nil {
				return nil
			}
			name := st.char.Name
			target := netid.ID("RPC", name)
			if target != st.winTarget {
				st.win, st.bowWin, st.winTarget = nil, nil, target
				st.bowGait, st.bowFace = gaitIdle, nil
				if st.brain != nil {
					st.brain.Reset()
				}
				st.combat.ammo, st.combat.reloadT0, st.combat.spread = 50, -1, 8000
				h.log("hostbot", "bot %d now driving %s", c.BotNumber, name)
			}
			if st.brain == nil {
				st.brain = brain.New(cfg, h.Nav)
			}
			me, have := hp.Slots[st.slot]
			creature := st.kind == "creature"
			st.brain.Shooting = shootOn && !creature
			st.brain.Melee, st.brain.MeleeSpeed = creature && creatureOn && bowAtk != 0, bowSpeed
			if creature && st.bowGait != gaitLoop {
				st.brain.MeleeSpeed = bowStartSpeed // the start motion covers ground slowly
			}
			st.brain.MeleeStop = bowFollow // trailing
			if float64(k)/hz >= st.bowAtkNext {
				st.brain.MeleeStop = bowRange * 0.5 // time for a hit: close in
			}
			var resolved *nav.Vec
			if have && me.Name == name {
				resolved = &nav.Vec{me.X, me.Y, me.Z}
			}
			t := float64(k) / hz
			act := st.brain.Step(t, 1/hz, brain.Host{X: hp.X, Y: hp.Y, Z: hp.Z, Yaw: hp.Yaw, HasYaw: hp.HasYaw}, resolved)
			if act.Pos == nil {
				return nil
			}
			cs := &st.combat
			if k%int(2*hz) == 0 && have {
				p := *act.Pos
				reload := "n"
				if cs.reloadT0 >= 0 {
					reload = "y"
				}
				los := "n"
				if st.brain.LOS {
					los = "y"
				}
				h.log("hostbot", "bot %d cmd=(%.1f,%.1f,%.1f) host=(%.1f,%.1f,%.1f) d_xz=%.2f dy=%.2f state=%s ammo=%d shots=%d reload=%s los=%s kind=%s moving=%v",
					c.BotNumber, p[0], p[1], p[2], me.X, me.Y, me.Z, math.Hypot(p[0]-me.X, p[2]-me.Z), p[1]-me.Y,
					st.brain.State, cs.ammo, cs.shots, reload, los, st.kind, act.Moving)
			}
			ts := uint64(float64(k)*1000/hz) + 20
			var A, B []byte
			if creature {
				if !creatureOn {
					return nil
				}
				power, bits, wheel, moveYaw, look := st.creatureGait(t, act)
				body := *st.bowFace
				// in reach of the host: face it and press the attack (a short press, then a pause)
				// measure the reach from where the host has the body (it trails the commanded position while the
				// walk starts and drifts on through the stop motion)
				p := *act.Pos
				if resolved != nil {
					p = *resolved
				}
				dx, dz := hp.X-p[0], hp.Z-p[2]
				if bowAtk != 0 && math.Hypot(dx, dz) <= bowRange && math.Abs(hp.Y-p[1]) < 2 {
					body = math.Atan2(dx, dz)
					look = body
					*st.bowFace = body
					if t >= st.bowAtkNext {
						st.bowAtkUntil, st.bowAtkNext = t+0.25, t+bowPause[0]+rand.Float64()*(bowPause[1]-bowPause[0])
						if st.bowAtkCount++; st.bowAtkCount%10 == 1 {
							h.log("hostbot", "bot %d creature attack #%d (bits %#x, %.1f m)", c.BotNumber, st.bowAtkCount, bowAtk, math.Hypot(dx, dz))
						}
					}
				}
				if t < st.bowAtkUntil {
					bits, power, wheel = bowAtk|(bits&0xff00), 0, 0
				}
				cmd := usercmd.BowCmd{TS: ts, Pos: usercmd.Vec3(*act.Pos), RotY: wrapAngle(body),
					Power: power, Wheel: wheel, MoveAngle: wrapAngle(moveYaw) * 180 / math.Pi,
					Watch: wrapAngle(look) * 180 / math.Pi, ActionBits: bits, SpeedRate: 1}
				st.bowWin = append(st.bowWin, cmd)
				if len(st.bowWin) > 5 {
					st.bowWin = st.bowWin[len(st.bowWin)-5:]
				}
				A, B = usercmd.EncodeBowWindow(st.bowWin)
			} else {
				// weapon state as the real client reports it (docs/protocol.md)
				if cs.reloadT0 >= 0 {
					el := t - cs.reloadT0
					if el >= 0.4 && !cs.reloadOff {
						cs.reloadOff = true
						cs.seq++
					}
					if el >= 1.35 {
						cs.ammo, cs.reloadT0 = 50, -1
						st.brain.Reloading = false
					}
				}
				if act.Shot && cs.reloadT0 < 0 && cs.ammo > 0 {
					cs.seq++
					cs.ammo--
					if infiniteAmmo && cs.ammo <= 1 {
						// refill without a reload (counting 50..1 then back; a constant 50 was suspected of crashing the host)
						cs.ammo = 50
					}
					cs.spread = max(6500, cs.spread-150)
					cs.shots++
					cs.r = rand.IntN(64)
					cs.low = (cs.shots<<12 | 0x200 | cs.r) & 0xffff
					if cs.ammo == 0 {
						cs.reloadT0, cs.reloadOff = t+0.1, false
						st.brain.Reloading = true
					}
				} else {
					if cs.low > 63 {
						cs.low = cs.r
					}
					if act.Aim != nil {
						cs.spread = min(10000, cs.spread+70)
					} else {
						cs.spread = 8000
					}
				}
				cs.v94 = uint32(cs.spread)<<16 | uint32(cs.low)
				if act.RollEdge {
					cs.seq++
				}
				reloadFlag := cs.reloadT0 >= 0 && t-cs.reloadT0 >= 0 && t-cs.reloadT0 < 0.4
				var st86, st88 uint16 = usercmd.PetientIdle, 0
				aimWalk := act.Aim != nil && act.Moving
				switch {
				case act.Aim != nil && act.Shot:
					st86 = usercmd.PetientHoldWheel | usercmd.PetientFocusHold
				case aimWalk:
					st86 = holdWalk
				case act.Aim != nil:
					st86 = usercmd.PetientHold | usercmd.PetientFocusHold
				case act.Moving:
					st86 = usercmd.PetientJog
				}
				switch {
				case act.Rolling:
					st88 = usercmd.PrecedeHoldDodge
				case reloadFlag:
					st88 = usercmd.PrecedeReload
				case act.Firing:
					st88 = usercmd.PrecedeAttack
				}
				power := 0.0
				if act.Moving {
					power = 1
				}
				body := wrapAngle(act.Body)
				moveAngle := body
				if aimWalk {
					moveAngle = wrapAngle(act.MoveYaw) // the body faces the target, the feet go along the path
				}
				cmd := usercmd.NewCmd(ts, usercmd.Vec3(*act.Pos), [6]float64{body, power, 0, moveAngle, body, wrapAngle(act.Look)})
				if act.Aim != nil {
					cmd.Aim = &usercmd.Aim{A: usercmd.Vec3(act.Aim[0]), B: usercmd.Vec3(act.Aim[1])}
				}
				cmd.St86, cmd.St88, cmd.Seq8a = st86, st88, uint8(cs.seq)
				cmd.V90, cmd.V94 = uint32(cs.ammo)<<24|0x000223, cs.v94
				st.win = append(st.win, cmd)
				if len(st.win) > 5 {
					st.win = st.win[len(st.win)-5:]
				}
				A, B = usercmd.EncodeWindow(st.win)
			}
			st.serial = (st.serial + 1) & 0xffff
			pl := append([]byte{0xdd, 0, 0, 0, 6}, msgpack.Marshal([]any{0, msgpack.Bin{1}, 0, st.serial, 0})...)
			pl = append(append(pl, 0xce), be32(target)...)
			pl = append(pl, userCmdMethod...)
			pl = append(pl, 0x00, 0xc4, byte(len(A)))
			pl = append(pl, A...)
			pl = append(pl, 0xc4, byte(len(B)))
			pl = append(pl, B...)
			pkt := wire.DataPacket(c.BotNonce, c.Game, st.ao.NextSeq, st.ao.Rel, st.ao.Ack, []wire.Msg{{Flags: 0x20, Data: pl}})
			st.ao.NextSeq++
			return pkt
		}
	}
	c.Schedule(0.3, tick(0))
}

// Creature movement as a real client sends it (recorded from the game as a joiner, 2026-12-17): a walk is a
// start phase (MOVE_START|WALK, ~0.8 s, ~1.3 m/s while the creature turns into the direction), a loop
// (MOVE_LOOP|WALK, ~3 m/s) and a stop (MOVE_STOP, walk released, movePower easing to 0 over ~1.5 s while the
// stop motion carries the body on). While the facing lags the direction the client adds WHEEL with
// wheelRateTarget +-1. watchDirTarget follows the move direction while walking. Without the phase bits the
// host moves the body to the commanded positions but never runs the walk cycle (a frozen, gliding pose).
const (
	gaitIdle = iota
	gaitStart
	gaitLoop
	gaitStop

	bowStartSpeed = 1.4
	bowStartTime  = 0.8
	bowStopTime   = 1.6
	bowTurnRate   = 4.0 // rad/s
)

func (st *botState) setGait(g int, t float64) {
	if st.bowGait != g {
		st.bowGait, st.bowGaitT0 = g, t
	}
}

// creatureGait advances the movement phase and returns movePower, actionBits, wheelRateTarget, the move
// direction and the watch direction (radians).
func (st *botState) creatureGait(t float64, act brain.Action) (float64, uint16, float64, float64, float64) {
	if st.bowFace == nil {
		f := act.Body
		st.bowFace = &f
	}
	moveYaw, look := act.MoveYaw, act.Look
	if act.Moving {
		switch st.bowGait {
		case gaitIdle, gaitStop:
			st.setGait(gaitStart, t)
		case gaitStart:
			if t-st.bowGaitT0 >= bowStartTime {
				st.setGait(gaitLoop, t)
			}
		}
	} else {
		switch st.bowGait {
		case gaitStart, gaitLoop:
			st.setGait(gaitStop, t)
		case gaitStop:
			if t-st.bowGaitT0 >= bowStopTime {
				st.setGait(gaitIdle, t)
			}
		}
	}
	var power, wheel float64
	var bits uint16
	switch st.bowGait {
	case gaitStart, gaitLoop:
		power, bits, look = 1, usercmd.BowMoveStart|usercmd.BowActWalk, moveYaw
		if st.bowGait == gaitLoop {
			bits = usercmd.BowMoveLoop | usercmd.BowActWalk
		}
		// turn the facing toward the direction of travel; WHEEL while it lags
		d := wrapAngle(moveYaw - *st.bowFace)
		step := bowTurnRate / 80
		*st.bowFace = wrapAngle(*st.bowFace + math.Max(-step, math.Min(step, d)))
		if math.Abs(d) > 10*math.Pi/180 {
			bits |= usercmd.BowActWheel
			wheel = -math.Copysign(1, d)
		}
	case gaitStop:
		power, bits, moveYaw, look = math.Exp(-4.5*(t-st.bowGaitT0)), usercmd.BowMoveStop, *st.bowFace, *st.bowFace
	default:
		moveYaw = *st.bowFace
	}
	return power, bits, wheel, moveYaw, look
}
