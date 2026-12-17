// Package tracker reads every player body's position from the running game (small targeted reads only - bulk
// memory scanning crashes the game). The host's game never sends its own position over the network, so the
// bots need this. Chain (RE Engine, addresses for image base 0x140000000, rebased to the actual module base):
// network object list [[0x147c4ed88]+0x50]+0x180038 bucket 86, chain +0x20 -> RGO object named
// 'obj_RemoteSlot_<slot><life>_<n>' (name UTF-16 at +0x5e, prefix at +0x54) -> +0x10 GameObject ->
// +0x18 Transform -> +0x30 position (3 floats), +0x40 rotation quaternion.
package tracker

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reverse-offline/internal/paths"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"reverse-offline/internal/bots"
	"reverse-offline/internal/logx"
)

const imageBase = 0x140000000

// process is the platform's memory access to the game.
type process interface {
	Read(addr uint64, n int) []byte
	Alive() bool
	Close()
	Base() uint64
	PID() int
}

type mem struct {
	p    process
	base uint64
}

func (m *mem) rd(a uint64, n int) []byte { return m.p.Read(a, n) }

func (m *mem) q(a uint64) uint64 {
	b := m.rd(a, 8)
	if len(b) != 8 {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}

func (m *mem) ws(a uint64) string {
	b := m.rd(a, 96)
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		c := binary.LittleEndian.Uint16(b[i:])
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return string(utf16.Decode(u))
}

var rgo = []byte{'R', 0, 'G', 0, 'O', 0}

type obj struct {
	n    int
	addr uint64
	name string
}

func (m *mem) findAll() map[int]obj {
	tbl := m.q(m.q(m.base+(0x147c4ed88-imageBase)) + 0x50) // image-relative 0x7c4ed88
	best := map[int]obj{}
	o := m.q(tbl + 86*8 + 0x180038)
	for guard := 0; o != 0 && guard < 5000; guard++ {
		name := m.ws(o + 0x5e)
		if strings.HasPrefix(name, "obj_RemoteSlot_") && len(name) >= 17 && string(m.rd(o+0x54, 6)) == string(rgo) {
			slot, err1 := strconv.Atoi(name[15:17])
			n, err2 := strconv.Atoi(name[strings.LastIndex(name, "_")+1:])
			if err1 == nil && err2 == nil {
				if b, ok := best[slot]; !ok || n > b.n {
					best[slot] = obj{n, o, name}
				}
			}
		}
		o = m.q(o + 0x20)
	}
	return best
}

func (m *mem) transform(o uint64) uint64 { return m.q(m.q(o+0x10) + 0x18) }

func (m *mem) pos(o uint64) ([3]float64, bool) {
	b := m.rd(m.transform(o)+0x30, 12)
	var v [3]float64
	if len(b) != 12 {
		return v, false
	}
	for i := range v {
		f := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:])))
		if math.IsNaN(f) || math.Abs(f) >= 5000 {
			return v, false
		}
		v[i] = f
	}
	return v, true
}

// Tracker publishes the latest positions.
type Tracker struct {
	root   string
	latest atomic.Pointer[bots.Positions]
	at     atomic.Int64
}

// Latest returns the newest snapshot (nil if none in the last 3 s).
func (t *Tracker) Latest() *bots.Positions {
	if time.Since(time.Unix(0, t.at.Load())) > 3*time.Second {
		return nil
	}
	return t.latest.Load()
}

// Start runs the tracker in the background; it waits for the game and follows restarts.
func Start(root string) *Tracker {
	t := &Tracker{root: root}
	go t.run()
	return t
}

func logf(f string, a ...any) { logx.Log("tracker", f, a...) }

func (t *Tracker) run() {
	var lastTrail time.Time
	for {
		p, err := openGame()
		if err != nil || p == nil {
			time.Sleep(2 * time.Second)
			continue
		}
		m := &mem{p: p, base: p.Base()}
		if m.base == 0 {
			m.base = imageBase
		}
		logf("tracking game pid %d (module base %#x)", p.PID(), m.base)
		var slots map[int]obj
		var lastScan time.Time
		var hostName string
		for p.Alive() {
			now := time.Now()
			if slots == nil || now.Sub(lastScan) > 3*time.Second {
				lastScan = now
				slots = m.findAll()
				if h, ok := slots[0]; ok && h.name != hostName {
					hostName = h.name
					logf("host body: %s", h.name)
				}
			}
			host, ok := slots[0]
			if ok {
				if hp, ok := m.pos(host.addr); ok {
					rec := &bots.Positions{X: hp[0], Y: hp[1], Z: hp[2], Slots: map[int]bots.SlotPos{}}
					if qb := m.rd(m.transform(host.addr)+0x40, 16); len(qb) == 16 {
						qy := float64(math.Float32frombits(binary.LittleEndian.Uint32(qb[4:])))
						qw := float64(math.Float32frombits(binary.LittleEndian.Uint32(qb[12:])))
						rec.Yaw, rec.HasYaw = 2*math.Atan2(qy, qw), true
					}
					for sl, o := range slots {
						if pp, ok := m.pos(o.addr); ok {
							rec.Slots[sl] = bots.SlotPos{X: pp[0], Y: pp[1], Z: pp[2], Name: o.name}
						}
					}
					t.latest.Store(rec)
					t.at.Store(now.UnixNano())
					t.write(rec, now)
					if now.Sub(lastTrail) >= 500*time.Millisecond {
						lastTrail = now
						t.trail(rec, now)
					}
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		p.Close()
		logf("game exited; waiting for it to start again")
	}
}

func r2(v float64) float64 { return math.Round(v*100) / 100 }

func (t *Tracker) write(r *bots.Positions, now time.Time) {
	slots := map[string]any{}
	for k, v := range r.Slots {
		slots[strconv.Itoa(k)] = map[string]any{"x": v.X, "y": v.Y, "z": v.Z, "name": v.Name}
	}
	rec := map[string]any{"x": r.X, "y": r.Y, "z": r.Z, "t": float64(now.UnixNano()) / 1e9, "slots": slots}
	if r.HasYaw {
		rec["yaw"] = r.Yaw
	}
	b, _ := json.Marshal(rec)
	p := paths.Root(t.root).Logs("host_pos.json")
	os.WriteFile(p+".tmp", b, 0o644)
	os.Rename(p+".tmp", p)
}

func (t *Tracker) trail(r *bots.Positions, now time.Time) {
	pts := [][3]float64{{r2(r.X), r2(r.Y), r2(r.Z)}}
	for k, v := range r.Slots {
		if k != 0 {
			pts = append(pts, [3]float64{r2(v.X), r2(v.Y), r2(v.Z)})
		}
	}
	b, _ := json.Marshal(map[string]any{"t": math.Round(float64(now.UnixNano())/1e8) / 10, "p": pts})
	f, err := os.OpenFile(paths.Root(t.root).Trail(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintln(f, string(b))
		f.Close()
	}
}

// GameRunning reports whether Reverse.exe is running.
func GameRunning() bool {
	p, err := openGame()
	if err != nil {
		return true // found but not readable
	}
	if p == nil {
		return false
	}
	p.Close()
	return true
}
