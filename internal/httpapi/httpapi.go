// Package httpapi serves the game's HTTP services and the notification WebSocket.
// The launch option /Rebe/HjmUriStr:http://<host>:5080 points the game here over plain HTTP; port 443 with
// TLS (hosts-file setup) is auto-detected per connection.
package httpapi

import (
	"bufio"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reverse-offline/internal/paths"
	"strconv"
	"strings"
	"sync"
	"time"

	"reverse-offline/internal/lobby"
	"reverse-offline/internal/logx"
)

const app = "RVS-B-WW"

var sessionKey = func() string {
	h := sha256.Sum256([]byte("rebe-mock-session"))
	return strings.ToUpper(hex.EncodeToString(h[:]))
}()

// TUVer is the title update the server reports ("TUVer" in custom_property), one of PatchTypes; "" = not sent.
// The game takes its current patch from it (ExtraContentsManager.CurrentPatchType) and every character carries
// the patch that released it (CharacterSpawnData.PatchType), so it decides which characters can be picked.
// A value newer than the game's own content makes it say a newer version is available and drop the connection:
// on Steam build 11027038 TITLE_UPDATE_3_B and later do that, TITLE_UPDATE_3_5 is accepted and has every
// survivor (Canine, the last one, is missing on 2_B). Set with "serve --tu" (the panel's Game content setting).
var TUVer = DefaultTU

// DefaultTU is the newest title update the last Steam build accepts.
const DefaultTU = "TITLE_UPDATE_3_5"

// PatchTypes is app.village.ExtraContents.PatchType, oldest first.
var PatchTypes = []string{"PREMASTER", "MAIN_GAME", "TITLE_UPDATE_1_0", "TITLE_UPDATE_1_A", "TITLE_UPDATE_1_B",
	"TITLE_UPDATE_2_3", "TITLE_UPDATE_2_A", "TITLE_UPDATE_2_B", "TITLE_UPDATE_3_5", "TITLE_UPDATE_3_A",
	"TITLE_UPDATE_3_B", "TITLE_UPDATE_3_C", "TITLE_UPDATE_4_9", "TITLE_UPDATE_4_A", "TITLE_UPDATE_4_B"}

// ValidTU reports whether tu can be sent ("" = send nothing).
func ValidTU(tu string) bool {
	for _, p := range PatchTypes {
		if p == tu {
			return true
		}
	}
	return tu == ""
}

// customProperty: the keys app.village.network.CustomPropertyParser reads (its built-in stub also has
// maintenance.end_time, Version, EulaVer, OBT and LoserValue_NewCharacter).
func customProperty() string {
	m := map[string]any{
		"D2Deadline": "655122816000000000", "ELOFormulaConstant": "400", "MR_Factor": "1.0",
		"LoserValues": []any{map[string]any{"MR_Under": 1500, "LoserValue": 0.95},
			map[string]any{"MR_Under": 2000, "LoserValue": 0.9}, map[string]any{"MR_Under": 3300, "LoserValue": 0.9}},
		"Weapons": []any{}, "Skills": []any{}}
	if TUVer != "" {
		m["TUVer"] = TUVer
	}
	b, _ := json.Marshal(m)
	return base64.StdEncoding.EncodeToString(b)
}

var services = []string{"mtms", "notification", "crossapp", "presence", "relationship", "messaging",
	"lastonemile", "playarea", "matchmaking", "gamesession"}

// Server answers HTTP requests for one lobby.
type Server struct {
	Root  string
	Lobby *lobby.Lobby
}

func logf(f string, a ...any) { logx.Log("http", f, a...) }

type reply struct {
	status int
	body   any // map / []byte
	ctype  string
}

func (s *Server) bases(r *http.Request) (string, string) {
	tls := r.TLS != nil
	host := r.Host
	if host == "" {
		if tls {
			host = "hjm.rebe.capcom.com"
		} else {
			host = "127.0.0.1:5080"
		}
	}
	if tls {
		return "https://" + host, "wss://" + host + "/"
	}
	return "http://" + host, "ws://" + host + "/"
}

func makeToken(t int64) string {
	p, _ := json.Marshal(map[string]any{"iat": t, "exp": t + 7*86400, "linked": true})
	enc := strings.TrimRight(base64.StdEncoding.EncodeToString(p), "=")
	h := md5.Sum([]byte(strconv.FormatInt(t, 10)))
	return "header." + enc + "." + hex.EncodeToString(h[:])
}

