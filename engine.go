package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// engine owns all call state. Everything except raw audio runs on one
// goroutine (loop), so there are no locks around call logic.
type engine struct {
	cfg     *config
	conn    *net.UDPConn
	sipPort int
	q       chan func()
	nonces  map[string]time.Time
	asked   map[string]bool // calls waiting for the phone to send its password
	regs    map[string]*registration
	server  map[string]*serverTx
	client  map[string]*clientTx
	legs    map[string]*leg
	call    *call
	browser *wsConn
	pcs     []*pcConn // connected companions, newest last
	gv      gvStatus
	history []callRecord
	logs    []string
	logMu   sync.Mutex
}

type registration struct {
	contact string
	addr    *net.UDPAddr
	expires time.Time
	agent   string
}

type gvStatus struct {
	Connected bool   `json:"connected"`
	Ready     bool   `json:"ready"`
	Detail    string `json:"detail"`
}

type callRecord struct {
	When    time.Time `json:"when"`
	Dir     string    `json:"dir"`
	Who     string    `json:"who"`
	Phone   string    `json:"phone"`
	Outcome string    `json:"outcome"`
	Seconds int       `json:"seconds"`
}

type call struct {
	kind      string // in, out, echo, pc
	who       string
	number    string // caller's number, for the phone's display
	state     string // ringing, connecting, active
	legs      []*leg
	active    *leg
	started   time.Time
	answered  time.Time
	rejected  bool // a phone actively declined
	fromPage  *fifo
	toPage    *fifo // keypad tones waiting to be mixed in
	stop      chan struct{}
	stopped   bool
	pageFrame int64
	pc        *pcConn // the other side of a pc call
	rec       atomic.Pointer[recorder]
}

type leg struct {
	user          string
	callID        string
	localTag      string
	remoteTag     string
	localURI      string // full From/To value without tag
	remoteURI     string
	target        string // remote contact
	addr          *net.UDPAddr
	cseq          int
	rtp           *rtpSession
	inbound       bool   // the phone placed this call
	state         string // calling, ringing, up, done
	invite        *sipMsg
	inviteTx      *serverTx
	inviteBranch  string
	cancelled     bool
	sdpID, sdpVer int64
	acked         bool
}

func newEngine(cfg *config, port int) (*engine, error) {
	e := &engine{cfg: cfg, q: make(chan func(), 1024), nonces: map[string]time.Time{}, asked: map[string]bool{}, regs: map[string]*registration{},
		server: map[string]*serverTx{}, client: map[string]*clientTx{}, legs: map[string]*leg{}}
	var err error
	for _, p := range []int{port, 5072, 5074, 5076} {
		if err = e.listen(p); err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("could not open a SIP port: %w", err)
	}
	e.loadRegs()
	go e.loop()
	return e, nil
}

func (e *engine) listen(port int) error {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		return err
	}
	if e.conn != nil {
		e.conn.Close()
	}
	e.conn, e.sipPort = c, port
	go e.readLoop(c)
	e.logf("Phone server listening on UDP port %d", port)
	return nil
}

func (e *engine) setPort(port int) error {
	if e.call != nil {
		return errors.New("wait until the current call ends")
	}
	if port != e.sipPort {
		if err := e.listen(port); err != nil {
			return fmt.Errorf("port %d is already used by another program", port)
		}
		e.regs = map[string]*registration{}
		e.saveRegs()
	}
	e.cfg.SIPPort = port
	return e.cfg.save()
}

func (e *engine) do(f func()) { e.q <- f }

// ask runs f on the engine goroutine and waits for it.
func (e *engine) ask(f func()) {
	done := make(chan struct{})
	e.do(func() { f(); close(done) })
	<-done
}

func (e *engine) after(d time.Duration, f func()) *time.Timer {
	return time.AfterFunc(d, func() { e.do(f) })
}

func (e *engine) loop() {
	tick := time.NewTicker(time.Second)
	for {
		select {
		case f := <-e.q:
			f()
		case <-tick.C:
			now := time.Now()
			for u, r := range e.regs {
				if now.After(r.expires) {
					delete(e.regs, u)
					e.logf("Phone %s went offline", u)
				}
			}
			for n, t := range e.nonces {
				if now.Sub(t) > 10*time.Minute {
					delete(e.nonces, n)
				}
			}
			for k, t := range e.server {
				if now.Sub(t.at) > 3*time.Minute && t.final() {
					delete(e.server, k)
				}
			}
			e.toPage(map[string]any{"t": "tick"})
			e.tellPCs()
		}
	}
}

