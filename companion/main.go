// DeskLine Companion connects a desk phone to a Windows PC, so the phone can
// be the speaker and microphone in Discord or any other program.
package main

import (
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var page []byte

const uiPort = "47617"

type settings struct {
	Server string `json:"server"`
	ID     string `json:"id"`
	Token  string `json:"token"`
	Pin    string `json:"pin"`
	// Device IDs. Empty means choose automatically.
	Mic  string `json:"mic"`  // where the phone's voice is played, normally a virtual cable
	Hear string `json:"hear"` // whose sound the phone plays
}

type device struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Default bool   `json:"default"`
}

type app struct {
	mu     sync.Mutex
	dir    string
	cfg    settings
	link   *link
	status string // connection problem, if any
	call   string // idle, busy, ringing, active
	phones int
	note   string // last error worth showing
	stop   chan struct{}
	micLvl int
	outLvl int

	devs   []device
	devErr error
	listed time.Time
}

func (a *app) save() error {
	b, _ := json.MarshalIndent(a.cfg, "", "  ")
	tmp := filepath.Join(a.dir, "settings.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(a.dir, "settings.json"))
}

// pick chooses the two devices. The microphone needs a virtual cable; the
// sound the phone plays comes from a second cable or the normal speakers.
func pick(ds []device, cfg settings) (mic, hear *device) {
	find := func(ok func(d *device) bool) *device {
		for i := range ds {
			if ok(&ds[i]) {
				return &ds[i]
			}
		}
		return nil
	}
	named := func(s string) func(*device) bool {
		return func(d *device) bool { return strings.HasPrefix(strings.ToLower(d.Name), s) }
	}
	if mic = find(func(d *device) bool { return d.ID == cfg.Mic }); mic == nil {
		mic = find(named("cable input"))
	}
	if hear = find(func(d *device) bool { return d.ID == cfg.Hear }); hear == nil {
		if hear = find(named("hi-fi cable input")); hear == nil {
			hear = find(func(d *device) bool { return d.Default })
		}
	}
	return
}

// run keeps the connection to the server up.
func (a *app) run() {
	for {
		a.mu.Lock()
		cfg := a.cfg
		a.mu.Unlock()
		if cfg.Token == "" {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		l, err := connect(cfg)
		a.mu.Lock()
		if a.cfg.Token != cfg.Token { // paired again meanwhile
			a.mu.Unlock()
			if l != nil {
				l.c.Close()
			}
			continue
		}
		if err != nil {
			a.status = "Can't reach DeskLine at " + cfg.Server + ". Trying again."
			if strings.Contains(err.Error(), "certificate has changed") {
				a.status = "DeskLine's certificate has changed. If you reinstalled it, unpair this PC and pair it again."
			}
			if errors.Is(err, errUnpaired) {
				a.cfg.ID, a.cfg.Token, a.status = "", "", "This PC was removed on the DeskLine page. Pair it again to keep using it."
				a.save()
			}
			a.mu.Unlock()
			time.Sleep(3 * time.Second)
			continue
		}
		a.link, a.status = l, ""
		a.mu.Unlock()
		a.serve(l)
		l.c.Close()
		a.mu.Lock()
		a.link, a.phones = nil, 0
		a.setCall("idle", l)
		a.status = "Reconnecting to DeskLine"
		a.mu.Unlock()
		time.Sleep(time.Second)
	}
}

func (a *app) serve(l *link) {
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Second):
				l.send("hi")
			}
		}
	}()
	for {
		kind, b, err := l.read()
		if err != nil {
			return
		}
		if kind == 2 {
			s := make([]int16, len(b)/2)
			for i := range s {
				s[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
			}
			voice.push(s)
			continue
		}
		var m struct {
			T, Call, Text string
			Phones        int
		}
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		a.mu.Lock()
		switch m.T {
		case "state":
			a.phones = m.Phones
			a.setCall(m.Call, l)
		case "error":
			a.note = strings.ToUpper(m.Text[:1]) + m.Text[1:]
		}
		a.mu.Unlock()
	}
}

var voice = &fifo{prime: 480, max: 2400} // phone to PC, 8 kHz

// setCall starts and stops the sound devices with the call. a.mu is held.
func (a *app) setCall(st string, l *link) {
	was := a.call
	a.call = st
	if st == "active" && was != "active" {
		a.note = ""
		a.stop = make(chan struct{})
		go a.audio(l, a.stop, a.cfg)
	} else if st != "active" && was == "active" {
		close(a.stop)
		a.micLvl, a.outLvl = 0, 0
	}
}

func (a *app) problem(err error) {
	if err != nil {
		a.mu.Lock()
		a.note = err.Error()
		a.mu.Unlock()
	}
}

