// Package usercmd encodes RemotePlayer.UserCmdMsg input windows (survivor SVUserCmd and creature BOWUserCmd),
// reversed from SimpleBitStream / SVUserCmd.serialize (full 0x1412095b0, delta 0x141209ad0) and
// BOWUserCmd.serialize (0x1412a8f50 / 0x1412a9380).
//
// A window carries 1..5 commands: the first in full, the rest as deltas vs the previous one. Two streams: bits
// (LSB-first per byte) and bytes (starting with the command count). Per-byte compare: equal byte -> bit 1;
// different -> bit 0 + the byte. Vector delta: flag byte cx*36+cy*6+cz with classes 0 none, 2/3 one byte
// |d|*2048 (+/-), 4/5 uint16, 1 full float.
package usercmd

import (
	"encoding/binary"
	"math"
)

// Vec3 is a position / aim point.
type Vec3 [3]float64

// Aim is the shot ray: A = point the camera ray hits, B = ray start at the gun.
type Aim struct{ A, B Vec3 }

// Cmd is one survivor command (app.village.network.SVUserCmd; the game's field names are in the comments).
// Vals: rotationY, movePower, watchDirTarget, moveAngleTarget, wheelRateTarget, faceDirTarget (radians/units).
type Cmd struct {
	TS    uint64
	Pos   Vec3
	Vals  [6]float64
	Warp  bool   // bWarp
	Aim   *Aim   // bHold + camShieldPoint / camRayStartPoint
	B85   bool   // bWeaponCritical
	St86  uint16 // petientBits: held orders, Petient* below
	St88  uint16 // precedeBits: one-off orders, Precede* below
	Seq8a uint8  // precedeID: action counter
	St8c  uint16 // skillBits
	V90   uint32 // weaponSync: top byte = magazine
	Shell uint32 // shellSync
	V94   uint32 // shellSpread: spread<<16 | shot value
}

// petientBits: bit (value-1) of app.village.SurvivorDefine.ActionOrder.Petient (INVALID, IDLE, LIGHT_WHEEL, MOVE,
// JOG, HOLD, HOLD_WHEEL, HOLD_WALK, EX_HOLD_WALK, FOCUS_HOLD, HOLD_DODGE, FALL, SKILL_CANCEL, ...).
// Seen from real clients: IDLE alone, JOG alone, HOLD|FOCUS_HOLD (aiming), HOLD_WHEEL|FOCUS_HOLD (frame a shot
// fires). FOCUS_HOLD alone and SKILL_CANCEL alone crash the host.
const (
	PetientIdle      uint16 = 0x0001
	PetientJog       uint16 = 0x0008
	PetientHold      uint16 = 0x0010
	PetientHoldWheel uint16 = 0x0020
	PetientHoldWalk  uint16 = 0x0040 // walking with the gun up
	PetientFocusHold uint16 = 0x0100
)

// precedeBits: bit (value-1) of app.village.SurvivorDefine.ActionOrder.Precede (INVALID, TURN, QUICK_TURN, ATTACK,
// RELOAD, CHANGE_WEAPON, SWITCH_SIGHT, SWITCH_LIGHT, CHANGE_BULLET, STEP_UP, STEP_DOWN, FORCE_EQUIP_KNIFE,
// HOLD_DODGE, ...).
const (
	PrecedeAttack    uint16 = 0x0004
	PrecedeReload    uint16 = 0x0008
	PrecedeHoldDodge uint16 = 0x0800
)

// NewCmd returns a command with the client's default extras.
func NewCmd(ts uint64, pos Vec3, vals [6]float64) Cmd {
	return Cmd{TS: ts, Pos: pos, Vals: vals, St86: PetientIdle, V90: 0x32000223, V94: 0x1f40003c}
}

type writer struct {
	bits []bool
	out  []byte
}

func (w *writer) bit(b bool) { w.bits = append(w.bits, b) }

func (w *writer) pb(cur, base []byte) {
	for i := range cur {
		if cur[i] == base[i] {
			w.bit(true)
		} else {
			w.bit(false)
			w.out = append(w.out, cur[i])
		}
	}
}

func (w *writer) packBits() []byte {
	n := (len(w.bits) + 7) / 8
	b := make([]byte, n)
	for i, v := range w.bits {
		if v {
			b[i/8] |= 1 << uint(i%8)
		}
	}
	return b
}

