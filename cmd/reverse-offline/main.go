// reverse-offline: offline server for Resident Evil Re:Verse.
//
//	reverse-offline                       control panel (http://127.0.0.1:5090/), starts/stops the server
//	reverse-offline setup | uninstall     one-click install on Windows (internal/setup)
//	reverse-offline play                  control panel, and start the server and the game (the desktop shortcut)
//	reverse-offline serve [ports...] [--bots N] [--players N] [--fill-wait S] [--root DIR]
package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"reverse-offline/internal/paths"
	"reverse-offline/internal/setup"
	"runtime"
	"strconv"
	"strings"

	assets "reverse-offline"

	"reverse-offline/internal/bots"
	"reverse-offline/internal/httpapi"
	"reverse-offline/internal/lobby"
	"reverse-offline/internal/logx"
	"reverse-offline/internal/panel"
	"reverse-offline/internal/signaling"
	"reverse-offline/internal/tracker"
)

// findRoot: the folder holding config/, data/ and logs/. A project folder (one with config/templates) next to the
// executable or in the working directory wins; otherwise the per-user data folder, which a lone executable
// fills from the files built into it (see unpack).
func findRoot() string {
	isRoot := func(d string) bool {
		_, err := os.Stat(filepath.Join(d, filepath.FromSlash(paths.Marker)))
		return err == nil
	}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		if d := filepath.Dir(exe); isRoot(d) {
			return d
		}
	}
	if wd, err := os.Getwd(); err == nil && isRoot(wd) {
		return wd
	}
	return dataDir()
}

// dataDir is the per-user folder: %LOCALAPPDATA%\reverse-offline, or ~/.local/share/reverse-offline.
func dataDir() string {
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "reverse-offline")
		}
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "reverse-offline")
	}
	h, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		return filepath.Join(h, "AppData", "Local", "reverse-offline")
	}
	return filepath.Join(h, ".local", "share", "reverse-offline")
}

// keepIn is where setup keeps a copy of the program: the per-user data folder when that is the root (a lone
// download), nowhere ("") when the program already lives in a project folder.
func keepIn(root string) string {
	if root == dataDir() {
		return root
	}
	return ""
}

