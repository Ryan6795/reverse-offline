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

// BOWUserCmd.actionBits: input bits as PlayerBOWControllerThink.isExecuteActionType (0x140f31c70) reads them
// for each EExecuteActionType: WALK is bit 0x1 and WHEEL bit 0x2; NORMAL_ATTACK 0x4, HEAVY_ATTACK 0x8,
// SPECIAL_SKILL 0x10, ULTIMATE_SKILL 0x20, TURN 0x40 and WATCH_TURN 0x80 test their own value; IDLE has no bit.
// While WALK is held the host moves the creature to the command's position (updateServerControl sets
// ForceSyncPosition). Each creature's control table maps R2 to NORMAL_ATTACK, R1 to SPECIAL_SKILL and L1 to
// ULTIMATE_SKILL.
const (
	BowActWalk         = 0x001
	BowActWheel        = 0x002
	BowActNormalAttack = 0x004
	BowActHeavyAttack  = 0x008
	BowActSpecialSkill = 0x010
	BowActUltimate     = 0x020
	BowActTurn         = 0x040
	BowActWatchTurn    = 0x080

	// movement phase bits a real client adds while walking (recorded from the game as a joiner)
	BowMoveStart = 0x8200
	BowMoveLoop  = 0x8400
	BowMoveStop  = 0x8800
)

// BowCmd is one creature command (field semantics in docs/protocol.md).
type BowCmd struct {
	TS                                   uint64
	Pos                                  Vec3
	RotY, Power, Wheel, MoveAngle, Watch float64 // RotY radians; MoveAngle, Watch degrees
	Warp, LookAt, Inhibit                bool
	ActionBits                           uint16
	Aim                                  *Aim
	ShellSync, ShellSpread               uint32
	FireSlur                             float64
	SpeedRate                            float64
}

// Creature (BOWUserCmd) floats go through one decoder (full 0x1411af260, delta 0x1411af390) with a mode per field.
// Full: 3 = i16 of value*2048 (rotationY, movePower, wheelRateTarget, moveSpeedRate), 2 = u16 of (degrees+180)*100
// (moveAngleTarget, watchDirTarget), 0 = i32 of value*2048 byte-masked against 0 (fireSlur).
// Delta: 1 = size class + bytes (rotationY, fireSlur), 3 = the i16 byte-masked against the previous one
// (movePower, wheelRateTarget, moveSpeedRate), 2 = the degree u16 byte-masked against the previous one.
func q16(v float64) uint16 { return uint16(clampI16(math.RoundToEven(v * 2048))) }

func fullF(v float64) []byte { return u16(q16(v)) }

// degU16v is the wire u16 for an angle in degrees.
func degU16v(deg float64) uint16 {
	v := math.Mod(deg+180, 360)
	if v < 0 {
		v += 360
	}
	return uint16(math.Round(v * 100))
}

// degBase is the u16 the game rebuilds from the previous decoded angle (0x14119bfd0, then truncation): the
// float32 round trip can land one below the sent value, and the byte mask must use the game's number.
func degBase(prev uint16) uint16 {
	f := float32(float64(prev)/100 - 180)
	x := float32(float64(f) + 180)
	y := float32(math.Mod(float64(x), 360) * 100)
	return uint16(int32(float64(y)))
}

func (w *writer) deltaF(cur, prev float64) {
	d := cur - prev
	k := cls(d)
	w.class3(k)
	w.out = append(w.out, enc(k, cur, d)...)
}

// EncodeBowWindow encodes 1..5 creature commands -> (bits, bytes). Field order as BOWUserCmd.deserialize
// (0x14127a740 / 0x14127ab60): rotationY, movePower, wheelRateTarget, moveAngleTarget, watchDirTarget, bWarp,
// bIsLookAtActive, bIsInhibitPlayerControl, actionBits, [aim], shellSync, shellSpread, fireSlur, moveSpeedRate.
// RotY is radians; MoveAngle and Watch are degrees.
func EncodeBowWindow(cmds []BowCmd) ([]byte, []byte) {
	w := &writer{out: []byte{byte(len(cmds))}}
	f := &cmds[0]
	w.pb(u64(f.TS), make([]byte, 8))
	for _, v := range f.Pos {
		w.out = append(w.out, f32(v)...)
	}
	w.out = append(w.out, fullF(f.RotY)...)
	w.out = append(w.out, fullF(f.Power)...)
	w.out = append(w.out, fullF(f.Wheel)...)
	w.out = append(w.out, u16(degU16v(f.MoveAngle))...)
	w.out = append(w.out, u16(degU16v(f.Watch))...)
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
	w.pb(u32(uint32(int32(f.FireSlur*2048))), make([]byte, 4))
	w.out = append(w.out, fullF(f.SpeedRate)...)
	prev := f
	for i := 1; i < len(cmds); i++ {
		c := &cmds[i]
		w.pb(u64(c.TS), u64(prev.TS))
		w.out = append(w.out, vecDelta(c.Pos, prev.Pos)...)
		w.deltaF(c.RotY, prev.RotY)
		w.pb(fullF(c.Power), fullF(prev.Power))
		w.pb(fullF(c.Wheel), fullF(prev.Wheel))
		w.pb(u16(degU16v(c.MoveAngle)), u16(degBase(degU16v(prev.MoveAngle))))
		w.pb(u16(degU16v(c.Watch)), u16(degBase(degU16v(prev.Watch))))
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
		w.deltaF(c.FireSlur, prev.FireSlur)
		w.pb(fullF(c.SpeedRate), fullF(prev.SpeedRate))
		prev = c
	}
	return w.packBits(), w.out
}
