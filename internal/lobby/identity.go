package lobby

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"reverse-offline/internal/paths"
)

// AccountForIP maps a client IP to its account id.
func AccountForIP(ip string) string {
	return "player-" + strings.NewReplacer(".", "-", ":", "-").Replace(ip)
}

// IsBot reports a fake player account.
func IsBot(account string) bool { return strings.HasPrefix(account, "bot-") }

// BotAccounts lists bot-1..bot-N.
func (l *Lobby) BotAccounts() []string {
	var r []string
	for i := 1; i <= l.Bots; i++ {
		r = append(r, fmt.Sprintf("bot-%d", i))
	}
	return r
}

// botsUpTo is BotAccounts cut to at most n.
func (l *Lobby) botsUpTo(n int) []string {
	bots := l.BotAccounts()
	if len(bots) > n {
		bots = bots[:n]
	}
	return bots
}

// readJSON loads a JSON object from disk; a missing or broken file gives nil.
func readJSON(path string) map[string]any {
	var m map[string]any
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func (l *Lobby) names() map[string]any { return readJSON(paths.Root(l.Root).Players()) }

func (l *Lobby) script() map[string]any { return readJSON(paths.Root(l.Root).BotScript()) }

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// Nickname is the display name: players.json by account or IP, else "Bot N" / "Player N".
func (l *Lobby) Nickname(account string) string {
	names := l.names()
	if v, ok := names[account]; ok {
		return trunc(fmt.Sprint(v), 31)
	}
	if IsBot(account) {
		return "Bot " + strings.SplitN(account, "-", 2)[1]
	}
	for ip, v := range names {
		if AccountForIP(ip) == account {
			return trunc(fmt.Sprint(v), 32)
		}
	}
	parts := strings.Split(account, "-")
	return "Player " + parts[len(parts)-1]
}

// profiles is the serviceProfiles list the game expects for a player.
func (l *Lobby) profiles(account string) []any {
	nick := l.Nickname(account)
	return []any{
		map[string]any{"encryptedUserId": account, "service": "capcom", "nickname": nick},
		map[string]any{"encryptedUserId": account, "service": "steam", "nickname": nick}}
}

// HostFor is the address the player used to reach us (for the signaling endpoint).
func (l *Lobby) HostFor(account string) string {
	l.hostsMu.Lock()
	defer l.hostsMu.Unlock()
	if h, ok := l.hosts[account]; ok {
		return h
	}
	return "127.0.0.1"
}

// rememberHost records the Host header a player sent, without its port.
func (l *Lobby) rememberHost(account, host string) {
	host = strings.TrimSpace(host)
	if host == "" {
		return
	}
	l.hostsMu.Lock()
	l.hosts[account] = stripPort(host)
	l.hostsMu.Unlock()
}

// stripPort turns "name:port", "[v6]:port" or "[v6]" into the bare host. A bare IPv6 address is left alone.
func stripPort(host string) string {
	if strings.Count(host, ":") > 1 && !strings.HasPrefix(host, "[") {
		return host
	}
	h := host
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.HasSuffix(host, "]") {
		h = host[:i]
	}
	return strings.Trim(h, "[]")
}