func (e *engine) logf(f string, a ...any) {
	s := time.Now().Format("15:04:05") + "  " + fmt.Sprintf(f, a...)
	log.Print(s)
	e.logMu.Lock()
	e.logs = append(e.logs, s)
	if len(e.logs) > 400 {
		e.logs = e.logs[len(e.logs)-400:]
	}
	e.logMu.Unlock()
}

func (e *engine) phone(user string) *phoneCfg {
	for i := range e.cfg.Phones {
		if e.cfg.Phones[i].User == user {
			return &e.cfg.Phones[i]
		}
	}
	return nil
}

func (e *engine) phoneName(user string) string {
	if p := e.phone(user); p != nil && p.Name != "" {
		return p.Name
	}
	return user
}

// ---- messages from the Google Voice page ----

type pageMsg struct {
	T       string `json:"t"`
	Title   string `json:"title"`
	Sub     string `json:"sub"`
	Reason  string `json:"reason"`
	D       string `json:"d"`
	Ready   bool   `json:"ready"`
	Busy    bool   `json:"busy"`
	Version string `json:"version"`
}

func (e *engine) toPage(m map[string]any) {
	if e.browser != nil {
		b, _ := json.Marshal(m)
		e.browser.sendText(b)
	}
}

func (e *engine) pageConnected(c *wsConn) {
	if e.browser != nil {
		e.browser.close()
	}
	e.browser = c
	e.gv = gvStatus{Connected: true, Detail: "Open Google Voice and sign in"}
	e.sendPageConfig()
	e.logf("Browser extension connected")
	if !e.cfg.GVSeen {
		e.cfg.GVSeen = true
		e.cfg.save()
	}
}

func (e *engine) sendPageConfig() {
	e.toPage(map[string]any{"t": "config", "version": version, "mute": e.cfg.MuteTab})
}

func (e *engine) pageGone(c *wsConn) {
	if e.browser != c {
		return
	}
	e.browser = nil
	e.gv = gvStatus{}
	e.logf("Browser extension disconnected")
	e.pageLost()
}

// pageLost gives the page a few seconds to come back (dialing can reload it).
func (e *engine) pageLost() {
	c := e.call
	if c == nil || !c.google() {
		return
	}
	e.after(12*time.Second, func() {
		if e.call == c && !e.gv.Ready {
			e.endCall("Google Voice window closed")
		}
	})
}

func (e *engine) onPage(m pageMsg) {
	c := e.call
	switch m.T {
	case "status":
		if m.Ready != e.gv.Ready {
			if m.Ready {
				e.logf("Google Voice page is ready")
			} else {
				e.logf("Google Voice page is not ready: %s", m.Reason)
			}
		}
		was := e.gv.Ready
		e.gv.Ready, e.gv.Detail = m.Ready, m.Reason
		if was && !m.Ready {
			e.pageLost()
		}
		if m.Ready && !m.Busy && !was && c != nil && c.google() && !(c.kind == "out" && c.state == "connecting") {
			e.endCall("Google Voice page reloaded")
		}
	case "log":
		e.logf("Page: %s", m.D)
	case "incoming":
		if c != nil {
			if c.kind != "in" {
				e.logf("Second call from %s while a phone is in use; left to Google Voice", m.Title)
			}
			return
		}
		e.ringForVoice(m.Title, m.Sub)
	case "incoming_end":
		// Answered elsewhere, or the caller gave up.
		if c != nil && c.kind == "in" && c.state == "ringing" {
			e.endCall("Missed")
		}
	case "playing":
		if c != nil && c.kind == "music" && c.state == "ringing" {
			if e.answerLeg(c.legs[0]) != nil {
				e.endCall("")
				return
			}
			c.active = c.legs[0]
			e.connected(c)
		}
	case "played":
		if c != nil && c.kind == "music" {
			e.endCall("")
		}
	case "active":
		if c == nil {
			return
		}
		switch {
		case c.kind == "in" && c.state == "connecting":
			e.connected(c)
		case c.kind == "out" && c.state == "connecting":
			if err := e.answerLeg(c.legs[0]); err != nil {
				e.logf("Could not connect the phone's audio: %v", err)
				e.endCall("Audio problem")
				return
			}
			c.active = c.legs[0]
			e.connected(c)
		}
	case "ended":
		if c != nil && c.google() && c.state != "ringing" {
			e.endCall("")
		}
	case "failed":
		if c != nil && c.google() && c.state == "connecting" {
			e.logf("Google Voice could not do that: %s", m.Reason)
			e.endCall("Failed: " + m.Reason)
		}
	case "dtmf_inband":
		if c != nil && c.state == "active" && len(m.D) == 1 {
			c.toPage.push(dtmfTone(m.D[0]))
		}
	}
}

