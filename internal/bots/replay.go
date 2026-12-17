package bots

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"reverse-offline/internal/msgpack"
	"reverse-offline/internal/wire"
)

// "Bot hosts" mode: the bot is the host and replays a recorded host session to the real (joining) game,
// gating recorded packets on the joiner's own progress (loading phases, PlayerReady, SurvivorReady,
// RPCGameModeSysn) and re-sending RemoteSlot answers the joiner asked for after they were replayed.

var (
	captureRx = regexp.MustCompile(`\[(\d{4}-\d\d-\d\dT[\d:.]+)\].*(?:FULL game data message|JOINER data|HOST data to bot \d+) \(\d+ bytes\): ([0-9a-f]+)`)
	gateRx    = regexp.MustCompile(`\[(\d{4}-\d\d-\d\dT[\d:.]+)\].*(?:RPC REPLY|SURVIVOR msg) by bot \d+.*plain ([0-9a-f]+)`)
	phasePat  = []byte{0xce, 0xf7, 0xa3, 0x0b, 0xe3, 0xce, 0xdf, 0x01, 0x81, 0x30} // GameFlowManager . ReadyProgress
	slotIDs   = []uint32{0xd78eee76, 0xc1a8e7a9, 0xc1da4a7e, 0xc4c66486, 0x5949cdcd, 0xe2f867b4, 0x538ce6fc}
	op3Rx     = binPat{{0xce}, capture4, {0x03, 0x0a, 0xcc, 0xff, 0x00, 0xce}, capture4}
	op4Rx     = binPat{{0x94, 0xce}, capture4, {0x04, 0x00, 0xce}}
	gates     = []struct {
		name string
		pat  []byte
	}{
		{"PlayerReady(3,1)", append(append([]byte(nil), phasePat...), 3, 1)},
		{"SurvivorReady(4,1)", append(append([]byte(nil), phasePat...), 4, 1)},
		{"RPCGameModeSysn", []byte{0xce, 0x6e, 0x51, 0x8f, 0x98, 0xce, 0xe0, 0xc6, 0x14, 0xc0}},
	}
)

const postDataReadyDelay = 3.0

func parseTS(s string) float64 {
	t, err := time.ParseInLocation("2006-01-02T15:04:05.000", s, time.Local)
	if err != nil {
		t, _ = time.ParseInLocation("2006-01-02T15:04:05", strings.Split(s, ".")[0], time.Local)
	}
	return float64(t.UnixNano()) / 1e9
}

type capPkt struct {
	d    float64
	body []byte
}

func reliableRange(body []byte) (byte, int, bool) {
	ch := wire.ChannelPlain(body)
	if ch == nil {
		return 0, 0, false
	}
	n := 0
	for i := 9; i+2 <= len(ch); {
		fl := ch[i]
		ln := int(ch[i+1])
		if fl&4 != 0 {
			ln += 256
		}
		if fl&3 != 0 {
			n++
		}
		i += 2 + ln
	}
	return ch[5], n, n > 0
}

func adapt(body []byte, bot, game uint32, ack byte, seq uint32, relShift int) []byte {
	ch := wire.ChannelPlain(body)
	if ch != nil {
		ch = append([]byte(nil), ch...)
		binary.BigEndian.PutUint32(ch[1:5], seq)
		ch[5] += byte(relShift)
		ch[6], ch[7] = ack, 0xff
	} else {
		ln := int(binary.BigEndian.Uint16(body[10:12]))
		ch = body[12 : 12+ln]
	}
	b := []byte{4, 2}
	b = binary.BigEndian.AppendUint32(b, bot)
	b = binary.BigEndian.AppendUint32(b, game)
	b = binary.BigEndian.AppendUint16(b, uint16(len(ch)))
	return append(b, ch...)
}

