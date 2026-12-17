// Package brain is the bots' behaviour in host mode: positioning around the host player on the map's
// walkability grid, spreading out, line of sight, burst fire, dodge rolls and catching up.
// Engine yaw convention: forward = (sin yaw, cos yaw) in (x, z).
package brain

import (
	"container/heap"
	"math"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"reverse-offline/internal/nav"
)

const (
	link    = 2.2 // m: trail points closer than this are connected (fallback graph)
	nodeGap = 1.2 // m: min spacing of recorded trail points
)

// Config is the bot behaviour (config/bot_script.json "usercmd_synth").
type Config struct {
	Speed, Near, Far, Catchup, Warp                             float64
	AimConeDeg, RollChance, DodgeCooldown, ShootRange, FireRate float64
	Burst                                                       [2]int
	BurstPause, Reaction                                        [2]float64
	TurnRate, Spread, MissChance, Spacing, RoamChance           float64
	Shoot                                                       bool
	// MoveShoot: keep walking a path while the gun is up (at AimSpeed) instead of stopping to shoot.
	MoveShoot bool
	AimSpeed  float64 // m/s while aiming
	// Lead: s of host movement to aim ahead of a moving host. AimTrack: how fast the aim follows its target (1/s).
	// Memory: s a bot stays alert after losing sight of the host, so it fires without a new reaction delay
	// when the host peeks again.
	Lead, AimTrack, Memory float64
}

// Defaults match the Python defaults.
func Defaults() Config {
	return Config{Speed: 3.7, Near: 8, Far: 15, Catchup: 24, Warp: 150, AimConeDeg: 9, RollChance: 0.55,
		DodgeCooldown: 2.5, ShootRange: 22, FireRate: 3, Burst: [2]int{2, 4}, BurstPause: [2]float64{1.5, 4},
		Reaction: [2]float64{0.6, 1.0}, TurnRate: 7, Spread: 0.9, MissChance: 0.55, Spacing: 9, RoamChance: 0.3, Shoot: true,
		MoveShoot: true, AimSpeed: 1.8, Lead: 0.2, AimTrack: 14, Memory: 2}
}

// FromMap overlays values from a JSON object.
func FromMap(m map[string]any) Config {
	c := Defaults()
	f := func(k string, dst *float64) {
		if v, ok := m[k].(float64); ok {
			*dst = v
		}
	}
	f("speed", &c.Speed)
	f("near", &c.Near)
	f("far", &c.Far)
	f("catchup", &c.Catchup)
	f("warp", &c.Warp)
	f("aim_cone_deg", &c.AimConeDeg)
	f("roll_chance", &c.RollChance)
	f("dodge_cooldown", &c.DodgeCooldown)
	f("shoot_range", &c.ShootRange)
	f("fire_rate", &c.FireRate)
	f("turn_rate", &c.TurnRate)
	f("spread", &c.Spread)
	f("miss_chance", &c.MissChance)
	f("spacing", &c.Spacing)
	f("roam_chance", &c.RoamChance)
	f("aim_speed", &c.AimSpeed)
	f("lead", &c.Lead)
	f("aim_track", &c.AimTrack)
	f("memory", &c.Memory)
	pair := func(k string) ([2]float64, bool) {
		a, ok := m[k].([]any)
		if !ok || len(a) < 2 {
			return [2]float64{}, false
		}
		x, ok1 := a[0].(float64)
		y, ok2 := a[1].(float64)
		return [2]float64{x, y}, ok1 && ok2
	}
	if p, ok := pair("burst"); ok {
		c.Burst = [2]int{int(p[0]), int(p[1])}
	}
	if p, ok := pair("burst_pause"); ok {
		c.BurstPause = p
	}
	if p, ok := pair("reaction"); ok {
		c.Reaction = p
	}
	if v, ok := m["shoot"].(bool); ok {
		c.Shoot = v
	}
	if v, ok := m["move_shoot"].(bool); ok {
		c.MoveShoot = v
	}
	return c
}

// Host is the host player's state.
type Host struct {
	X, Y, Z, Yaw float64
	HasYaw       bool
}

