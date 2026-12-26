package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// The connection to the DeskLine server: HTTPS to pair, then one WebSocket
// that carries the state and, during a call, 20 ms frames of 8 kHz audio.

var errUnpaired = errors.New("this PC is no longer paired")

func isLocal(addr string) bool { return strings.HasPrefix(addr, "127.0.0.1:") }

// dial connects and checks the server's certificate against the one seen when
// pairing. The server makes its own certificate, so there is no authority to
// ask. pin "" accepts any and reports what it saw.
func dial(addr, pin string) (net.Conn, string, error) {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, "", err
	}
	if isLocal(addr) && !strings.HasSuffix(addr, ":47616") {
		return c, "", nil // DeskLine for Windows, on this same PC
	}
	seen := ""
	t := tls.Client(c, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			h := sha256.Sum256(raw[0])
			if seen = hex.EncodeToString(h[:]); pin != "" && seen != pin {
				return errors.New("the server's certificate has changed")
			}
			return nil
		}})
	t.SetDeadline(time.Now().Add(8 * time.Second))
	if err := t.Handshake(); err != nil {
		c.Close()
		return nil, "", err
	}
	t.SetDeadline(time.Time{})
	return t, seen, nil
}

func pair(addr, code string) (id, token, pin string, err error) {
	c, pin, err := dial(addr, "")
	if err != nil {
		return "", "", "", fmt.Errorf("could not reach DeskLine at %s. Check the address, and that this PC is on the same network", addr)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	host, _ := os.Hostname()
	b, _ := json.Marshal(map[string]string{"code": code, "name": host})
	r, _ := http.NewRequest("POST", "http://"+addr+"/pair", bytes.NewReader(b))
	r.Header.Set("X-DeskLine", "1")
	r.Close = true
	if err = r.Write(c); err != nil {
		return
	}
	res, err := http.ReadResponse(bufio.NewReader(c), r)
	if err != nil {
		return "", "", "", errors.New("that address answered, but it isn't DeskLine 1.1 or later")
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode == 404 || res.StatusCode == 401 {
		return "", "", "", errors.New("that DeskLine is too old. Update it to 1.1 or later")
	}
	if res.StatusCode != 200 {
		return "", "", "", errors.New(strings.TrimSpace(string(body)))
	}
	var out struct{ ID, Token string }
	if err = json.Unmarshal(body, &out); err != nil {
		return
	}
	return out.ID, out.Token, pin, nil
}

type link struct {
	c  net.Conn
	r  *bufio.Reader
	mu sync.Mutex
}

func connect(cfg settings) (*link, error) {
	c, _, err := dial(cfg.Server, cfg.Pin)
	if err != nil {
		return nil, err
	}
	k := make([]byte, 16)
	rand.Read(k)
	c.SetDeadline(time.Now().Add(8 * time.Second))
	fmt.Fprintf(c, "GET /pc HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\nAuthorization: Bearer %s.%s\r\n\r\n",
		cfg.Server, base64.StdEncoding.EncodeToString(k), cfg.ID, cfg.Token)
	r := bufio.NewReader(c)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	if res.StatusCode != 101 {
		c.Close()
		if res.StatusCode == 401 {
			return nil, errUnpaired
		}
		return nil, fmt.Errorf("DeskLine answered %s", res.Status)
	}
	c.SetDeadline(time.Time{})
	return &link{c: c, r: r}, nil
}

func (l *link) write(op byte, p []byte) {
	b := []byte{0x80 | op}
	if len(p) < 126 {
		b = append(b, 0x80|byte(len(p)))
	} else {
		b = binary.BigEndian.AppendUint16(append(b, 0x80|126), uint16(len(p)))
	}
	var mask [4]byte
	rand.Read(mask[:])
	b = append(b, mask[:]...)
	for i, v := range p {
		b = append(b, v^mask[i&3])
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.c.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := l.c.Write(b); err != nil {
		l.c.Close()
	}
}

func (l *link) send(t string) { l.write(1, []byte(`{"t":"`+t+`"}`)) }

func (l *link) sendAudio(s []int16) {
	b := make([]byte, 0, len(s)*2)
	for _, v := range s {
		b = binary.LittleEndian.AppendUint16(b, uint16(v))
	}
	l.write(2, b)
}

func (l *link) read() (byte, []byte, error) {
	l.c.SetReadDeadline(time.Now().Add(10 * time.Second)) // the server speaks every second
	for {
		h := make([]byte, 2)
		if _, err := io.ReadFull(l.r, h); err != nil {
			return 0, nil, err
		}
		n := int(h[1] & 0x7f)
		if n == 127 {
			return 0, nil, errors.New("message too large")
		}
		if n == 126 {
			x := make([]byte, 2)
			if _, err := io.ReadFull(l.r, x); err != nil {
				return 0, nil, err
			}
			n = int(binary.BigEndian.Uint16(x))
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(l.r, p); err != nil {
			return 0, nil, err
		}
		switch h[0] & 0x0f {
		case 1, 2:
			return h[0] & 0x0f, p, nil
		case 8:
			return 0, nil, io.EOF
		}
	}
}