// unpack puts the built-in files that are missing into root (all of them on a first run without a project folder).
func unpack(root string) {
	n, err := assets.Extract(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot write the program's files to %s: %v\n", root, err)
		os.Exit(1)
	}
	if n > 0 {
		fmt.Printf("wrote %d built-in file(s) to %s\n", n, root)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  reverse-offline [--port P] [--no-browser]       control panel
  reverse-offline play [--port P] [--no-browser]  control panel + start the server and the game (Windows)
  reverse-offline setup [--achievements block|allow] [--game DIR]
                                                   one-click install: shortcuts, optional achievement blocker (Windows)
  reverse-offline uninstall [--game DIR]           undo setup
  reverse-offline serve [ports...] [--bots N] [--players N] [--fill-wait S] [--root DIR] [--tu PATCH|none]
  reverse-offline tools ...                        developer tools (run without arguments for help)`)
	os.Exit(2)
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "serve" {
		serve(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "tools" {
		tools(args[1:])
		return
	}
	if len(args) > 0 && (args[0] == "setup" || args[0] == "uninstall") {
		os.Exit(install(args[0] == "uninstall", args[1:]))
	}
	autoPlay := false
	if len(args) > 0 && args[0] == "play" {
		autoPlay, args = true, args[1:]
	} else if len(args) > 0 && args[0] == "panel" {
		args = args[1:]
	}
	port, browser := 5090, true
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--no-browser":
			browser = false
		case "--port":
			if i+1 >= len(args) {
				usage()
			}
			i++
			port, _ = strconv.Atoi(args[i])
		default:
			usage()
		}
	}
	if autoPlay {
		// a panel that is already open does the work; this process only brings it to the front
		if msg, ok := panel.RemotePlay(port); ok {
			fmt.Println(msg)
			if browser {
				panel.OpenURL(fmt.Sprintf("http://127.0.0.1:%d/", port))
			}
			return
		}
	}
	exe, _ := os.Executable()
	root := findRoot()
	unpack(root)
	p := &panel.Panel{Root: root, Exe: exe, KeepIn: keepIn(root), AutoPlay: autoPlay}
	if err := p.Serve(port, browser); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// install is "setup" (one-click install) and "uninstall". It returns the exit code.
func install(undo bool, args []string) int {
	game, choice := "", ""
	for i := 0; i < len(args); i++ {
		if (args[i] == "--game" || args[i] == "--achievements") && i+1 < len(args) {
			if args[i] == "--game" {
				game = args[i+1]
			} else {
				choice = args[i+1]
			}
			i++
		} else {
			usage()
		}
	}
	root := findRoot()
	if undo {
		lines, err := setup.Uninstall(game, tracker.GameRunning())
		for _, l := range lines {
			fmt.Println(l)
		}
		if err != nil {
			fmt.Println("\nNot finished:", err)
			return 1
		}
		fmt.Printf("\nUninstalled. To remove everything, delete %s\n(a Steam launch option set by hand is still there).\n", root)
		return 0
	}
	if choice != "" && choice != "block" && choice != "allow" {
		usage()
	}
	if choice == "" {
		fmt.Println("Steam achievements: playing offline against bots can unlock Re:Verse achievements on your Steam profile.")
		fmt.Println("  B = block them while this is installed (the game's steam_api64.dll gets a wrapper; uninstall undoes it)")
		fmt.Println("  A = allow them (the game's files are not touched)")
		in := bufio.NewReader(os.Stdin)
		for choice == "" {
			fmt.Print("Block or allow? [B/A]: ")
			line, err := in.ReadString('\n')
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "b", "block":
				choice = "block"
			case "a", "allow":
				choice = "allow"
			}
			if err != nil && choice == "" {
				fmt.Println("\nNo answer - nothing was changed. Run setup again, or: reverse-offline setup --achievements block|allow")
				return 1
			}
		}
		fmt.Println()
	}
	exe, _ := os.Executable()
	unpack(root)
	lines, err := setup.Install(exe, keepIn(root), game, choice == "block", tracker.GameRunning())
	for _, l := range lines {
		fmt.Println(l)
	}
	if err != nil {
		fmt.Println("\nNot finished:", err)
		return 1
	}
	fmt.Printf("\nDone. Double-click \"%s\" on your desktop to play: it starts the server and the game.\n", setup.ShortcutName)
	fmt.Println("Then search for a public match in the game; the bots fill the lobby.")
	return 0
}

func serve(args []string) {
	root := findRoot()
	nbots, players, fill := 0, 2, 15
	var ports []int
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() string {
			if i+1 >= len(args) {
				usage()
			}
			i++
			return args[i]
		}
		num := func() int {
			n, err := strconv.Atoi(val())
			if err != nil {
				usage()
			}
			return n
		}
		switch a {
		case "--bots":
			nbots = num()
		case "--players":
			players = num()
		case "--fill-wait":
			fill = num()
		case "--root":
			root = val()
		case "--tu":
			tu := val()
			if tu == "none" {
				tu = ""
			}
			if !httpapi.ValidTU(tu) {
				fmt.Fprintf(os.Stderr, "--tu: %q is not \"none\" or one of %v\n", tu, httpapi.PatchTypes)
				os.Exit(2)
			}
			httpapi.TUVer = tu
		default:
			n, err := strconv.Atoi(a)
			if err != nil {
				usage()
			}
			ports = append(ports, n)
		}
	}
	if len(ports) == 0 {
		ports = []int{5080}
	}
	unpack(root)
	os.MkdirAll(paths.Root(root).Logs(), 0o755)
	logx.Open(paths.Root(root).Logs())
	lb := lobby.New(root, players, fill, nbots)
	if lb.Bots > 0 {
		logx.Log("lobby", "BOT MODE: %d bot player(s) will fill matches/lobbies (public match size %d)", lb.Bots, lb.MatchPlayers)
	}
	tr := tracker.Start(root)
	handler := bots.NewHandler(root, lb.Nickname, tr.Latest)
	dir, err := signaling.Start(root, 5070, lb.HostFor, handler)
	if err != nil {
		logx.Log("signaling", "DISABLED: cannot bind UDP port (%v)", err)
	} else {
		lb.Sig = dir
	}
	srv := &httpapi.Server{Root: root, Lobby: lb}
	if _, err := srv.Listen(ports); err != nil {
		logx.Log("main", "%v - exiting", err)
		os.Exit(1)
	}
	select {}
}