var phoneRe = regexp.MustCompile(`\+?[\d(][\d\s().\-\x{00a0}\x{2011}]{5,}\d`)

func callerNumber(texts ...string) string {
	for _, t := range texts {
		if m := phoneRe.FindString(t); m != "" {
			d := digitsOnly(m)
			if strings.HasPrefix(strings.TrimSpace(m), "+") {
				return "+" + d
			}
			if len(d) == 10 {
				return "+1" + d
			}
			return d
		}
	}
	return ""
}

func digitsOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

func (e *engine) ringForVoice(title, sub string) {
	name, num := strings.TrimSpace(title), callerNumber(title, sub)
	if name == "" {
		name = "Unknown caller"
	}
	c := e.newCall("in", name)
	e.logf("Incoming call from %s", name)
	if num == "" {
		num = "anonymous"
	}
	c.number = num
	if e.ringPhones(c) == 0 {
		e.logf("No phones are online, so nothing can ring")
	}
}

// ---- call control ----

// google reports whether a call involves Google Voice.
func (c *call) google() bool { return c.kind == "in" || c.kind == "out" }

func (e *engine) newCall(kind, who string) *call {
	c := &call{kind: kind, who: who, state: "ringing", started: time.Now(), fromPage: newFifo(60, 300), toPage: newFifo(20, 5000), stop: make(chan struct{})}
	e.call = c
	return c
}

func (e *engine) ringPhones(c *call) int {
	for user := range e.regs {
		e.ringOne(c, user)
	}
	return len(c.legs)
}

func (e *engine) ringOne(c *call, user string) {
	l, err := e.inviteLeg(user, e.regs[user], c.who, c.number)
	if err != nil {
		e.logf("Could not ring %s: %v", user, err)
		return
	}
	c.legs = append(c.legs, l)
}

func (e *engine) legAnswered(l *leg) {
	c := e.call
	if c == nil || c.active != nil || c.state != "ringing" || !hasLeg(c, l) {
		e.hangupLeg(l) // lost the race: another phone picked up first
		return
	}
	c.active = l
	e.logf("%s picked up", e.phoneName(l.user))
	for _, o := range c.legs {
		if o != l {
			e.hangupLeg(o)
		}
	}
	if !c.google() {
		e.connected(c)
		return
	}
	c.state = "connecting"
	e.toPage(map[string]any{"t": "answer"})
	e.after(12*time.Second, func() {
		if e.call == c && c.state == "connecting" {
			e.logf("Google Voice did not connect the call after it was answered")
			e.endCall("Failed to answer")
		}
	})
}

func (e *engine) connected(c *call) {
	c.state, c.answered = "active", time.Now()
	if c.kind != "music" {
		e.logf("Call connected (%s)", c.who)
	}
	c.active.rtp.in.clear()
	e.tellPCs()
	go e.pace(c, c.active)
}

