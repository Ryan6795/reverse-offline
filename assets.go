// Package assets carries the files the program needs at run time (bot script templates, navigation grids,
// hello ids, the bot-hosts recording), so a release is the executable alone: started outside a project folder it
// unpacks them into its data folder. Per-user files (players.json, panel_settings.json) and developer-only data
// (mcol_paths.json, data/mcol) are deliberately not listed.
package assets

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed config/templates config/bot_script.json
//go:embed data/nav/index.json data/nav/map_*.json
//go:embed data/game/static_hello_ids.json data/game/loadouts.json
//go:embed data/recordings/host_timer7_f2722fd2.log
var files embed.FS

// Extract writes every embedded file that is missing under root and returns how many it wrote.
// Files that exist are never overwritten (they may hold the player's settings or learned characters).
func Extract(root string) (int, error) {
	n := 0
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		dst := filepath.Join(root, filepath.FromSlash(p))
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		b, err := files.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
		n++
		return nil
	})
	return n, err
}
