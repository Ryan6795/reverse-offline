# Navigation

Re:Verse ships no navmesh (no AI players). The bots use walkability grids built offline from the game's
character collision.

## Pipeline

```
re_chunk_000.pak ──tools pak dump──▶ data/mcol/*.mcol (909 collision meshes)
scene files (SCN) ──tools mcolpaths──▶ data/nav/mcol_paths.json (path → file)
both ──tools navbuild──▶ data/nav/map_<name>.json + index.json
runtime: internal/nav (A*, line of sight, spots)   used by internal/brain
```
Rebuild (`--game <dir>` if the game isn't in the default Steam library):
```
./reverse-offline tools pak dump MCOL data/mcol mcol   # data/mcol is not in the repo: extract it from your install
./reverse-offline tools mcolpaths
./reverse-offline tools navbuild                           # ~0.2 s
```

## The archive
`re_chunk_000.pak` is KPKA v4 with a plain table of contents: 48-byte entries
`u32 hash_lower, u32 hash_upper, u64 offset, u64 compressed, u64 size, u64 attributes, u64 checksum`;
`attributes & 0xf`: 0 stored, 1 raw deflate, 2 zstd. Files are named only by hash:
`MurmurHash3_x86_32(UTF-16LE(lower("natives/stm/" + path + ".<version>")), seed 0xffffffff)`
(upper-case path for `hash_upper`). Extracted meshes are named `<hash_lower>_<hash_upper>.mcol`. Almost every entry is
zstd-compressed; the reader uses the pure-Go `github.com/klauspost/compress` (compiled in, nothing to install).

## Which files
Scene files contain their resource paths as UTF-16 strings; 909 `.mcol` paths are referenced (mcol version
10019, all matched to archive entries). Each map piece has two versions:
- `*_00ct.mcol` paired with `Phys_Collision_TerrainDefault_CF.cfil`: **terrain/character collision** (used)
- `*_00ce.mcol` paired with `Phys_Collision_EffectDefault_CF.cfil`: effect/bullet collision

Maps are the folders under `Environment/Location/`:

| Grid | Folder | Map |
|---|---|---|
| `map_RE2_st4_Police` | `RE2/st4_Police` | RPD |
| `map_RE3_st01_UpTown` | `RE3/st01_UpTown` | Uptown |
| `map_RE3_st01_Playground` | `RE3/st01_Playground` | Uptown playground section |
| `map_RE7_Chapter3` | `RE7/Chapter3` | Baker house |
| `map_RE8_VL` | `RE8/VL_101..104` | Village |

Props (`SetModel/...`) are placed by scene transforms and are not included yet.

## MCOL layout
```
0x00  'MCOL' header
0x20  'BVHM'   u32 V (vertices) @0x24, u32 T (triangle records) @0x28
0x48  u64 offsets: [0] BVH nodes (0x90), [1] vertices, [2] triangles, ...
nodes      64 B each: bounding box floats + child/leaf index
vertices   2 header rows (vec4), then V × vec4 (x, y, z, w)
triangles  T × 64 B records, record 0 is a dummy:
           u32 0, u32 v0, v1, v2, u32 n0, n1, n2 (neighbour records, 1-based, 0xffffffff none), ...
trailer    surface material names (EmWoodA__EbDefault__ ...); triangle field 9 = material index
```
Reading vertices without skipping the two header rows shifts every index by two and produces junk walls;
that was the cause of all early navmesh failures.

## Grid
0.5 m cells. For every triangle:
- **floor** if its normal points up (`ny ≥ 0.65`): the height at each covered cell centre is recorded. Heights
  are clustered per cell relative to the cluster's lowest height (0.25 m), so stacked floors (stairs under a
  landing, two storeys) stay separate.
- **wall** otherwise (including down-facing ceilings/undersides): cells whose centre lies within 0.3 m (a
  character's radius) of one of the triangle's edges get the triangle's height interval.

A floor at height h is **standable** if no wall interval in its cell overlaps h+0.35…h+1.7 and no other floor
lies 0.35…1.7 m above it. Validation against every position recorded from real players (`data/recordings/trail.jsonl`):
100% of positions have standable floor within one cell.

## Runtime (internal/nav)
- **Map detection**: `Nav.map_at(x, y, z)` picks the grid with floor under you (sticky).
- **Neighbours**: 8 directions, height change ≤ 0.45 m (steps, stairs); diagonals need both side cells.
  Connected components are computed at startup.
- **path(a, b)**: A* then string pulling (keep a waypoint only where walking straight would leave the floor).
- **walkable(a, b)**: samples every 0.25 m stay on connected floor with small height changes.
- **los(a, b)**: every 0.4 m sample of the line must have standable floor within 1.5 m of the line's height;
  a gap in the floor under the line means a wall in between.
- **spots(center, rmin, rmax, near)**: random reachable cells in a ring around a point.
- **block(x, z, seconds)**: temporary obstacle, set when the game stops a bot (props not in the grid).