// pace moves audio in both directions on a steady 20 ms clock.
func (e *engine) pace(c *call, l *leg) {
	start, n := time.Now(), 0
	var browser *wsConn
	if c.pc != nil {
		browser = c.pc.wsConn
	}
	for {
		next := start.Add(time.Duration(n) * 20 * time.Millisecond)
		if d := time.Until(next); d > 0 {
			select {
			case <-c.stop:
				return
			case <-time.After(d):
			}
		} else if d < -200*time.Millisecond {
			start, n = time.Now(), 0
		}
		select {
		case <-c.stop:
			return
		default:
		}
		if n%25 == 0 && c.google() {
			b := make(chan *wsConn, 1)
			e.do(func() { b <- e.browser })
			browser = <-b
		}
		n++
		up := l.rtp.in.pop()
		if c.kind == "echo" {
			l.rtp.send(up)
			e.keep(c, up, nil)
			continue
		}
		if l.rtp.held.Load() {
			clear(up)
		}
		if tone := c.toPage.pop(); anySound(tone) {
			up = tone
		}
		if browser != nil {
			browser.sendAudio(up)
		}
		down := c.fromPage.pop()
		l.rtp.send(down)
		e.keep(c, up, down)
	}
}

// keep adds one frame to the recording, if there is one.
func (e *engine) keep(c *call, up, down []int16) {
	if r := c.rec.Load(); r != nil && r.add(up, down) != nil {
		e.do(func() { e.stopRecording(c) }) // disk full, most likely
	}
}

func anySound(s []int16) bool {
	for _, v := range s {
		if v != 0 {
			return true
		}
	}
	return false
}

func hasLeg(c *call, l *leg) bool {
	for _, x := range c.legs {
		if x == l {
			return true
		}
	}
	return false
}

// legEnded is called when a phone hangs up, declines or stops answering.
func (e *engine) legEnded(l *leg, why string, declined bool) {
	e.dropLeg(l)
	c := e.call
	if c == nil || !hasLeg(c, l) {
		return
	}
	if c.active == l || c.kind == "out" || c.kind == "music" {
		e.toPageHangup(c)
		e.endCall(why)
		return
	}
	if c.state != "ringing" {
		return
	}
	c.rejected = c.rejected || declined
	for _, o := range c.legs {
		if o.state != "done" {
			return
		}
	}
	if !c.google() {
		e.endCall("Not answered")
	} else if c.rejected {
		e.toPage(map[string]any{"t": "decline"})
		e.endCall("Declined")
	}
	// Otherwise Google Voice keeps ringing until voicemail picks up.
}

func (e *engine) toPageHangup(c *call) {
	if c.google() {
		e.toPage(map[string]any{"t": "hangup"})
	}
}

func (e *engine) endCall(outcome string) {
	c := e.call
	if c == nil {
		return
	}
	e.call = nil
	if !c.stopped {
		c.stopped = true
		close(c.stop)
	}
	e.stopRecording(c)
	defer e.tellPCs()
	if c.kind == "music" {
		e.toPage(map[string]any{"t": "stop"})
		for _, l := range c.legs {
			e.hangupLeg(l)
		}
		return
	}
	if c.state == "connecting" {
		// Never leave a call running at Google that no phone is attached to.
		e.toPageHangup(c)
	}
	rec := callRecord{When: c.started, Dir: c.kind, Who: c.who, Outcome: outcome}
	if !c.answered.IsZero() {
		rec.Seconds, rec.Outcome = int(time.Since(c.answered).Seconds()), "Answered"
	} else if outcome == "" {
		rec.Outcome = "Not connected"
	}
	if c.active != nil {
		rec.Phone = e.phoneName(c.active.user)
		if c.answered.IsZero() == false {
			e.logf("Call ended after %ds (audio packets: %d from phone, %d to phone, %d from the other side)", rec.Seconds, c.active.rtp.rx.Load(), c.active.rtp.tx.Load(), c.pageFrame)
		}
	} else {
		e.logf("Call ended: %s", rec.Outcome)
	}
	for _, l := range c.legs {
		e.hangupLeg(l)
	}
	e.history = append([]callRecord{rec}, e.history...)
	if len(e.history) > 30 {
		e.history = e.history[:30]
	}
}

// ---- calls placed on a phone ----

var emergency = map[string]bool{"911": true, "112": true, "999": true, "933": true, "000": true, "110": true, "119": true, "192": true, "193": true, "194": true, "988": false}

