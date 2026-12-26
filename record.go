package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// recorder writes one call to a WAV file, both sides mixed together. The
// header is kept up to date as it goes, so a crash still leaves a usable file.
type recorder struct {
	mu     sync.Mutex
	f      *os.File
	name   string
	began  time.Time
	buf    []byte
	size   uint32
	err    error
	closed bool
}

const wavHeader = 44

func startRecording(dir, who string) (*recorder, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	who = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" +-()", r) {
			return r
		}
		return -1
	}, who))
	if r := []rune(who); len(r) > 60 {
		who = string(r[:60])
	}
	now := time.Now()
	name := strings.TrimSpace(now.Format("2006-01-02 15-04-05")+" "+who) + ".wav"
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	r := &recorder{f: f, name: name, began: now}
	h := make([]byte, wavHeader)
	copy(h, "RIFF\x00\x00\x00\x00WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:], 1) // mono
	binary.LittleEndian.PutUint32(h[24:], 8000)
	binary.LittleEndian.PutUint32(h[28:], 16000)
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	if _, err := f.Write(h); err != nil {
		f.Close()
		return nil, err
	}
	return r, nil
}

// add mixes one frame from each side. b may be nil.
func (r *recorder) add(a, b []int16) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.err != nil {
		return r.err
	}
	for i, v := range a {
		s := int(v)
		if i < len(b) {
			s = max(-32768, min(32767, s+int(b[i])))
		}
		r.buf = binary.LittleEndian.AppendUint16(r.buf, uint16(int16(s)))
	}
	if len(r.buf) >= 16000 { // once a second
		r.flush()
	}
	return r.err
}

func (r *recorder) flush() {
	if _, r.err = r.f.Write(r.buf); r.err != nil {
		return
	}
	r.size += uint32(len(r.buf))
	r.buf = r.buf[:0]
	var n [4]byte
	binary.LittleEndian.PutUint32(n[:], r.size+36)
	r.f.WriteAt(n[:], 4)
	binary.LittleEndian.PutUint32(n[:], r.size)
	r.f.WriteAt(n[:], 40)
}

func (r *recorder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.closed = true
		if r.err == nil {
			r.flush()
		}
		r.f.Close()
	}
}

// ---- control, on the engine goroutine ----

func (e *engine) recordingsDir() string { return filepath.Join(e.cfg.dir, "recordings") }

func (e *engine) record(on bool) error {
	c := e.call
	if !on {
		if c != nil {
			e.stopRecording(c)
		}
		return nil
	}
	if c == nil || c.state != "active" || c.kind == "music" {
		return errors.New("start recording once the call is connected")
	}
	if c.rec.Load() != nil {
		return nil
	}
	r, err := startRecording(e.recordingsDir(), c.who)
	if err != nil {
		return fmt.Errorf("could not start recording: %w", err)
	}
	c.rec.Store(r)
	e.logf("Recording started")
	return nil
}

func (e *engine) stopRecording(c *call) {
	if r := c.rec.Swap(nil); r != nil {
		r.close()
		if r.err != nil {
			e.logf("Recording stopped early: %v", r.err)
		} else {
			e.logf("Recording saved")
		}
	}
}

// ---- the list on the web page ----

type recordingInfo struct {
	Name    string    `json:"name"`
	When    time.Time `json:"when"`
	Seconds int       `json:"seconds"`
}

func listRecordings(dir, active string) []recordingInfo {
	out := []recordingInfo{}
	ds, _ := os.ReadDir(dir)
	for _, d := range ds {
		i, err := d.Info()
		if err != nil || !i.Mode().IsRegular() || !strings.HasSuffix(d.Name(), ".wav") || d.Name() == active {
			continue
		}
		out = append(out, recordingInfo{d.Name(), i.ModTime(), int(max(0, i.Size()-wavHeader) / 16000)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out
}

func validRecording(n string) bool {
	return fs.ValidPath(n) && !strings.ContainsAny(n, `/\:`) && strings.HasSuffix(n, ".wav")
}

func (s *server) recording(w http.ResponseWriter, r *http.Request) {
	n := r.PathValue("name")
	if !validRecording(n) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Has("download") {
		w.Header().Set("Content-Disposition", "attachment")
	}
	http.ServeFile(w, r, filepath.Join(s.e.recordingsDir(), n))
}
