package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const frame = 160 // 20 ms at 8 kHz

// ---- G.711 ----

var ulawDec, alawDec [256]int16

func init() {
	for i := range 256 {
		u := ^byte(i)
		v := (int(u&0x0f)<<3 + 0x84) << ((u & 0x70) >> 4)
		if u&0x80 != 0 {
			ulawDec[i] = int16(0x84 - v)
		} else {
			ulawDec[i] = int16(v - 0x84)
		}
		a := byte(i) ^ 0x55
		t := int(a&0x0f) << 4
		seg := (a & 0x70) >> 4
		switch seg {
		case 0:
			t += 8
		case 1:
			t += 0x108
		default:
			t = (t + 0x108) << (seg - 1)
		}
		if a&0x80 == 0 {
			t = -t
		}
		alawDec[i] = int16(t)
	}
}

func ulawEnc(s int16) byte {
	x, sign := int(s), byte(0)
	if x < 0 {
		x, sign = -x, 0x80
	}
	x = min(x, 32635) + 0x84
	exp := byte(7)
	for m := 0x4000; x&m == 0 && exp > 0; m >>= 1 {
		exp--
	}
	return ^(sign | exp<<4 | byte(x>>(exp+3))&0x0f)
}

func alawEnc(s int16) byte {
	x, sign := int(s), byte(0x80)
	if x < 0 {
		x, sign = -x-1, 0
	}
	var out byte
	if x < 256 {
		out = byte(x >> 4)
	} else {
		exp := byte(7)
		for m := 0x4000; x&m == 0 && exp > 1; m >>= 1 {
			exp--
		}
		out = exp<<4 | byte(x>>(exp+3))&0x0f
	}
	return (out | sign) ^ 0x55
}

// ---- playout buffer ----

// fifo smooths out arrival jitter: it waits for prime samples before playing
// and throws away the oldest audio if it ever builds up past max.
type fifo struct {
	mu         sync.Mutex
	buf        []int16
	prime, max int
	primed     bool
}

func newFifo(primeMs, maxMs int) *fifo { return &fifo{prime: primeMs * 8, max: maxMs * 8} }

func (f *fifo) push(s []int16) {
	f.mu.Lock()
	f.buf = append(f.buf, s...)
	if len(f.buf) > f.max {
		f.buf = append(f.buf[:0], f.buf[len(f.buf)-f.prime:]...)
	}
	f.mu.Unlock()
}

// pop always returns one frame; silence when nothing is ready.
func (f *fifo) pop() []int16 {
	out := make([]int16, frame)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.primed && len(f.buf) < f.prime {
		return out
	}
	f.primed = true
	if len(f.buf) < frame {
		f.primed = false
		return out
	}
	copy(out, f.buf)
	f.buf = append(f.buf[:0], f.buf[frame:]...)
	return out
}

func (f *fifo) clear() { f.mu.Lock(); f.buf, f.primed = f.buf[:0], false; f.mu.Unlock() }

// ---- keypad tones, mixed in-band when the page can't send them itself ----

var dtmfFreq = map[byte][2]float64{
	'1': {697, 1209}, '2': {697, 1336}, '3': {697, 1477}, 'A': {697, 1633},
	'4': {770, 1209}, '5': {770, 1336}, '6': {770, 1477}, 'B': {770, 1633},
	'7': {852, 1209}, '8': {852, 1336}, '9': {852, 1477}, 'C': {852, 1633},
	'*': {941, 1209}, '0': {941, 1336}, '#': {941, 1477}, 'D': {941, 1633},
}

func dtmfTone(d byte) []int16 {
	f, ok := dtmfFreq[d]
	if !ok {
		return nil
	}
	out := make([]int16, frame*12) // 160 ms tone, 80 ms gap
	for i := range frame * 8 {
		t := float64(i) / 8000
		out[i] = int16(7000 * (math.Sin(2*math.Pi*f[0]*t) + math.Sin(2*math.Pi*f[1]*t)))
	}
	return out
}

// ---- SDP ----

type sdpInfo struct {
	addr    *net.UDPAddr
	codec   byte // 0 = PCMU, 8 = PCMA
	dtmfPT  int  // -1 when absent
	dir     string
	version int
}

var errNoCodec = errors.New("no common audio codec")

func parseSDP(b []byte) (*sdpInfo, error) {
	s := &sdpInfo{dtmfPT: -1, dir: "sendrecv", codec: 255}
	var ip string
	var port int
	media := 0 // 0 session, 1 our audio, 2 other
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch k {
		case "c":
			if f := strings.Fields(v); len(f) == 3 && media < 2 {
				ip = f[2]
			}
		case "m":
			f := strings.Fields(v)
			if len(f) < 4 || f[0] != "audio" || media == 1 {
				media = 2
				continue
			}
			media = 1
			port, _ = strconv.Atoi(f[1])
			for _, p := range f[3:] {
				if (p == "0" || p == "8") && s.codec == 255 {
					n, _ := strconv.Atoi(p)
					s.codec = byte(n)
				}
			}
		case "a":
			if media == 2 {
				continue
			}
			if v == "sendonly" || v == "recvonly" || v == "inactive" || v == "sendrecv" {
				s.dir = v
			}
			if r, ok := strings.CutPrefix(v, "rtpmap:"); ok && strings.Contains(strings.ToLower(r), "telephone-event/8000") {
				s.dtmfPT, _ = strconv.Atoi(strings.Fields(r)[0])
			}
		}
	}
	if s.codec == 255 || port == 0 {
		return nil, errNoCodec
	}
	pip := net.ParseIP(ip)
	if pip == nil {
		return nil, fmt.Errorf("bad address %q in SDP", ip)
	}
	if pip.IsUnspecified() { // old-style hold
		s.dir = "inactive"
	}
	s.addr = &net.UDPAddr{IP: pip, Port: port}
	return s, nil
}