func u16(v uint16) []byte  { return binary.BigEndian.AppendUint16(nil, v) }
func u32(v uint32) []byte  { return binary.BigEndian.AppendUint32(nil, v) }
func u64(v uint64) []byte  { return binary.BigEndian.AppendUint64(nil, v) }
func f32(v float64) []byte { return binary.BigEndian.AppendUint32(nil, math.Float32bits(float32(v))) }

func cls(d float64) int {
	d2 := d * d
	switch {
	case d2 < 1.421084963300432e-14:
		return 0
	case d2 < 0.015625:
		if d <= 0 {
			return 3
		}
		return 2
	case d2 < 1024.0:
		if d <= 0 {
			return 5
		}
		return 4
	}
	return 1
}

func enc(c int, cur, d float64) []byte {
	switch c {
	case 0:
		return nil
	case 2, 3:
		return []byte{byte(int64(math.Abs(d) * 2048.0))}
	case 4, 5:
		return u16(uint16(int64(math.Abs(d) * 2048.0)))
	}
	return f32(cur)
}

func vecDelta(cur, base Vec3) []byte {
	var c [3]int
	for i := range c {
		c[i] = cls(cur[i] - base[i])
	}
	out := []byte{byte(c[0]*36 + c[1]*6 + c[2])}
	for i := range c {
		out = append(out, enc(c[i], cur[i], cur[i]-base[i])...)
	}
	return out
}

func clampI16(v float64) int16 {
	return int16(max(-32768, min(32767, v)))
}

func (w *writer) extras(c, p *Cmd) {
	w.bit(c.Warp)
	w.bit(c.Aim != nil)
	w.bit(c.B85)
	if p == nil {
		w.pb(u16(c.St86), []byte{0, 0})
		w.pb(u16(c.St88), []byte{0, 0})
		w.out = append(w.out, c.Seq8a)
		w.pb(u16(c.St8c), []byte{0, 0})
		if c.Aim != nil {
			for _, v := range append(c.Aim.A[:], c.Aim.B[:]...) {
				w.out = append(w.out, f32(v)...)
			}
		}
		w.pb(u32(c.V90), make([]byte, 4))
		w.pb(u32(c.Shell), make([]byte, 4))
		w.pb(u32(c.V94), make([]byte, 4))
		return
	}
	w.pb(u16(c.St86), u16(p.St86))
	w.pb(u16(c.St88), u16(p.St88))
	w.pb([]byte{c.Seq8a}, []byte{p.Seq8a})
	w.pb(u16(c.St8c), u16(p.St8c))
	if c.Aim != nil {
		if p.Aim != nil {
			w.out = append(w.out, vecDelta(c.Aim.A, p.Aim.A)...)
			w.out = append(w.out, vecDelta(c.Aim.B, p.Aim.B)...)
		} else {
			for _, v := range append(c.Aim.A[:], c.Aim.B[:]...) {
				w.out = append(w.out, f32(v)...)
			}
		}
	}
	w.pb(u32(c.V90), u32(p.V90))
	w.pb(u32(c.Shell), u32(p.Shell))
	w.pb(u32(c.V94), u32(p.V94))
}

func (w *writer) class3(k int) {
	for s := 2; s >= 0; s-- {
		w.bit((k>>uint(s))&1 != 0)
	}
}

// EncodeWindow encodes 1..5 survivor commands (oldest first) -> (bits, bytes).
func EncodeWindow(cmds []Cmd) ([]byte, []byte) {
	w := &writer{out: []byte{byte(len(cmds))}}
	f := &cmds[0]
	w.pb(u64(f.TS), make([]byte, 8))
	for _, v := range f.Pos {
		w.out = append(w.out, f32(v)...)
	}
	for _, v := range f.Vals {
		w.out = binary.BigEndian.AppendUint16(w.out, uint16(clampI16(math.RoundToEven(v*2048))))
	}
	w.extras(f, nil)
	prev := f
	for i := 1; i < len(cmds); i++ {
		c := &cmds[i]
		w.pb(u64(c.TS), u64(prev.TS))
		w.out = append(w.out, vecDelta(c.Pos, prev.Pos)...)
		for k := 0; k < 6; k++ {
			d := c.Vals[k] - prev.Vals[k]
			cl := cls(d)
			w.class3(cl)
			w.out = append(w.out, enc(cl, c.Vals[k], d)...)
		}
		w.extras(c, prev)
		prev = c
	}
	return w.packBits(), w.out
}

