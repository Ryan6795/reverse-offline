package wire

import "encoding/binary"

// RxMsg is a decoded channel 0x20 message: flags, reliable seq (HasRel) and plaintext.
type RxMsg struct {
	Flags  byte
	Rel    byte
	HasRel bool
	Data   []byte
}

// Stats counts what the decoder dropped or held.
type Stats struct{ StaleUnrel, Dup, Early, DecodeErr int }

// StreamDecoder is the reference receiver for one direction of channel 0x20: reliable messages delivered in
// order (early ones held until the gap fills, duplicates dropped, late packets still scanned), fragments
// reassembled, stateful LZ kept in sync.
type StreamDecoder struct {
	state   *State
	lastPkt uint32
	nextRel int // -1 = unknown
	pending map[byte]Msg
	frag    []byte
	Stats   Stats
}

// NewStreamDecoder returns a decoder for one direction.
func NewStreamDecoder() *StreamDecoder {
	return &StreamDecoder{state: NewState(), nextRel: -1, pending: map[byte]Msg{}}
}

func (s *StreamDecoder) deliver(fl byte, rel byte, hasRel bool, d []byte, out []RxMsg) []RxMsg {
	if fl&8 != 0 {
		s.frag = append(s.frag, d...)
		return out
	}
	if len(s.frag) > 0 {
		d = append(s.frag, d...)
		s.frag = nil
	}
	if fl&0x10 != 0 {
		st := s.state
		if fl&3 == 0 {
			st = st.Clone()
		}
		p, err := Decode(d, st)
		if err != nil {
			s.Stats.DecodeErr++
			return out
		}
		d = p
	} else {
		d = append([]byte(nil), d...)
	}
	return append(out, RxMsg{fl, rel, hasRel, d})
}

// Feed decodes one 04 02 body.
func (s *StreamDecoder) Feed(body []byte) []RxMsg {
	ch := ChannelPlain(body)
	if ch == nil {
		return nil
	}
	seq := binary.BigEndian.Uint32(ch[1:5])
	stale := seq <= s.lastPkt
	if !stale {
		s.lastPkt = seq
	}
	rel := ch[5]
	var out []RxMsg
	n := 0
	for i := 9; i+2 <= len(ch); {
		fl := ch[i]
		ln := int(ch[i+1])
		if fl&4 != 0 {
			ln += 256
		}
		end := i + 2 + ln
		if end > len(ch) {
			end = len(ch)
		}
		d := ch[i+2 : end]
		i += 2 + ln
		if fl&3 == 0 {
			if stale {
				s.Stats.StaleUnrel++
				continue
			}
			out = s.deliver(fl, 0, false, d, out)
			continue
		}
		r := rel + byte(n)
		n++
		if s.nextRel < 0 {
			s.nextRel = int(r)
		}
		ahead := r - byte(s.nextRel)
		if ahead >= 128 {
			s.Stats.Dup++
			continue
		}
		if ahead > 0 {
			if _, ok := s.pending[r]; !ok {
				s.Stats.Early++
			}
			s.pending[r] = Msg{fl, append([]byte(nil), d...)}
			continue
		}
		out = s.deliver(fl, r, true, d, out)
		s.nextRel = int(r + 1)
		for {
			m, ok := s.pending[byte(s.nextRel)]
			if !ok {
				break
			}
			delete(s.pending, byte(s.nextRel))
			out = s.deliver(m.Flags, byte(s.nextRel), true, m.Data, out)
			s.nextRel = int(byte(s.nextRel + 1))
		}
	}
	return out
}
