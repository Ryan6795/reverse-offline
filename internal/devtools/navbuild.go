package devtools

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Walkability grids from the game's terrain collision (see docs/navigation.md).
const (
	cell  = 0.5
	upNY  = 0.65
	wallR = 0.3 // character capsule radius: a wall on a cell border blocks both cells
)

// Mesh is one collision mesh.
type Mesh struct {
	V [][3]float64
	T [][3]int
}

// LoadMCOL reads an MCOL/BVHM file: vertices start 32 bytes after the vertex offset (2 header rows);
// triangle record 0 is a dummy.
func LoadMCOL(path string) (*Mesh, error) {
	d, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(d) < 0x78 || string(d[0x20:0x24]) != "BVHM" {
		return nil, fmt.Errorf("not BVHM")
	}
	nv := int(binary.LittleEndian.Uint32(d[0x24:]))
	nt := int(binary.LittleEndian.Uint32(d[0x28:]))
	vo := binary.LittleEndian.Uint64(d[0x48+8:])
	to := binary.LittleEndian.Uint64(d[0x48+16:])
	if vo+32+uint64(nv)*16 > uint64(len(d)) || to+uint64(nt)*64 > uint64(len(d)) {
		return nil, fmt.Errorf("truncated")
	}
	m := &Mesh{}
	for i := 0; i < nv; i++ {
		o := int(vo) + 32 + i*16
		var v [3]float64
		for k := 0; k < 3; k++ {
			v[k] = float64(math.Float32frombits(binary.LittleEndian.Uint32(d[o+4*k:])))
		}
		m.V = append(m.V, v)
	}
	for i := 1; i < nt; i++ {
		o := int(to) + i*64
		t := [3]int{int(binary.LittleEndian.Uint32(d[o+4:])), int(binary.LittleEndian.Uint32(d[o+8:])),
			int(binary.LittleEndian.Uint32(d[o+12:]))}
		if t[0] >= nv || t[1] >= nv || t[2] >= nv {
			return nil, fmt.Errorf("index out of range")
		}
		m.T = append(m.T, t)
	}
	return m, nil
}

type key struct{ x, z int }

func fl(v float64) int { return int(math.Floor(v)) }

// Rasterize turns meshes into standable floor heights per 0.5 m cell.
func Rasterize(meshes []*Mesh) map[key][]float64 {
	floors := map[key][]float64{}
	walls := map[key][][2]float64{}
	for _, m := range meshes {
		for _, t := range m.T {
			A, B, C := m.V[t[0]], m.V[t[1]], m.V[t[2]]
			e1 := [3]float64{B[0] - A[0], B[1] - A[1], B[2] - A[2]}
			e2 := [3]float64{C[0] - A[0], C[1] - A[1], C[2] - A[2]}
			n := [3]float64{e1[1]*e2[2] - e1[2]*e2[1], e1[2]*e2[0] - e1[0]*e2[2], e1[0]*e2[1] - e1[1]*e2[0]}
			ln := math.Sqrt(n[0]*n[0] + n[1]*n[1] + n[2]*n[2])
			if !(ln > 1e-9) {
				continue
			}
			ny := n[1] / ln
			if ny <= -upNY {
				ny = 0 // down-facing (ceilings/undersides) -> walls
			}
			x0, x1 := math.Min(A[0], math.Min(B[0], C[0])), math.Max(A[0], math.Max(B[0], C[0]))
			z0, z1 := math.Min(A[2], math.Min(B[2], C[2])), math.Max(A[2], math.Max(B[2], C[2]))
			ix0, ix1, iz0, iz1 := fl(x0/cell), fl(x1/cell), fl(z0/cell), fl(z1/cell)
			if (ix1-ix0+1)*(iz1-iz0+1) > 40000 {
				continue
			}
			if ny >= upNY {
				d00 := (B[0]-A[0])*(C[2]-A[2]) - (C[0]-A[0])*(B[2]-A[2])
				if math.Abs(d00) < 1e-12 {
					continue
				}
				any := false
				for ix := ix0; ix <= ix1; ix++ {
					X := (float64(ix) + 0.5) * cell
					for iz := iz0; iz <= iz1; iz++ {
						Z := (float64(iz) + 0.5) * cell
						l1 := ((X-A[0])*(C[2]-A[2]) - (C[0]-A[0])*(Z-A[2])) / d00
						l2 := ((B[0]-A[0])*(Z-A[2]) - (X-A[0])*(B[2]-A[2])) / d00
						if l1 >= -1e-6 && l2 >= -1e-6 && l1+l2 <= 1+1e-6 {
							any = true
							floors[key{ix, iz}] = append(floors[key{ix, iz}], A[1]+l1*(B[1]-A[1])+l2*(C[1]-A[1]))
						}
					}
				}
				if !any { // tiny triangle: credit the cell of its centroid
					cx, cz := (A[0]+B[0]+C[0])/3, (A[2]+B[2]+C[2])/3
					k := key{fl(cx / cell), fl(cz / cell)}
					floors[k] = append(floors[k], (A[1]+B[1]+C[1])/3)
				}
				continue
			}
			y0, y1 := math.Min(A[1], math.Min(B[1], C[1])), math.Max(A[1], math.Max(B[1], C[1]))
			cells := map[key]bool{}
			for _, e := range [3][2][3]float64{{A, B}, {B, C}, {C, A}} {
				px, pz, qx, qz := e[0][0], e[0][2], e[1][0], e[1][2]
				L2 := (qx-px)*(qx-px) + (qz-pz)*(qz-pz)
				for ix := fl((math.Min(px, qx) - wallR) / cell); ix <= fl((math.Max(px, qx)+wallR)/cell); ix++ {
					for iz := fl((math.Min(pz, qz) - wallR) / cell); iz <= fl((math.Max(pz, qz)+wallR)/cell); iz++ {
						cx, cz := (float64(ix)+0.5)*cell, (float64(iz)+0.5)*cell
						u := 0.0
						if L2 >= 1e-12 {
							u = math.Max(0, math.Min(1, ((cx-px)*(qx-px)+(cz-pz)*(qz-pz))/L2))
						}
						dx, dz := px+(qx-px)*u-cx, pz+(qz-pz)*u-cz
						if dx*dx+dz*dz < wallR*wallR {
							cells[key{ix, iz}] = true
						}
					}
				}
			}
			for k := range cells {
				walls[k] = append(walls[k], [2]float64{y0, y1})
			}
		}
	}
	out := map[key][]float64{}
	for k, hs := range floors {
		sort.Float64s(hs)
		var merged []float64
		start := math.NaN()
		for _, h := range hs { // cluster relative to the cluster's lowest height
			if math.IsNaN(start) || h-start > 0.25 {
				merged = append(merged, h)
				start = h
			} else {
				merged[len(merged)-1] = math.Max(merged[len(merged)-1], h)
			}
		}
		var stand []float64
		for _, h := range merged {
			blocked := false
			for _, w := range walls[k] {
				if w[0] < h+1.7 && w[1] > h+0.35 {
					blocked = true
					break
				}
			}
			for _, h2 := range merged {
				if h2-h > 0.35 && h2-h < 1.7 {
					blocked = true
					break
				}
			}
			if !blocked {
				stand = append(stand, round2(h))
			}
		}
		if len(stand) > 0 {
			out[k] = stand
		}
	}
	return out
}

