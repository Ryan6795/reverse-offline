package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reverse-offline/internal/paths"

	"reverse-offline/internal/devtools"
)

func toolsUsage() {
	fmt.Fprintln(os.Stderr, `developer tools (outputs live in data/; players never need these):
  reverse-offline tools pak magics                     group archive entries by their first 4 bytes
  reverse-offline tools pak dump <MAGIC> <dir> [ext]    extract entries starting with MAGIC (e.g. MCOL dir mcol)
  reverse-offline tools mcolpaths                      scene files -> data/nav/mcol_paths.json
  reverse-offline tools navbuild                       collision -> data/nav/map_*.json + index.json
  reverse-offline tools tdb [--methods] <type|0xhash>... describe game types (fields, methods)
options: --game <dir> (Re:Verse install folder, default: Steam library)`)
	os.Exit(2)
}

func tools(args []string) {
	root := findRoot()
	game := devtools.GameDir()
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--game" && i+1 < len(args) {
			game = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	if len(rest) == 0 {
		toolsUsage()
	}
	fail := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	openPak := func() *devtools.Pak {
		p, err := devtools.OpenPak(filepath.Join(game, "re_chunk_000.pak"))
		fail(err)
		return p
	}
	switch rest[0] {
	case "pak":
		if len(rest) < 2 {
			toolsUsage()
		}
		p := openPak()
		defer p.Close()
		switch {
		case rest[1] == "magics":
			p.Magics(os.Stdout)
		case rest[1] == "dump" && len(rest) >= 4:
			ext := "bin"
			if len(rest) >= 5 {
				ext = rest[4]
			}
			n, err := p.Dump(rest[2], rest[3], ext)
			fail(err)
			fmt.Println("extracted", n)
		default:
			toolsUsage()
		}
	case "mcolpaths":
		p := openPak()
		defer p.Close()
		table, err := devtools.MCOLPaths(p, paths.Root(root).MCOL())
		fail(err)
		out := filepath.Join(paths.Root(root).Nav(), "mcol_paths.json")
		fail(devtools.WriteMCOLPaths(table, out))
		matched := 0
		for _, v := range table {
			if v != nil {
				matched++
			}
		}
		fmt.Printf("%d mcol paths, %d matched -> %s\n", len(table), matched, out)
	case "navbuild":
		fail(devtools.BuildMaps(paths.Root(root).MCOL(), paths.Root(root).Nav(), os.Stdout))
	case "tdb":
		methods := false
		var keys []string
		for _, a := range rest[1:] {
			if a == "--methods" {
				methods = true
			} else {
				keys = append(keys, a)
			}
		}
		db, err := devtools.OpenTDB(filepath.Join(game, "Reverse.exe"), paths.Root(root).Game("tdb_methods_runtime.bin"))
		fail(err)
		for _, k := range keys {
			for _, t := range db.Find(k) {
				fmt.Println(db.Describe(t, methods))
			}
		}
	default:
		toolsUsage()
	}
}
