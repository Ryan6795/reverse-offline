package lobby

import (
	"encoding/json"
	mrand "math/rand/v2"
	"strings"
	"time"
)

// maxFieldLen caps any string field read from a request.
const maxFieldLen = 16384

// reqStr reads a required, non-blank string field.
func reqStr(obj any, name string) (string, error) {
	m, _ := obj.(map[string]any)
	v, ok := m[name].(string)
	if !ok || strings.TrimSpace(v) == "" || len(v) > maxFieldLen {
		return "", apiErr(400, "%s is missing or empty.", name)
	}
	return v, nil
}

// ReadNonce parses customData1 {"version": int, "nonce": int}.
func ReadNonce(custom string) (uint32, error) {
	var m map[string]any
	if json.Unmarshal([]byte(custom), &m) == nil {
		n, ok1 := m["nonce"].(float64)
		_, ok2 := m["version"].(float64)
		if ok1 && ok2 {
			return uint32(int64(n)), nil
		}
	}
	return 0, apiErr(400, "Join data is invalid: it needs a numeric version and nonce.")
}

// newPlayer is the record of a joined player, as sessions store and report it.
func (l *Lobby) newPlayer(account, custom string) map[string]any {
	return map[string]any{"accountId": account, "platform": "steam", "serviceProfiles": l.profiles(account),
		"joinState": "JOINED", "joinTimestamp": time.Now().Unix(), "customData1": custom}
}

// reservedPlayer stands in for someone who has a seat but has not joined yet.
func reservedPlayer(account string) map[string]any {
	return map[string]any{"accountId": account, "platform": "steam", "serviceProfiles": []any{},
		"joinState": "RESERVED", "joinTimestamp": 0, "customData1": ""}
}

// parsePlayer checks a join request: one player, the caller, joining directly, with valid join data.
func (l *Lobby) parsePlayer(account string, body map[string]any) (map[string]any, error) {
	players, ok := body["players"].([]any)
	if !ok || len(players) != 1 {
		return nil, apiErr(400, "Send exactly one player.")
	}
	p, ok := players[0].(map[string]any)
	if !ok {
		return nil, apiErr(400, "Send exactly one player.")
	}
	if a, err := reqStr(p, "accountId"); err != nil {
		return nil, err
	} else if a != account {
		return nil, apiErr(403, "You can only join as yourself.")
	}
	if js, err := reqStr(p, "joinState"); err != nil {
		return nil, err
	} else if js != "JOINED" {
		return nil, apiErr(400, "Players can only be added by joining directly.")
	}
	custom, err := reqStr(p, "customData1")
	if err != nil {
		return nil, err
	}
	if _, err := ReadNonce(custom); err != nil {
		return nil, err
	}
	return l.newPlayer(account, custom), nil
}

// botPlayer is a bot's player record, with a random nonce.
func (l *Lobby) botPlayer(account string) map[string]any {
	c, _ := json.Marshal(map[string]any{"version": 1, "nonce": mrand.Uint32() >> 1})
	return l.newPlayer(account, string(c))
}

// botsJoin joins every bot that holds a seat in s. A bot host then starts signaling on its own.
func (l *Lobby) botsJoin(s *Session) {
	joined := false
	for _, a := range append([]string(nil), s.Reserved...) {
		if IsBot(a) && s.Players[a] == nil {
			l.addPlayer(s, a, l.botPlayer(a))
			joined = true
		}
	}
	if !joined {
		return
	}
	logf("bots joined session %s, players %d/%d", s.ID[:8], len(s.Players), s.Capacity)
	if IsBot(s.Representative) && s.sigTimeout == 0 {
		s.requestSignaling(60)
		logf("bot host started signaling for session %s", s.ID[:8])
	}
	l.tryAllocate(s)
}

func joinReply(s *Session, player map[string]any) map[string]any {
	return map[string]any{"sessionId": s.ID, "players": []any{player}, "serviceEncryptionKey": "", "keyword": s.Keyword}
}
