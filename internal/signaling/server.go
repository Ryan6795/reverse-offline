package signaling

import (
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// Server is the UDP signaling server. All connection state is touched only by its goroutine.
type Server struct {
	conn  *net.UDPConn
	conns map[string]*dtlsConn
	dir   *Directory
	bots  BotHandler
}

// Start binds UDP port and runs the server; it returns the Directory for the lobby.
func Start(root string, port int, hostFor func(string) string, bots BotHandler) (*Directory, error) {
	if p := os.Getenv("REBE_SIGNALING_PORT"); p != "" {
		fmt.Sscan(p, &port)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		return nil, err
	}
	if bots == nil {
		bots = mirrorBot{}
	}
	bots.Warm()
	s := &Server{conn: conn, conns: map[string]*dtlsConn{}, dir: newDirectory(root, port, hostFor), bots: bots}
	go s.run()
	logf("listening on UDP 0.0.0.0:%d (DTLS-PSK)", port)
	return s.dir, nil
}

func (s *Server) drop(a *net.UDPAddr) { delete(s.conns, a.String()) }

func (s *Server) run() {
	buf := make([]byte, 65535)
	last := time.Now()
	for {
		s.conn.SetReadDeadline(time.Now().Add(4 * time.Millisecond))
		n, addr, err := s.conn.ReadFromUDP(buf)
		if err == nil {
			key := addr.String()
			c := s.conns[key]
			if c == nil && len(s.conns) < 64 {
				c = newDTLS(s, addr)
				s.conns[key] = c
			}
			if c != nil {
				data := append([]byte(nil), buf[:n]...)
				func() {
					defer func() {
						if r := recover(); r != nil {
							logf("%s error: %v", addr, r)
							c.close(fmt.Sprint(r))
						}
					}()
					c.datagram(data)
				}()
			}
		} else {
			var ne net.Error
			if !(errors.As(err, &ne) && ne.Timeout()) {
				time.Sleep(time.Millisecond)
			}
		}
		if t := time.Now(); t.Sub(last) >= 4*time.Millisecond {
			last = t
			for _, c := range s.conns {
				func() {
					defer func() {
						if r := recover(); r != nil {
							logf("tick error %v", r)
							c.close(fmt.Sprint(r))
						}
					}()
					c.tick()
				}()
			}
		}
	}
}