// BOWUserCmd.actionBits: app.village.ThinkControl.EExecuteActionType flags. Each creature's control table
// (PlayerBOWControllerThink.BOWPlayerControlActionTable) maps R2 to NORMAL_ATTACK, R1 to SPECIAL_SKILL and
// L1 to ULTIMATE_SKILL.
const (
	BowActIdle         = 0x001
	BowActWalk         = 0x002
	BowActNormalAttack = 0x004
	BowActHeavyAttack  = 0x008
	BowActSpecialSkill = 0x010
	BowActUltimate     = 0x020
	BowActTurn         = 0x040
	BowActWatchTurn    = 0x080
	BowActWheel        = 0x100
)

// BowCmd is one creature command (field semantics in docs/protocol.md).
type BowCmd struct {
	TS                                   uint64
	Pos                                  Vec3
	RotY, Power, Wheel, MoveAngle, Watch float64 // MoveAngle / Watch in degrees
	Warp, LookAt, Inhibit                bool
	ActionBits                           uint16
	Aim                                  *Aim
	ShellSync, ShellSpread               uint32
	FireSlur                             float64
	SpeedRate                            float64
}

func i16(v float64) []byte { return u16(uint16(clampI16(float64(int64(v * 2048.0))))) }

func degU16(deg float64) []byte {
	v := deg + 180.0
	if v >= 0 {
		v = math.Mod(v, 360.0)
	} else {
		v = 360.0 - math.Mod(math.Abs(v), 360.0)
	}
	return u16(uint16(int64(v * 100.0)))
}

// EncodeBowWindow encodes 1..5 creature commands -> (bits, bytes).
func EncodeBowWindow(cmds []BowCmd) ([]byte, []byte) {
	w := &writer{out: []byte{byte(len(cmds))}}
	f := &cmds[0]
	w.pb(u64(f.TS), make([]byte, 8))
	for _, v := range f.Pos {
		w.out = append(w.out, f32(v)...)
	}
	w.out = append(w.out, i16(f.RotY)...)
	w.out = append(w.out, i16(f.Power)...)
	w.out = append(w.out, i16(f.Wheel)...)
	w.out = append(w.out, degU16(f.MoveAngle)...)
	w.out = append(w.out, degU16(f.Watch)...)
	w.bit(f.Warp)
	w.bit(f.LookAt)
	w.bit(f.Inhibit)
	w.pb(u16(f.ActionBits), []byte{0, 0})
	if f.LookAt && f.Aim != nil {
		for _, v := range append(f.Aim.A[:], f.Aim.B[:]...) {
			w.out = append(w.out, f32(v)...)
		}
	}
	w.pb(u32(f.ShellSync), make([]byte, 4))
	w.pb(u32(f.ShellSpread), make([]byte, 4))
	w.pb(u32(uint32(int32(f.FireSlur*2048.0))), make([]byte, 4))
	w.out = append(w.out, i16(f.SpeedRate)...)
	prev := f
	for i := 1; i < len(cmds); i++ {
		c := &cmds[i]
		w.pb(u64(c.TS), u64(prev.TS))
		w.out = append(w.out, vecDelta(c.Pos, prev.Pos)...)
		d := c.RotY - prev.RotY
		k := cls(d)
		w.class3(k)
		w.out = append(w.out, enc(k, c.RotY, d)...)
		w.pb(i16(c.Power), i16(prev.Power))
		w.pb(i16(c.Wheel), i16(prev.Wheel))
		w.pb(degU16(c.MoveAngle), degU16(prev.MoveAngle))
		w.pb(degU16(c.Watch), degU16(prev.Watch))
		w.bit(c.Warp)
		w.bit(c.LookAt)
		w.bit(c.Inhibit)
		w.pb(u16(c.ActionBits), u16(prev.ActionBits))
		if c.LookAt && c.Aim != nil {
			if prev.LookAt && prev.Aim != nil {
				w.out = append(w.out, vecDelta(c.Aim.A, prev.Aim.A)...)
				w.out = append(w.out, vecDelta(c.Aim.B, prev.Aim.B)...)
			} else {
				for _, v := range append(c.Aim.A[:], c.Aim.B[:]...) {
					w.out = append(w.out, f32(v)...)
				}
			}
		}
		w.pb(u32(c.ShellSync), u32(prev.ShellSync))
		w.pb(u32(c.ShellSpread), u32(prev.ShellSpread))
		d = c.FireSlur - prev.FireSlur
		k = cls(d)
		w.class3(k)
		w.out = append(w.out, enc(k, c.FireSlur, d)...)
		w.pb(i16(c.SpeedRate), i16(prev.SpeedRate))
		prev = c
	}
	return w.packBits(), w.out
}
