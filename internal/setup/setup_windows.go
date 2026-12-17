package setup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unsafe"
)

// Supported: one-click setup exists on this OS.
const Supported = true

func regString(root syscall.Handle, path, name string) string {
	p, _ := syscall.UTF16PtrFromString(path)
	n, _ := syscall.UTF16PtrFromString(name)
	var k syscall.Handle
	if syscall.RegOpenKeyEx(root, p, 0, syscall.KEY_READ, &k) != nil {
		return ""
	}
	defer syscall.RegCloseKey(k)
	var typ, size uint32
	if syscall.RegQueryValueEx(k, n, nil, &typ, nil, &size) != nil || size == 0 {
		return ""
	}
	buf := make([]uint16, size/2+1)
	size = uint32(len(buf) * 2)
	if syscall.RegQueryValueEx(k, n, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size) != nil {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

// steamDir is the Steam install folder, "" when Steam is not installed.
func steamDir() string {
	for _, c := range []struct {
		root       syscall.Handle
		path, name string
	}{
		{syscall.HKEY_CURRENT_USER, `Software\Valve\Steam`, "SteamPath"},
		{syscall.HKEY_LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Valve\Steam`, "InstallPath"},
		{syscall.HKEY_LOCAL_MACHINE, `SOFTWARE\Valve\Steam`, "InstallPath"},
	} {
		if s := regString(c.root, c.path, c.name); s != "" {
			if d := filepath.Clean(filepath.FromSlash(s)); exists(filepath.Join(d, "steam.exe")) {
				return d
			}
		}
	}
	if d := `C:\Program Files (x86)\Steam`; exists(filepath.Join(d, "steam.exe")) {
		return d
	}
	return ""
}

var envRef = regexp.MustCompile(`%([^%]+)%`)

// shellFolder is a per-user shell folder ("Desktop", "Programs" = Start menu), following redirection (OneDrive).
func shellFolder(name, fallback string) string {
	s := regString(syscall.HKEY_CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`, name)
	s = envRef.ReplaceAllStringFunc(s, func(m string) string {
		if v := os.Getenv(strings.Trim(m, "%")); v != "" {
			return v
		}
		return m
	})
	if s == "" || strings.Contains(s, "%") {
		return fallback
	}
	return s
}

type shortcut struct{ label, file string }

func shortcuts() []shortcut {
	home, _ := os.UserHomeDir()
	lnk := ShortcutName + ".lnk"
	return []shortcut{
		{"Desktop", filepath.Join(shellFolder("Desktop", filepath.Join(home, "Desktop")), lnk)},
		{"Start menu", filepath.Join(shellFolder("Programs", filepath.Join(os.Getenv("APPDATA"), `Microsoft\Windows\Start Menu\Programs`)), lnk)},
	}
}

func shortcutFiles() []string {
	var f []string
	for _, s := range shortcuts() {
		f = append(f, s.file)
	}
	return f
}

// The values travel in environment variables, so no path needs quoting inside the script.
const lnkScript = `$ErrorActionPreference='Stop'
$s=(New-Object -ComObject WScript.Shell).CreateShortcut($env:RO_LNK)
$s.TargetPath=$env:RO_EXE
$s.Arguments='play'
$s.WorkingDirectory=$env:RO_DIR
$s.IconLocation=$env:RO_ICON
$s.Description='Play Resident Evil Re:Verse offline (starts the server and the game)'
$s.WindowStyle=7
$s.Save()`

// createShortcuts makes "Re-Verse Offline" on the desktop and in the Start menu: this program with "play",
// minimized, with the game's icon.
func createShortcuts(exe, icon string) ([]string, error) {
	var made []string
	for _, s := range shortcuts() {
		if err := os.MkdirAll(filepath.Dir(s.file), 0o755); err != nil {
			return made, err
		}
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", lnkScript)
		cmd.Env = append(os.Environ(), "RO_LNK="+s.file, "RO_EXE="+exe, "RO_DIR="+filepath.Dir(exe), "RO_ICON="+icon+",0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return made, fmt.Errorf("%s: %v: %s", s.label, err, strings.TrimSpace(string(out)))
		}
		made = append(made, s.label)
	}
	return made, nil
}

// LaunchGame starts Re:Verse through Steam, pointed at the server on this PC.
func LaunchGame(port int) error {
	steam := steamDir()
	if steam == "" {
		return errors.New("Steam was not found on this PC")
	}
	return exec.Command(filepath.Join(steam, "steam.exe"), "-applaunch", AppID, ServerArg(port)).Start()
}
