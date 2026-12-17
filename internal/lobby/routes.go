package lobby

import (
	"fmt"
	"math"
	mrand "math/rand/v2"
	"strings"
)

const (
	ticketPath  = "/v1/matchmaking/ticket"
	sessionPath = "/v1/gameSession"
	membersPath = "/v1/gameSession/members"
)

// request is one call to the session API, with the session it targets once resolved.
type request struct {
	account, method, path string
	query                 map[string]string
	header                func(string) string
	body                  map[string]any
	ids                   []string // session ids from X-Be-Session-Id(s)
	keyword               string   // X-Be-Session-Keyword, for joining a private lobby
	s                     *Session
	host                  bool // the caller is the session's host
}

// Handle serves /v1/matchmaking* and /v1/gameSession*. header reads the request headers (canonical keys).
func (l *Lobby) Handle(account, method, path string, query map[string]string, header func(string) string,
	body map[string]any) (map[string]any, error) {
	l.rememberHost(account, header("Host"))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep()
	if path == ticketPath {
		switch method {
		case "POST":
			return l.submit(account, body)
		case "DELETE":
			return l.cancel(account, header("X-Be-Ticket-Id"))
		}
		return nil, apiErr(405, "This request type isn't allowed here; use POST or DELETE.")
	}
	if strings.HasPrefix(path, sessionPath) {
		return l.sessionRequest(&request{account: account, method: method, path: path, query: query,
			header: header, body: body})
	}
	return nil, apiErr(404, "This matchmaking address doesn't exist.")
}

// sessionRequest routes /v1/gameSession*. The checks run in this order on purpose: some requests are answered
// before any session is looked up.
func (l *Lobby) sessionRequest(r *request) (map[string]any, error) {
	listing := r.path == sessionPath && r.method == "GET"
	if listing {
		r.ids = splitList(r.header("X-Be-Session-Ids"))
	} else {
		r.ids = splitList(r.header("X-Be-Session-Id"))
	}
	r.keyword = r.header("X-Be-Session-Keyword")

	switch {
	case r.path == "/v1/gameSession/invitation":
		return map[string]any{"invitations": []any{}}, nil
	case listing:
		return l.listSessions(r)
	case r.path == sessionPath && r.method == "POST":
		return l.createPrivate(r.account, r.body)
	case strings.HasSuffix(r.path, "/spectators"):
		return nil, apiErr(501, "Spectating isn't supported.")
	case r.method == "DELETE" && (r.path == sessionPath || r.path == membersPath) && len(r.ids) > 0 &&
		l.sessions[r.ids[0]] == nil:
		return empty() // leaving or closing a session that is already gone
	}

	if err := l.resolve(r); err != nil {
		return nil, err
	}
	switch {
	case r.path == sessionPath:
		return l.updateSession(r)
	case strings.HasSuffix(r.path, "/member/players"):
		return l.joinSession(r)
	case strings.HasSuffix(r.path, "/members"):
		return l.updateMember(r)
	case strings.HasSuffix(r.path, "/signaling"):
		return l.signaling(r)
	case strings.HasSuffix(r.path, "/sessionMessage"):
		return l.sendMessage(r)
	}
	return nil, apiErr(404, "This match address doesn't exist.")
}

// resolve finds the session a request is about. A join may name it by keyword and need not hold a seat;
// anything else must name exactly one session the caller has a seat in.
func (l *Lobby) resolve(r *request) error {
	join := strings.HasSuffix(r.path, "/member/players") && r.method == "POST"
	switch {
	case join && len(r.ids) == 0 && r.keyword != "":
		r.s = l.byKeyword(r.keyword)
	case len(r.ids) != 1:
		return apiErr(400, "Specify exactly one match.")
	case join:
		r.s = l.sessions[r.ids[0]]
	default:
		s, err := l.authorized(r.account, r.ids[0])
		if err != nil {
			return err
		}
		r.s = s
	}
	if r.s == nil {
		return apiErr(404, "That match doesn't exist or has already closed.")
	}
	r.host = r.s.Representative == r.account
	return nil
}

func (l *Lobby) authorized(account, sid string) (*Session, error) {
	s := l.sessions[sid]
	if s == nil || !s.reservedHas(account) {
		return nil, apiErr(404, "That match doesn't exist or has already closed.")
	}
	return s, nil
}

func splitList(v string) []string {
	var r []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			r = append(r, x)
		}
	}
	return r
}

// listSessions is GET /v1/gameSession: the caller's sessions among the ids asked for.
func (l *Lobby) listSessions(r *request) (map[string]any, error) {
	if len(r.ids) == 0 {
		return nil, apiErr(400, "No match was specified.")
	}
	var fields map[string]bool // nil = every field
	if f := r.query["fields"]; f != "" {
		fields = map[string]bool{}
		for _, x := range splitList(f) {
			fields[x] = true
		}
		if fields["@default"] {
			fields = nil
		}
	}
	filter := r.query["joinStateFilter"]
	if filter == "" {
		filter = "RESERVED,JOINED"
	}
	states := map[string]bool{}
	for _, x := range strings.Split(filter, ",") {
		states[strings.TrimSpace(x)] = true
	}
	ups, hasUps := r.query["usePlayerSessionFilter"]
	var found []*Session
	seen := map[*Session]bool{}
	for _, id := range r.ids {
		s, err := l.authorized(r.account, id)
		if err != nil {
			return nil, err
		}
		if !seen[s] && (!hasUps || ups != "true") {
			seen[s] = true
			found = append(found, s)
		}
	}
	if len(found) == 0 {
		return nil, apiErr(404, "No matches found.")
	}
	var out []any
	for _, s := range found {
		out = append(out, serialize(s, fields, states))
	}
	return map[string]any{"gameSessions": out}, nil
}

