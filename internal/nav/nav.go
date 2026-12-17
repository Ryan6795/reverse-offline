// Package nav does runtime navigation over the walkability grids built from the game's collision
// (data/nav/map_<name>.json, reverse-offline tools navbuild): 0.5 m cells, each with the heights of its standable floors.
package nav

import (
	"container/heap"
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Step is the largest height change between neighbouring cells (steps, stairs).
const Step = 0.45

type cellKey struct{ X, Z int }

// Node is a standable floor: cell + floor index.
type Node struct {
	X, Z int
	L    int
}

// Vec is a world position (x, y, z).
type Vec [3]float64

var neigh = [8][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}, {1, 1}, {1, -1}, {-1, 1}, {-1, -1}}

// Map is one map's grid.
type Map struct {
	Name    string
	cell    float64
	floors  map[cellKey][]float64
	mu      sync.Mutex
	blocked map[cellKey]time.Time
	comp    map[Node]int
}

func load(path string) (*Map, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var d struct {
		Name   string               `json:"name"`
		Cell   float64              `json:"cell"`
		Floors map[string][]float64 `json:"floors"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	m := &Map{Name: d.Name, cell: d.Cell, floors: make(map[cellKey][]float64, len(d.Floors)), blocked: map[cellKey]time.Time{}}
	for k, hs := range d.Floors {
		x, z, ok := strings.Cut(k, ",")
		if !ok {
			continue
		}
		xi, _ := strconv.Atoi(x)
		zi, _ := strconv.Atoi(z)
		m.floors[cellKey{xi, zi}] = hs
	}
	return m, nil
}

func (m *Map) cellOf(x, z float64) (int, int) {
	return int(math.Floor(x / m.cell)), int(math.Floor(z / m.cell))
}

func (m *Map) centre(ix, iz int) (float64, float64) {
	return (float64(ix) + 0.5) * m.cell, (float64(iz) + 0.5) * m.cell
}

func (m *Map) layer(ix, iz int, y, tol float64) int {
	hs := m.floors[cellKey{ix, iz}]
	if len(hs) == 0 {
		return -1
	}
	best := 0
	for i := range hs {
		if math.Abs(hs[i]-y) < math.Abs(hs[best]-y) {
			best = i
		}
	}
	if math.Abs(hs[best]-y) <= tol {
		return best
	}
	return -1
}

// NodeAt finds the nearest standable node to a point (search radius in cells, height tolerance).
func (m *Map) NodeAt(p Vec, radius int, tol float64) (Node, bool) {
	cx, cz := m.cellOf(p[0], p[2])
	var best Node
	bd := math.Inf(1)
	found := false
	for r := 0; r <= radius; r++ {
		for dx := -r; dx <= r; dx++ {
			for dz := -r; dz <= r; dz++ {
				if max(abs(dx), abs(dz)) != r {
					continue
				}
				hs := m.floors[cellKey{cx + dx, cz + dz}]
				for i, h := range hs {
					if math.Abs(h-p[1]) > tol {
						continue
					}
					px, pz := m.centre(cx+dx, cz+dz)
					d := (px-p[0])*(px-p[0]) + (pz-p[2])*(pz-p[2]) + (h-p[1])*(h-p[1])
					if d < bd {
						best, bd, found = Node{cx + dx, cz + dz, i}, d, true
					}
				}
			}
		}
		if found {
			return best, true
		}
	}
	return Node{}, false
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// HasFloor reports standable floor within one cell of p near its height.
func (m *Map) HasFloor(p Vec, tol float64) bool {
	cx, cz := m.cellOf(p[0], p[2])
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			if m.layer(cx+dx, cz+dz, p[1], tol) >= 0 {
				return true
			}
		}
	}
	return false
}

// FloorY is the floor height under p closest to its height.
func (m *Map) FloorY(p Vec) (float64, bool) {
	n, ok := m.NodeAt(p, 2, 2.0)
	if !ok {
		return 0, false
	}
	return m.floors[cellKey{n.X, n.Z}][n.L], true
}

// Pos is a node's world position.
func (m *Map) Pos(n Node) Vec {
	x, z := m.centre(n.X, n.Z)
	return Vec{x, m.floors[cellKey{n.X, n.Z}][n.L], z}
}

func (m *Map) free(ix, iz int, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.blocked[cellKey{ix, iz}]
	return !ok || u.Before(now)
}

func (m *Map) neighbours(n Node, now time.Time, ignoreBlocks bool, fn func(Node, float64)) {
	h := m.floors[cellKey{n.X, n.Z}][n.L]
	for _, d := range neigh {
		jx, jz := n.X+d[0], n.Z+d[1]
		hs := m.floors[cellKey{jx, jz}]
		if len(hs) == 0 || (!ignoreBlocks && !m.free(jx, jz, now)) {
			continue
		}
		diag := d[0] != 0 && d[1] != 0
		for lj, h2 := range hs {
			if math.Abs(h2-h) > Step {
				continue
			}
			if diag && (m.layer(n.X+d[0], n.Z, h, Step) < 0 || m.layer(n.X, n.Z+d[1], h, Step) < 0) {
				continue
			}
			w := 1.0
			if diag {
				w = 1.4142
			}
			fn(Node{jx, jz, lj}, w+math.Abs(h2-h))
		}
	}
}

// BuildComponents computes connected areas (done once at load).
func (m *Map) BuildComponents() {
	m.comp = make(map[Node]int)
	id := 0
	for k, hs := range m.floors {
		for li := range hs {
			s := Node{k.X, k.Z, li}
			if _, ok := m.comp[s]; ok {
				continue
			}
			id++
			m.comp[s] = id
			stack := []Node{s}
			for len(stack) > 0 {
				u := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				m.neighbours(u, time.Time{}, true, func(v Node, _ float64) {
					if _, ok := m.comp[v]; !ok {
						m.comp[v] = id
						stack = append(stack, v)
					}
				})
			}
		}
	}
}

type qItem struct {
	f, g float64
	n    Node
}
type pq []qItem

func (h pq) Len() int           { return len(h) }
func (h pq) Less(i, j int) bool { return h[i].f < h[j].f }
func (h pq) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *pq) Push(x any)        { *h = append(*h, x.(qItem)) }
func (h *pq) Pop() any          { o := *h; x := o[len(o)-1]; *h = o[:len(o)-1]; return x }

// Path finds A* waypoints from a to b (straightened); nil if unreachable.
func (m *Map) Path(a, b Vec) []Vec {
	s, ok1 := m.NodeAt(a, 3, 1.2)
	g, ok2 := m.NodeAt(b, 3, 1.2)
	if !ok1 || !ok2 || m.comp[s] != m.comp[g] {
		return nil
	}
	now := time.Now()
	cost := map[Node]float64{s: 0}
	prev := map[Node]Node{}
	open := &pq{{0, 0, s}}
	seen := 0
	for open.Len() > 0 {
		it := heap.Pop(open).(qItem)
		if it.n == g {
			break
		}
		if c, ok := cost[it.n]; ok && it.g > c {
			continue
		}
		seen++
		if seen > 60000 {
			return nil
		}
		m.neighbours(it.n, now, false, func(v Node, w float64) {
			nd := it.g + w
			if c, ok := cost[v]; !ok || nd < c {
				cost[v], prev[v] = nd, it.n
				heap.Push(open, qItem{nd + math.Hypot(float64(v.X-g.X), float64(v.Z-g.Z)), nd, v})
			}
		})
	}
	if _, ok := cost[g]; !ok {
		return nil
	}
	nodes := []Node{g}
	for u := g; u != s; {
		u = prev[u]
		nodes = append(nodes, u)
	}
	pts := []Vec{a}
	for i := len(nodes) - 2; i >= 1; i-- {
		pts = append(pts, m.Pos(nodes[i]))
	}
	pts = append(pts, m.Pos(g))
	return m.smooth(pts)
}

func (m *Map) smooth(pts []Vec) []Vec {
	if len(pts) <= 2 {
		return pts[1:]
	}
	var out []Vec
	for i := 0; i < len(pts)-1; {
		j := len(pts) - 1
		for j > i+1 && !m.Walkable(pts[i], pts[j]) {
			j--
		}
		out = append(out, pts[j])
		i = j
	}
	return out
}

// Walkable: walking straight a->b keeps standable, unblocked floor under every 0.25 m sample.
func (m *Map) Walkable(a, b Vec) bool {
	d := math.Hypot(b[0]-a[0], b[2]-a[2])
	n := max(1, int(d/0.25))
	y := a[1]
	now := time.Now()
	for i := 1; i <= n; i++ {
		t := float64(i) / float64(n)
		x, z := a[0]+(b[0]-a[0])*t, a[2]+(b[2]-a[2])*t
		ix, iz := m.cellOf(x, z)
		li := m.layer(ix, iz, y, Step)
		if li < 0 || !m.free(ix, iz, now) {
			return false
		}
		y = m.floors[cellKey{ix, iz}][li]
	}
	return true
}

// LOS: line of sight between two chest-height points; every 0.4 m sample must have standable floor within
// 1.5 m of the line's height (walls make cells unstandable, so a gap in the floor under the line blocks it).
func (m *Map) LOS(a, b Vec) bool {
	d := math.Hypot(b[0]-a[0], b[2]-a[2])
	n := max(1, int(d/0.4))
	for i := 1; i < n; i++ {
		t := float64(i) / float64(n)
		x, y, z := a[0]+(b[0]-a[0])*t, a[1]+(b[1]-a[1])*t, a[2]+(b[2]-a[2])*t
		ix, iz := m.cellOf(x, z)
		ok := false
		for _, h := range m.floors[cellKey{ix, iz}] {
			if y-h > -1.5 && y-h < 1.5 {
				ok = true
				break
			}
		}
		if !ok {
			for _, dd := range neigh[:4] {
				if m.layer(ix+dd[0], iz+dd[1], y, 1.5) >= 0 {
					ok = true
					break
				}
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// Spots returns up to k random reachable standable points rmin..rmax (xz) from center, in near's area.
func (m *Map) Spots(center Vec, rmin, rmax float64, near *Vec, k int) []Vec {
	cx, cz := m.cellOf(center[0], center[2])
	comp := -1
	if near != nil {
		if n, ok := m.NodeAt(*near, 3, 1.2); ok {
			comp = m.comp[n]
		}
	}
	r := int(rmax/m.cell) + 1
	var out []Vec
	for try := 0; try < k*6 && len(out) < k; try++ {
		ix, iz := cx+rand.IntN(2*r+1)-r, cz+rand.IntN(2*r+1)-r
		hs := m.floors[cellKey{ix, iz}]
		if len(hs) == 0 {
			continue
		}
		li := rand.IntN(len(hs))
		px, pz := m.centre(ix, iz)
		dd := math.Hypot(px-center[0], pz-center[2])
		if dd < rmin || dd > rmax || math.Abs(hs[li]-center[1]) > 6 {
			continue
		}
		if comp >= 0 && m.comp[Node{ix, iz, li}] != comp {
			continue
		}
		out = append(out, Vec{px, hs[li], pz})
	}
	return out
}

// Block marks a cell temporarily blocked (the game stopped a bot there: a prop not in the grid).
func (m *Map) Block(x, z float64, d time.Duration) {
	ix, iz := m.cellOf(x, z)
	m.mu.Lock()
	m.blocked[cellKey{ix, iz}] = time.Now().Add(d)
	m.mu.Unlock()
}

// Nav holds every map grid.
type Nav struct {
	Maps    []*Map
	mu      sync.Mutex
	current *Map
}

// Load reads <dir>/index.json and every listed grid, and builds connectivity.
func Load(dir string) *Nav {
	n := &Nav{}
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return n
	}
	var idx []struct {
		File string `json:"file"`
	}
	json.Unmarshal(b, &idx)
	var wg sync.WaitGroup
	maps := make([]*Map, len(idx))
	for i, e := range idx {
		wg.Add(1)
		go func(i int, f string) {
			defer wg.Done()
			if m, err := load(filepath.Join(dir, f)); err == nil {
				m.BuildComponents()
				maps[i] = m
			}
		}(i, e.File)
	}
	wg.Wait()
	for _, m := range maps {
		if m != nil {
			n.Maps = append(n.Maps, m)
		}
	}
	return n
}

// MapAt picks the map with floor under p (sticky while the current one still fits).
func (n *Nav) MapAt(p Vec) *Map {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.current != nil && n.current.HasFloor(p, 0.6) {
		return n.current
	}
	for _, m := range n.Maps {
		if m.HasFloor(p, 0.6) {
			n.current = m
			return m
		}
	}
	return nil
}