func (s *Server) respond(r *http.Request, body []byte) reply {
	p := r.URL.Path
	rel := path.Clean("/" + p)[1:]
	if f := filepath.Join(paths.Root(s.Root).Responses(), filepath.FromSlash(rel)); rel != "" {
		if st, err := os.Stat(f); err == nil && !st.IsDir() {
			data, _ := os.ReadFile(f)
			logf("serving override file config/responses/%s", rel)
			return reply{200, data, "application/json; charset=utf-8"}
		}
	}
	httpBase, wsBase := s.bases(r)
	seg := strings.Split(strings.TrimRight(p, "/"), "/")
	t := time.Now().Unix()
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	acct := lobby.AccountForIP(ip)
	nick := s.Lobby.Nickname(acct)
	m := r.Method
	ok := func(v any) reply { return reply{200, v, ""} }
	trim := strings.TrimRight(p, "/")

	if strings.HasPrefix(p, "/v1/matchmaking") || strings.HasPrefix(p, "/v1/gameSession") {
		req := map[string]any{}
		if strings.TrimSpace(string(body)) != "" {
			var v any
			if err := json.Unmarshal(body, &v); err != nil {
				return reply{400, map[string]any{"error": "Invalid JSON."}, ""}
			}
			if mm, ok := v.(map[string]any); ok {
				req = mm
			}
		}
		q := map[string]string{}
		for k, v := range r.URL.Query() {
			q[k] = v[len(v)-1]
		}
		res, err := s.Lobby.Handle(acct, m, p, q, r.Header.Get, req)
		if err != nil {
			if ae, ok := err.(*lobby.APIError); ok {
				logf("lobby error %d: %s", ae.Status, ae.Msg)
				return reply{ae.Status, map[string]any{"error": ae.Msg}, ""}
			}
			return reply{500, map[string]any{"error": err.Error()}, ""}
		}
		return ok(res)
	}
	switch {
	case strings.HasPrefix(p, "/systems/") && strings.HasSuffix(p, "/system.json"):
		return ok(map[string]any{"json_ver": "1.0.1", "api_timeout": 60000, "mtm": httpBase, "mtms": httpBase,
			"tmr": httpBase, "nkm": "", "selector": httpBase, "working_state": "alive", "custom_property": customProperty()})
	case p == "/v1/selector/destination":
		var svc []any
		for _, n := range services {
			ep := httpBase
			if n == "notification" {
				ep = wsBase
			}
			svc = append(svc, map[string]any{"name": n, "endpoint": ep, "apiTimeout": 30000})
		}
		return ok(map[string]any{
			"notificationTransportParameter": map[string]any{"reconnectRetryNum": 5, "reconnectWaitTime": 5000, "reconnectCapTime": 30000},
			"gameSessionParameter":           map[string]any{"sureNotificationTimeout": map[string]any{"defaultTimeout": 60000}, "abandonedTimeout": 120000},
			"matchmakingParameter":           map[string]any{"sureNotificationTimeout": map[string]any{"defaultTimeout": 60000}},
			"authsessionParameter":           map[string]any{"gameServiceActivatedAfterOpenTime": 1},
			"services":                       svc})
	case strings.HasPrefix(p, "/v1/steam-steam/sign/") || strings.HasPrefix(p, "/v1/refresh/") || trim == "/v1/token/refresh":
		return ok(map[string]any{"rebe_token": makeToken(t), "gcp_token": "local-rebe-token", "gcp_token_expire": t + 7*86400})
	case strings.HasPrefix(p, "/v1/open/"):
		return ok(map[string]any{"expires_at": t + 86400, "session_key": sessionKey})
	case strings.HasPrefix(p, "/v1/verify/"):
		return ok(map[string]any{"id_token": map[string]any{"sub": acct, "sub_nickname": nick}})
	case strings.HasPrefix(p, "/v1/close/"), strings.HasPrefix(p, "/v1/accuse/"):
		return ok(map[string]any{})
	case trim == "/v1/batch-get/service-id/reverse":
		return ok(map[string]any{"matched": []any{map[string]any{"sub": acct}}, "unmatched": []any{}})
	case trim == "/v1/batch-get/service-id":
		return ok(map[string]any{"matched": []any{map[string]any{"service": "steam", "sub": acct, "service_user_id": acct}}, "unmatched": []any{}})
	case strings.HasPrefix(p, "/v1/service_profile/by_sub"):
		sub := acct
		if len(seg) > 4 {
			sub = seg[4]
		}
		return ok(map[string]any{"users": []any{map[string]any{"service": "steam", "sub": sub, "service_profiles": []any{
			map[string]any{"service": "steam", "service_user_id": sub, "nickname": s.Lobby.Nickname(sub)}}}}})
	case strings.HasPrefix(p, "/v1/nickname/by_match"):
		sub := acct
		if len(seg) > 4 {
			sub = seg[4]
		}
		return ok(map[string]any{"users": []any{map[string]any{"service": "steam", "sub": sub,
			"nicknames": []any{map[string]any{"service": "steam", "nickname": s.Lobby.Nickname(sub)}}}}})
	case p == "/v1/crossapp/apps":
		return ok(map[string]any{"apps": []any{map[string]any{"name": "reverse"}}})
	case trim == "/v1/presence/presence/get" || trim == "/v1/presence/gamesession":
		return ok(map[string]any{"presences": []any{map[string]any{"accountId": acct, "online": true, "lastOfflineChangedAt": 0,
			"apps": []any{map[string]any{"app": "reverse", "platform": "steam", "service": "steam", "userId": acct, "gamesessionIds": []any{}}}}}})
	case p == "/v1/relationship/1stparty":
		return ok(map[string]any{"requestList": []any{}, "relations": []any{}})
	case strings.HasPrefix(p, "/v2/relationship/relation"):
		if m == "GET" {
			return ok(map[string]any{"amount": 0, "relations": []any{}})
		}
		return ok(map[string]any{})
	case strings.HasPrefix(p, "/v2/relationship/friend/request"):
		if m == "GET" {
			return ok(map[string]any{"amount": 0, "requestType": "FRIEND_REQ", "requestList": []any{}})
		}
		return ok(map[string]any{})
	case strings.HasPrefix(p, "/v1/playarea/user"):
		return ok(playarea(app))
	case strings.HasPrefix(p, "/v1/lastonemile/playarea/"):
		pid := seg[len(seg)-1]
		pa := playarea(pid)
		pa["playarea"], pa["region"] = pid, pid
		return ok(pa)
	case p == "/v1/messaging/message":
		if m == "GET" {
			return ok(map[string]any{"messages": []any{}})
		}
		h := md5.Sum([]byte(strconv.FormatInt(t, 10)))
		return ok(map[string]any{"messageId": hex.EncodeToString(h[:])})
	}
	lp := strings.ToLower(p)
	if strings.Contains(lp, "/eula") || strings.Contains(lp, "/privacy") || strings.Contains(lp, "/manual") {
		return reply{200, []byte("<html><body><h1>Terms</h1><p>Accepted.</p></body></html>"), "text/html; charset=utf-8"}
	}
	logf("!! UNHANDLED ENDPOINT %s %s - returning {}", m, r.URL.RequestURI())
	return ok(map[string]any{})
}

