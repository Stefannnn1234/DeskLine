//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// voiceBrowser keeps a real browser running on a virtual screen, so a server
// without a monitor can stay signed in to Google Voice. The screen is only
// reachable through a private socket, which the web page connects to.
type voiceBrowser struct {
	e    *engine
	dir  string
	mu   sync.Mutex
	quit bool
	proc map[string]*exec.Cmd
}

const display = ":47"

func startVoiceBrowser(e *engine, dir string) *voiceBrowser {
	v := &voiceBrowser{e: e, dir: dir, proc: map[string]*exec.Cmd{}}
	sock := filepath.Join(dir, "screen.sock")
	e.ask(func() {
		if e.cfg.RanAs != version {
			// Drop the extension from the previous version, so the browser
			// fetches the one that came with this version when it starts.
			forgetExtension(filepath.Join(dir, "browser", "Default"))
			e.cfg.RanAs = version
			e.cfg.save()
		}
	})
	go v.keep("screen", func() *exec.Cmd {
		os.Remove(sock)
		return exec.Command("Xtigervnc", display, "-geometry", "1100x760", "-depth", "24", "-rfbport", "-1", "-rfbunixpath", sock,
			"-rfbunixmode", "0600", "-SecurityTypes", "None", "-nolisten", "tcp", "-AlwaysShared", "-desktop", "DeskLine")
	})
	go func() {
		for range 100 { // the browser needs the screen first
			if _, err := os.Stat(sock); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		go v.keep("window manager", func() *exec.Cmd { return exec.Command("openbox") })
		v.keep("browser", func() *exec.Cmd {
			b := findBrowser()
			if b == "" {
				return nil
			}
			// A crash or power cut can leave this behind and block the profile.
			os.Remove(filepath.Join(dir, "browser", "SingletonLock"))
			return exec.Command(b, append(voiceArgs(dir), "--start-maximized", "--hide-crash-restore-bubble", "--password-store=basic", voiceURL)...)
		})
	}()
	return v
}

// keep runs a program and starts it again whenever it exits.
func (v *voiceBrowser) keep(name string, make func() *exec.Cmd) {
	for {
		began := time.Now()
		c := make()
		if c == nil {
			v.e.do(func() { v.e.logf("Google Chrome isn't installed; run the installer again") })
			time.Sleep(time.Minute)
			continue
		}
		c.Env = append(os.Environ(), "DISPLAY="+display)
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		v.mu.Lock()
		if v.quit {
			v.mu.Unlock()
			return
		}
		err := c.Start()
		if err == nil {
			v.proc[name] = c
		}
		v.mu.Unlock()
		if err == nil {
			err = c.Wait()
		}
		v.mu.Lock()
		quit := v.quit
		v.mu.Unlock()
		if quit {
			return
		}
		v.e.do(func() { v.e.logf("The %s stopped (%v), starting it again", name, err) })
		if time.Since(began) < 10*time.Second {
			time.Sleep(5 * time.Second)
		}
	}
}

func (v *voiceBrowser) restart() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if c := v.proc["browser"]; c != nil {
		syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
	}
}

func (v *voiceBrowser) stop() {
	v.mu.Lock()
	v.quit = true
	if c := v.proc["browser"]; c != nil { // first, so it saves the sign-in
		syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
	}
	v.mu.Unlock()
	time.Sleep(1500 * time.Millisecond)
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, c := range v.proc {
		syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
	}
}

// forgetExtension makes a stopped browser treat our extension as not yet
// installed. Its policy then installs the current one.
func forgetExtension(profile string) {
	os.RemoveAll(filepath.Join(profile, "Extensions", extensionID))
	for _, name := range []string{"Preferences", "Secure Preferences"} {
		p := filepath.Join(profile, name)
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var prefs map[string]any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber() // keep large numbers exact
		if d.Decode(&prefs) != nil {
			continue
		}
		found := false
		for _, path := range [][]string{{"extensions", "settings"}, {"protection", "macs", "extensions", "settings"}} {
			m := prefs
			for _, k := range path {
				m, _ = m[k].(map[string]any)
			}
			if _, ok := m[extensionID]; ok {
				delete(m, extensionID)
				found = true
			}
		}
		if found {
			if b, err = json.Marshal(prefs); err == nil {
				os.WriteFile(p, b, 0o600)
			}
		}
	}
}