// Replay is the per-connection replay state.
type Replay struct {
	Game        uint32
	bot         uint32
	packets     []capPkt
	gateTimes   map[string]float64
	gateNeed    []map[string]bool
	gatesPassed map[string]bool
	gateLogged  string
	Ack         byte
	started     bool
	nextSeq     uint32
	lastHB      float64
	joinerPhase int
	joinerSD    *wire.StreamDecoder
	barriers    []int
	delayAfter  int
	startIdx    int
	slotNeed    []map[uint32]bool
	slotEpoch   map[uint32]uint32
	capOp4      map[string]bool
	op4Sent     map[string]bool
	inject      [][]byte
	slotsReq    map[uint32]bool
	slotInject  []uint32
	maxRel      int // -1 none
	relShift    int
	ctrl07      bool
	releaseAt   float64
	idx         int
	lastSend    float64
	waitLogged  int
	sched       func(float64, func() []byte)
	tStart      float64
	log         func(string, ...any)
}

func nowf() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// LoadReplay reads a capture (signaling log lines) for replay to a joining game.
func LoadReplay(path string, bot, game uint32) (*Replay, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	type row struct {
		t    float64
		body []byte
	}
	var rows []row
	var tFirst float64
	haveFirst := false
	botEv := map[string]float64{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		line := sc.Text()
		if m := captureRx.FindStringSubmatch(line); m != nil {
			t := parseTS(m[1])
			if !haveFirst {
				tFirst, haveFirst = t, true
			}
			b, _ := hex.DecodeString(m[2])
			rows = append(rows, row{t, b})
		}
		if g := gateRx.FindStringSubmatch(line); g != nil {
			pl, _ := hex.DecodeString(g[2])
			for _, gt := range gates {
				if bytes.Contains(pl, gt.pat) {
					k := 1
					for n := range botEv {
						if strings.HasPrefix(n, gt.name+"#") {
							k++
						}
					}
					botEv[fmt.Sprintf("%s#%d", gt.name, k)] = parseTS(g[1])
				}
			}
		}
	}
	last := -1
	for i, r := range rows {
		if !wire.IsHeartbeat(r.body) {
			last = i
		}
	}
	r := &Replay{Game: game, bot: bot, gateTimes: map[string]float64{}, gatesPassed: map[string]bool{},
		nextSeq: 1, joinerSD: wire.NewStreamDecoder(), delayAfter: -1, startIdx: -1, slotEpoch: map[uint32]uint32{},
		capOp4: map[string]bool{}, op4Sent: map[string]bool{}, slotsReq: map[uint32]bool{}, maxRel: -1,
		waitLogged: -1, log: func(string, ...any) {}}
	if len(rows) == 0 {
		return r, nil
	}
	t0 := rows[0].t
	for _, x := range rows[:last+1] {
		if !wire.IsHeartbeat(x.body) {
			r.packets = append(r.packets, capPkt{x.t - t0, x.body})
		}
	}
	for n, t := range botEv {
		r.gateTimes[n] = t - tFirst
	}
	for _, p := range r.packets {
		need := map[string]bool{}
		for n, t := range r.gateTimes {
			if p.d > t {
				need[n] = true
			}
		}
		r.gateNeed = append(r.gateNeed, need)
	}
	sd, sd2, sd3, sd4 := wire.NewStreamDecoder(), wire.NewStreamDecoder(), wire.NewStreamDecoder(), wire.NewStreamDecoder()
	for i, p := range r.packets {
		k := 0
		for _, m := range sd.Feed(p.body) {
			if j := bytes.Index(m.Data, phasePat); j >= 0 && j+12 <= len(m.Data) && m.Data[j+11] == 1 {
				k = max(k, int(m.Data[j+10]))
			}
		}
		if k > 2 {
			k = 0 // only MapReady / DataReady are real ordering constraints for a joiner
		}
		r.barriers = append(r.barriers, k)
		if k == 2 {
			r.delayAfter = i
		}
		for _, m := range sd2.Feed(p.body) {
			if r.startIdx < 0 && bytes.Contains(m.Data, []byte{0xce, 0x2f, 0x33, 0xdc, 0xc5}) {
				r.startIdx = i
			}
		}
		need := map[uint32]bool{}
		for _, m := range sd3.Feed(p.body) {
			for _, sid := range slotIDs {
				pat := append(append([]byte{0xce}, be32(sid)...), 2, 0, 0, 0, 0xce)
				if k := bytes.Index(m.Data, pat); k >= 0 && k+14 <= len(m.Data) {
					need[sid] = true
					r.slotEpoch[sid] = binary.BigEndian.Uint32(m.Data[k+10 : k+14])
				}
			}
		}
		r.slotNeed = append(r.slotNeed, need)
		for _, m := range sd4.Feed(p.body) {
			for _, mm := range op4Rx.findAll(m.Data) {
				r.capOp4[string(mm[1])] = true
			}
		}
	}
	return r, nil
}

