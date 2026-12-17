package lobby

import (
	"time"
)

// Session is a game session (match or private lobby).
type Session struct {
	ID             string
	Reserved       []string                  // everyone with a seat, in seat order; joined or not
	Players        map[string]map[string]any // joined players by account
	Representative string                    // the host
	Capacity       int
	Deadline       float64 // a match that has not started signaling ends here
	Created        int64
	Sequence       int
	JoinDisabled   bool
	UseCrossPlay   bool
	OfferID        string
	Keyword        string // set only for private lobbies
	Custom1        string
	Custom2        string
	sigTimeout     int
	sigDeadline    float64 // 0 = none
	Allocated      bool
}

func (s *Session) private() bool { return s.Keyword != "" }

// allJoined reports that every seat holder has joined.
func (s *Session) allJoined() bool { return len(s.Players) == len(s.Reserved) }

func (s *Session) sigStatus() string {
	if s.Allocated {
		return "COMPLETED"
	}
	if s.sigDeadline == 0 {
		return "NONE"
	}
	return "IN_PROGRESS"
}

// requestSignaling starts the signaling countdown. Asking again with the same timeout is fine; a different one is not.
func (s *Session) requestSignaling(timeout int) error {
	if s.sigTimeout != 0 {
		if s.sigTimeout != timeout {
			return apiErr(409, "A connection setup with a different time limit is already waiting.")
		}
		return nil
	}
	s.sigTimeout = timeout
	s.sigDeadline = now() + float64(timeout)
	return nil
}

func (s *Session) reservedHas(a string) bool {
	for _, r := range s.Reserved {
		if r == a {
			return true
		}
	}
	return false
}

func (s *Session) unreserve(account string) {
	for i, a := range s.Reserved {
		if a == account {
			s.Reserved = append(s.Reserved[:i], s.Reserved[i+1:]...)
			return
		}
	}
}

// newSession opens a session with seats for accounts (duplicates dropped); the first is the host.
func (l *Lobby) newSession(accounts []string, capacity int, deadline float64, keyword string) *Session {
	var seats []string
	seen := map[string]bool{}
	for _, a := range accounts {
		if !seen[a] {
			seen[a] = true
			seats = append(seats, a)
		}
	}
	s := &Session{ID: newID(), Reserved: seats, Players: map[string]map[string]any{}, Representative: accounts[0],
		Capacity: capacity, Deadline: deadline, Created: time.Now().Unix(), Sequence: 1, Keyword: keyword}
	l.sessions[s.ID] = s
	l.order = append(l.order, s.ID)
	return s
}

// sessionList returns live sessions oldest first, and forgets ended ones.
func (l *Lobby) sessionList() []*Session {
	var r []*Session
	var keep []string
	for _, id := range l.order {
		if s, ok := l.sessions[id]; ok {
			r = append(r, s)
			keep = append(keep, id)
		}
	}
	l.order = keep
	return r
}

// inSession reports whether account holds a seat in any live session.
func (l *Lobby) inSession(account string) bool {
	for _, s := range l.sessionList() {
		if s.reservedHas(account) {
			return true
		}
	}
	return false
}

func (l *Lobby) byKeyword(keyword string) *Session {
	for _, s := range l.sessionList() {
		if s.private() && s.Keyword == keyword {
			return s
		}
	}
	return nil
}

// sessionEvent notifies recipients (by default every seat holder) of a change to s.
func (l *Lobby) sessionEvent(s *Session, suffix string, body map[string]any, recipients []string) {
	b := map[string]any{}
	for k, v := range body {
		b[k] = v
	}
	b["sessionId"] = s.ID
	b["gameSessionSequenceNo"] = s.Sequence
	if recipients == nil {
		recipients = s.Reserved
	}
	l.publish(recipients, "gameSession:"+suffix, b)
}

// bumpSequence advances s and tells everyone, for changes that carry no other notification.
func (l *Lobby) bumpSequence(s *Session) {
	s.Sequence++
	l.sessionEvent(s, "operateSequenceNo", map[string]any{"skip": 0}, nil)
}

// addPlayer seats and joins a player, and announces them.
func (l *Lobby) addPlayer(s *Session, account string, player map[string]any) {
	s.Players[account] = player
	s.Sequence++
	l.sessionEvent(s, "member:players:created", map[string]any{"member": map[string]any{"players": []any{player}}}, nil)
}

// serialize is a session as GET /v1/gameSession reports it. fields limits the optional fields (nil = all);
// states picks which members are listed (RESERVED, JOINED).
func serialize(s *Session, fields map[string]bool, states map[string]bool) map[string]any {
	members := []any{}
	for _, a := range s.Reserved {
		p := s.Players[a]
		state := "RESERVED"
		if p != nil {
			state = "JOINED"
		}
		if !states[state] {
			continue
		}
		if p == nil {
			p = reservedPlayer(a)
		}
		members = append(members, p)
	}
	r := map[string]any{"sessionId": s.ID, "gameSessionSequenceNo": s.Sequence, "createdTimestamp": s.Created,
		"representative": map[string]any{"accountId": s.Representative}, "maxPlayers": s.Capacity,
		"serviceEncryptionKey": "", "signaling": s.sigStatus(),
		"member": map[string]any{"players": members, "spectators": []any{}}}
	optional := []struct {
		field, key string
		value      any
	}{
		{"maxSpectators", "maxSpectators", 0},
		{"joinDisabled", "joinDisabled", s.JoinDisabled},
		{"customData1", "customData1", s.Custom1},
		{"customData2", "customData2", s.Custom2},
		{"useCrossPlay", "useCrossPlay", s.UseCrossPlay},
		{"usePlayerSession", "usePlayerSession", false},
		{"supportedServices", "supportedService", []any{"steam"}},
		{"matchmaking", "matchmaking", map[string]any{"offerId": s.OfferID}},
	}
	for _, o := range optional {
		if fields == nil || fields[o.field] {
			r[o.key] = o.value
		}
	}
	return r
}