// audio runs one call's sound until stop closes.
func (a *app) audio(l *link, stop chan struct{}, cfg settings) {
	ds, err := devices()
	if err != nil {
		a.problem(err)
		return
	}
	mic, hear := pick(ds, cfg)
	voice.clear()
	if mic == nil {
		a.problem(errors.New("The phone can hear this PC, but there's no virtual microphone yet. Install VB-CABLE below."))
	} else {
		go func() {
			var up upsampler
			a.problem(play(mic.ID, stop, func() []int16 {
				s := voice.pop(small)
				a.mu.Lock()
				a.micLvl = max(loudness(s), a.micLvl-4)
				a.mu.Unlock()
				return up.run(s)
			}))
		}()
	}
	out := &fifo{prime: 480, max: 2000} // PC to phone, 8 kHz
	switch {
	case hear == nil:
		a.problem(errors.New("No sound output was found on this PC."))
	case mic != nil && mic.ID == hear.ID:
		// Would send the phone's own voice straight back to it.
		a.problem(errors.New("The phone is set to play the same cable its microphone uses. Pick your speakers or a second cable under \"The phone plays\"."))
	default:
		go func() {
			var down downsampler
			a.problem(capture(hear.ID, stop, func(s []int16) { out.push(down.run(s)) }))
		}()
	}
	// Send on a steady clock, silence included.
	for start, n := time.Now(), 0; ; n++ {
		if d := time.Until(start.Add(time.Duration(n) * 20 * time.Millisecond)); d < -time.Second {
			start, n = time.Now(), 0
		} else {
			select {
			case <-stop:
				return
			case <-time.After(d):
			}
		}
		s := out.pop(small)
		a.mu.Lock()
		a.outLvl = max(loudness(s), a.outLvl-4)
		a.mu.Unlock()
		l.sendAudio(s)
	}
}

// ---- the window ----

func (a *app) state(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Since(a.listed) > 2*time.Second { // the window asks more often than this
		a.devs, a.devErr = devices()
		a.listed = time.Now()
	}
	ds, err := a.devs, a.devErr
	mic, hear := pick(ds, a.cfg)
	id := func(d *device) string {
		if d == nil {
			return ""
		}
		return d.ID
	}
	if err != nil && a.note == "" {
		a.note = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"paired": a.cfg.Token != "", "server": a.cfg.Server, "connected": a.link != nil, "status": a.status, "call": a.call, "phones": a.phones,
		"note": a.note, "devices": ds, "mic": id(mic), "hear": id(hear), "micLevel": a.micLvl, "outLevel": a.outLvl, "autostart": autostartEnabled(),
	})
}

func (a *app) action(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Server, Code, ID string
		On               bool
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
	var err error
	what := r.PathValue("action")
	switch what {
	case "pair":
		addr := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(in.Server), "https://"), "http://"), "/")
		if _, _, e := net.SplitHostPort(addr); e != nil {
			addr += ":47616"
		}
		var id, token, pin string
		if id, token, pin, err = pair(addr, in.Code); err == nil {
			a.mu.Lock()
			a.cfg.Server, a.cfg.ID, a.cfg.Token, a.cfg.Pin, a.status, a.note = addr, id, token, pin, "", ""
			err = a.save()
			if a.link != nil {
				a.link.c.Close()
			}
			a.mu.Unlock()
		}
	case "unpair":
		a.mu.Lock()
		a.cfg.ID, a.cfg.Token, a.status = "", "", ""
		err = a.save()
		if a.link != nil {
			a.link.c.Close()
		}
		a.mu.Unlock()
	case "ring", "hangup":
		a.mu.Lock()
		l := a.link
		a.note = ""
		a.mu.Unlock()
		if l == nil {
			err = errors.New("not connected to DeskLine")
		} else {
			l.send(what)
		}
	case "mic", "hear":
		a.mu.Lock()
		if what == "mic" {
			a.cfg.Mic = in.ID
		} else {
			a.cfg.Hear = in.ID
		}
		err = a.save()
		if a.call == "active" { // switch devices mid-call
			close(a.stop)
			a.stop, a.note = make(chan struct{}), ""
			go a.audio(a.link, a.stop, a.cfg)
		}
		a.mu.Unlock()
	case "autostart":
		err = setAutostart(in.On)
	case "quit":
		a.mu.Lock()
		if a.link != nil && a.call != "idle" && a.call != "busy" {
			a.link.send("hangup")
		}
		a.mu.Unlock()
		time.AfterFunc(300*time.Millisecond, func() { os.Exit(0) })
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

func main() {
	home, _ := os.UserConfigDir()
	dir := flag.String("data", filepath.Join(home, "DeskLine Companion"), "settings folder")
	quiet := flag.Bool("background", false, "start without opening the window")
	flag.Parse()
	url := "http://127.0.0.1:" + uiPort + "/"
	ln, err := net.Listen("tcp4", "127.0.0.1:"+uiPort)
	if err != nil {
		openWindow(*dir, url) // already running
		return
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fatal(err)
	}
	a := &app{dir: *dir, call: "idle"}
	if b, err := os.ReadFile(filepath.Join(*dir, "settings.json")); err == nil {
		json.Unmarshal(b, &a.cfg)
	}
	go a.run()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self' 'unsafe-inline'; img-src data:; frame-ancestors 'none'")
		w.Write(page)
	})
	mux.HandleFunc("GET /api/state", a.state)
	mux.HandleFunc("POST /api/{action}", a.action)
	if !*quiet {
		openWindow(*dir, url)
	}
	fatal((&http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only our own page: stops DNS rebinding and posts from other sites.
		if r.Host != "127.0.0.1:"+uiPort || r.Method == "POST" && r.Header.Get("X-DeskLine") == "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})}).Serve(ln))
}
