package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

//go:embed ui/index.html
var uiPage []byte

//go:embed extension
var extensionFS embed.FS

//go:embed all:crx
var crxFS embed.FS

const webPort = 47615

type server struct {
	e      *engine
	extDir string
	quit   chan struct{}
	auth   lanAuth
	remote bool // server version: managed over the network
	voice  *voiceBrowser
	pairing
}

// unpackExtension writes the browser extension next to the settings, so the
// browser always loads the copy that matches this version of the app.
func unpackExtension(dir string) (string, error) {
	out := filepath.Join(dir, "extension")
	return out, fs.WalkDir(extensionFS, "extension", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		to := filepath.Join(dir, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		b, err := extensionFS.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, 0o644)
	})
}

// routes are the pages a signed-in person can use.
func (s *server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' wss:; frame-ancestors 'none'")
		w.Write(uiPage)
	})
	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) {
		s.e.logMu.Lock()
		defer s.e.logMu.Unlock()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte(strings.Join(s.e.logs, "\n")))
	})
	mux.HandleFunc("GET /api/recordings/{name}", s.recording)
	mux.HandleFunc("GET /companion", s.companion)
	mux.HandleFunc("POST /api/pairpc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"code": s.pairing.start()})
	})
	mux.HandleFunc("POST /api/{action}", s.action)
}

// localHandler serves this computer: the browser extension always, and the
// app window too unless this is a server managed over the network.
func (s *server) localHandler() http.Handler {
	mux := http.NewServeMux()
	if !s.remote {
		s.routes(mux)
	}
	mux.HandleFunc("GET /ext", s.extension)
	mux.HandleFunc("POST /pair", s.pair)
	mux.HandleFunc("GET /pc", s.pcLink)
	mux.HandleFunc("GET /extension/update.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<?xml version='1.0' encoding='UTF-8'?><gupdate xmlns='http://www.google.com/update2/response' protocol='2.0'><app appid='%s'><updatecheck codebase='http://127.0.0.1:%d/extension/deskline.crx' version='%s'/></app></gupdate>`, extensionID, webPort, version)
	})
	mux.HandleFunc("GET /extension/deskline.crx", func(w http.ResponseWriter, r *http.Request) {
		b, err := crxFS.ReadFile("crx/deskline.crx")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-chrome-extension")
		w.Write(b)
	})
	// The Host check stops DNS rebinding, and the custom header stops other
	// websites from posting to us.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, _, _ := net.SplitHostPort(r.Host)
		if h != "127.0.0.1" && h != "localhost" || r.Method == "POST" && r.Header.Get("X-DeskLine") == "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *server) extension(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "chrome-extension://"+extensionID {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	c, err := wsUpgrade(w, r)
	if err != nil {
		return
	}
	defer c.close()
	s.e.do(func() { s.e.pageConnected(c) })
	defer s.e.do(func() { s.e.pageGone(c) })
	for {
		kind, b, err := c.read()
		if err != nil {
			return
		}
		if kind == 2 {
			s.e.audioFromPage(c, b)
			continue
		}
		var m pageMsg
		if json.Unmarshal(b, &m) == nil {
			s.e.do(func() {
				if s.e.browser == c {
					s.e.onPage(m)
				}
			})
		}
	}
}