// endSession closes s, frees its signaling and fails any offer still pointing at it.
func (l *Lobby) endSession(s *Session) {
	delete(l.sessions, s.ID)
	if l.Sig != nil {
		l.Sig.Remove(s.ID)
	}
	for _, t := range l.tickets {
		if t.SessionID == s.ID && t.State == ticketOffered {
			l.failOffer(t)
		}
	}
	logf("closed session %s", s.ID[:8])
}

// leaveSession removes account from s. A public match, or a private lobby its host leaves, ends instead.
// reason "kicked" or "forced" is reported to the others as CLIENT_KILLED.
func (l *Lobby) leaveSession(s *Session, account, reason string) {
	if !s.private() || s.Representative == account {
		l.endSession(s)
		return
	}
	recipients := append([]string(nil), s.Reserved...)
	player := s.Players[account]
	delete(s.Players, account)
	s.unreserve(account)
	if player == nil {
		return
	}
	s.Sequence++
	gone := map[string]any{}
	for k, v := range player {
		gone[k] = v
	}
	if reason == "kicked" || reason == "forced" {
		gone["joinState"] = "CLIENT_KILLED"
	}
	l.sessionEvent(s, "member:players:deleted", map[string]any{"member": map[string]any{"players": []any{gone}}}, recipients)
	logf("%s left session %s, players %d/%d", account, s.ID[:8], len(s.Players), s.Capacity)
	if !s.Allocated {
		return
	}
	if len(s.Players) < 2 {
		if l.Sig != nil {
			l.Sig.Remove(s.ID)
		}
		s.Allocated = false
	} else {
		l.refreshSignaling(s, "")
	}
}

// disconnected cancels the searches and leaves the sessions of a player whose last connection closed.
func (l *Lobby) disconnected(account string) {
	for _, t := range l.tickets {
		if t.Owner == account && t.State == ticketQueued {
			l.queueChanged[t.Ruleset] = now()
			t.State = ticketCanceled
			t.Sequence++
		}
	}
	for _, s := range l.sessionList() {
		if s.reservedHas(account) {
			l.leaveSession(s, account, "")
		}
	}
}

// ---------------------------------------------------------------- signaling

// members lists the joined players, in seat order, for the signaling server.
func (l *Lobby) members(s *Session) []Member {
	var r []Member
	for _, a := range s.Reserved {
		if p := s.Players[a]; p != nil {
			n, _ := ReadNonce(p["customData1"].(string))
			r = append(r, Member{a, n})
		}
	}
	return r
}

// readyForSignaling: signaling was requested, at least two players and every seat holder has joined.
func (l *Lobby) readyForSignaling(s *Session) bool {
	return l.Sig != nil && len(s.Players) >= 2 && s.allJoined()
}

// tryAllocate starts signaling once s is ready, and hands each player their endpoint.
func (l *Lobby) tryAllocate(s *Session) {
	if s.Allocated || s.sigDeadline == 0 || !l.readyForSignaling(s) {
		return
	}
	if !l.Sig.Allocate(s.ID, s.Representative, l.members(s), time.Unix(0, int64(s.sigDeadline*1e9))) {
		return
	}
	s.Allocated = true
	s.Sequence++
	for _, a := range s.Reserved {
		if d := l.Sig.Descriptor(s.ID, a); d != nil {
			l.sendSignaling(s, a, d)
		}
	}
}

// refreshSignaling re-registers the players after the line-up changed. With credentialAccount set, that player
// gets their endpoint and everyone else a sequence bump.
func (l *Lobby) refreshSignaling(s *Session, credentialAccount string) {
	if s.sigTimeout == 0 || !l.readyForSignaling(s) {
		return
	}
	if !l.Sig.Replace(s.ID, s.Representative, l.members(s), time.Now().Add(time.Duration(s.sigTimeout)*time.Second)) {
		return
	}
	s.Allocated = true
	if credentialAccount == "" {
		return
	}
	s.Sequence++
	for _, a := range s.Reserved {
		var d map[string]any
		if a == credentialAccount {
			d = l.Sig.Descriptor(s.ID, a)
		}
		if d != nil {
			l.sendSignaling(s, a, d)
		} else {
			l.publish([]string{a}, "gameSession:operateSequenceNo",
				map[string]any{"sessionId": s.ID, "gameSessionSequenceNo": s.Sequence, "skip": 0})
		}
	}
}

func (l *Lobby) sendSignaling(s *Session, account string, descriptor map[string]any) {
	l.publish([]string{account}, "gameSession:signaling:created",
		map[string]any{"sessionId": s.ID, "gameSessionSequenceNo": s.Sequence, "signaling": descriptor})
}