func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

// OnGameData tracks the joiner's ack/progress; returns true when the replay should start.
func (r *Replay) OnGameData(body []byte) bool {
	rel, ok := wire.ReliableLast(body)
	if ok && (!r.started || (rel-r.Ack > 0 && rel-r.Ack < 128)) {
		r.Ack = rel
	}
	for _, m := range r.joinerSD.Feed(body) {
		p := m.Data
		if j := bytes.Index(p, phasePat); j >= 0 && j+12 <= len(p) && p[j+11] == 1 {
			r.joinerPhase = max(r.joinerPhase, int(p[j+10]))
		}
		for _, sid := range slotIDs {
			if !r.slotsReq[sid] && bytes.Contains(p, append(append([]byte{0xce}, be32(sid)...), 0, 0x0a)) {
				r.slotsReq[sid] = true
				for _, n := range r.slotNeed[:min(r.idx, len(r.slotNeed))] {
					if n[sid] {
						r.slotInject = append(r.slotInject, sid)
						break
					}
				}
			}
		}
		for _, g := range gates {
			if bytes.Contains(p, g.pat) {
				k := 1
				for n := range r.gatesPassed {
					if strings.HasPrefix(n, g.name+"#") {
						k++
					}
				}
				name := fmt.Sprintf("%s#%d", g.name, k)
				r.gatesPassed[name] = true
				r.log("[replay] joiner sent %s", name)
			}
		}
		for _, mm := range op3Rx.findAll(p) {
			oid, ep := string(mm[1]), mm[2]
			if !r.capOp4[oid] && !r.op4Sent[oid] {
				r.op4Sent[oid] = true
				r.inject = append(r.inject, msgpack.Marshal([]any{msgpack.U32(binary.BigEndian.Uint32([]byte(oid))), 4, 0,
					msgpack.U32(binary.BigEndian.Uint32(ep))}))
				r.log("[replay] joiner accepted host ownership of %x (epoch %x); confirming with subop 4", oid, ep)
			}
		}
	}
	if !r.started && ok {
		r.started = true
		return true
	}
	return false
}

// Schedule starts the self-rescheduling pump.
func (r *Replay) Schedule(sched func(float64, func() []byte), log func(string, ...any)) int {
	r.sched, r.log, r.tStart = sched, log, nowf()
	sched(0.05, r.pump)
	return len(r.packets)
}

func (r *Replay) hb() []byte {
	b := wire.Heartbeat(r.bot, r.Game, r.nextSeq, r.Ack)
	r.nextSeq++
	return b
}

func (r *Replay) hold(now float64) []byte {
	r.sched(0.05, r.pump)
	if now-r.lastHB >= 1.0 {
		r.lastHB = now
		return r.hb()
	}
	return nil
}

