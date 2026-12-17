package signaling

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"time"
)

// DTLS 1.2 PSK server (RFC 6347 / 5487 / 6655), minimal and strict.
const (
	suiteGCM  = 0x00A8
	suiteCCM8 = 0xC0A8
)

var (
	v12          = []byte{0xfe, 0xfd}
	v10          = []byte{0xfe, 0xff}
	cookieSecret = func() []byte { b := make([]byte, 32); rand.Read(b); return b }()
)

func prf(secret []byte, label string, seed []byte, n int) []byte {
	s := append([]byte(label), seed...)
	var out []byte
	a := s
	for len(out) < n {
		m := hmac.New(sha256.New, secret)
		m.Write(a)
		a = m.Sum(nil)
		m = hmac.New(sha256.New, secret)
		m.Write(a)
		m.Write(s)
		out = append(out, m.Sum(nil)...)
	}
	return out[:n]
}

func u24(v int) []byte { return []byte{byte(v >> 16), byte(v >> 8), byte(v)} }

func hsMsg(mtype byte, mseq int, body []byte) []byte {
	b := append([]byte{mtype}, u24(len(body))...)
	b = binary.BigEndian.AppendUint16(b, uint16(mseq))
	b = append(b, 0, 0, 0)
	b = append(b, u24(len(body))...)
	return append(b, body...)
}

type hsBuf struct {
	t      byte
	length int
	data   []byte
	got    int
}

type dtlsConn struct {
	srv           *Server
	addr          *net.UDPAddr
	created, last time.Time
	state         string
	seq           [2]uint64
	transcript    [][]byte
	hs            map[int]*hsBuf
	nextMseq      int // -1 = none yet
	serverMseq    int
	flight        [][]byte
	peer          *Peer
	wire          *WireSession
	suite         int
	clientRandom  []byte
	serverRandom  []byte
	master        []byte
	cAEAD, sAEAD  cipher.AEAD
	cIV, sIV      []byte
	tag           int
	haveCipher    bool
}

func newDTLS(s *Server, addr *net.UDPAddr) *dtlsConn {
	return &dtlsConn{srv: s, addr: addr, created: time.Now(), last: time.Now(), state: "hello",
		hs: map[int]*hsBuf{}, nextMseq: -1}
}

func (c *dtlsConn) record(ctype byte, payload []byte, epoch int, version []byte) []byte {
	s := c.seq[epoch]
	c.seq[epoch]++
	hdrSeq := binary.BigEndian.AppendUint16(nil, uint16(epoch))
	hdrSeq = append(hdrSeq, byte(s>>40), byte(s>>32), byte(s>>24), byte(s>>16), byte(s>>8), byte(s))
	if epoch == 1 {
		nonce := append(append([]byte(nil), c.sIV...), hdrSeq...)
		aad := append(append(append([]byte(nil), hdrSeq...), ctype), version...)
		aad = binary.BigEndian.AppendUint16(aad, uint16(len(payload)))
		payload = c.sAEAD.Seal(append([]byte(nil), hdrSeq...), nonce, payload, aad)
	}
	b := append([]byte{ctype}, version...)
	b = append(b, hdrSeq...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(payload)))
	return append(b, payload...)
}

func (c *dtlsConn) send(d []byte) { c.srv.conn.WriteToUDP(d, c.addr) }

func (c *dtlsConn) sendAppData(p []byte) { c.send(c.record(23, p, 1, v12)) }

func (c *dtlsConn) datagram(data []byte) {
	c.last = time.Now()
	r := &reader{d: data}
	for r.remaining() >= 13 && r.err == nil {
		ctype := r.u8()
		version := r.bytes(2)
		epochSeq := r.bytes(8)
		frag := r.bytes(r.u16())
		if r.err != nil {
			return
		}
		epoch := binary.BigEndian.Uint16(epochSeq[:2])
		if epoch == 1 {
			if !c.haveCipher || len(frag) < 8+c.tag {
				continue
			}
			ct := frag[8:]
			aad := append(append(append([]byte(nil), epochSeq...), ctype), version...)
			aad = binary.BigEndian.AppendUint16(aad, uint16(len(ct)-c.tag))
			nonce := append(append([]byte(nil), c.cIV...), frag[:8]...)
			p, err := c.cAEAD.Open(nil, nonce, ct, aad)
			if err != nil {
				continue // bad MAC / replay: drop silently
			}
			frag = p
		}
		switch ctype {
		case 22:
			c.handshake(frag, epochSeq[2:])
			if c.state == "closed" {
				return
			}
		case 21:
			if len(frag) >= 2 && (frag[0] == 2 || frag[1] == 0) {
				c.close("alert")
				return
			}
		case 23:
			if c.state == "established" && epoch == 1 {
				if err := c.wire.receive(frag); err != nil {
					c.close("protocol rejected: " + err.Error())
					return
				}
				c.srv.dir.mu.Lock()
				c.peer.LastSeen = time.Now()
				c.srv.dir.mu.Unlock()
			}
		}
	}
}

