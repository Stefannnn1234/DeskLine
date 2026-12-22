package main

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Just enough WebSocket for one trusted local client, the browser extension.
type wsConn struct {
	c    net.Conn
	r    *bufio.Reader
	mu   sync.Mutex
	once sync.Once
}

func wsUpgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	h, ok := w.(http.Hijacker)
	if key == "" || !ok {
		http.Error(w, "WebSocket only", http.StatusBadRequest)
		return nil, errors.New("not a websocket request")
	}
	c, rw, err := h.Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")
	return &wsConn{c: c, r: rw.Reader}, nil
}

func (w *wsConn) write(op byte, b []byte) {
	h := []byte{0x80 | op}
	switch {
	case len(b) < 126:
		h = append(h, byte(len(b)))
	case len(b) < 65536:
		h = binary.BigEndian.AppendUint16(append(h, 126), uint16(len(b)))
	default:
		h = binary.BigEndian.AppendUint64(append(h, 127), uint64(len(b)))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := w.c.Write(append(h, b...)); err != nil {
		w.close()
	}
}

func (w *wsConn) sendText(b []byte) { w.write(1, b) }

func (w *wsConn) sendAudio(s []int16) {
	b := make([]byte, 0, len(s)*2)
	for _, v := range s {
		b = append(b, byte(v), byte(uint16(v)>>8))
	}
	w.write(2, b)
}

func (w *wsConn) close() { w.once.Do(func() { w.c.Close() }) }

// read returns the next text (1) or binary (2) message.
func (w *wsConn) read() (byte, []byte, error) {
	var msg []byte
	var kind byte
	for {
		var h [8]byte
		if _, err := io.ReadFull(w.r, h[:2]); err != nil {
			return 0, nil, err
		}
		fin, op, n := h[0]&0x80 != 0, h[0]&0x0f, uint64(h[1]&0x7f)
		if h[1]&0x80 == 0 {
			return 0, nil, errors.New("unmasked frame")
		}
		switch n {
		case 126:
			if _, err := io.ReadFull(w.r, h[:2]); err != nil {
				return 0, nil, err
			}
			n = uint64(binary.BigEndian.Uint16(h[:]))
		case 127:
			if _, err := io.ReadFull(w.r, h[:8]); err != nil {
				return 0, nil, err
			}
			n = binary.BigEndian.Uint64(h[:])
		}
		if n > 1<<20 || uint64(len(msg))+n > 1<<20 {
			return 0, nil, errors.New("message too large")
		}
		var mask [4]byte
		if _, err := io.ReadFull(w.r, mask[:]); err != nil {
			return 0, nil, err
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(w.r, p); err != nil {
			return 0, nil, err
		}
		for i := range p {
			p[i] ^= mask[i&3]
		}
		switch op {
		case 8:
			return 0, nil, io.EOF
		case 9:
			w.write(10, p)
			continue
		case 10:
			continue
		case 1, 2:
			kind = op
		}
		msg = append(msg, p...)
		if fin {
			return kind, msg, nil
		}
	}
}
