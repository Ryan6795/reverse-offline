// Package setup is the one-click install: find the game through Steam, put the achievement blocker in its
// folder, create the shortcuts and launch the game pointed at this server (so no Steam launch option is needed).
//
// Game-folder files (names are historic, the DLL reads rebe_mock.ini):
//
//	steam_api64.dll        the blocker (scripts/steamblock), in front of
//	steam_api64_o.dll      the game's original
//	.rebe-mock-steamblock  marker: the two files above were arranged by us
//	rebe_mock.ini          [steam] block_achievements=1|0
//	rebe_achievements.log  written by the blocker
package setup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"reverse-offline/scripts/steamblock"
)

const (
	AppID        = "1236300"
	ShortcutName = "Re-Verse Offline" // ':' is not allowed in file names
	gameExe      = "Reverse.exe"
	defaultDir   = "Resident Evil ReVerse"
	dllName      = "steam_api64.dll"
	origName     = "steam_api64_o.dll"
	markerName   = ".rebe-mock-steamblock"
	iniName      = "rebe_mock.ini"
	logName      = "rebe_achievements.log"
	iniText      = "[steam]\r\n; 1 = block Steam achievement unlocks (default), 0 = allow\r\nblock_achievements=1\r\n"
)

// Blocker states.
const (
	BlockerInstalled = "installed"
	BlockerOutdated  = "outdated" // an older build of the blocker
	BlockerRemoved   = "removed"  // Steam's "verify game files" put the original back
	BlockerMissing   = "missing"
	BlockerBroken    = "broken" // blocker present, the original it forwards to is gone
)

// Status is what the control panel shows.
type Status struct {
	Supported bool   `json:"supported"` // one-click setup exists on this OS
	Game      string `json:"game"`      // game folder, "" when not found
	GameError string `json:"game_error,omitempty"`
	Blocker   string `json:"blocker"`
	Shortcut  bool   `json:"shortcut"`
}

