//go:build !windows

package main

import (
	"log"
	"os/exec"
)

const (
	osName = "linux"
	// 5060 belongs to FreePBX when both run on one server.
	defaultSIPPort = 5070
)

func browserPaths() []string {
	return []string{"/usr/bin/google-chrome-stable", "/usr/bin/google-chrome", "/usr/bin/microsoft-edge-stable", "/usr/bin/chromium"}
}

func openURL(u string)          { start(exec.Command("xdg-open", u)) }
func openFolder(p string) error { return start(exec.Command("xdg-open", p)) }
func autostartEnabled() bool    { return false }
func setAutostart(bool) error   { return nil } // systemd does this
func keepAwake(bool)            {}
func fatal(err error)           { log.Fatal(err) }
