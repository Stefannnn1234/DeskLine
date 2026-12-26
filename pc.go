package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// A paired PC runs the DeskLine Companion. A desk phone can be connected to it
// and used as a speaker and microphone, for example in Discord.

const pcCode = "4444" // what a phone dials to reach the PC

type pcCfg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Hash string `json:"hash"` // SHA-256 of its random 256-bit token
}

type pcConn struct {
	*wsConn
	id, name string
}

func tokenHash(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

// ---- pairing ----

type pairing struct {
	mu    sync.Mutex
	code  string
	until time.Time
	fails int
}

func (p *pairing) start() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.code, p.until, p.fails = fmt.Sprintf("%06d", n), time.Now().Add(10*time.Minute), 0
	return p.code
}

// use accepts the current code once. Five wrong tries cancel it.
func (p *pairing) use(code string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.code == "" || time.Now().After(p.until) {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(p.code), []byte(code)) != 1 {
		if p.fails++; p.fails >= 5 {
			p.code = ""
		}
		return false
	}
	p.code = ""
	return true
}

func (p *pairing) active() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.code != "" && time.Now().Before(p.until)
}

func (s *server) pair(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code, Name string }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in)
	if !s.pairing.use(digitsOnly(in.Code)) {
		http.Error(w, "That code is wrong or has expired. Get a new one on the DeskLine page.", http.StatusForbidden)
		return
	}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 {
			return -1
		}
		return r
	}, in.Name))
	if n := []rune(name); len(n) > 40 {
		name = string(n[:40])
	}
	if name == "" {
		name = "PC"
	}
	p, t := pcCfg{ID: token(6), Name: name}, token(32)
	p.Hash = tokenHash(t)
	var err error
	s.e.ask(func() {
		s.e.cfg.PCs = append(s.e.cfg.PCs, p)
		err = s.e.cfg.save()
		s.e.logf("%s was paired", name)
	})
	if err != nil {
		http.Error(w, "Could not save the pairing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"id": p.ID, "token": t})
}

// pcLink is the connection a paired PC keeps open.
func (s *server) pcLink(w http.ResponseWriter, r *http.Request) {
	id, t, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	var p *pcCfg
	s.e.ask(func() {
		for _, x := range s.e.cfg.PCs {
			if x.ID == id && subtle.ConstantTimeCompare([]byte(x.Hash), []byte(tokenHash(t))) == 1 {
				p = &x
			}
		}
	})
	if p == nil {
		http.Error(w, "not paired", http.StatusUnauthorized)
		return
	}
	c, err := wsUpgrade(w, r)
	if err != nil {
		return
	}
	defer c.close()
	pc := &pcConn{c, p.ID, p.Name}
	s.e.do(func() { s.e.pcConnected(pc) })
	defer s.e.do(func() { s.e.pcGone(pc) })
	for {
		c.c.SetReadDeadline(time.Now().Add(10 * time.Second)) // it checks in every 2 s
		kind, b, err := c.read()
		if err != nil {
			return
		}
		if kind == 2 {
			s.e.audioFromPC(pc, b)
			continue
		}
		var m struct{ T string }
		if json.Unmarshal(b, &m) == nil {
			s.e.do(func() { s.e.onPC(pc, m.T) })
		}
	}
}

// companionPath is the Windows app that ships beside the server.
func companionPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	p := filepath.Join(filepath.Dir(exe), "DeskLine-Companion.exe")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func (s *server) companion(w http.ResponseWriter, r *http.Request) {
	p := companionPath()
	if p == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="DeskLine-Companion.exe"`)
	http.ServeFile(w, r, p)
}

// ---- calls, on the engine goroutine ----

func (e *engine) pcConnected(p *pcConn) {
	e.pcs = slices.DeleteFunc(e.pcs, func(o *pcConn) bool {
		if o.id == p.id {
			o.close()
		}
		return o.id == p.id
	})
	e.pcs = append(e.pcs, p)
	e.logf("%s connected", p.name)
	e.tellPCs()
}

func (e *engine) pcGone(p *pcConn) {
	i := slices.Index(e.pcs, p)
	if i >= 0 {
		e.pcs = slices.Delete(e.pcs, i, i+1)
		e.logf("%s disconnected", p.name)
	}
	if c := e.call; c != nil && c.pc == p {
		e.endCall("PC disconnected")
	}
}

// tellPCs keeps every companion's window current.
func (e *engine) tellPCs() {
	for _, p := range e.pcs {
		st := "idle"
		if c := e.call; c != nil {
			if st = "busy"; c.pc == p {
				st = c.state
			}
		}
		b, _ := json.Marshal(map[string]any{"t": "state", "call": st, "phones": len(e.regs)})
		p.sendText(b)
	}
}

func (e *engine) onPC(p *pcConn, t string) {
	switch t {
	case "ring":
		if err := e.ringForPC(p); err != nil {
			b, _ := json.Marshal(map[string]any{"t": "error", "text": err.Error()})
			p.sendText(b)
		}
	case "hangup":
		if e.call != nil && e.call.pc == p {
			e.endCall("Ended from the PC")
		}
	}
}

func (e *engine) ringForPC(p *pcConn) error {
	if e.call != nil {
		return errors.New("the phones are already in a call")
	}
	if len(e.regs) == 0 {
		return errors.New("no phones are online")
	}
	c := e.newCall("pc", p.name)
	c.pc, c.number = p, pcCode
	e.logf("%s is ringing the phones", p.name)
	e.ringPhones(c)
	e.tellPCs()
	e.after(30*time.Second, func() {
		if e.call == c && c.state == "ringing" {
			e.endCall("Not answered")
		}
	})
	return nil
}

// phoneToPC connects a phone that dialed the PC's code.
func (e *engine) phoneToPC(l *leg) {
	name := e.phoneName(l.user)
	if e.call != nil {
		e.logf("%s dialed %s during another call", name, pcCode)
		e.rejectLeg(l, 486, "Busy Here")
		return
	}
	if len(e.pcs) == 0 {
		e.logf("%s dialed %s but no paired PC is connected", name, pcCode)
		e.rejectLeg(l, 480, "Temporarily Unavailable")
		return
	}
	p := e.pcs[len(e.pcs)-1] // the one that connected last
	c := e.newCall("pc", p.name)
	c.pc, c.legs = p, []*leg{l}
	if err := e.answerLeg(l); err != nil {
		e.endCall("Audio problem")
		return
	}
	c.active = l
	e.connected(c)
}

func (e *engine) audioFromPC(p *pcConn, b []byte) {
	s := pcm16(b)
	e.do(func() {
		if c := e.call; c != nil && c.pc == p && c.state == "active" {
			c.pageFrame++
			c.fromPage.push(s)
		}
	})
}