func (c *dtlsConn) handshake(frag, recSeq []byte) {
	r := &reader{d: frag}
	for r.remaining() >= 12 && r.err == nil {
		mtype := r.u8()
		lb := r.bytes(3)
		mseq := r.u16()
		ob := r.bytes(3)
		fb := r.bytes(3)
		if r.err != nil {
			return
		}
		length := int(lb[0])<<16 | int(lb[1])<<8 | int(lb[2])
		off := int(ob[0])<<16 | int(ob[1])<<8 | int(ob[2])
		flen := int(fb[0])<<16 | int(fb[1])<<8 | int(fb[2])
		body := r.bytes(flen)
		if r.err != nil {
			return
		}
		if mtype == 1 && c.state == "hello" {
			if off != 0 || flen != length {
				continue
			}
			c.clientHello(mseq, body, recSeq)
			continue
		}
		if mtype == 1 {
			c.resend()
			continue
		}
		if c.nextMseq < 0 || mseq < c.nextMseq {
			c.resend()
			continue
		}
		b := c.hs[mseq]
		if b == nil {
			b = &hsBuf{t: mtype, length: length, data: make([]byte, length)}
			c.hs[mseq] = b
		}
		if off+flen <= len(b.data) {
			copy(b.data[off:], body)
			b.got += flen
		}
		for {
			nb := c.hs[c.nextMseq]
			if nb == nil || nb.got < nb.length {
				break
			}
			delete(c.hs, c.nextMseq)
			c.nextMseq++
			c.message(nb.t, nb.data)
			if c.state == "closed" {
				return
			}
		}
	}
}

func (c *dtlsConn) clientHello(mseq int, body, recSeq []byte) {
	r := &reader{d: body}
	r.bytes(2)
	c.clientRandom = append([]byte(nil), r.bytes(32)...)
	r.bytes(int(r.u8()))
	cookie := r.bytes(int(r.u8()))
	suites := r.bytes(r.u16())
	r.bytes(int(r.u8()))
	exts := map[int][]byte{}
	if r.remaining() >= 2 {
		er := &reader{d: r.bytes(r.u16())}
		for er.remaining() >= 4 && er.err == nil {
			et := er.u16()
			exts[et] = er.bytes16()
		}
	}
	if r.err != nil {
		return
	}
	m := hmac.New(sha256.New, cookieSecret)
	m.Write([]byte(c.addr.String()))
	m.Write(c.clientRandom)
	want := m.Sum(nil)[:16]
	if !hmac.Equal(cookie, want) {
		hvr := hsMsg(3, mseq, append(append(append([]byte(nil), v10...), byte(len(want))), want...))
		rec := append([]byte{22}, v10...)
		rec = append(rec, 0, 0)
		rec = append(rec, recSeq...)
		rec = binary.BigEndian.AppendUint16(rec, uint16(len(hvr)))
		c.send(append(rec, hvr...))
		return
	}
	offered := map[int]bool{}
	for i := 0; i+1 < len(suites); i += 2 {
		offered[int(binary.BigEndian.Uint16(suites[i:]))] = true
	}
	switch {
	case offered[suiteGCM]:
		c.suite = suiteGCM
	case offered[suiteCCM8]:
		c.suite = suiteCCM8
	default:
		c.send(c.record(21, []byte{2, 0x28}, 0, v12))
		c.srv.drop(c.addr)
		c.state = "closed"
		return
	}
	rs := uint64(0)
	for _, b := range recSeq {
		rs = rs<<8 | uint64(b)
	}
	c.seq[0] = max(c.seq[0], rs)
	c.transcript = [][]byte{hsMsg(1, mseq, body)}
	c.serverMseq = mseq
	c.nextMseq = mseq + 1
	c.serverRandom = binary.BigEndian.AppendUint32(nil, uint32(time.Now().Unix()))
	rnd := make([]byte, 28)
	rand.Read(rnd)
	c.serverRandom = append(c.serverRandom, rnd...)
	var ext []byte
	if _, ok := exts[0xFF01]; ok {
		ext = []byte{0xff, 0x01, 0, 1, 0}
	}
	sh := append(append([]byte(nil), v12...), c.serverRandom...)
	sh = append(sh, 0)
	sh = binary.BigEndian.AppendUint16(sh, uint16(c.suite))
	sh = append(sh, 0)
	if len(ext) > 0 {
		sh = binary.BigEndian.AppendUint16(sh, uint16(len(ext)))
		sh = append(sh, ext...)
	}
	shm := hsMsg(2, c.serverMseq, sh)
	shd := hsMsg(14, c.serverMseq+1, nil)
	c.transcript = append(c.transcript, shm, shd)
	c.flight = [][]byte{append(c.record(22, shm, 0, v12), c.record(22, shd, 0, v12)...)}
	c.state = "wait_ckx"
	c.resend()
}

