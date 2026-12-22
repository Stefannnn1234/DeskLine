package main

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// A small SIP message type: just what desk phones on a LAN need.

type header struct{ name, value string }

type sipMsg struct {
	method, uri string // requests
	code        int    // responses
	reason      string
	headers     []header
	body        []byte
}

var compact = map[string]string{
	"v": "Via", "f": "From", "t": "To", "m": "Contact", "i": "Call-ID",
	"l": "Content-Length", "c": "Content-Type", "s": "Subject", "k": "Supported",
}

func parseSIP(b []byte) (*sipMsg, error) {
	head, body, ok := bytes.Cut(b, []byte("\r\n\r\n"))
	if !ok {
		return nil, errors.New("no header end")
	}
	lines := strings.Split(string(head), "\r\n")
	m := &sipMsg{}
	first := strings.SplitN(lines[0], " ", 3)
	if len(first) < 2 {
		return nil, errors.New("bad start line")
	}
	if strings.HasPrefix(first[0], "SIP/") {
		c, err := strconv.Atoi(first[1])
		if err != nil || c < 100 || c > 699 {
			return nil, errors.New("bad status")
		}
		m.code = c
		if len(first) == 3 {
			m.reason = first[2]
		}
	} else {
		if len(first) != 3 || first[2] != "SIP/2.0" {
			return nil, errors.New("bad request line")
		}
		m.method, m.uri = first[0], first[1]
	}
	for _, l := range lines[1:] {
		if l == "" {
			continue
		}
		if (l[0] == ' ' || l[0] == '\t') && len(m.headers) > 0 {
			m.headers[len(m.headers)-1].value += " " + strings.TrimSpace(l)
			continue
		}
		n, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		n = strings.TrimSpace(n)
		if full, ok := compact[strings.ToLower(n)]; ok {
			n = full
		}
		m.headers = append(m.headers, header{n, strings.TrimSpace(v)})
	}
	if n, err := strconv.Atoi(m.get("Content-Length")); err == nil && n >= 0 && n < len(body) {
		body = body[:n]
	}
	m.body = append([]byte(nil), body...)
	if m.get("Via") == "" || m.get("Call-ID") == "" || m.get("CSeq") == "" || m.get("From") == "" || m.get("To") == "" {
		return nil, errors.New("missing mandatory header")
	}
	return m, nil
}

func (m *sipMsg) get(name string) string {
	for _, h := range m.headers {
		if strings.EqualFold(h.name, name) {
			return h.value
		}
	}
	return ""
}

func (m *sipMsg) add(name, value string) { m.headers = append(m.headers, header{name, value}) }

func (m *sipMsg) bytes() []byte {
	var b bytes.Buffer
	if m.method != "" {
		fmt.Fprintf(&b, "%s %s SIP/2.0\r\n", m.method, m.uri)
	} else {
		fmt.Fprintf(&b, "SIP/2.0 %d %s\r\n", m.code, m.reason)
	}
	for _, h := range m.headers {
		if !strings.EqualFold(h.name, "Content-Length") {
			fmt.Fprintf(&b, "%s: %s\r\n", h.name, h.value)
		}
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(m.body))
	b.Write(m.body)
	return b.Bytes()
}

func (m *sipMsg) cseq() (int, string) {
	n, meth, _ := strings.Cut(m.get("CSeq"), " ")
	i, _ := strconv.Atoi(n)
	return i, strings.TrimSpace(meth)
}

func (m *sipMsg) branch() string { return param(m.get("Via"), "branch") }

// param reads ;name=value from a header, ignoring anything inside <...>.
func param(h, name string) string {
	if i := strings.LastIndex(h, ">"); i >= 0 {
		h = h[i+1:]
	}
	for _, p := range strings.Split(h, ";")[1:] {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		if strings.EqualFold(k, name) {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// addrURI returns the URI in a From/To/Contact header.
func addrURI(h string) string {
	if i := strings.Index(h, "<"); i >= 0 {
		if j := strings.Index(h[i:], ">"); j > 0 {
			return h[i+1 : i+j]
		}
	}
	h, _, _ = strings.Cut(h, ";")
	return strings.TrimSpace(h)
}

func uriUser(u string) string {
	for _, p := range []string{"sip:", "sips:", "tel:"} {
		if len(u) >= len(p) && strings.EqualFold(u[:len(p)], p) {
			u = u[len(p):]
			break
		}
	}
	if at := strings.Index(u, "@"); at >= 0 {
		u = u[:at]
	} else {
		return strings.SplitN(u, ";", 2)[0]
	}
	u, _, _ = strings.Cut(u, ";")
	return unescape(u)
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
				b.WriteByte(v[0])
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func token(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func md5hex(s string) string { h := md5.Sum([]byte(s)); return hex.EncodeToString(h[:]) }

// digestFields parses Digest k="v", k2=v2
func digestFields(h string) map[string]string {
	out := map[string]string{}
	h = strings.TrimSpace(h)
	if len(h) < 7 || !strings.EqualFold(h[:7], "digest ") {
		return out
	}
	h = h[7:]
	for len(h) > 0 {
		h = strings.TrimLeft(h, " ,\t")
		k, rest, ok := strings.Cut(h, "=")
		if !ok {
			break
		}
		rest = strings.TrimLeft(rest, " ")
		var v string
		if strings.HasPrefix(rest, `"`) {
			end := strings.Index(rest[1:], `"`)
			if end < 0 {
				break
			}
			v, h = rest[1:1+end], rest[end+2:]
		} else {
			v, h, _ = strings.Cut(rest, ",")
		}
		out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return out
}

func digestResponse(f map[string]string, user, realm, pass, method string) string {
	ha1 := md5hex(user + ":" + realm + ":" + pass)
	ha2 := md5hex(method + ":" + f["uri"])
	if f["qop"] != "" {
		return md5hex(strings.Join([]string{ha1, f["nonce"], f["nc"], f["cnonce"], f["qop"], ha2}, ":"))
	}
	return md5hex(ha1 + ":" + f["nonce"] + ":" + ha2)
}
