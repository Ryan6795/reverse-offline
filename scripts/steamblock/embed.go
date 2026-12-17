// Package steamblock carries the achievement blocker DLL (built from steamblock.c) inside the program, so the
// one-click install needs nothing but the executable.
package steamblock

import _ "embed"

// DLL is the wrapper steam_api64.dll that goes in front of the game's original (kept as steam_api64_o.dll).
//
//go:embed steam_api64.dll
var DLL []byte