func (s *server) state(w http.ResponseWriter, r *http.Request) {
	type phone struct {
		phoneCfg
		Online bool   `json:"online"`
		IP     string `json:"ip"`
		Agent  string `json:"agent"`
	}
	type pc struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Online bool   `json:"online"`
	}
	active := ""
	var out struct {
		Version   string       `json:"version"`
		OS        string       `json:"os"`
		Server    []string     `json:"server"`
		Port      int          `json:"port"`
		GV        gvStatus     `json:"gv"`
		GVSeen    bool         `json:"gvSeen"`
		Phones    []phone      `json:"phones"`
		Call      any          `json:"call"`
		History   []callRecord `json:"history"`
		KeepAwake bool         `json:"keepAwake"`
		MuteTab   bool         `json:"muteTab"`
		Autostart bool         `json:"autostart"`
		ExtDir    string       `json:"extDir"`
		Remote    bool         `json:"remote"`
		PBXUser   string       `json:"pbxUser"`
		PCs       []pc         `json:"pcs"`
		Pairing   bool         `json:"pairing"`
		Companion bool         `json:"companion"`
		PCAddress string       `json:"pcAddress"`

		Recordings []recordingInfo `json:"recordings"`
	}
	s.e.ask(func() {
		e := s.e
		out.Port, out.GV, out.GVSeen, out.KeepAwake, out.MuteTab = e.sipPort, e.gv, e.cfg.GVSeen, e.cfg.KeepAwake, e.cfg.MuteTab
		for _, p := range e.cfg.Phones {
			x := phone{phoneCfg: p}
			if g := e.regs[p.User]; g != nil {
				x.Online, x.IP, x.Agent = true, g.addr.IP.String(), g.agent
			}
			out.Phones = append(out.Phones, x)
		}
		if c := e.call; c != nil && c.kind != "music" {
			m := map[string]any{"kind": c.kind, "who": c.who, "state": c.state}
			if !c.answered.IsZero() {
				m["seconds"] = int(time.Since(c.answered).Seconds())
			}
			if c.active != nil {
				m["phone"] = e.phoneName(c.active.user)
			}
			if r := c.rec.Load(); r != nil {
				active = r.name
				m["recording"] = int(time.Since(r.began).Seconds())
			}
			out.Call = m
		}
		out.PCs = []pc{}
		for _, p := range e.cfg.PCs {
			on := slices.ContainsFunc(e.pcs, func(c *pcConn) bool { return c.id == p.ID })
			out.PCs = append(out.PCs, pc{p.ID, p.Name, on})
		}
		out.History = append([]callRecord{}, e.history...)
	})
	out.Remote, out.PBXUser = s.remote, pbxUser
	out.Recordings = listRecordings(s.e.recordingsDir(), active)
	out.Pairing, out.Companion = s.pairing.active(), companionPath() != ""
	if out.PCAddress = fmt.Sprintf("127.0.0.1:%d", webPort); s.remote {
		out.PCAddress = fmt.Sprintf("127.0.0.1:%d", lanPort)
		if ips := lanIPs(); len(ips) > 0 {
			out.PCAddress = fmt.Sprintf("%s:%d", ips[0], lanPort)
		}
	}
	out.Version, out.OS, out.Server, out.ExtDir, out.Autostart = version, osName, lanIPs(), s.extDir, autostartEnabled()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (s *server) action(w http.ResponseWriter, r *http.Request) {
	var in struct {
		User, Name, Password string
		On                   bool
		Port                 int
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
	var err error
	switch r.PathValue("action") {
	case "ringtest":
		err = s.e.ringTest()
	case "check":
		s.e.ask(func() {
			if s.e.browser == nil {
				err = errors.New("the Google Voice browser isn't connected")
				return
			}
			s.e.toPage(map[string]any{"t": "inspect"})
			for u, g := range s.e.regs {
				s.e.logf("check: %s is online at %s", s.e.phoneName(u), g.addr)
			}
		})
	case "hangup":
		s.e.ask(func() {
			if c := s.e.call; c != nil {
				s.e.toPageHangup(c)
				s.e.endCall("Ended from the app")
			}
		})
	case "record":
		s.e.ask(func() { err = s.e.record(in.On) })
	case "deleterecording":
		s.e.ask(func() {
			if c := s.e.call; c != nil {
				if r := c.rec.Load(); r != nil && r.name == in.Name {
					err = errors.New("stop recording first")
					return
				}
			}
			if !validRecording(in.Name) {
				err = errors.New("no such recording")
				return
			}
			err = os.Remove(filepath.Join(s.e.recordingsDir(), in.Name))
		})
	case "removepc":
		s.e.ask(func() {
			s.e.cfg.PCs = slices.DeleteFunc(s.e.cfg.PCs, func(p pcCfg) bool { return p.ID == in.User })
			for _, p := range s.e.pcs {
				if p.id == in.User {
					p.close()
				}
			}
			err = s.e.cfg.save()
		})
	case "rename":
		s.e.ask(func() {
			if p := s.e.phone(in.User); p != nil && strings.TrimSpace(in.Name) != "" {
				p.Name = strings.TrimSpace(in.Name)
				err = s.e.cfg.save()
			}
		})
	case "addphone":
		s.e.ask(func() {
			for n := 101; n < 200; n++ {
				if u := fmt.Sprint(n); s.e.phone(u) == nil {
					s.e.cfg.Phones = append(s.e.cfg.Phones, phoneCfg{u, randomPassword(), "Phone " + u})
					break
				}
			}
			err = s.e.cfg.save()
		})
	case "removephone":
		s.e.ask(func() {
			s.e.cfg.Phones = slices.DeleteFunc(s.e.cfg.Phones, func(p phoneCfg) bool { return p.User == in.User && p.User != pbxUser })
			if s.e.phone(in.User) == nil {
				delete(s.e.regs, in.User)
			}
			err = s.e.cfg.save()
		})
	case "sipport":
		if in.Port < 1024 || in.Port > 39999 {
			err = errors.New("pick a port from 1024 to 39999")
			break
		}
		s.e.ask(func() { err = s.e.setPort(in.Port) })
	case "password":
		if len(in.Password) < 8 {
			err = errors.New("use at least 8 characters")
			break
		}
		s.e.ask(func() { err = s.e.cfg.setPassword(in.Password) })
		if err == nil { // sign out everyone else
			s.auth.mu.Lock()
			for k := range s.auth.sessions {
				if c, e := r.Cookie("deskline"); e != nil || c.Value != k {
					delete(s.auth.sessions, k)
				}
			}
			s.auth.mu.Unlock()
		}
	case "restartbrowser":
		if s.voice != nil {
			s.voice.restart()
		}
	case "keepawake":
		s.e.ask(func() { s.e.cfg.KeepAwake = in.On; err = s.e.cfg.save() })
		keepAwake(in.On)
	case "mutetab":
		s.e.ask(func() { s.e.cfg.MuteTab = in.On; s.e.sendPageConfig(); err = s.e.cfg.save() })
	case "autostart":
		err = setAutostart(in.On)
	case "openvoice":
		err = openVoice(s.e.cfg.dir, false)
	case "openfolder":
		err = openFolder(s.extDir)
	case "quit":
		if s.remote {
			break
		}
		s.e.ask(func() {
			if c := s.e.call; c != nil {
				s.e.toPageHangup(c)
				s.e.endCall("App closed")
			}
		})
		defer time.AfterFunc(300*time.Millisecond, func() { close(s.quit) })
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// lanIPs lists this computer's local addresses, the default route's first.
func lanIPs() []string {
	first := ""
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil { // sends nothing
		first = c.LocalAddr().(*net.UDPAddr).IP.String()
		c.Close()
	}
	var out []string
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && (n.IP.IsPrivate() || n.IP.String() == first) {
			out = append(out, n.IP.String())
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i] == first && out[j] != first })
	return out
}
