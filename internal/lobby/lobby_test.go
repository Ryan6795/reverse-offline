package lobby

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The transcript test drives the lobby through scripted public, private and error flows and records every
// response and every notification each player receives. The result is compared with testdata/transcript.golden,
// so any change in behaviour shows up as a diff. Run `go test ./internal/lobby -update` to accept a deliberate change.

var update = flag.Bool("update", false, "rewrite testdata/transcript.golden")

const (
	alice = "player-10-0-0-1"
	bob   = "player-10-0-0-2"
	carol = "player-10-0-0-3"
)

// fakeSig stands in for the signaling server: it accepts every allocation and records the calls it gets.
type fakeSig struct {
	mu    sync.Mutex
	calls []string
	live  map[string]bool
}

func (f *fakeSig) note(s string, a ...any) {
	f.mu.Lock()
	f.calls = append(f.calls, fmt.Sprintf(s, a...))
	f.mu.Unlock()
}

func memberList(ms []Member) string {
	var r []string
	for _, m := range ms {
		if IsBot(m.Account) {
			r = append(r, m.Account+"#<random>")
		} else {
			r = append(r, fmt.Sprintf("%s#%d", m.Account, m.Nonce))
		}
	}
	return strings.Join(r, ",")
}

func (f *fakeSig) Allocate(sid, rep string, ms []Member, _ time.Time) bool {
	f.note("allocate %s rep=%s members=%s", sid, rep, memberList(ms))
	f.mu.Lock()
	f.live[sid] = true
	f.mu.Unlock()
	return true
}

func (f *fakeSig) Replace(sid, rep string, ms []Member, _ time.Time) bool {
	f.note("replace %s rep=%s members=%s", sid, rep, memberList(ms))
	return true
}

func (f *fakeSig) Descriptor(sid, account string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.live[sid] {
		return nil
	}
	return map[string]any{"session": sid, "for": account}
}

func (f *fakeSig) Remove(sid string) {
	f.note("remove %s", sid)
	f.mu.Lock()
	delete(f.live, sid)
	f.mu.Unlock()
}

func (f *fakeSig) IsAlive(sid string) bool { return true }

// harness wraps a lobby with one notification connection per player and a running transcript.
type harness struct {
	t     *testing.T
	l     *Lobby
	sig   *fakeSig
	out   []string
	mu    sync.Mutex
	inbox map[string][]string
	conns map[string]*Conn
	ids   map[string]string
}

func newHarness(t *testing.T, matchPlayers, bots int) *harness {
	return newHarnessWith(t, matchPlayers, 0, bots, "")
}

func newHarnessWith(t *testing.T, matchPlayers, fillWait, bots int, botScript string) *harness {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "config"), 0o755)
	if botScript != "" {
		os.WriteFile(filepath.Join(root, "config", "bot_script.json"), []byte(botScript), 0o644)
	}
	os.WriteFile(filepath.Join(root, "config", "players.json"), []byte(`{"`+alice+`":"Alice","10.0.0.2":"Bob"}`), 0o644)
	h := &harness{t: t, sig: &fakeSig{live: map[string]bool{}}, inbox: map[string][]string{},
		conns: map[string]*Conn{}, ids: map[string]string{}}
	h.l = New(root, matchPlayers, fillWait, bots)
	h.l.Sig = h.sig
	return h
}

func (h *harness) connect(account string) {
	c := NewConn(account, func(msg string) error {
		h.mu.Lock()
		h.inbox[account] = append(h.inbox[account], msg)
		h.mu.Unlock()
		return nil
	})
	h.conns[account] = c
	h.l.HubAssign(c)
	h.log("connect %s (%s)", account, h.l.Nickname(account))
}

var hexID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// norm replaces random values (ids, keywords, bot nonces, timestamps) with stable placeholders.
func (h *harness) norm(v any, key string) any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		m := map[string]any{}
		for _, k := range keys {
			m[k] = h.norm(x[k], k)
		}
		return m
	case []any:
		r := make([]any, len(x))
		for i, e := range x {
			r[i] = h.norm(e, key)
		}
		return r
	case string:
		if hexID.MatchString(x) || (key == "keyword" && x != "") {
			if _, ok := h.ids[x]; !ok {
				h.ids[x] = fmt.Sprintf("<%s%d>", map[bool]string{true: "kw", false: "id"}[key == "keyword"], len(h.ids)+1)
			}
			return h.ids[x]
		}
		if key == "customData1" && strings.Contains(x, "nonce") {
			var c map[string]any
			if json.Unmarshal([]byte(x), &c) == nil {
				if n, _ := c["nonce"].(float64); n > 1000 {
					return `{"nonce":<random>,"version":1}`
				}
			}
		}
		return x
	case float64:
		if key == "joinTimestamp" || key == "createdTimestamp" {
			if x == 0 {
				return 0
			}
			return "<time>"
		}
	case int64:
		if key == "joinTimestamp" || key == "createdTimestamp" {
			return "<time>"
		}
	}
	return v
}