func round2(h float64) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(h, 'f', 2, 64), 64)
	return v
}

// BuildMaps builds one grid per map from mcol_paths.json (terrain collision *_00ct.mcol).
func BuildMaps(mcolDir, navDir string, w io.Writer) error {
	b, err := os.ReadFile(filepath.Join(navDir, "mcol_paths.json"))
	if err != nil {
		return err
	}
	var table map[string]*string
	if err := json.Unmarshal(b, &table); err != nil {
		return err
	}
	groups := map[string][]string{}
	var gpaths []string
	for p := range table {
		gpaths = append(gpaths, p)
	}
	sort.Strings(gpaths)
	for _, p := range gpaths {
		f := table[p]
		q := strings.Split(p, "/")
		if f == nil || len(q) <= 4 || q[0] != "Environment" || q[1] != "Location" || !strings.HasSuffix(strings.ToLower(p), "ct.mcol") {
			continue
		}
		name := q[2] + "_" + q[3]
		if q[2] == "RE8" {
			name = "RE8_VL"
		}
		groups[name] = append(groups[name], *f)
	}
	var names []string
	for n := range groups {
		names = append(names, n)
	}
	sort.Strings(names)
	var index []map[string]any
	for _, name := range names {
		var meshes []*Mesh
		mn := [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)}
		mx := [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
		tris := 0
		for _, f := range groups[name] {
			m, err := LoadMCOL(filepath.Join(mcolDir, f))
			if err != nil || len(m.T) == 0 {
				continue
			}
			meshes = append(meshes, m)
			tris += len(m.T)
			for _, v := range m.V {
				for k := 0; k < 3; k++ {
					mn[k], mx[k] = math.Min(mn[k], v[k]), math.Max(mx[k], v[k])
				}
			}
		}
		floors := Rasterize(meshes)
		fm := make(map[string][]float64, len(floors))
		for k, v := range floors {
			fm[fmt.Sprintf("%d,%d", k.x, k.z)] = v
		}
		file := "map_" + name + ".json"
		bbox := [][3]float64{mn, mx}
		out, _ := json.Marshal(map[string]any{"name": name, "cell": cell, "bbox": bbox, "files": groups[name], "floors": fm})
		if err := os.WriteFile(filepath.Join(navDir, file), out, 0o644); err != nil {
			return err
		}
		index = append(index, map[string]any{"name": name, "file": file, "bbox": bbox, "cells": len(fm)})
		fmt.Fprintf(w, "%s: %d files, %d tris, %d standable cells\n", file, len(meshes), tris, len(fm))
	}
	out, _ := json.MarshalIndent(index, "", " ")
	return os.WriteFile(filepath.Join(navDir, "index.json"), out, 0o644)
}
