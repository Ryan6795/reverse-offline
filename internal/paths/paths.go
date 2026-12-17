// Package paths is the project layout, relative to the root folder (the one holding the program):
//
//	config/   bot_script.json, players.json, panel_settings.json, templates/, responses/, certs/
//	data/     nav/, mcol/, recordings/ (incl. trail.jsonl), game/ (type tables, hello ids, learned loadouts)
//	logs/     disposable: recreated by the server
package paths

import "path/filepath"

// Root is the project folder.
type Root string

func (r Root) j(p ...string) string { return filepath.Join(append([]string{string(r)}, p...)...) }

// Path joins a root-relative path (e.g. from a config file).
func (r Root) Path(rel string) string {
	if filepath.IsAbs(rel) {
		return rel
	}
	return r.j(filepath.FromSlash(rel))
}

func (r Root) BotScript() string     { return r.j("config", "bot_script.json") }
func (r Root) Players() string       { return r.j("config", "players.json") }
func (r Root) PanelSettings() string { return r.j("config", "panel_settings.json") }
func (r Root) Templates() string     { return r.j("config", "templates") }
func (r Root) Responses() string     { return r.j("config", "responses") }
func (r Root) Certs() string         { return r.j("config", "certs") }
func (r Root) Nav() string           { return r.j("data", "nav") }
func (r Root) MCOL() string          { return r.j("data", "mcol") }
func (r Root) Game(name string) string {
	return r.j("data", "game", name) // static_hello_ids.json, loadouts.json, tdb_type_hashes.json, tdb_methods_runtime.bin
}

// Trail is the position history of real players (validates the navigation grids; not a log).
func (r Root) Trail() string { return r.j("data", "recordings", "trail.jsonl") }

func (r Root) Logs(name ...string) string { return r.j(append([]string{"logs"}, name...)...) }

// Template is the bot script template of a panel mode ("host" or "joiner").
func (r Root) Template(mode string) string {
	if mode == "joiner" {
		return r.j("config", "templates", "bot-hosts.json")
	}
	return r.j("config", "templates", "host.json")
}

// Marker is a file whose presence identifies the root folder.
const Marker = "config/templates/host.json"