func buildSDP(ip net.IP, port int, answer *sdpInfo, id, ver int64) []byte {
	pts, maps, dt, dir := "0 8 101", "a=rtpmap:0 PCMU/8000\r\na=rtpmap:8 PCMA/8000\r\n", 101, "sendrecv"
	if answer != nil {
		if answer.codec == 0 {
			pts, maps = "0", "a=rtpmap:0 PCMU/8000\r\n"
		} else {
			pts, maps = "8", "a=rtpmap:8 PCMA/8000\r\n"
		}
		dt = answer.dtmfPT
		if dt >= 0 {
			pts += " " + strconv.Itoa(dt)
		}
		dir = map[string]string{"sendrecv": "sendrecv", "sendonly": "recvonly", "recvonly": "sendonly", "inactive": "inactive"}[answer.dir]
	}
	s := fmt.Sprintf("v=0\r\no=deskline %d %d IN IP4 %s\r\ns=DeskLine\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP %s\r\n%s", id, ver, ip, ip, port, pts, maps)
	if dt >= 0 {
		s += fmt.Sprintf("a=rtpmap:%d telephone-event/8000\r\na=fmtp:%d 0-15\r\n", dt, dt)
	}
	return []byte(s + "a=ptime:20\r\na=" + dir + "\r\n")
}

// ---- RTP ----

type rtpSession struct {
	conn    *net.UDPConn
	peer    net.IP // where the phone's signalling comes from
	port    int
	remote  atomic.Pointer[net.UDPAddr]
	codec   atomic.Uint32
	dtmfPT  atomic.Int32
	held    atomic.Bool
	in      *fifo
	onDigit func(byte)
	rx, tx  atomic.Int64
	seq     uint16
	ts      uint32
	ssrc    uint32
}

func newRTP(onDigit func(byte)) (*rtpSession, error) {
	base := rand.IntN(500) * 2
	for i := range 500 {
		p := 40000 + (base+i*2)%1000
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: p})
		if err != nil {
			continue
		}
		r := &rtpSession{conn: c, port: p, in: newFifo(60, 240), onDigit: onDigit,
			seq: uint16(rand.Uint32()), ts: rand.Uint32(), ssrc: rand.Uint32()}
		r.dtmfPT.Store(-1)
		go r.readLoop()
		return r, nil
	}
	return nil, errors.New("no free audio port")
}

func (r *rtpSession) apply(s *sdpInfo) {
	r.codec.Store(uint32(s.codec))
	r.dtmfPT.Store(int32(s.dtmfPT))
	r.held.Store(s.dir == "sendonly" || s.dir == "inactive")
	if !s.addr.IP.IsUnspecified() {
		r.remote.Store(s.addr)
	}
}

func (r *rtpSession) readLoop() {
	buf := make([]byte, 2048)
	var lastSeq uint16
	var lastEvent uint32
	started, haveEvent := false, false
	for {
		n, from, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue // Windows reports ICMP "port unreachable" here; harmless
		}
		rem := r.remote.Load()
		if n < 12 || buf[0]>>6 != 2 || rem == nil {
			continue
		}
		if !from.IP.Equal(rem.IP) {
			// A PBX with several addresses may send audio from another one.
			if !from.IP.Equal(r.peer) && !from.IP.IsLoopback() {
				continue
			}
			r.remote.Store(from)
		}
		off := 12 + int(buf[0]&0x0f)*4
		if buf[0]&0x10 != 0 && off+4 <= n {
			off += 4 + int(binary.BigEndian.Uint16(buf[off+2:]))*4
		}
		if buf[0]&0x20 != 0 {
			n -= int(buf[n-1])
		}
		if off > n {
			continue
		}
		pt, seq, ts, pl := buf[1]&0x7f, binary.BigEndian.Uint16(buf[2:]), binary.BigEndian.Uint32(buf[4:]), buf[off:n]
		if int32(pt) == r.dtmfPT.Load() {
			if len(pl) >= 4 && pl[0] < 16 && (!haveEvent || ts != lastEvent) {
				haveEvent, lastEvent = true, ts
				r.onDigit("0123456789*#ABCD"[pl[0]])
			}
			continue
		}
		if d := int16(seq - lastSeq); started && d <= 0 && d > -50 {
			continue // duplicate or late
		}
		started, lastSeq = true, seq
		dec := &ulawDec
		if pt == 8 {
			dec = &alawDec
		} else if pt != 0 {
			continue
		}
		s := make([]int16, len(pl))
		for i, b := range pl {
			s[i] = dec[b]
		}
		r.rx.Add(1)
		r.in.push(s)
	}
}

// send transmits exactly one 20 ms frame. Only the pacer goroutine calls it.
func (r *rtpSession) send(s []int16) {
	r.seq++
	r.ts += frame
	rem := r.remote.Load()
	if rem == nil || r.held.Load() {
		return
	}
	p := make([]byte, 12+frame)
	p[0], p[1] = 0x80, byte(r.codec.Load())
	binary.BigEndian.PutUint16(p[2:], r.seq)
	binary.BigEndian.PutUint32(p[4:], r.ts)
	binary.BigEndian.PutUint32(p[8:], r.ssrc)
	if p[1] == 8 {
		for i, v := range s {
			p[12+i] = alawEnc(v)
		}
	} else {
		for i, v := range s {
			p[12+i] = ulawEnc(v)
		}
	}
	r.tx.Add(1)
	r.conn.WriteToUDP(p, rem)
}

func (r *rtpSession) close() { r.conn.Close() }