func (r *Replay) pump() []byte {
	now := nowf()
	if now-r.tStart > 900 {
		return nil
	}
	if len(r.slotInject) > 0 {
		sids := r.slotInject
		r.slotInject = nil
		r.log("[replay] joiner requested RemoteSlot(s) %x after the host answer was replayed; re-sending op2", sids)
		for _, sid := range sids {
			ep, ok := r.slotEpoch[sid]
			if !ok {
				var b [4]byte
				rand.Read(b[:])
				ep = binary.BigEndian.Uint32(b[:])
			}
			r.inject = append(r.inject, msgpack.Marshal([]any{msgpack.U32(sid), 2, 0, 0, 0, msgpack.U32(ep)}))
		}
	}
	if len(r.inject) > 0 && r.started {
		n := min(20, len(r.inject))
		var msgs []wire.Msg
		for _, m := range r.inject[:n] {
			msgs = append(msgs, wire.Msg{Flags: 0x01, Data: m})
		}
		r.inject = r.inject[n:]
		rel := byte(max(r.maxRel, 0) + 1 + r.relShift)
		if r.maxRel < 0 {
			rel = byte(1 + r.relShift)
		}
		r.relShift += len(msgs)
		r.sched(0.02, r.pump)
		seq := r.nextSeq
		r.nextSeq++
		return wire.DataPacket(r.bot, r.Game, seq, rel, r.Ack, msgs)
	}
	if r.idx < len(r.packets) {
		p := r.packets[r.idx]
		need := r.barriers[r.idx]
		if need > 0 && r.joinerPhase < need {
			if r.waitLogged != need {
				r.waitLogged = need
				r.log("[replay] holding host packet %d until joiner sends ReadyProgress(%d,1)", r.idx, need)
			}
			return r.hold(now)
		}
		var missing []string
		for n := range r.gateNeed[r.idx] {
			if !r.gatesPassed[n] {
				missing = append(missing, n)
			}
		}
		if len(missing) > 0 {
			s := strings.Join(missing, ", ")
			if r.gateLogged != s {
				r.gateLogged = s
				r.log("[replay] holding host packet %d until joiner sends %s", r.idx, s)
			}
			return r.hold(now)
		}
		if r.gateLogged != "" {
			r.log("[replay] gate passed; continuing with host packet %d", r.idx)
			r.gateLogged, r.lastSend = "", 0
		}
		if r.delayAfter >= 0 && r.idx == r.delayAfter+1 && len(r.gateTimes) == 0 {
			if r.releaseAt == 0 {
				r.releaseAt = now + postDataReadyDelay
			}
			if now < r.releaseAt {
				return r.hold(now)
			}
		}
		if r.idx == r.startIdx && !r.ctrl07 {
			r.ctrl07 = true
			r.log("[replay] sending control-stream record 07 (game starting) before host packet %d", r.idx)
			r.sched(0.01, r.pump)
			b := []byte{2, 1}
			b = binary.BigEndian.AppendUint32(b, r.bot)
			b = binary.BigEndian.AppendUint32(b, r.Game)
			return append(b, 0, 1, 0, 2, 0, 1, 7)
		}
		prevD := p.d
		if r.idx > 0 {
			prevD = r.packets[r.idx-1].d
		}
		gap := min(max(p.d-prevD, 0), 0.5)
		if r.lastSend != 0 && now-r.lastSend < gap && !(need > 0 && r.waitLogged == need) {
			r.sched(0.02, r.pump)
			return nil
		}
		r.idx++
		r.lastSend = now
		if need > 0 {
			r.log("[replay] joiner reached phase %d; continuing with host packet %d", need, r.idx-1)
		}
		next := 0.02
		if r.idx >= len(r.packets) {
			next = 1.0
		}
		r.sched(next, r.pump)
		seq := r.nextSeq
		r.nextSeq++
		shift := 0
		if r0, n, ok := reliableRange(p.body); ok {
			last := int(r0 + byte(n-1))
			if r.maxRel < 0 || (byte(last-r.maxRel) > 0 && byte(last-r.maxRel) < 128) {
				shift = r.relShift
				r.maxRel = last
			}
		}
		return adapt(p.body, r.bot, r.Game, r.Ack, seq, shift)
	}
	r.sched(1.0, r.pump)
	return r.hb()
}