func (h *harness) text(v any) string {
	b, _ := json.Marshal(v)
	var g any
	json.Unmarshal(b, &g)
	b, _ = json.Marshal(h.norm(g, ""))
	return string(b)
}

func (h *harness) log(f string, a ...any) { h.out = append(h.out, fmt.Sprintf(f, a...)) }

func (h *harness) ids2(s string) string {
	for raw, p := range h.ids {
		s = strings.ReplaceAll(s, raw, p)
	}
	return s
}

// call sends one request and records the reply, then every notification and signaling call it caused.
func (h *harness) call(account, method, path string, hdr map[string]string, query map[string]string,
	body map[string]any) map[string]any {
	if hdr == nil {
		hdr = map[string]string{}
	}
	if query == nil {
		query = map[string]string{}
	}
	res, err := h.l.Handle(account, method, path, query, func(k string) string { return hdr[k] }, body)
	line := fmt.Sprintf("%s %s %s", account, method, path)
	var ae *APIError
	switch {
	case errors.As(err, &ae):
		h.log("%s -> %d %s", line, ae.Status, ae.Msg)
	case err != nil:
		h.log("%s -> error %v", line, err)
	default:
		h.log("%s -> %s", line, h.text(res))
	}
	h.flush()
	return res
}

func (h *harness) flush() {
	h.mu.Lock()
	accts := []string{alice, bob, carol}
	for _, a := range accts {
		for _, m := range h.inbox[a] {
			var g any
			json.Unmarshal([]byte(m), &g)
			h.out = append(h.out, "  "+a+" <- "+h.text(g))
		}
		h.inbox[a] = nil
	}
	h.mu.Unlock()
	h.sig.mu.Lock()
	for _, c := range h.sig.calls {
		h.out = append(h.out, "  signaling: "+h.ids2(c))
	}
	h.sig.calls = nil
	h.sig.mu.Unlock()
}

// waitFor lets the background matcher run until an account has received a notification of the given type.
func (h *harness) waitFor(account, dataType string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for _, m := range h.inbox[account] {
			if strings.Contains(m, `"dataType":"`+dataType+`"`) {
				h.mu.Unlock()
				h.log("(matcher ran)")
				h.flush()
				return
			}
		}
		h.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("%s never received %s", account, dataType)
}

func (h *harness) onlySession() string {
	h.l.mu.Lock()
	defer h.l.mu.Unlock()
	for id := range h.l.sessions {
		return id
	}
	return ""
}

func ticketBody(account string, region string) map[string]any {
	return map[string]any{"rulesetName": "standard",
		"players":  []any{map[string]any{"accountId": account, "playerAttributes": map[string]any{"skill": 1}}},
		"playarea": map[string]any{"regions": []any{map[string]any{"name": region}}}}
}

func joinBody(account string, nonce int) map[string]any {
	return map[string]any{"players": []any{map[string]any{"accountId": account, "joinState": "JOINED",
		"customData1": fmt.Sprintf(`{"version":1,"nonce":%d}`, nonce)}}}
}

func sid(res map[string]any) string {
	if gs, ok := res["gameSessions"].([]any); ok {
		return gs[0].(map[string]any)["sessionId"].(string)
	}
	return res["sessionId"].(string)
}

