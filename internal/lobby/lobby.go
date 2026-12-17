// Package lobby implements matchmaking, game sessions (lobbies) and the notification hub.
//
// Identity: a player is the IP their game connects from (account "player-<ip>"); names from config/players.json.
// Fake players for solo play are accounts "bot-1".."bot-N".
//
// Files:
//   - lobby.go       the Lobby itself, its background loop and shared helpers
//   - identity.go    accounts, display names and the address each player reached us on
//   - hub.go         notification WebSockets: delivery, numbering and replay
//   - players.go     reading join requests and building player records, bots included
//   - session.go     game sessions: membership, signaling and teardown
//   - matchmaking.go tickets, the matcher and expiry
//   - routes.go      the HTTP API: one handler per route
package lobby

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"reverse-offline/internal/logx"
)

// Signaling is the UDP signaling provider (implemented by the signaling package).
type Signaling interface {
	Allocate(sid, representative string, members []Member, deadline time.Time) bool
	Replace(sid, representative string, members []Member, deadline time.Time) bool
	Descriptor(sid, account string) map[string]any
	Remove(sid string)
	IsAlive(sid string) bool
}

// Member is one joined player as signaling sees it.
type Member struct {
	Account string
	Nonce   uint32
}

// APIError is returned to the HTTP layer as {"error": msg} with Status.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return e.Msg }

func apiErr(status int, f string, a ...any) *APIError { return &APIError{status, fmt.Sprintf(f, a...)} }

// Lobby holds all matchmaking state.
type Lobby struct {
	Root         string // project dir (players.json, bot_script.json)
	MatchPlayers int
	FillWait     int
	Bots         int
	Sig          Signaling

	mu           sync.Mutex
	conns        map[string]map[*Conn]bool
	sessions     map[string]*Session
	order        []string // session creation order (stable iteration)
	tickets      map[string]*Ticket
	queueChanged map[string]float64
	nextOrder    int
	hosts        map[string]string
	hostsMu      sync.Mutex // separate from mu: HostFor is called back from signaling while mu is held
}

// New creates a lobby and starts its matcher.
func New(root string, matchPlayers, fillWait, bots int) *Lobby {
	l := &Lobby{
		Root:         root,
		MatchPlayers: clamp(matchPlayers, 2, 10),
		FillWait:     max(0, fillWait),
		Bots:         clamp(bots, 0, 9),
		conns:        map[string]map[*Conn]bool{},
		sessions:     map[string]*Session{},
		tickets:      map[string]*Ticket{},
		queueChanged: map[string]float64{},
		hosts:        map[string]string{},
	}
	go l.loop()
	return l
}

// loop expires old tickets and sessions and runs the matcher four times a second.
func (l *Lobby) loop() {
	for {
		time.Sleep(250 * time.Millisecond)
		l.tick()
	}
}

func (l *Lobby) tick() {
	defer func() {
		if r := recover(); r != nil {
			logf("matchmaking loop panicked, recovered: %v", r)
		}
	}()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep()
	l.match()
}

func clamp(v, lo, hi int) int { return min(hi, max(lo, v)) }

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func logf(f string, a ...any) { logx.Log("lobby", f, a...) }

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// empty is the empty success body most routes answer with.
func empty() (map[string]any, error) { return map[string]any{}, nil }
