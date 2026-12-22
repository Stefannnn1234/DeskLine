package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
)

func listenLocal() (net.Listener, error) {
	return net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", webPort))
}

func findBrowser() string {
	for _, p := range browserPaths() {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

const voiceURL = "https://voice.google.com/u/0/calls"

// voiceArgs are for the dedicated Google Voice browser. It has its own
// profile, so it never touches the person's normal browsing. The flags keep
// the page running at full speed while nobody is looking at it.
func voiceArgs(dir string) []string {
	return []string{"--user-data-dir=" + filepath.Join(dir, "browser"), "--no-first-run", "--no-default-browser-check",
		"--autoplay-policy=no-user-gesture-required", "--disable-background-timer-throttling",
		"--disable-renderer-backgrounding", "--disable-backgrounding-occluded-windows"}
}

func openVoice(dir string, minimized bool) error {
	b := findBrowser()
	if b == "" {
		return errors.New("install Google Chrome or Microsoft Edge first")
	}
	args := voiceArgs(dir)
	if minimized {
		args = append(args, "--start-minimized")
	}
	return start(exec.Command(b, append(args, voiceURL)...))
}

func openUI(dir, url string) {
	if b := findBrowser(); b != "" {
		if start(exec.Command(b, "--user-data-dir="+filepath.Join(dir, "window"), "--no-first-run", "--no-default-browser-check", "--window-size=880,860", "--app="+url)) == nil {
			return
		}
	}
	openURL(url)
}

func start(c *exec.Cmd) error {
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}