func playarea(id string) map[string]any {
	return map[string]any{"set": map[string]any{"area": id, "region": id}, "auto": map[string]any{"area": id, "region": id},
		"areas": []any{map[string]any{"name": id, "regions": []any{map[string]any{"name": id, "state": "up", "latency": 1}}}}}
}

// ServeHTTP logs and answers one request (or upgrades to the notification WebSocket).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var hb strings.Builder
	for k, v := range r.Header {
		fmt.Fprintf(&hb, "%s: %s\n", k, strings.Join(v, ", "))
	}
	msg := fmt.Sprintf("REQUEST %s %s%s\n%s", r.Method, r.Host, r.URL.RequestURI(), strings.TrimRight(hb.String(), "\n"))
	if len(body) > 0 {
		b := string(body)
		if len(b) > 4000 {
			b = b[:4000]
		}
		msg += fmt.Sprintf("\nBODY (%d bytes): %s", len(body), b)
	}
	logf("%s", msg)
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		s.websocket(w, r)
		return
	}
	rep := s.respond(r, body)
	var data []byte
	switch b := rep.body.(type) {
	case []byte:
		data = b
	default:
		data, _ = json.Marshal(b)
		if rep.ctype == "" {
			rep.ctype = "application/json; charset=utf-8"
		}
	}
	w.Header().Set("Content-Type", rep.ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Server", "nginx")
	w.WriteHeader(rep.status)
	if r.Method != "HEAD" {
		w.Write(data)
	}
	d := string(data)
	if len(d) > 500 {
		d = d[:500]
	}
	logf("RESPONSE %d %s -> %s", rep.status, r.URL.RequestURI(), d)
}

// ---------------------------------------------------------------- WebSocket (notification hub)