// updateSession is PATCH or DELETE /v1/gameSession, host only: change joinDisabled and custom data, or close it.
func (l *Lobby) updateSession(r *request) (map[string]any, error) {
	s := r.s
	if !r.host {
		return nil, apiErr(403, "Only the match host can do this.")
	}
	if r.method == "DELETE" {
		l.endSession(s)
		return empty()
	}
	if r.method != "PATCH" {
		return nil, apiErr(405, "This request type isn't allowed here; use GET, POST, PATCH or DELETE.")
	}
	patch := r.body
	if g, ok := r.body["gameSession"].(map[string]any); ok {
		patch = g
	}
	disabled, c1, c2 := s.JoinDisabled, s.Custom1, s.Custom2
	if v, ok := patch["joinDisabled"].(bool); ok {
		disabled = v
	}
	if v, ok := patch["customData1"].(string); ok {
		c1 = v
	}
	if v, ok := patch["customData2"].(string); ok {
		c2 = v
	}
	joinChanged := disabled != s.JoinDisabled
	if !joinChanged && c1 == s.Custom1 && c2 == s.Custom2 {
		return empty()
	}
	s.JoinDisabled, s.Custom1, s.Custom2 = disabled, c1, c2
	if joinChanged {
		s.Sequence++
		l.sessionEvent(s, "joinDisabled:updated", map[string]any{"joinDisabled": disabled}, nil)
	} else {
		l.bumpSequence(s)
	}
	return empty()
}

// joinSession is POST .../member/players. Someone without a seat may join a private lobby with its keyword.
func (l *Lobby) joinSession(r *request) (map[string]any, error) {
	s, account := r.s, r.account
	if r.method != "POST" {
		return nil, apiErr(405, "This request type isn't allowed here; use POST to join.")
	}
	player, err := l.parsePlayer(account, r.body)
	if err != nil {
		return nil, err
	}
	if !s.reservedHas(account) {
		if len(s.Players) >= s.Capacity {
			return nil, apiErr(409, "That match is closed or full.")
		}
		if !s.private() || r.keyword != s.Keyword {
			return nil, apiErr(403, "You weren't invited to this match.")
		}
	}
	if p := s.Players[account]; p != nil {
		return joinReply(s, p), nil // already in
	}
	if s.JoinDisabled || len(s.Players) >= s.Capacity {
		return nil, apiErr(409, "That match is closed or full.")
	}
	signalingRunning := s.Allocated
	if !s.reservedHas(account) {
		s.Reserved = append(s.Reserved, account)
	}
	l.addPlayer(s, account, player)
	if signalingRunning {
		l.refreshSignaling(s, account)
	} else {
		l.tryAllocate(s)
	}
	logf("%s joined session %s, players %d/%d", account, s.ID[:8], len(s.Players), s.Capacity)
	reply := joinReply(s, player)
	l.botsJoin(s)
	return reply, nil
}

// updateMember is PATCH or DELETE .../members, for the caller or, by the host, for X-Be-Account-Id.
// DELETE leaves (or kicks); PATCH changes customData2. customData1 is fixed once joined.
func (l *Lobby) updateMember(r *request) (map[string]any, error) {
	s := r.s
	if r.method != "PATCH" && r.method != "DELETE" {
		return nil, apiErr(405, "This request type isn't allowed here; use PATCH or DELETE.")
	}
	target := r.header("X-Be-Account-Id")
	if target == "" {
		target = r.account
	}
	if target != r.account && !r.host {
		return nil, apiErr(403, "You can't change another player's settings.")
	}
	if !s.reservedHas(target) {
		return nil, apiErr(404, "That player isn't in this match.")
	}
	if r.method == "DELETE" {
		reason := r.query["reason"]
		if r.host && s.private() && target != s.Representative && reason == "" {
			reason = "kicked"
		}
		l.leaveSession(s, target, reason)
		return empty()
	}
	p := s.Players[target]
	if p == nil {
		return nil, apiErr(409, "That player hasn't finished joining yet.")
	}
	vals := map[string]any{}
	for _, k := range []string{"customData1", "customData2"} {
		if v, ok := r.body[k]; ok {
			vals[k] = v
		}
	}
	if unchanged(p, vals) {
		return empty()
	}
	if v, ok := vals["customData1"]; ok && v != p["customData1"] {
		return nil, apiErr(409, "Join data can't change after joining. Leave the match and rejoin to change it.")
	}
	for k, v := range vals {
		p[k] = v
	}
	l.bumpSequence(s)
	return empty()
}

