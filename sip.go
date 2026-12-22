package main

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// serverTx remembers our last response so retransmitted requests get the same answer.
type serverTx struct {
	resp []byte
	code int
	at   time.Time
}

func (t *serverTx) final() bool { return t.code >= 200 }

type clientTx struct {
	req    *sipMsg
	addr   *net.UDPAddr
	onResp func(*sipMsg)
	timer  *time.Timer
	wait   time.Duration
	sent   time.Time
	quiet  bool // stop retransmitting
	done   bool
}

const agent = "DeskLine/" + version

func (e *engine) readLoop(conn *net.UDPConn) {
	buf := make([]byte, 65535)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue // Windows surfaces ICMP errors here
		}
		// Desk phones on the local network only; never answer the internet.
		if !trusted(from.IP) {
			continue
		}
		m, err := parseSIP(buf[:n])
		if err != nil {
			continue
		}
		e.do(func() {
			if m.code != 0 {
				e.onResponse(m)
			} else {
				e.onRequest(m, from)
			}
		})
	}
}

func (e *engine) send(b []byte, to *net.UDPAddr) { e.conn.WriteToUDP(b, to) }

// localIP is this PC's address as seen from the given phone.
func localIP(peer *net.UDPAddr) net.IP {
	c, err := net.DialUDP("udp4", nil, peer)
	if err != nil {
		return net.IPv4(127, 0, 0, 1)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP
}

func (e *engine) hostport(peer *net.UDPAddr) string {
	return fmt.Sprintf("%s:%d", localIP(peer), e.sipPort)
}

// ---- requests from phones ----

func (e *engine) respond(req *sipMsg, from *net.UDPAddr, code int, reason, toTag string, extra []header, body []byte) *serverTx {
	r := &sipMsg{code: code, reason: reason}
	first := true
	for _, h := range req.headers {
		switch strings.ToLower(h.name) {
		case "via":
			v := h.value
			if first {
				first = false
				v = strings.Replace(v, ";rport=", ";xrport=", 1)
				if strings.Contains(v, ";rport") && !strings.Contains(v, ";xrport") {
					v = strings.Replace(v, ";rport", fmt.Sprintf(";rport=%d;received=%s", from.Port, from.IP), 1)
				}
			}
			r.add("Via", v)
		case "from", "call-id", "cseq", "record-route":
			r.add(h.name, h.value)
		case "to":
			v := h.value
			if param(v, "tag") == "" && code > 100 {
				if toTag == "" {
					toTag = token(6)
				}
				v += ";tag=" + toTag
			}
			r.add("To", v)
		}
	}
	r.add("Server", agent)
	r.headers = append(r.headers, extra...)
	if body != nil {
		r.add("Content-Type", "application/sdp")
		r.body = body
	}
	key := req.branch() + "|" + req.method
	t := e.server[key]
	if t == nil {
		t = &serverTx{}
		e.server[key] = t
	}
	t.resp, t.code, t.at = r.bytes(), code, time.Now()
	e.send(t.resp, from)
	return t
}

func (e *engine) onRequest(m *sipMsg, from *net.UDPAddr) {
	if m.method == "ACK" {
		if l := e.legs[m.get("Call-ID")]; l != nil {
			l.acked = true
		}
		return
	}
	if t := e.server[m.branch()+"|"+m.method]; t != nil {
		if t.resp != nil {
			e.send(t.resp, from)
		}
		return
	}
	if m.method == "OPTIONS" && param(m.get("To"), "tag") == "" {
		e.respond(m, from, 200, "OK", "", []header{{"Allow", allow}, {"Accept", "application/sdp"}}, nil)
		return
	}
	switch m.method {
	case "REGISTER":
		e.onRegister(m, from)
		return
	case "INVITE":
		if param(m.get("To"), "tag") == "" {
			e.onInvite(m, from)
			return
		}
	case "SUBSCRIBE", "PUBLISH":
		e.respond(m, from, 489, "Bad Event", "", nil, nil)
		return
	case "MESSAGE", "REFER":
		e.respond(m, from, 405, "Method Not Allowed", "", []header{{"Allow", allow}}, nil)
		return
	}
	l := e.legs[m.get("Call-ID")]
	if l == nil {
		e.respond(m, from, 481, "Call/Transaction Does Not Exist", "", nil, nil)
		return
	}
	switch m.method {
	case "INVITE", "UPDATE":
		e.onReinvite(l, m, from)
	case "CANCEL":
		e.respond(m, from, 200, "OK", l.localTag, nil, nil)
		if l.inbound && l.state != "up" {
			e.rejectLeg(l, 487, "Request Terminated")
			e.legEnded(l, "Cancelled", false)
		}
	case "BYE":
		e.respond(m, from, 200, "OK", l.localTag, nil, nil)
		l.state = "done"
		e.legEnded(l, "Hung up", false)
	case "INFO":
		e.respond(m, from, 200, "OK", l.localTag, nil, nil)
		if d := infoDigit(m); d != 0 {
			e.phoneDigit(l, d)
		}
	case "OPTIONS", "NOTIFY", "PRACK":
		e.respond(m, from, 200, "OK", l.localTag, nil, nil)
	default:
		e.respond(m, from, 405, "Method Not Allowed", l.localTag, []header{{"Allow", allow}}, nil)
	}
}

const allow = "INVITE, ACK, CANCEL, BYE, OPTIONS, INFO, UPDATE, REGISTER"

func infoDigit(m *sipMsg) byte {
	s := string(m.body)
	if strings.Contains(strings.ToLower(m.get("Content-Type")), "dtmf-relay") {
		for _, l := range strings.Split(s, "\n") {
			if k, v, ok := strings.Cut(l, "="); ok && strings.EqualFold(strings.TrimSpace(k), "Signal") {
				s = v
				break
			}
		}
	}
	s = strings.TrimSpace(s)
	if len(s) == 1 && strings.Contains("0123456789*#ABCD", s) {
		return s[0]
	}
	return 0
}

const realm = "deskline"

// authorize checks digest credentials and challenges when they are missing.
func (e *engine) authorize(m *sipMsg, from *net.UDPAddr) (string, bool) {
	name, code, reason, ch := "Authorization", 401, "Unauthorized", "WWW-Authenticate"
	if m.method != "REGISTER" {
		name, code, reason, ch = "Proxy-Authorization", 407, "Proxy Authentication Required", "Proxy-Authenticate"
	}
	f := digestFields(m.get(name))
	stale := ""
	if f["response"] != "" {
		p := e.phone(f["username"])
		_, known := e.nonces[f["nonce"]]
		switch {
		case p == nil:
			e.logf("Rejected unknown phone user %q from %s", f["username"], from.IP)
			e.respond(m, from, 403, "Forbidden", "", nil, nil)
			return "", false
		case digestResponse(f, p.User, realm, p.Password, m.method) != f["response"]:
			if known {
				e.logf("Wrong password for phone %s from %s", p.User, from.IP)
				e.respond(m, from, 403, "Forbidden", "", nil, nil)
				return "", false
			}
		case known:
			delete(e.asked, m.get("Call-ID"))
			return p.User, true
		default:
			stale = ", stale=true"
		}
	}
	n := token(16)
	e.nonces[n] = time.Now()
	if id := m.get("Call-ID"); m.method == "INVITE" && !e.asked[id] {
		e.asked[id] = true
		e.after(5*time.Second, func() {
			if e.asked[id] {
				delete(e.asked, id)
				e.logf("A call to %s from %s was refused because it came without the trunk's password. In FreePBX, set the trunk's Authentication to Outbound", uriUser(m.uri), from.IP)
			}
		})
	}
	e.respond(m, from, code, reason, "", []header{{ch, fmt.Sprintf(`Digest realm="%s", nonce="%s", algorithm=MD5, qop="auth"%s`, realm, n, stale)}}, nil)
	return "", false
}

func (e *engine) onRegister(m *sipMsg, from *net.UDPAddr) {
	user, ok := e.authorize(m, from)
	if !ok {
		return
	}
	contact := m.get("Contact")
	exp := 3600
	if v, err := strconv.Atoi(m.get("Expires")); err == nil {
		exp = v
	}
	if v, err := strconv.Atoi(param(contact, "expires")); err == nil {
		exp = v
	}
	var hs []header
	fresh := false
	if contact != "" {
		if exp <= 0 {
			if e.regs[user] != nil {
				e.logf("%s signed out", e.phoneName(user))
			}
			delete(e.regs, user)
		} else {
			exp = max(60, min(exp, 300)) // short, so an unplugged phone shows as offline quickly
			if fresh = e.regs[user] == nil; fresh {
				e.logf("%s is online at %s (%s)", e.phoneName(user), from.IP, m.get("User-Agent"))
			}
			e.regs[user] = &registration{contact: addrURI(contact), addr: from, agent: m.get("User-Agent"),
				expires: time.Now().Add(time.Duration(exp+30) * time.Second)}
			hs = []header{{"Contact", fmt.Sprintf("<%s>;expires=%d", addrURI(contact), exp)}}
		}
	}
	e.respond(m, from, 200, "OK", "", hs, nil)
	e.saveRegs()
	if c := e.call; fresh && c != nil && c.kind == "in" && c.state == "ringing" {
		e.ringOne(c, user) // came online while a call is ringing
	}
}

func (e *engine) onInvite(m *sipMsg, from *net.UDPAddr) {
	user, ok := e.authorize(m, from)
	if !ok {
		return
	}
	l := &leg{user: user, callID: m.get("Call-ID"), localTag: token(6), remoteTag: param(m.get("From"), "tag"),
		localURI: m.get("To"), remoteURI: "<" + addrURI(m.get("From")) + ">", target: addrURI(m.get("Contact")), addr: from,
		inbound: true, state: "calling", invite: m, sdpID: time.Now().Unix()}
	e.legs[l.callID] = l
	e.respond(m, from, 100, "Trying", "", nil, nil)
	if err := e.attachRTP(l); err != nil {
		e.rejectLeg(l, 500, "No audio port")
		return
	}
	s, err := parseSDP(m.body)
	if err != nil {
		e.logf("%s: %v (enable PCMU on the phone)", e.phoneName(user), err)
		e.rejectLeg(l, 488, "Not Acceptable Here")
		return
	}
	l.rtp.apply(s)
	e.phoneDialed(l, uriUser(m.uri))
}

func (e *engine) attachRTP(l *leg) (err error) {
	defer func() {
		if l.rtp != nil {
			l.rtp.peer = l.addr.IP
		}
	}()
	l.rtp, err = newRTP(func(d byte) { e.do(func() { e.phoneDigit(l, d) }) })
	return
}

func (e *engine) contact(l *leg) header {
	return header{"Contact", fmt.Sprintf("<sip:deskline@%s>", e.hostport(l.addr))}
}

// answerLeg accepts a call the phone placed.
func (e *engine) answerLeg(l *leg) error {
	s, err := parseSDP(l.invite.body)
	if err != nil {
		return err
	}
	l.sdpVer++
	t := e.respond(l.invite, l.addr, 200, "OK", l.localTag, []header{e.contact(l), {"Allow", allow}},
		buildSDP(localIP(l.addr), l.rtp.port, s, l.sdpID, l.sdpVer))
	l.state = "up"
	e.repeat200(l, t.resp, 500*time.Millisecond, time.Now())
	return nil
}

// repeat200 resends the 200 OK until the phone acknowledges it.
func (e *engine) repeat200(l *leg, b []byte, wait time.Duration, since time.Time) {
	e.after(wait, func() {
		if l.acked || l.state != "up" {
			return
		}
		if time.Since(since) > 32*time.Second {
			e.logf("%s never confirmed the call", e.phoneName(l.user))
			e.hangupLeg(l)
			e.legEnded(l, "Phone stopped responding", false)
			return
		}
		e.send(b, l.addr)
		e.repeat200(l, b, min(wait*2, 4*time.Second), since)
	})
}

func (e *engine) rejectLeg(l *leg, code int, reason string) {
	if l.state == "done" {
		return
	}
	l.state = "done"
	e.respond(l.invite, l.addr, code, reason, l.localTag, nil, nil)
	e.dropLeg(l)
}

// onReinvite handles hold, resume and session refresh.
func (e *engine) onReinvite(l *leg, m *sipMsg, from *net.UDPAddr) {
	if c := m.get("Contact"); c != "" {
		l.target = addrURI(c)
	}
	var body []byte
	if len(m.body) > 0 {
		s, err := parseSDP(m.body)
		if err != nil {
			e.respond(m, from, 488, "Not Acceptable Here", l.localTag, nil, nil)
			return
		}
		l.rtp.apply(s)
		l.sdpVer++
		body = buildSDP(localIP(l.addr), l.rtp.port, s, l.sdpID, l.sdpVer)
	} else if m.method == "INVITE" {
		l.sdpVer++
		body = buildSDP(localIP(l.addr), l.rtp.port, nil, l.sdpID, l.sdpVer)
	}
	e.respond(m, from, 200, "OK", l.localTag, []header{e.contact(l), {"Allow", allow}}, body)
}

// ---- requests to phones ----

func (e *engine) request(m *sipMsg, to *net.UDPAddr, onResp func(*sipMsg)) {
	t := &clientTx{req: m, addr: to, onResp: onResp, wait: 500 * time.Millisecond, sent: time.Now()}
	key := m.branch() + "|" + m.method
	e.client[key] = t
	e.send(m.bytes(), to)
	var again func()
	again = func() {
		if t.done || t.quiet {
			return
		}
		if time.Since(t.sent) > 16*time.Second {
			t.done = true
			delete(e.client, key)
			onResp(&sipMsg{code: 408, reason: "No reply"})
			return
		}
		e.send(m.bytes(), to)
		t.wait = min(t.wait*2, 4*time.Second)
		e.after(t.wait, again)
	}
	e.after(t.wait, again)
	e.after(3*time.Minute, func() { delete(e.client, key) })
}

func (e *engine) onResponse(m *sipMsg) {
	_, meth := m.cseq()
	t := e.client[m.branch()+"|"+meth]
	if t == nil {
		return
	}
	t.quiet = t.quiet || meth == "INVITE" || m.code >= 200
	if meth == "INVITE" && m.code >= 300 {
		ack := &sipMsg{method: "ACK", uri: t.req.uri}
		ack.add("Via", t.req.get("Via"))
		ack.add("Max-Forwards", "70")
		ack.add("From", t.req.get("From"))
		ack.add("To", m.get("To"))
		ack.add("Call-ID", t.req.get("Call-ID"))
		n, _ := t.req.cseq()
		ack.add("CSeq", fmt.Sprintf("%d ACK", n))
		e.send(ack.bytes(), t.addr)
	}
	if t.done && !(meth == "INVITE" && m.code >= 200 && m.code < 300) {
		return
	}
	if m.code >= 200 {
		t.done = true
	}
	t.onResp(m)
}

func (e *engine) legRequest(l *leg, method string) *sipMsg {
	if method != "ACK" {
		l.cseq++
	}
	m := &sipMsg{method: method, uri: l.target}
	m.add("Via", fmt.Sprintf("SIP/2.0/UDP %s;branch=z9hG4bK%s;rport", e.hostport(l.addr), token(8)))
	m.add("Max-Forwards", "70")
	m.add("From", l.localURI+";tag="+l.localTag)
	to := l.remoteURI
	if l.remoteTag != "" {
		to += ";tag=" + l.remoteTag
	}
	m.add("To", to)
	m.add("Call-ID", l.callID)
	m.add("CSeq", fmt.Sprintf("%d %s", l.cseq, method))
	m.add("User-Agent", agent)
	return m
}

func (e *engine) inviteLeg(user string, r *registration, name, num string) (*leg, error) {
	hp := e.hostport(r.addr)
	name = strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", " ").Replace(name)
	l := &leg{user: user, callID: token(12), localTag: token(6), addr: r.addr, target: r.contact, state: "calling",
		localURI: fmt.Sprintf(`"%s" <sip:%s@%s>`, name, num, hp), remoteURI: fmt.Sprintf("<sip:%s@%s>", user, hp), sdpID: time.Now().Unix(), sdpVer: 1}
	if err := e.attachRTP(l); err != nil {
		return nil, err
	}
	m := e.legRequest(l, "INVITE")
	h := e.contact(l)
	m.add(h.name, h.value)
	m.add("Allow", allow)
	m.add("Content-Type", "application/sdp")
	m.body = buildSDP(localIP(r.addr), l.rtp.port, nil, l.sdpID, l.sdpVer)
	l.invite = m
	e.legs[l.callID] = l
	e.request(m, l.addr, func(r *sipMsg) { e.onInviteResponse(l, r) })
	return l, nil
}

func (e *engine) onInviteResponse(l *leg, r *sipMsg) {
	switch {
	case r.code < 200:
		if l.state == "calling" {
			l.state = "ringing"
			if l.cancelled {
				l.state = "done"
				e.sendCancel(l)
			}
		}
	case r.code < 300:
		if l.remoteTag == "" {
			l.remoteTag = param(r.get("To"), "tag")
		}
		if c := addrURI(r.get("Contact")); c != "" {
			l.target = c
		}
		e.send(e.legRequest(l, "ACK").bytes(), l.addr)
		if l.state == "up" || l.state == "done" && !l.cancelled {
			return // retransmission
		}
		l.state = "up"
		if l.cancelled { // our CANCEL crossed with the pick-up
			l.cancelled = false
			e.hangupLeg(l)
			return
		}
		s, err := parseSDP(r.body)
		if err != nil {
			e.logf("%s: %v (enable PCMU on the phone)", e.phoneName(l.user), err)
			e.hangupLeg(l)
			e.legEnded(l, "Audio problem", false)
			return
		}
		l.rtp.apply(s)
		e.legAnswered(l)
	default:
		if l.state == "done" {
			e.dropLeg(l)
			return
		}
		l.state = "done"
		if r.code != 487 {
			e.logf("%s: %d %s", e.phoneName(l.user), r.code, r.reason)
		}
		e.legEnded(l, r.reason, r.code == 603 || r.code == 486)
	}
}

func (e *engine) sendCancel(l *leg) {
	m := &sipMsg{method: "CANCEL", uri: l.invite.uri}
	for _, n := range []string{"Via", "Max-Forwards", "From", "To", "Call-ID"} {
		m.add(n, l.invite.get(n))
	}
	n, _ := l.invite.cseq()
	m.add("CSeq", fmt.Sprintf("%d CANCEL", n))
	e.request(m, l.addr, func(*sipMsg) {})
}

// hangupLeg ends a leg with whatever message its state calls for.
func (e *engine) hangupLeg(l *leg) {
	switch l.state {
	case "done":
		return
	case "up":
		e.request(e.legRequest(l, "BYE"), l.addr, func(*sipMsg) {})
		l.state = "done"
	case "ringing":
		l.cancelled, l.state = true, "done"
		e.sendCancel(l)
	case "calling":
		if l.inbound {
			e.rejectLeg(l, 480, "Temporarily Unavailable")
			return
		}
		l.cancelled = true // CANCEL has to wait for the first response
		if l.rtp != nil {
			l.rtp.close()
		}
		return
	}
	e.dropLeg(l)
}

func (e *engine) dropLeg(l *leg) {
	if l.rtp != nil {
		l.rtp.close()
	}
	if l.state != "done" {
		return
	}
	// Keep the leg briefly so late messages for it are still understood.
	e.after(35*time.Second, func() { delete(e.legs, l.callID) })
}
