// DeskLine lets SIP desk phones, or a FreePBX/Asterisk server, use a Google
// Voice number through Google Voice's own web page.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const (
	version     = "1.1.0"
	extensionID = "bjkdeaoanpploafkamcalagejljhdggh"
)

func main() {
	home, _ := os.UserConfigDir()
	dir := flag.String("data", filepath.Join(home, "DeskLine"), "settings folder")
	service := flag.Bool("service", false, "server mode: run the browser on a virtual screen, manage everything from a web page")
	port := flag.Int("sip-port", 0, "UDP port phones connect to (saved)")
	setpw := flag.Bool("new-password", false, "make a new web page password, print it and exit")
	flag.Parse()

	if *setpw {
		cfg, err := loadConfig(*dir)
		if err != nil {
			log.Fatal(err)
		}
		pw := randomPassword()
		if err := cfg.setPassword(pw); err != nil {
			log.Fatal(err)
		}
		fmt.Println(pw)
		return
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/", webPort)
	ln, err := listenLocal()
	if err != nil {
		// Already running: just show its window.
		if !*service {
			openUI(*dir, url)
			return
		}
		log.Fatal(err)
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fatal(err)
	}
	if f, err := os.Create(filepath.Join(*dir, "deskline.log")); err == nil && !*service {
		log.SetOutput(f)
	}
	log.SetFlags(0)
	cfg, err := loadConfig(*dir)
	if err != nil {
		fatal(fmt.Errorf("could not read settings: %w", err))
	}
	if *port != 0 && *port != cfg.SIPPort {
		cfg.SIPPort = *port
		cfg.save()
	}
	ext, err := unpackExtension(*dir)
	if err != nil {
		fatal(err)
	}
	e, err := newEngine(cfg, cfg.SIPPort)
	if err != nil {
		fatal(err)
	}
	s := &server{e: e, extDir: ext, quit: make(chan struct{}), remote: *service, auth: lanAuth{sessions: map[string]time.Time{}}}
	go func() {
		fatal((&http.Server{Handler: s.localHandler(), ReadHeaderTimeout: 10 * time.Second}).Serve(ln))
	}()
	if *service {
		go func() { fatal(s.serveLAN()) }()
		s.voice = startVoiceBrowser(e, *dir)
		defer s.voice.stop()
	} else {
		if cfg.KeepAwake {
			keepAwake(true)
		}
		if cfg.GVSeen {
			openVoice(*dir, true)
		}
		openUI(*dir, url)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-s.quit:
	case <-sig:
		e.ask(func() {
			if c := e.call; c != nil {
				e.toPageHangup(c)
				e.endCall("App closed")
			}
		})
		time.Sleep(200 * time.Millisecond)
	}
}