func TestTranscript(t *testing.T) {
	var all []string

	// Public match against bots: search, offer, join, bots fill, signaling, messages, member edits, leave.
	{
		h := newHarness(t, 3, 2)
		h.log("== public match with bots")
		h.connect(alice)
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		var offer string
		deadline := time.Now().Add(5 * time.Second)
		for offer == "" && time.Now().Before(deadline) {
			h.l.mu.Lock()
			for _, s := range h.l.sessions {
				offer = s.ID
			}
			h.l.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
		h.waitFor(alice, "matchmaking:offers:created")
		ids := map[string]string{"X-Be-Session-Ids": offer}
		one := map[string]string{"X-Be-Session-Id": offer}
		h.call(alice, "GET", "/v1/gameSession", ids, nil, nil)
		h.call(alice, "GET", "/v1/gameSession", ids, map[string]string{"fields": "joinDisabled,matchmaking",
			"joinStateFilter": "JOINED"}, nil)
		h.call(alice, "GET", "/v1/gameSession/signaling", one, nil, nil)
		h.call(alice, "POST", "/v1/gameSession/member/players", one, nil, joinBody(alice, 7))
		h.call(alice, "POST", "/v1/gameSession/member/players", one, nil, joinBody(alice, 7))
		h.call(alice, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 1.5})
		h.call(alice, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 30.0})
		h.call(alice, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 45.0})
		h.call(alice, "GET", "/v1/gameSession/signaling", one, nil, nil)
		h.call(alice, "GET", "/v1/gameSession", ids, nil, nil)
		h.call(alice, "POST", "/v1/gameSession/sessionMessage", one, nil, map[string]any{"content": "hello"})
		h.call(alice, "POST", "/v1/gameSession/sessionMessage", one, nil, map[string]any{"content": " "})
		h.call(alice, "PATCH", "/v1/gameSession/members", one, nil, map[string]any{"customData2": "ready"})
		h.call(alice, "PATCH", "/v1/gameSession/members", one, nil, map[string]any{"customData2": "ready"})
		h.call(alice, "PATCH", "/v1/gameSession/members", one, nil, map[string]any{"customData1": "other"})
		h.call(alice, "PATCH", "/v1/gameSession/members", map[string]string{"X-Be-Session-Id": offer,
			"X-Be-Account-Id": "bot-9"}, nil, map[string]any{})
		h.call(alice, "PATCH", "/v1/gameSession", one, nil, map[string]any{"gameSession": map[string]any{"joinDisabled": true}})
		h.call(alice, "PATCH", "/v1/gameSession", one, nil, map[string]any{"customData1": "x"})
		h.call(alice, "PATCH", "/v1/gameSession", one, nil, map[string]any{"customData1": "x"})
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		h.call(alice, "DELETE", "/v1/gameSession/members", one, nil, nil)
		h.call(alice, "GET", "/v1/gameSession", ids, nil, nil)
		h.call(alice, "DELETE", "/v1/gameSession/members", one, nil, nil)
		all = append(all, h.out...)
	}

	// Two people matched with each other, then one disconnects.
	{
		h := newHarness(t, 2, 0)
		h.log("== two players, no bots")
		h.connect(alice)
		h.connect(bob)
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "us"))
		h.call(bob, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(bob, "eu"))
		h.waitFor(bob, "matchmaking:offers:created")
		var s string
		h.l.mu.Lock()
		for id := range h.l.sessions {
			s = id
		}
		h.l.mu.Unlock()
		one := map[string]string{"X-Be-Session-Id": s}
		h.call(alice, "POST", "/v1/gameSession/member/players", one, nil, joinBody(alice, 7))
		h.call(alice, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 30.0})
		h.call(bob, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 30.0})
		h.call(bob, "POST", "/v1/gameSession/member/players", one, nil, joinBody(bob, 8))
		h.call(bob, "PATCH", "/v1/gameSession/members", map[string]string{"X-Be-Session-Id": s,
			"X-Be-Account-Id": alice}, nil, map[string]any{})
		h.l.HubDisconnect(h.conns[bob])
		h.log("disconnect %s", bob)
		h.flush()
		h.call(alice, "GET", "/v1/gameSession", map[string]string{"X-Be-Session-Ids": s}, nil, nil)
		all = append(all, h.out...)
	}

	// Private lobby: create, join by keyword, kick, full and closed lobbies, delete.
	{
		h := newHarness(t, 2, 0)
		h.log("== private lobby")
		h.connect(alice)
		h.connect(bob)
		h.connect(carol)
		h.call(alice, "POST", "/v1/gameSession", nil, nil, map[string]any{"maxPlayers": 11.0})
		h.call(alice, "POST", "/v1/gameSession", nil, nil, map[string]any{"gameSession": "bad"})
		h.call(alice, "POST", "/v1/gameSession", nil, nil, map[string]any{"maxPlayers": 2.0,
			"member": map[string]any{"players": []any{map[string]any{"accountId": bob}}}})
		res := h.call(alice, "POST", "/v1/gameSession", nil, nil, map[string]any{"gameSession": []any{map[string]any{
			"maxPlayers": 2.0, "useCrossPlay": false, "customData2": "lobby",
			"member": map[string]any{"players": []any{map[string]any{"accountId": alice}}}}}})
		s := sid(res)
		kw := res["gameSessions"].([]any)[0].(map[string]any)["keyword"].(string)
		h.call(alice, "POST", "/v1/gameSession", nil, nil, map[string]any{"maxPlayers": 2.0,
			"member": map[string]any{"players": []any{map[string]any{"accountId": alice}}}})
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		h.call(bob, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Keyword": "nope"}, nil, joinBody(bob, 8))
		h.call(bob, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Id": s}, nil, joinBody(bob, 8))
		h.call(bob, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Keyword": kw}, nil, joinBody(alice, 8))
		h.call(bob, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Keyword": kw}, nil,
			map[string]any{"players": []any{map[string]any{"accountId": bob, "joinState": "RESERVED", "customData1": "{}"}}})
		h.call(bob, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Keyword": kw}, nil,
			map[string]any{"players": []any{map[string]any{"accountId": bob, "joinState": "JOINED", "customData1": "{}"}}})
		h.call(bob, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Keyword": kw}, nil, joinBody(bob, 8))
		h.call(carol, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Keyword": kw}, nil, joinBody(carol, 9))
		one := map[string]string{"X-Be-Session-Id": s}
		h.call(bob, "PATCH", "/v1/gameSession", one, nil, map[string]any{"joinDisabled": true})
		h.call(bob, "GET", "/v1/gameSession", map[string]string{"X-Be-Session-Ids": s + ", " + s}, map[string]string{"fields": "@default"}, nil)
		h.call(bob, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 30.0})
		h.call(alice, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 30.0})
		h.call(alice, "DELETE", "/v1/gameSession/members", map[string]string{"X-Be-Session-Id": s, "X-Be-Account-Id": bob}, nil, nil)
		h.call(alice, "PATCH", "/v1/gameSession", one, nil, map[string]any{"joinDisabled": true})
		h.call(carol, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Keyword": kw}, nil, joinBody(carol, 9))
		h.call(alice, "DELETE", "/v1/gameSession", one, nil, nil)
		h.call(alice, "DELETE", "/v1/gameSession", one, nil, nil)
		all = append(all, h.out...)
	}

	// A bot hosts the match: it starts signaling by itself once the person joins.
	{
		h := newHarnessWith(t, 2, 0, 1, `{"bot_representative":true}`)
		h.log("== bot host")
		h.connect(alice)
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		h.waitFor(alice, "matchmaking:offers:created")
		s := h.onlySession()
		one := map[string]string{"X-Be-Session-Id": s}
		h.call(alice, "GET", "/v1/gameSession", map[string]string{"X-Be-Session-Ids": s}, map[string]string{"fields": "matchmaking"}, nil)
		h.call(alice, "PATCH", "/v1/gameSession/signaling", one, nil, map[string]any{"signalingTimeoutSeconds": 30.0})
		h.call(alice, "POST", "/v1/gameSession/member/players", one, nil, joinBody(alice, 7))
		h.call(alice, "DELETE", "/v1/gameSession", one, nil, nil)
		all = append(all, h.out...)
	}

	// Without a full match, two people who share a region are matched once the queue has been quiet for FillWait.
	{
		h := newHarnessWith(t, 4, 1, 0, "")
		h.log("== short match after fill wait")
		h.connect(alice)
		h.connect(bob)
		h.connect(carol)
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		h.call(carol, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(carol, "us"))
		h.call(bob, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(bob, "eu"))
		h.waitFor(bob, "matchmaking:offers:created")
		all = append(all, h.out...)
	}

	// Requests the server turns away, plus ticket cancel and notification replay.
	{
		h := newHarness(t, 4, 0)
		h.log("== errors, cancel and replay")
		h.connect(alice)
		h.call(alice, "GET", "/v1/somewhere", nil, nil, nil)
		h.call(alice, "PUT", "/v1/matchmaking/ticket", nil, nil, nil)
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, map[string]any{})
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, map[string]any{"rulesetName": "standard"})
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, map[string]any{"rulesetName": "standard",
			"players": []any{map[string]any{"accountId": bob}}})
		h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, map[string]any{"rulesetName": "standard",
			"players": []any{map[string]any{"accountId": alice}}})
		h.call(alice, "DELETE", "/v1/matchmaking/ticket", map[string]string{"X-Be-Ticket-Id": "missing"}, nil, nil)
		res := h.call(alice, "POST", "/v1/matchmaking/ticket", nil, nil, ticketBody(alice, "eu"))
		tid := res["ticketId"].(string)
		h.call(alice, "DELETE", "/v1/matchmaking/ticket", map[string]string{"X-Be-Ticket-Id": tid}, nil, nil)
		h.call(alice, "DELETE", "/v1/matchmaking/ticket", map[string]string{"X-Be-Ticket-Id": tid}, nil, nil)
		h.call(alice, "GET", "/v1/gameSession/invitation", nil, nil, nil)
		h.call(alice, "GET", "/v1/gameSession/spectators", nil, nil, nil)
		h.call(alice, "GET", "/v1/gameSession", nil, nil, nil)
		h.call(alice, "GET", "/v1/gameSession", map[string]string{"X-Be-Session-Ids": "abc"}, nil, nil)
		h.call(alice, "GET", "/v1/gameSession/members", nil, nil, nil)
		h.call(alice, "DELETE", "/v1/gameSession", map[string]string{"X-Be-Session-Id": "gone"}, nil, nil)
		h.call(alice, "DELETE", "/v1/gameSession/members", map[string]string{"X-Be-Session-Id": "gone"}, nil, nil)
		h.call(alice, "POST", "/v1/gameSession/member/players", map[string]string{"X-Be-Session-Id": "gone"}, nil, joinBody(alice, 7))
		res = h.call(alice, "POST", "/v1/gameSession", nil, nil, map[string]any{"maxPlayers": 4.0,
			"member": map[string]any{"players": []any{map[string]any{"accountId": alice}}}})
		one := map[string]string{"X-Be-Session-Id": sid(res)}
		for _, m := range []string{"GET", "POST", "PUT"} {
			h.call(alice, m, "/v1/gameSession", one, nil, nil)
		}
		h.call(alice, "GET", "/v1/gameSession/member/players", one, nil, nil)
		h.call(alice, "GET", "/v1/gameSession/members", one, nil, nil)
		h.call(alice, "DELETE", "/v1/gameSession/signaling", one, nil, nil)
		h.call(alice, "GET", "/v1/gameSession/sessionMessage", one, nil, nil)
		h.call(alice, "GET", "/v1/gameSession/other", one, nil, nil)
		h.call(alice, "PATCH", "/v1/gameSession/members", map[string]string{"X-Be-Session-Id": sid(res),
			"X-Be-Account-Id": bob}, nil, map[string]any{})
		h.conns[alice].Ack("assign")
		h.conns[alice].Replay(map[string]any{"lost_seqs": []any{2.0, "1", 2.0}})
		h.conns[alice].Replay(map[string]any{"seq": 4.0})
		h.conns[alice].Replay(map[string]any{"seq": 50.0})
		h.log("ack and replays")
		h.flush()
		all = append(all, h.out...)
	}

	got := strings.Join(all, "\n") + "\n"
	golden := filepath.Join("testdata", "transcript.golden")
	if *update {
		os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := 0; i < max(len(gl), len(wl)); i++ {
			var g, w string
			if i < len(gl) {
				g = gl[i]
			}
			if i < len(wl) {
				w = wl[i]
			}
			if g != w {
				t.Fatalf("transcript differs at line %d\n got: %s\nwant: %s", i+1, g, w)
			}
		}
	}
}