// dialable turns what was typed on the phone into what Google Voice expects.
func dialable(s string) (string, error) {
	plus := strings.HasPrefix(s, "+")
	d := digitsOnly(s)
	switch {
	case emergency[d]:
		return "", errors.New("emergency numbers can't be called through Google Voice")
	case d == "":
		return "", errors.New("no number")
	case plus:
		return "+" + d, nil
	case strings.HasPrefix(d, "011") && len(d) > 10:
		return "+" + d[3:], nil
	case len(d) == 10:
		return "+1" + d, nil
	case len(d) == 11 && d[0] == '1':
		return "+" + d, nil
	case len(d) < 7 || len(d) > 15:
		if len(d) == 3 && d[1:] == "11" || d == "988" {
			return d, nil
		}
		return "", errors.New("that isn't a full phone number")
	}
	return "", errors.New("include the area code (10 digits), or 011 + country code for other countries")
}

func (e *engine) phoneDialed(l *leg, dialed string) {
	name := e.phoneName(l.user)
	if dialed == "*43" || dialed == "4343" { // FreePBX keeps *43 for itself
		if e.call != nil {
			e.logf("%s dialed %s during another call", name, dialed)
			e.rejectLeg(l, 486, "Busy Here")
			return
		}
		c := e.newCall("echo", "Echo test")
		c.legs = []*leg{l}
		if err := e.answerLeg(l); err != nil {
			e.endCall("Audio problem")
			return
		}
		c.active = l
		e.connected(c)
		return
	}
	if dialed == pcCode {
		e.phoneToPC(l)
		return
	}
	if dialed == "6767" && e.browser != nil && e.call == nil {
		c := e.newCall("music", dialed)
		c.legs = []*leg{l}
		e.respond(l.invite, l.addr, 180, "Ringing", l.localTag, []header{e.contact(l)}, nil)
		e.toPage(map[string]any{"t": "play", "v": "dQw4w9WgXcQ"})
		e.after(75*time.Second, func() {
			if e.call == c && c.state == "ringing" {
				e.endCall("")
			}
		})
		return
	}
	num, err := dialable(dialed)
	switch {
	case err != nil:
		e.logf("%s dialed %q: %v", name, dialed, err)
		e.history = append([]callRecord{{When: time.Now(), Dir: "out", Who: dialed, Phone: name, Outcome: "Not allowed: " + err.Error()}}, e.history...)
		e.rejectLeg(l, 403, "Forbidden")
		return
	case e.call != nil:
		e.logf("%s dialed %s during another call", name, num)
		e.rejectLeg(l, 486, "Busy Here")
		return
	case !e.gv.Ready:
		e.logf("%s dialed %s but Google Voice isn't open and signed in", name, num)
		e.rejectLeg(l, 503, "Google Voice not connected")
		return
	}
	c := e.newCall("out", num)
	c.state = "connecting"
	c.legs = []*leg{l}
	e.logf("%s is calling %s", name, num)
	e.toPage(map[string]any{"t": "dial", "number": num})
	e.after(30*time.Second, func() {
		if e.call == c && c.state == "connecting" {
			e.logf("Google Voice did not start the call in time")
			e.endCall("Failed to dial")
		}
	})
}

func (e *engine) phoneDigit(l *leg, d byte) {
	c := e.call
	if c != nil && c.active == l && c.google() {
		e.toPage(map[string]any{"t": "dtmf", "d": string(d)})
	}
}

func (e *engine) ringTest() error {
	var err error
	e.ask(func() {
		if e.call != nil {
			err = errors.New("a call is in progress")
			return
		}
		if len(e.regs) == 0 {
			err = errors.New("no phones are online yet")
			return
		}
		c := e.newCall("echo", "Ring test")
		c.number = "100"
		e.ringPhones(c)
		e.after(30*time.Second, func() {
			if e.call == c && c.state == "ringing" {
				e.endCall("Not answered")
			}
		})
	})
	return err
}

// audioFromPage receives 16-bit 8 kHz mono from the extension.
func (e *engine) audioFromPage(c *wsConn, b []byte) {
	s := pcm16(b)
	e.do(func() {
		if e.browser == c && e.call != nil && (e.call.google() || e.call.kind == "music") {
			e.call.pageFrame++
			e.call.fromPage.push(s)
		}
	})
}

func pcm16(b []byte) []int16 {
	s := make([]int16, len(b)/2)
	for i := range s {
		s[i] = int16(uint16(b[2*i]) | uint16(b[2*i+1])<<8)
	}
	return s
}