func (s *Server) websocket(w http.ResponseWriter, r *http.Request) {
	h := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", 500)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(h[:]) + "\r\n"
	if p := r.Header.Get("Sec-WebSocket-Protocol"); p != "" {
		resp += "Sec-WebSocket-Protocol: " + strings.TrimSpace(strings.Split(p, ",")[0]) + "\r\n"
	}
	rw.WriteString(resp + "\r\n")
	rw.Flush()
	logf("WEBSOCKET upgraded on %s", r.URL.Path)
	var wmu sync.Mutex
	send := func(payload []byte, op byte) error {
		n := len(payload)
		head := []byte{0x80 | op}
		switch {
		case n < 126:
			head = append(head, byte(n))
		case n < 65536:
			head = binary.BigEndian.AppendUint16(append(head, 126), uint16(n))
		default:
			head = binary.BigEndian.AppendUint64(append(head, 127), uint64(n))
		}
		wmu.Lock()
		defer wmu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Write(append(head, payload...)); err != nil {
			return err
		}
		if op == 1 {
			d := string(payload)
			if len(d) > 500 {
				d = d[:500]
			}
			logf("WS -> %s", d)
		}
		return nil
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	account := lobby.AccountForIP(ip)
	var hub *lobby.Conn
	defer func() {
		if hub != nil {
			s.Lobby.HubDisconnect(hub)
		}
	}()
	br := rw.Reader
	for {
		op, data, err := readFrame(br)
		if err != nil {
			logf("WEBSOCKET closed: %v", err)
			return
		}
		d := string(data)
		if len(d) > 2000 {
			d = d[:2000]
		}
		logf("WS <- op=%d len=%d: %s", op, len(data), d)
		switch op {
		case 8:
			send(nil, 8)
			return
		case 9:
			send(data, 0xA)
		case 1:
			var msg map[string]any
			json.Unmarshal(data, &msg)
			cmd, _ := msg["command"].(string)
			switch {
			case cmd == "session_assign":
				if hub == nil {
					hub = lobby.NewConn(account, func(t string) error { return send([]byte(t), 1) })
					s.Lobby.HubAssign(hub)
				}
				hub.Ack(cmd)
			case cmd == "session_refresh":
				b, _ := json.Marshal(map[string]any{"dataFormatType": "CMD_RESPONSE", "command": cmd})
				send(b, 1)
			case cmd == "retransmission" && hub != nil:
				args, _ := msg["args"].(map[string]any)
				hub.Replay(args)
			default:
				logf("WS unknown command %q - not answered", cmd)
			}
		}
	}
}

func readFrame(r *bufio.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	op := hdr[0] & 0x0f
	n := uint64(hdr[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if n > 1<<24 {
		return 0, nil, fmt.Errorf("frame too large")
	}
	var mask [4]byte
	if hdr[1]&0x80 != 0 {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, err
	}
	for i := range data {
		data[i] ^= mask[i%4]
	}
	return op, data, nil
}

// ---------------------------------------------------------------- listeners (TLS auto-detect)

type peekConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekConn) Read(b []byte) (int, error) { return c.r.Read(b) }

type autoListener struct {
	net.Listener
	tls  *tls.Config
	port int
}

func (l *autoListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		logf("TCP CONNECT from %s on port %d", c.RemoteAddr(), l.port)
		c.SetReadDeadline(time.Now().Add(60 * time.Second))
		br := bufio.NewReader(c)
		first, err := br.Peek(1)
		if err != nil {
			logf("connection from %s closed without sending anything", c.RemoteAddr())
			c.Close()
			continue
		}
		c.SetReadDeadline(time.Time{})
		pc := &peekConn{c, br}
		if first[0] == 0x16 {
			if l.tls == nil {
				logf("TLS from %s but no certificate in certs/ - closing", c.RemoteAddr())
				c.Close()
				continue
			}
			return tls.Server(pc, l.tls), nil
		}
		return pc, nil
	}
}

// Listen serves the API on each port (plain HTTP and, if certs/server.crt exists, TLS on the same port).
func (s *Server) Listen(ports []int) (int, error) {
	var tcfg *tls.Config
	if cert, err := tls.LoadX509KeyPair(filepath.Join(paths.Root(s.Root).Certs(), "server.crt"),
		filepath.Join(paths.Root(s.Root).Certs(), "server.key")); err == nil {
		tcfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	n := 0
	for _, port := range ports {
		ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
		if err != nil {
			logf("Skipping port %d: %v", port, err)
			continue
		}
		n++
		srv := &http.Server{Handler: s, ReadHeaderTimeout: 60 * time.Second}
		go srv.Serve(&autoListener{ln, tcfg, port})
		logx.Log("main", "[reverse-offline] listening on 0.0.0.0:%d (plain HTTP%s)", port, map[bool]string{true: " + TLS", false: ""}[tcfg != nil])
	}
	if n == 0 {
		return 0, fmt.Errorf("no port could be bound")
	}
	return n, nil
}

var _ = url.Parse