// Action is what the bot does this tick.
type Action struct {
	Pos               *nav.Vec // nil: waiting for the body's real position
	Body, Look        float64
	Moving            bool
	MoveYaw           float64     // direction of travel (differs from Body while walking with the gun up)
	Aim               *[2]nav.Vec // (target point, ray start)
	Firing, Shot      bool
	Rolling, RollEdge bool
}

// team registry: every brain's position and goal, so bots spread out.
var (
	teamMu sync.Mutex
	team   = map[*Brain]teamEntry{}
	goals  = map[*Brain][2]float64{}
)

type teamEntry struct {
	x, y, z, t float64
}

// Brain is one bot's behaviour state.
type Brain struct {
	c          Config
	Navs       *nav.Nav
	Map        *nav.Map
	Shooting   bool
	Melee      bool    // creature form: chase the host instead of keeping shooting distance
	MeleeSpeed float64 // m/s while chasing (0 = the survivor speed)
	MeleeStop  float64 // m from the host where the chase stops (0 = 1.2); it resumes 1 m further out
	chasing    bool
	Reloading  bool // set while the magazine reloads
	State      string
	LOS        bool
	pos        *nav.Vec
	ground     *float64
	until      float64
	path       []nav.Vec
	lastDodge  float64
	rollT0     *float64
	rollDir    float64
	rollOff    bool
	strafeTill float64
	strafeDir  float64
	burstLeft  int
	nextShot   float64
	nextBurst  float64
	moveYaw    float64
	body, y    *float64
	losT       float64
	seenSince  *float64
	lostAt     float64     // when line of sight was lost (0: in sight, or forgotten)
	hostPrev   *[4]float64 // last distinct host position (x, y, z) and when it was seen
	hostVel    nav.Vec     // smoothed host velocity, m/s
	lastHost   *[2]float64
	graceUntil float64
	aimOff     nav.Vec
	aimPt      *nav.Vec
	wasFiring  bool
	gunUp      bool // the gun was up last tick: walk at AimSpeed
	side       float64
	roamUntil  float64
	nextPlan   float64
	mapT       float64
	blocked    float64
	now        float64
	// fallback trail graph
	nodes  []nav.Vec
	adj    []map[int]bool
	banned map[int]float64
}

// New creates a brain.
func New(c Config, navs *nav.Nav) *Brain {
	teamMu.Lock()
	n := len(team)
	b := &Brain{c: c, Navs: navs, Shooting: c.Shoot, State: "hold", lastDodge: -99, losT: -1,
		side: math.Mod(float64(n)*2.1, 2*math.Pi), mapT: -9, banned: map[int]float64{}}
	team[b] = teamEntry{t: -1e9}
	teamMu.Unlock()
	return b
}

// Reset forgets the body position (new body: wait for its real position).
func (b *Brain) Reset() {
	b.pos, b.y, b.path, b.Reloading = nil, nil, nil, false
}

func wrap(a float64) float64 {
	a = math.Mod(a+math.Pi, 2*math.Pi)
	if a < 0 {
		a += 2 * math.Pi
	}
	return a - math.Pi
}

func yawTo(dx, dz float64) float64 { return math.Atan2(dx, dz) }

func uniform(a, b float64) float64 { return a + rand.Float64()*(b-a) }

func dist2(ax, az, bx, bz float64) float64 { return math.Hypot(ax-bx, az-bz) }

// ---- fallback trail graph

func (b *Brain) addNode(p nav.Vec) {
	if n := len(b.nodes); n > 0 && dist2(p[0], p[2], b.nodes[n-1][0], b.nodes[n-1][2]) < nodeGap {
		return
	}
	i := len(b.nodes)
	b.nodes = append(b.nodes, p)
	b.adj = append(b.adj, map[int]bool{})
	if i > 0 {
		b.adj[i][i-1], b.adj[i-1][i] = true, true
	}
	for j := max(0, i-400); j < i-1; j++ {
		q := b.nodes[j]
		if math.Abs(q[1]-p[1]) < 1 && dist2(q[0], q[2], p[0], p[2]) < link {
			b.adj[i][j], b.adj[j][i] = true, true
		}
	}
}

