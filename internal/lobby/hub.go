package lobby

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"sync"

	"reverse-offline/internal/logx"
)

// historySize is how many recent notifications each connection keeps for replay.
const historySize = 128

// Conn is one assigned notification WebSocket.
type Conn struct {
	Account string
	send    func(string) error
	mu      sync.Mutex
	seq     int
	history map[int]map[string]any
	alive   bool
}

// NewConn wraps a WebSocket text sender.
func NewConn(account string, send func(string) error) *Conn {
	return &Conn{Account: account, send: send, history: map[int]map[string]any{}, alive: true}
}

func (c *Conn) sendObj(obj any) {
	b, _ := json.Marshal(obj)
	if err := c.send(string(b)); err != nil {
		c.alive = false
		logx.Log("hub", "failed to send to %s, marking connection dead: %v", c.Account, err)
	}
}

// Ack answers a WebSocket command.
func (c *Conn) Ack(command string) {
	c.sendObj(map[string]any{"dataFormatType": "CMD_RESPONSE", "command": command})
}

// publish numbers a notification, keeps it for replay and sends it.
func (c *Conn) publish(dataType string, body any) {
	c.mu.Lock()
	c.seq++
	msg := map[string]any{"dataFormatType": "MSG_DATA", "seq": c.seq, "dataType": dataType,
		"data": map[string]any{"data": body}}
	c.history[c.seq] = msg
	if len(c.history) > historySize {
		c.dropOldest()
	}
	c.mu.Unlock()
	c.sendObj(msg)
}

func (c *Conn) dropOldest() {
	lo := math.MaxInt
	for k := range c.history {
		lo = min(lo, k)
	}
	delete(c.history, lo)
}

// Replay re-sends lost notifications (WebSocket "retransmission"): either the listed lost_seqs, or everything
// from seq onwards.
func (c *Conn) Replay(args map[string]any) {
	c.mu.Lock()
	var wanted []int
	if lost, ok := args["lost_seqs"].([]any); ok && len(lost) > 0 {
		wanted = c.lostSeqs(lost)
	} else {
		wanted = c.seqsFrom(args["seq"])
	}
	var msgs []map[string]any
	for _, n := range wanted {
		if m, ok := c.history[n]; ok {
			msgs = append(msgs, m)
		}
	}
	c.mu.Unlock()
	for _, m := range msgs {
		c.sendObj(m)
	}
	c.Ack("retransmission")
}

// lostSeqs is the sorted, de-duplicated list of sequence numbers the client asked for.
func (c *Conn) lostSeqs(lost []any) []int {
	set := map[int]bool{}
	for _, v := range lost {
		if n, ok := toInt(v); ok {
			set[n] = true
		}
	}
	var r []int
	for n := range set {
		r = append(r, n)
	}
	sort.Ints(r)
	return r
}

// seqsFrom lists the kept notifications from start onwards. A client that is ahead of us moves our numbering
// forward to meet it.
func (c *Conn) seqsFrom(seq any) []int {
	start := c.seq + 1
	if v, ok := toInt(seq); ok {
		start = v
	}
	if start > c.seq+1 {
		logx.Log("hub", "%s asked to resume from seq %d; skipping ahead", c.Account, start)
		c.seq = start - 1
	}
	var r []int
	for n := range c.history {
		if n >= start {
			r = append(r, n)
		}
	}
	sort.Ints(r)
	return r
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case string:
		n, err := strconv.Atoi(x)
		return n, err == nil
	case int:
		return x, true
	}
	return 0, false
}

// online reports whether a player can be matched: bots always (when enabled), people while connected.
func (l *Lobby) online(account string) bool {
	if IsBot(account) {
		return l.Bots > 0
	}
	for c := range l.conns[account] {
		if c.alive {
			return true
		}
	}
	return false
}

// HubAssign registers a notification connection.
func (l *Lobby) HubAssign(c *Conn) {
	l.mu.Lock()
	if l.conns[c.Account] == nil {
		l.conns[c.Account] = map[*Conn]bool{}
	}
	l.conns[c.Account][c] = true
	l.mu.Unlock()
	logx.Log("hub", "%s (%s) connected to notification hub", c.Account, l.Nickname(c.Account))
}

// HubDisconnect unregisters it; a player with no connection left leaves queues and sessions.
func (l *Lobby) HubDisconnect(c *Conn) {
	l.mu.Lock()
	delete(l.conns[c.Account], c)
	if len(l.conns[c.Account]) == 0 {
		delete(l.conns, c.Account)
	}
	c.alive = false
	if !l.online(c.Account) {
		l.disconnected(c.Account)
	}
	l.mu.Unlock()
	logx.Log("hub", "%s disconnected from notification hub", c.Account)
}

// publish sends one notification to every connection of each account (each account once).
func (l *Lobby) publish(accounts []string, dataType string, body any) {
	seen := map[string]bool{}
	var list []string
	for _, a := range accounts {
		if seen[a] {
			continue
		}
		seen[a] = true
		list = append(list, a)
		for c := range l.conns[a] {
			c.publish(dataType, body)
		}
	}
	sort.Strings(list)
	logx.Log("hub", "sent %s to %v", dataType, list)
}