var vdfPath = regexp.MustCompile(`(?m)^\s*"path"\s+"([^"]*)"`)
var vdfInstallDir = regexp.MustCompile(`(?m)^\s*"installdir"\s+"([^"]*)"`)

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// libraries lists the Steam library folders (the Steam folder itself first).
func libraries(steam string) []string {
	libs := []string{steam}
	b, err := os.ReadFile(filepath.Join(steam, "steamapps", "libraryfolders.vdf"))
	if err != nil {
		return libs
	}
	for _, m := range vdfPath.FindAllStringSubmatch(string(b), -1) {
		p := filepath.Clean(strings.ReplaceAll(m[1], `\\`, `\`))
		dup := false
		for _, l := range libs {
			dup = dup || strings.EqualFold(l, p)
		}
		if !dup {
			libs = append(libs, p)
		}
	}
	return libs
}

// gameIn is the game folder inside one library, "" when the game is not there.
func gameIn(lib string) string {
	dir := defaultDir
	if b, err := os.ReadFile(filepath.Join(lib, "steamapps", "appmanifest_"+AppID+".acf")); err == nil {
		if m := vdfInstallDir.FindSubmatch(b); m != nil && len(m[1]) > 0 {
			dir = string(m[1])
		}
	}
	g := filepath.Join(lib, "steamapps", "common", dir)
	if exists(filepath.Join(g, gameExe)) {
		return g
	}
	return ""
}

// GameDir finds the Re:Verse install folder in any Steam library.
func GameDir() (string, error) {
	steam := steamDir()
	if steam == "" || !exists(steam) {
		return "", errors.New("Steam was not found on this PC")
	}
	for _, lib := range libraries(steam) {
		if g := gameIn(lib); g != "" {
			return g, nil
		}
	}
	return "", errors.New("Resident Evil Re:Verse is not installed in any Steam library")
}

// CheckGameDir validates a folder given by hand.
func CheckGameDir(dir string) error {
	if !exists(filepath.Join(dir, gameExe)) {
		return fmt.Errorf("%s is not in %q", gameExe, dir)
	}
	return nil
}

// isBlocker tells our wrapper from the game's own DLL: only the wrapper refers to steam_api64_o.
func isBlocker(dll []byte) bool { return bytes.Contains(dll, []byte("steam_api64_o.")) }

// BlockerState inspects the game folder.
func BlockerState(game string) string {
	cur, err := os.ReadFile(filepath.Join(game, dllName))
	switch {
	case err != nil:
		return BlockerMissing
	case !isBlocker(cur):
		if exists(filepath.Join(game, markerName)) {
			return BlockerRemoved
		}
		return BlockerMissing
	case !exists(filepath.Join(game, origName)):
		return BlockerBroken
	case bytes.Equal(cur, steamblock.DLL):
		return BlockerInstalled
	}
	return BlockerOutdated
}

func hint(err error) error {
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w (close the game; if it is closed, run this as administrator)", err)
	}
	return err
}

// InstallBlocker puts the blocker in front of the game's steam_api64.dll, or updates/repairs it.
// The game must not be running.
func InstallBlocker(game string) (string, error) {
	dll, orig, marker := filepath.Join(game, dllName), filepath.Join(game, origName), filepath.Join(game, markerName)
	cur, err := os.ReadFile(dll)
	if err != nil {
		return "", fmt.Errorf("cannot read the game's %s: %w", dllName, err)
	}
	msg := "installed (the game's original is kept as " + origName + ")"
	if isBlocker(cur) {
		if !exists(orig) {
			return "", fmt.Errorf("the game's original %s is missing: run \"Verify integrity of game files\" in Steam, then install again", dllName)
		}
		if bytes.Equal(cur, steamblock.DLL) {
			msg = "already installed"
		} else {
			msg = "updated"
		}
	} else {
		// cur is the game's own DLL: it becomes steam_api64_o.dll
		if exists(orig) {
			if !exists(marker) {
				return "", fmt.Errorf("%s already exists in the game folder and was not put there by reverse-offline - not touching it", origName)
			}
			// ours, left over from before Steam restored the original
			if err := os.Remove(orig); err != nil {
				return "", hint(err)
			}
			msg = "reinstalled (Steam had restored the original)"
		}
		if err := os.Rename(dll, orig); err != nil {
			return "", hint(err)
		}
	}
	if !bytes.Equal(cur, steamblock.DLL) {
		if err := os.WriteFile(dll, steamblock.DLL, 0o644); err != nil {
			if !isBlocker(cur) {
				os.Rename(orig, dll) // put the game's DLL back
			}
			return "", hint(err)
		}
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		return "", hint(err)
	}
	if ini := filepath.Join(game, iniName); !exists(ini) {
		if err := os.WriteFile(ini, []byte(iniText), 0o644); err != nil {
			return "", hint(err)
		}
	}
	return msg, nil
}

// UninstallBlocker restores the game's original steam_api64.dll and removes our files from the game folder.
func UninstallBlocker(game string) (string, error) {
	dll, orig, marker := filepath.Join(game, dllName), filepath.Join(game, origName), filepath.Join(game, markerName)
	if !exists(marker) {
		return "was not installed", nil
	}
	cur, err := os.ReadFile(dll)
	switch {
	case err == nil && !isBlocker(cur):
		os.Remove(orig) // Steam already restored the original; ours is a stale copy
	case exists(orig):
		if err == nil {
			if err := os.Remove(dll); err != nil {
				return "", hint(err)
			}
		}
		if err := os.Rename(orig, dll); err != nil {
			return "", hint(err)
		}
	default:
		return "", fmt.Errorf("%s is missing: run \"Verify integrity of game files\" in Steam to restore the game", origName)
	}
	for _, n := range []string{markerName, iniName, logName} {
		os.Remove(filepath.Join(game, n))
	}
	return "removed (the game's original " + dllName + " is back)", nil
}

// Check reports the setup state for the panel.
func Check() Status {
	st := Status{Supported: Supported, Blocker: BlockerMissing}
	if !Supported {
		return st
	}
	game, err := GameDir()
	if err != nil {
		st.GameError = err.Error()
		return st
	}
	st.Game, st.Blocker = game, BlockerState(game)
	for _, l := range shortcutFiles() {
		st.Shortcut = st.Shortcut || exists(l)
	}
	return st
}

// Install is the whole one-click setup. exe is this program, game "" = find it through Steam.
// block is the player's choice: true puts the achievement blocker in the game folder, false leaves the game's
// files alone (and removes a blocker installed earlier), so achievements unlock as usual.
// It returns the lines to show; err is set when a step failed (the lines up to it are still returned).
//
// keepIn is set for a lone download (the per-user data folder): a copy of exe is kept there and the shortcuts
// point at that copy, so the download can be moved or deleted. "" = the shortcuts point at exe where it is.
func Install(exe, keepIn, game string, block, gameRunning bool) (lines []string, err error) {
	if !Supported {
		return nil, errors.New("one-click setup is only available on Windows (see scripts/linux)")
	}
	if installed := filepath.Join(keepIn, "reverse-offline.exe"); keepIn != "" && !sameFile(exe, installed) {
		if err := copyFile(exe, installed); err != nil {
			return nil, fmt.Errorf("cannot copy the program to %s (if a reverse-offline server or panel is running from there, stop it first): %w", keepIn, err)
		}
		lines = append(lines, "Program:      "+installed)
		exe = installed
	}
	if game == "" {
		if game, err = GameDir(); err != nil {
			return nil, fmt.Errorf("%w. If it is installed somewhere unusual: reverse-offline setup --game \"<game folder>\"", err)
		}
	} else if err = CheckGameDir(game); err != nil {
		return nil, err
	}
	lines = append(lines, "Game:         "+game)
	ours := exists(filepath.Join(game, markerName))
	switch st := BlockerState(game); {
	case block && st == BlockerInstalled:
		lines = append(lines, "Achievements: blocked (blocker already installed)")
	case !block && !ours:
		lines = append(lines, "Achievements: allowed (game files untouched)")
	case gameRunning:
		return lines, errors.New("Re:Verse is running - close the game, then run setup again")
	case block:
		msg, err := InstallBlocker(game)
		if err != nil {
			return lines, fmt.Errorf("achievement blocker: %w", err)
		}
		lines = append(lines, "Achievements: blocked - blocker "+msg)
	default:
		msg, err := UninstallBlocker(game)
		if err != nil {
			return lines, fmt.Errorf("achievement blocker: %w", err)
		}
		lines = append(lines, "Achievements: allowed - blocker "+msg)
	}
	made, err := createShortcuts(exe, filepath.Join(game, gameExe))
	if err != nil {
		return lines, fmt.Errorf("shortcuts: %w", err)
	}
	lines = append(lines, "Shortcuts:    "+strings.Join(made, ", ")+" (\""+ShortcutName+"\")")
	return lines, nil
}

// Uninstall undoes Install. game "" = find it through Steam.
func Uninstall(game string, gameRunning bool) (lines []string, err error) {
	if !Supported {
		return nil, errors.New("only available on Windows (Linux: scripts/linux/uninstall.sh)")
	}
	for _, l := range shortcutFiles() {
		if exists(l) {
			if err := os.Remove(l); err != nil {
				return lines, err
			}
			lines = append(lines, "Removed "+l)
		}
	}
	if game == "" {
		if game, err = GameDir(); err != nil {
			return append(lines, "Game not found - nothing to restore there ("+err.Error()+")"), nil
		}
	}
	if gameRunning && exists(filepath.Join(game, markerName)) {
		return lines, errors.New("Re:Verse is running - close the game, then uninstall again")
	}
	msg, err := UninstallBlocker(game)
	if err != nil {
		return lines, fmt.Errorf("achievement blocker: %w", err)
	}
	return append(lines, "Achievement blocker: "+msg), nil
}

func sameFile(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o755)
}

// ServerArg is the game argument that points it at this server.
func ServerArg(port int) string { return fmt.Sprintf("/Rebe/HjmUriStr:http://127.0.0.1:%d", port) }