func TestNickname(t *testing.T) {
	h := newHarness(t, 2, 3)
	for _, c := range []struct{ account, want string }{
		{alice, "Alice"}, {bob, "Bob"}, {carol, "Player 3"}, {"bot-2", "Bot 2"},
	} {
		if got := h.l.Nickname(c.account); got != c.want {
			t.Errorf("Nickname(%s) = %q, want %q", c.account, got, c.want)
		}
	}
	if got := AccountForIP("::1"); got != "player---1" {
		t.Errorf("AccountForIP(::1) = %q", got)
	}
	if got := strings.Join(h.l.BotAccounts(), ","); got != "bot-1,bot-2,bot-3" {
		t.Errorf("BotAccounts = %s", got)
	}
}

func TestHostFor(t *testing.T) {
	h := newHarness(t, 2, 0)
	for _, c := range []struct{ host, want string }{
		{"", "127.0.0.1"}, {"example.org:8080", "example.org"}, {"192.168.1.5", "192.168.1.5"},
		{"[::1]:443", "::1"}, {"[fe80::1]", "fe80::1"}, {"fe80::1", "fe80::1"},
	} {
		acct := "player-" + c.host
		h.l.Handle(acct, "GET", "/v1/gameSession/invitation", nil, func(k string) string {
			if k == "Host" {
				return c.host
			}
			return ""
		}, nil)
		if got := h.l.HostFor(acct); got != c.want {
			t.Errorf("Host %q: HostFor = %q, want %q", c.host, got, c.want)
		}
	}
}