func (b *Brain) nearest(x, z float64) int {
	best, bd := 0, math.Inf(1)
	for i, p := range b.nodes {
		if d := (p[0]-x)*(p[0]-x) + (p[2]-z)*(p[2]-z); d < bd {
			best, bd = i, d
		}
	}
	return best
}

func (b *Brain) ok(i int) bool { u, has := b.banned[i]; return !has || u < b.now }

type fItem struct {
	d float64
	n int
}
type fpq []fItem

func (h fpq) Len() int           { return len(h) }
func (h fpq) Less(i, j int) bool { return h[i].d < h[j].d }
func (h fpq) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *fpq) Push(x any)        { *h = append(*h, x.(fItem)) }
func (h *fpq) Pop() any          { o := *h; x := o[len(o)-1]; *h = o[:len(o)-1]; return x }

func (b *Brain) planTrail(goal int) []int {
	start, bd := -1, math.Inf(1)
	for i, p := range b.nodes {
		if !b.ok(i) {
			continue
		}
		if d := (p[0]-b.pos[0])*(p[0]-b.pos[0]) + (p[2]-b.pos[2])*(p[2]-b.pos[2]); d < bd {
			start, bd = i, d
		}
	}
	if start < 0 {
		start = b.nearest(b.pos[0], b.pos[2])
	}
	dist := map[int]float64{start: 0}
	prev := map[int]int{}
	h := &fpq{{0, start}}
	for h.Len() > 0 {
		it := heap.Pop(h).(fItem)
		if it.n == goal {
			break
		}
		if d, ok := dist[it.n]; ok && it.d > d {
			continue
		}
		for v := range b.adj[it.n] {
			if !b.ok(v) && v != goal {
				continue
			}
			p, q := b.nodes[it.n], b.nodes[v]
			nd := it.d + math.Sqrt((p[0]-q[0])*(p[0]-q[0])+(p[1]-q[1])*(p[1]-q[1])+(p[2]-q[2])*(p[2]-q[2]))
			if d, ok := dist[v]; !ok || nd < d {
				dist[v], prev[v] = nd, it.n
				heap.Push(h, fItem{nd, v})
			}
		}
	}
	if _, ok := dist[goal]; !ok {
		return []int{start}
	}
	path := []int{goal}
	for u := goal; u != start; {
		u = prev[u]
		path = append(path, u)
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path
}

func (b *Brain) plan(goal nav.Vec) []nav.Vec {
	if b.Map != nil {
		if p := b.Map.Path(*b.pos, goal); len(p) > 0 {
			return p
		}
	}
	if len(b.nodes) == 0 {
		return nil
	}
	var out []nav.Vec
	for _, i := range b.planTrail(b.nearest(goal[0], goal[2])) {
		out = append(out, b.nodes[i])
	}
	return out
}

// ring: how far from the host the bot wants to stand, how often it roams and its spacing from other bots.
func (b *Brain) ring() (near, far, roam, spacing float64) {
	if b.Melee {
		return 0.8, 2.2, 0, 1.5
	}
	return b.c.Near, b.c.Far, b.c.RoamChance, b.c.Spacing
}

func (b *Brain) pickSpot(hx, hz, hy float64) nav.Vec {
	if b.Map != nil {
		host := nav.Vec{hx, hy, hz}
		near, far, roamChance, spacing := b.ring()
		roam := rand.Float64() < roamChance && b.now > b.roamUntil+8
		if roam {
			b.roamUntil = b.now + uniform(12, 25)
		}
		rmin, rmax := near, far
		if roam {
			rmin, rmax = 18, 35
		}
		cs := b.Map.Spots(host, rmin, rmax, b.pos, 40)
		if len(cs) > 0 {
			if !roam {
				var good []nav.Vec
				for _, p := range cs {
					if b.Map.LOS(nav.Vec{p[0], p[1] + 1.4, p[2]}, nav.Vec{hx, hy + 1.4, hz}) {
						good = append(good, p)
					}
				}
				if len(good) > 0 {
					cs = good
				}
			}
			teamMu.Lock()
			var mates [][2]float64
			for k, e := range team {
				if k != b && b.now-e.t < 3 {
					mates = append(mates, [2]float64{e.x, e.z})
					if g, ok := goals[k]; ok {
						mates = append(mates, g)
					}
				}
			}
			teamMu.Unlock()
			score := func(p nav.Vec) float64 {
				sc := dist2(p[0], p[2], b.pos[0], b.pos[2]) * 0.3
				for _, m := range mates {
					if dm := dist2(p[0], p[2], m[0], m[1]); dm < spacing {
						sc += (spacing - dm) * 8
					}
				}
				sc += math.Abs(wrap(math.Atan2(p[0]-hx, p[2]-hz)-b.side)) * 2.5
				return sc + uniform(0, 2)
			}
			scores := make([]float64, len(cs))
			for i, p := range cs {
				scores[i] = score(p)
			}
			best := 0
			for i := range cs {
				if scores[i] < scores[best] {
					best = i
				}
			}
			teamMu.Lock()
			goals[b] = [2]float64{cs[best][0], cs[best][2]}
			teamMu.Unlock()
			return cs[best]
		}
		return *b.pos
	}
	near, far, _, _ := b.ring()
	var cands []int
	for i, p := range b.nodes {
		if d := dist2(p[0], p[2], hx, hz); d >= near && d <= far {
			cands = append(cands, i)
		}
	}
	if len(cands) == 0 {
		for i := max(0, len(b.nodes)-30); i < len(b.nodes); i++ {
			cands = append(cands, i)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		pi, pj := b.nodes[cands[i]], b.nodes[cands[j]]
		return dist2(pi[0], pi[2], b.pos[0], b.pos[2]) < dist2(pj[0], pj[2], b.pos[0], b.pos[2])
	})
	n := max(3, len(cands)/3)
	if n > len(cands) {
		n = len(cands)
	}
	return b.nodes[cands[rand.IntN(n)]]
}

func (b *Brain) stepTo(x, z, dt, speed float64) bool {
	dx, dz := x-b.pos[0], z-b.pos[2]
	d := math.Hypot(dx, dz)
	if d < 1e-6 {
		return true
	}
	b.moveYaw = yawTo(dx, dz)
	k := math.Min(1, speed*dt/d)
	b.pos[0] += dx * k
	b.pos[2] += dz * k
	return d <= speed*dt+0.05
}

func (b *Brain) followPath(dt, speed float64) bool {
	for len(b.path) > 0 {
		n := b.path[0]
		if b.stepTo(n[0], n[2], dt, speed) {
			b.path = b.path[1:]
			continue
		}
		return true
	}
	return false
}

func (b *Brain) safeDir(yaw float64) bool {
	if b.Map != nil {
		to := nav.Vec{b.pos[0] + math.Sin(yaw)*2.5, b.pos[1], b.pos[2] + math.Cos(yaw)*2.5}
		return b.Map.Walkable(*b.pos, to)
	}
	for i := max(0, len(b.nodes)-300); i < len(b.nodes); i++ {
		p := b.nodes[i]
		dx, dz := p[0]-b.pos[0], p[2]-b.pos[2]
		if d := math.Hypot(dx, dz); d > 1 && d < 3.5 && math.Abs(wrap(yawTo(dx, dz)-yaw)) < 0.6 {
			return true
		}
	}
	return false
}

func (b *Brain) lineOfSight(hx, hy, hz float64) bool {
	if b.Map != nil {
		return b.Map.LOS(nav.Vec{b.pos[0], b.pos[1] + 1.4, b.pos[2]}, nav.Vec{hx, hy + 1.4, hz})
	}
	x0, z0, y0 := b.pos[0], b.pos[2], b.pos[1]
	d := math.Hypot(hx-x0, hz-z0)
	n := max(1, int(d))
	recent := b.nodes[max(0, len(b.nodes)-500):]
	for i := 1; i < n; i++ {
		t := float64(i) / float64(n)
		x, z, y := x0+(hx-x0)*t, z0+(hz-z0)*t, y0+(hy-y0)*t
		found := false
		for _, p := range recent {
			if (p[0]-x)*(p[0]-x)+(p[2]-z)*(p[2]-z) < 4 && math.Abs(p[1]-y) < 2 {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func clampf(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// trackHost keeps a smoothed estimate of the host's velocity. The host position arrives less often than the
// bot ticks, so the velocity is measured between distinct positions; a jump (respawn) resets it.
func (b *Brain) trackHost(now, hx, hy, hz float64) {
	p := b.hostPrev
	if p == nil || dist2(hx, hz, p[0], p[2]) > 15 {
		b.hostPrev, b.hostVel = &[4]float64{hx, hy, hz, now}, nav.Vec{}
		return
	}
	el := now - p[3]
	if hx == p[0] && hz == p[2] {
		if el > 0.3 { // no new position for a while: the host stood still
			b.hostVel, p[3] = nav.Vec{}, now
		}
		return
	}
	if el <= 0 {
		return
	}
	vx, vz := (hx-p[0])/el, (hz-p[2])/el
	if sp := math.Hypot(vx, vz); sp > 7 { // faster than a survivor runs: clamp
		vx, vz = vx*7/sp, vz*7/sp
	}
	b.hostVel[0] += (vx - b.hostVel[0]) * 0.5
	b.hostVel[2] += (vz - b.hostVel[2]) * 0.5
	b.hostPrev = &[4]float64{hx, hy, hz, now}
}

// Step advances one tick. resolved is the bot's position as the host simulates it (nil if unknown): the host
// runs collision for remote players, so a growing gap to the commanded position means the bot hit something.
func (b *Brain) Step(now, dt float64, h Host, resolved *nav.Vec) Action {
	var a Action
	b.now = now
	if b.pos != nil {
		teamMu.Lock()
		team[b] = teamEntry{b.pos[0], b.pos[1], b.pos[2], now}
		teamMu.Unlock()
	}
	hx, hy, hz := h.X, h.Y, h.Z
	b.addNode(nav.Vec{hx, hy, hz})
	if now-b.mapT > 1 && b.Navs != nil {
		b.mapT = now
		b.Map = b.Navs.MapAt(nav.Vec{hx, hy, hz})
	}
	if b.pos == nil {
		if resolved == nil {
			return a
		}
		p := *resolved
		b.pos = &p
	}
	if resolved != nil {
		gap := math.Hypot(b.pos[0]-resolved[0], b.pos[2]-resolved[2])
		if gap > 1 {
			b.blocked += dt
		} else {
			b.blocked = 0
		}
		if b.blocked > 0.4 || gap > 4 {
			p := *resolved
			b.pos = &p
			ax, az := resolved[0]+math.Sin(b.moveYaw)*0.6, resolved[2]+math.Cos(b.moveYaw)*0.6
			if b.Map != nil {
				b.Map.Block(ax, az, 25*time.Second)
			} else if len(b.nodes) > 0 {
				b.banned[b.nearest(ax, az)] = now + 25
			}
			b.path, b.blocked, b.strafeTill = nil, 0, 0
			b.State, b.until = "hold", now+uniform(0.3, 1)
		}
		if b.y == nil {
			y := resolved[1]
			b.y = &y
		} else {
			*b.y += clampf(resolved[1]-*b.y, -3*dt, 3*dt)
		}
	}
	dist := math.Hypot(hx-b.pos[0], hz-b.pos[2])
	if dist > b.c.Warp {
		p := b.pickSpot(hx, hz, hy)
		b.pos, b.path = &p, nil
		dist = math.Hypot(hx-b.pos[0], hz-b.pos[2])
	}
	aimedAt := h.HasYaw && dist < 40 &&
		math.Abs(wrap(yawTo(b.pos[0]-hx, b.pos[2]-hz)-h.Yaw)) < b.c.AimConeDeg*math.Pi/180

	// with the gun up a survivor walks, it doesn't run
	speed := b.c.Speed
	if b.c.MoveShoot && b.gunUp {
		speed = b.c.AimSpeed
	}
	moving := false
	if aimedAt && !b.Melee && now-b.lastDodge > b.c.DodgeCooldown && b.rollT0 == nil {
		b.lastDodge = now
		base := yawTo(hx-b.pos[0], hz-b.pos[2])
		sides := []float64{base - math.Pi/2, base + math.Pi/2}
		if rand.IntN(2) == 0 {
			sides[0], sides[1] = sides[1], sides[0]
		}
		for _, s := range sides {
			if b.safeDir(s) {
				b.burstLeft, b.wasFiring = 0, false
				if rand.Float64() < b.c.RollChance {
					t := now
					b.rollT0, b.rollDir, b.rollOff = &t, s, false
					a.RollEdge = true
				} else {
					b.strafeTill, b.strafeDir = now+uniform(0.4, 0.9), s
				}
				break
			}
		}
	}
	switch {
	case b.Melee:
		// chase: re-plan to where the host is now a few times a second and stop just short of it
		b.rollT0, b.strafeTill, b.State = nil, 0, "chase"
		stop := b.MeleeStop
		if stop <= 0 {
			stop = 1.2
		}
		if !b.chasing {
			stop++ // standing: let the host get a little further before following again
		}
		b.chasing = dist > stop
		if b.chasing {
			if now >= b.nextPlan || len(b.path) == 0 {
				b.nextPlan = now + 0.3
				b.path = b.plan(nav.Vec{hx, hy, hz})
			}
			if b.MeleeSpeed > 0 {
				speed = b.MeleeSpeed
			}
			moving = b.followPath(dt, speed)
		} else {
			b.path = nil
			// too close for the distance it should keep (just after a hit): back off, if there is room
			if away := yawTo(b.pos[0]-hx, b.pos[2]-hz); b.MeleeStop > 2 && dist < b.MeleeStop-1.5 && b.safeDir(away) {
				b.stepTo(b.pos[0]+math.Sin(away), b.pos[2]+math.Cos(away), dt, speed*0.6)
				moving = true
			}
		}
	case b.rollT0 != nil:
		t := now - *b.rollT0
		if t <= 0.5 {
			b.stepTo(b.pos[0]+math.Sin(b.rollDir), b.pos[2]+math.Cos(b.rollDir), dt, 5)
			a.Rolling, moving = t <= 0.2, true
			if t > 0.2 && !b.rollOff {
				b.rollOff, a.RollEdge = true, true
			}
		} else {
			b.rollT0, b.path = nil, nil
		}
	case now < b.strafeTill:
		b.stepTo(b.pos[0]+math.Sin(b.strafeDir), b.pos[2]+math.Cos(b.strafeDir), dt, b.c.Speed)
		moving, b.path = true, nil
	case !b.c.MoveShoot && b.wasFiring && dist <= b.c.Catchup:
		moving = false // stand still to finish the burst
	case dist > b.c.Catchup && now > b.roamUntil:
		if (len(b.path) == 0 && now >= b.nextPlan) || b.State != "catchup" {
			b.nextPlan, b.State = now+1, "catchup"
			b.path = b.plan(b.pickSpot(hx, hz, hy))
		}
		moving = b.followPath(dt, speed)
		if !moving {
			b.State, b.until = "hold", now+uniform(2.5, 6)
		}
	case b.State == "relocate":
		moving = b.followPath(dt, speed)
		if !moving {
			b.State, b.until = "hold", now+uniform(2.5, 6)
		}
	default:
		if b.State != "hold" {
			b.State, b.until = "hold", now+uniform(2.5, 6)
		}
		roaming := now < b.roamUntil
		near, far, _, _ := b.ring()
		if now > b.until || dist < near*0.6 || (dist > far*1.3 && !roaming) {
			b.State = "relocate"
			b.path = b.plan(b.pickSpot(hx, hz, hy))
		}
	}

	// fairness: respawn grace (host jumped far), line of sight + reaction before shooting
	if b.lastHost != nil && dist2(hx, hz, b.lastHost[0], b.lastHost[1]) > 15 {
		b.graceUntil, b.seenSince = now+5, nil
	}
	b.lastHost = &[2]float64{hx, hz}
	b.trackHost(now, hx, hy, hz)
	if now-b.losT > 0.2 {
		b.losT = now
		b.LOS = dist < b.c.ShootRange && b.lineOfSight(hx, hy, hz)
	}
	if b.LOS {
		b.lostAt = 0
		if b.seenSince == nil {
			s := now + uniform(b.c.Reaction[0], b.c.Reaction[1])
			b.seenSince = &s
		}
	} else if b.seenSince != nil {
		// stay alert for a moment: a host peeking back out is fired at without a fresh reaction delay
		if b.lostAt == 0 {
			b.lostAt = now
		}
		if now-b.lostAt > b.c.Memory {
			b.seenSince, b.lostAt = nil, 0
		}
	}
	canShoot := b.Shooting && b.LOS && b.seenSince != nil && now >= *b.seenSince && now >= b.graceUntil &&
		b.rollT0 == nil && !b.Reloading && (!moving || b.wasFiring || (b.c.MoveShoot && now >= b.strafeTill))
	look := yawTo(hx-b.pos[0], hz-b.pos[2])
	b.wasFiring = false
	if canShoot {
		if b.burstLeft <= 0 && now > b.nextBurst {
			b.burstLeft = b.c.Burst[0] + rand.IntN(max(1, b.c.Burst[1]-b.c.Burst[0]+1))
			sp := b.c.Spread
			if rand.Float64() < b.c.MissChance {
				ang, r := uniform(0, 2*math.Pi), uniform(1.2, 2.2)
				b.aimOff = nav.Vec{math.Cos(ang) * r, uniform(-0.3, 0.4), math.Sin(ang) * r}
			} else {
				b.aimOff = nav.Vec{uniform(-sp, sp), uniform(-0.3, 0.3), uniform(-sp, sp)}
			}
		}
		// aim where the host is going, not where it was
		lx, lz := b.hostVel[0]*b.c.Lead, b.hostVel[2]*b.c.Lead
		target := nav.Vec{hx + lx + b.aimOff[0], hy + 1.1 + b.aimOff[1], hz + lz + b.aimOff[2]}
		if b.aimPt == nil {
			t := target
			b.aimPt = &t
		}
		k := math.Min(1, b.c.AimTrack*dt)
		for i := 0; i < 3; i++ {
			b.aimPt[i] += (target[i] - b.aimPt[i]) * k
		}
		fx, fz := math.Sin(look), math.Cos(look)
		eye := nav.Vec{b.pos[0] + fx*0.5 - fz*0.3, b.pos[1] + 1.35, b.pos[2] + fz*0.5 + fx*0.3}
		a.Aim = &[2]nav.Vec{*b.aimPt, eye}
		if b.burstLeft > 0 {
			a.Firing, b.wasFiring = true, true
			if now >= b.nextShot {
				a.Shot = true
				b.burstLeft--
				b.nextShot = now + 1/b.c.FireRate
				if b.burstLeft <= 0 {
					b.nextBurst = now + uniform(b.c.BurstPause[0], b.c.BurstPause[1])
				}
			}
		} else if now < b.nextBurst-0.6 {
			a.Aim, b.aimPt = nil, nil
		}
	} else {
		b.burstLeft, b.aimPt = 0, nil
	}

	// height: host-resolved when available, else the grid's floor, else the trail
	switch {
	case resolved != nil:
		b.pos[1] = *b.y
	case b.Map != nil:
		if fy, ok := b.Map.FloorY(*b.pos); ok {
			if b.y == nil {
				b.y = &fy
			} else {
				*b.y += clampf(fy-*b.y, -3*dt, 3*dt)
			}
			b.pos[1] = *b.y
		}
	case len(b.nodes) > 0:
		near := b.nodes[b.nearest(b.pos[0], b.pos[2])]
		ty := hy
		if b.ground != nil {
			ty = *b.ground
		}
		if dist2(near[0], near[2], b.pos[0], b.pos[2]) < 2.5 {
			ty = near[1]
		}
		if b.y == nil {
			b.y = &ty
		} else {
			*b.y += clampf(ty-*b.y, -2*dt, 2*dt)
		}
		b.pos[1] = *b.y
	}

	want := b.moveYaw
	if a.Aim != nil || !moving {
		want = look
	}
	if b.body == nil {
		b.body = &want
	} else {
		*b.body = wrap(*b.body + clampf(wrap(want-*b.body), -b.c.TurnRate*dt, b.c.TurnRate*dt))
	}
	b.gunUp = a.Aim != nil
	p := *b.pos
	a.Pos, a.Body, a.Look, a.Moving, a.MoveYaw = &p, *b.body, look, moving, b.moveYaw
	return a
}
