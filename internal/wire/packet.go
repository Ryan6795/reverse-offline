package wire

import (
	"encoding/binary"
	"sync"
	"time"
)

// Msg is one channel 0x20 message as it goes on the wire.
type Msg struct {
	Flags byte
	Data  []byte
}

// DataPacket builds a 04 02 packet: tokens, channel 0x20 header (seq32, rel, ack, 0xff, 0) and messages.
func DataPacket(bot, game, seq uint32, rel, ack byte, msgs []Msg) []byte {
	ch := []byte{0x20}
	ch = binary.BigEndian.AppendUint32(ch, seq)
	ch = append(ch, rel, ack, 0xff, 0)
	for _, m := range msgs {
		fl := m.Flags
		if len(m.Data) > 0xff {
			fl |= 4
		}
		ch = append(ch, fl, byte(len(m.Data)))
		ch = append(ch, m.Data...)
	}
	return envelope(bot, game, ch)
}

// Heartbeat is an empty channel 0x20 packet carrying only an ack.
func Heartbeat(bot, game, seq uint32, ack byte) []byte {
	ch := []byte{0x20}
	ch = binary.BigEndian.AppendUint32(ch, seq)
	ch = append(ch, 0, ack, 0xff, 0)
	return envelope(bot, game, ch)
}

func envelope(sender, dest uint32, ch []byte) []byte {
	b := []byte{0x04, 0x02}
	b = binary.BigEndian.AppendUint32(b, sender)
	b = binary.BigEndian.AppendUint32(b, dest)
	b = binary.BigEndian.AppendUint16(b, uint16(len(ch)))
	return append(b, ch...)
}

// ChannelPlain returns the channel payload of a 04 02 body with channel-level compression removed, or nil
// if it isn't a decodable channel 0x20 packet.
func ChannelPlain(body []byte) []byte {
	if len(body) < 12 {
		return nil
	}
	ln := int(binary.BigEndian.Uint16(body[10:12]))
	end := 12 + ln
	if end > len(body) {
		end = len(body)
	}
	ch := body[12:end]
	if len(ch) == 0 {
		return nil
	}
	if ch[0]&0x80 != 0 {
		d, err := Decode(ch[1:], nil)
		if err != nil {
			return nil
		}
		ch = append([]byte{ch[0] & 0x7f}, d...)
	}
	if ch[0] != 0x20 || len(ch) < 9 {
		return nil
	}
	return ch
}

// IsHeartbeat reports an empty channel 0x20 packet.
func IsHeartbeat(body []byte) bool {
	ch := ChannelPlain(body)
	return ch != nil && len(ch) == 9
}

// ReliableLast returns the highest reliable seq carried by a packet.
func ReliableLast(body []byte) (byte, bool) {
	ch := ChannelPlain(body)
	if ch == nil {
		return 0, false
	}
	n := 0
	for i := 9; i+2 <= len(ch); {
		fl := ch[i]
		ln := int(ch[i+1])
		if fl&4 != 0 {
			ln += 256
		}
		if fl&3 != 0 {
			n++
		}
		i += 2 + ln
	}
	if n == 0 {
		return 0, false
	}
	return ch[5] + byte(n-1), true
}

// AckOnly is a quiet joiner: answers every host packet with an ack-only heartbeat (never echoes data).
type AckOnly struct {
	mu         sync.Mutex
	Bot, Game  uint32
	Ack        byte
	seen       bool
	NextSeq    uint32
	Rel        byte      // next reliable seq this bot sends
	QuietUntil time.Time // no heartbeats while a scripted upload owns the packet seq
}

// NewAckOnly starts after the scripted join (packet seq 1).
func NewAckOnly(bot, game uint32) *AckOnly { return &AckOnly{Bot: bot, Game: game, NextSeq: 2, Rel: 2} }

// OnHostData updates the ack and returns a heartbeat to send (nil while quiet).
func (a *AckOnly) OnHostData(body []byte) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r, ok := ReliableLast(body); ok {
		if d := r - a.Ack; !a.seen || (d > 0 && d < 128) {
			a.Ack, a.seen = r, true
		}
	}
	if time.Now().Before(a.QuietUntil) {
		return nil
	}
	hb := Heartbeat(a.Bot, a.Game, a.NextSeq, a.Ack)
	a.NextSeq++
	return hb
}

// Packet builds a data packet with the next packet seq and reliable seq (reliable messages advance Rel).
func (a *AckOnly) Packet(msgs []Msg) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := DataPacket(a.Bot, a.Game, a.NextSeq, a.Rel, a.Ack, msgs)
	a.NextSeq++
	for _, m := range msgs {
		if m.Flags&3 != 0 {
			a.Rel++
		}
	}
	return p
}