// unchanged reports that every value in vals already holds in p (a missing field counts as "").
func unchanged(p, vals map[string]any) bool {
	for k, v := range vals {
		cur, ok := p[k]
		if !ok {
			cur = ""
		}
		if cur != v {
			return false
		}
	}
	return true
}

// signaling is GET .../signaling (a joined player fetches their endpoint) or PATCH (the joined host sets the
// timeout, which starts signaling).
func (l *Lobby) signaling(r *request) (map[string]any, error) {
	s, joined := r.s, r.s.Players[r.account] != nil
	if r.method == "GET" {
		if !joined {
			return nil, apiErr(403, "Join the match before connecting to other players.")
		}
		l.tryAllocate(s)
		var d map[string]any
		if l.Sig != nil {
			d = l.Sig.Descriptor(s.ID, r.account)
		}
		if d == nil {
			return nil, apiErr(503, "No connection server is available yet; try again shortly.")
		}
		return d, nil
	}
	if r.method != "PATCH" {
		return nil, apiErr(405, "This request type isn't allowed here; use GET or PATCH.")
	}
	if !r.host || !joined {
		return nil, apiErr(403, "Only the match host, once joined, can do this.")
	}
	f, ok := r.body["signalingTimeoutSeconds"].(float64)
	if !ok || f != math.Trunc(f) || f < 1 || f > 600 {
		return nil, apiErr(400, "The connection time limit must be a whole number from 1 to 600 seconds.")
	}
	if err := s.requestSignaling(int(f)); err != nil {
		return nil, err
	}
	l.tryAllocate(s)
	return map[string]any{}, nil
}

// sendMessage is POST .../sessionMessage: a joined player's message to everyone in the session.
func (l *Lobby) sendMessage(r *request) (map[string]any, error) {
	if r.method != "POST" {
		return nil, apiErr(405, "This request type isn't allowed here; use POST.")
	}
	if r.s.Players[r.account] == nil {
		return nil, apiErr(403, "Join the match before sending messages.")
	}
	content, err := reqStr(r.body, "content")
	if err != nil {
		return nil, err
	}
	r.s.Sequence++
	l.sessionEvent(r.s, "sessionMessage:created", map[string]any{"from": r.account, "content": content}, nil)
	return empty()
}

// createPrivate is POST /v1/gameSession: a private lobby with the caller as host, joined by keyword.
// With bots on, they take the remaining seats.
func (l *Lobby) createPrivate(account string, body map[string]any) (map[string]any, error) {
	if l.inSession(account) {
		return nil, apiErr(409, "Leave your current match before creating another.")
	}
	var req map[string]any
	switch g := body["gameSession"].(type) {
	case map[string]any:
		req = g
	case []any:
		if len(g) == 1 {
			req, _ = g[0].(map[string]any)
		}
	case nil:
		req = body
	}
	if req == nil {
		return nil, apiErr(400, "The new match has a setting this server doesn't support.")
	}
	capf, ok := req["maxPlayers"].(float64)
	if !ok || capf != math.Trunc(capf) || capf < 2 || capf > 10 {
		return nil, apiErr(400, "A match must allow between 2 and 10 players.")
	}
	member, _ := req["member"].(map[string]any)
	players, _ := member["players"].([]any)
	if len(players) != 1 {
		return nil, apiErr(400, "Create the match with yourself as the only host.")
	}
	if a, err := reqStr(players[0], "accountId"); err != nil || a != account {
		return nil, apiErr(400, "Create the match with yourself as the only host.")
	}

	keyword := l.newKeyword()
	s := l.newSession([]string{account}, int(capf), math.Inf(1), keyword)
	s.UseCrossPlay = true
	if v, ok := req["useCrossPlay"].(bool); ok {
		s.UseCrossPlay = v
	}
	s.Custom1, _ = req["customData1"].(string)
	s.Custom2, _ = req["customData2"].(string)
	c1, _ := players[0].(map[string]any)["customData1"].(string)
	if c1 == "" {
		c1 = `{"version":1,"nonce":1}`
	}
	player, err := l.parsePlayer(account, map[string]any{"players": []any{map[string]any{
		"accountId": account, "joinState": "JOINED", "customData1": c1}}})
	if err != nil {
		delete(l.sessions, s.ID)
		return nil, err
	}
	l.addPlayer(s, account, player)
	logf("%s created private session %s (keyword %q, max %d players)", account, s.ID[:8], keyword, s.Capacity)
	s.Reserved = append(s.Reserved, l.botsUpTo(s.Capacity-1)...)
	l.botsJoin(s)
	return map[string]any{"gameSessions": []any{map[string]any{"sessionId": s.ID, "gameSessionSequenceNo": s.Sequence,
		"keyword": keyword, "serviceEncryptionKey": "",
		"member": map[string]any{"players": []any{player}, "spectators": []any{}}}}}, nil
}

// newKeyword picks a four-digit keyword no live lobby uses.
func (l *Lobby) newKeyword() string {
	for {
		keyword := fmt.Sprintf("%04d", mrand.IntN(10000))
		if l.byKeyword(keyword) == nil {
			return keyword
		}
	}
}