func (c *dtlsConn) message(mtype byte, body []byte) {
	full := hsMsg(mtype, c.nextMseq-1, body)
	switch {
	case mtype == 16 && c.state == "wait_ckx":
		c.transcript = append(c.transcript, full)
		ident := string((&reader{d: body}).bytes16())
		peer := c.srv.dir.lookup(ident)
		if peer == nil || peer.Conn != nil {
			logf("%s unknown/duplicate PSK identity - rejected", c.addr)
			c.send(c.record(21, []byte{2, 0x73}, 0, v12))
			c.srv.drop(c.addr)
			c.state = "closed"
			return
		}
		c.peer = peer
		psk := peer.PSK
		pms := binary.BigEndian.AppendUint16(nil, uint16(len(psk)))
		pms = append(pms, make([]byte, len(psk))...)
		pms = binary.BigEndian.AppendUint16(pms, uint16(len(psk)))
		pms = append(pms, psk...)
		c.master = prf(pms, "master secret", append(append([]byte(nil), c.clientRandom...), c.serverRandom...), 48)
		kb := prf(c.master, "key expansion", append(append([]byte(nil), c.serverRandom...), c.clientRandom...), 40)
		ck, sk := kb[:16], kb[16:32]
		c.cIV, c.sIV = kb[32:36], kb[36:40]
		cb, _ := aes.NewCipher(ck)
		sb, _ := aes.NewCipher(sk)
		if c.suite == suiteGCM {
			c.cAEAD, _ = cipher.NewGCM(cb)
			c.sAEAD, _ = cipher.NewGCM(sb)
			c.tag = 16
		} else {
			c.cAEAD, c.sAEAD, c.tag = newCCM(cb, 8), newCCM(sb, 8), 8
		}
		c.haveCipher = true
		c.state = "wait_finished"
	case mtype == 20 && c.state == "wait_finished":
		h := sha256.New()
		for _, t := range c.transcript {
			h.Write(t)
		}
		expect := prf(c.master, "client finished", h.Sum(nil), 12)
		if !hmac.Equal(expect, body) {
			c.send(c.record(21, []byte{2, 0x33}, 1, v12))
			c.srv.drop(c.addr)
			c.state = "closed"
			return
		}
		c.transcript = append(c.transcript, full)
		h = sha256.New()
		for _, t := range c.transcript {
			h.Write(t)
		}
		sfin := prf(c.master, "server finished", h.Sum(nil), 12)
		fin := hsMsg(20, c.serverMseq+2, sfin)
		c.flight = [][]byte{append(c.record(20, []byte{1}, 0, v12), c.record(22, fin, 1, v12)...)}
		c.resend()
		c.established()
	}
}

func (c *dtlsConn) resend() {
	for _, d := range c.flight {
		c.send(d)
	}
}

func (c *dtlsConn) established() {
	d := c.srv.dir
	d.mu.Lock()
	if c.peer.Conn != nil {
		d.mu.Unlock()
		c.close("duplicate association")
		return
	}
	c.wire = newWireSession(c.srv, c.peer, c.sendAppData)
	c.peer.Conn = c.wire
	c.peer.LastSeen = time.Now()
	d.mu.Unlock()
	c.state = "established"
	suite := "GCM"
	if c.suite == suiteCCM8 {
		suite = "CCM8"
	}
	logf("DTLS up: %s (peer %d) from %s suite %s", c.peer.Account, c.peer.Number, c.addr, suite)
}

func (c *dtlsConn) tick() {
	t := time.Now()
	if c.state != "established" {
		if t.Sub(c.created) > handshakeTimeout {
			c.srv.drop(c.addr)
		}
		return
	}
	if c.wire.closed {
		r := c.wire.closeReason
		if r == "" {
			r = "session removed"
		}
		c.close(r)
		return
	}
	if t.Sub(c.last) > idleTimeout {
		c.close("idle")
		return
	}
	if err := c.wire.tick(); err != nil {
		c.close(err.Error())
	}
}

func (c *dtlsConn) close(why string) {
	if c.state == "established" && c.peer != nil {
		d := c.srv.dir
		d.mu.Lock()
		if c.peer.Conn == c.wire {
			c.peer.Conn = nil
			c.peer.Alloc.Failed = true
		}
		d.mu.Unlock()
		logf("%s disconnected: %s", c.peer.Account, why)
		c.send(c.record(21, []byte{1, 0}, 1, v12))
	}
	c.state = "closed"
	c.srv.drop(c.addr)
}
