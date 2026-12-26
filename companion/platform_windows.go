package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	runKey  = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	runName = "DeskLine Companion"
)

func openWindow(dir, url string) {
	for _, p := range []string{`Google\Chrome\Application\chrome.exe`, `Microsoft\Edge\Application\msedge.exe`} {
		for _, root := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			b := filepath.Join(os.Getenv(root), p)
			if _, err := os.Stat(b); err != nil {
				continue
			}
			c := exec.Command(b, "--user-data-dir="+filepath.Join(dir, "window"), "--no-first-run", "--no-default-browser-check", "--window-size=560,820", "--app="+url)
			if c.Start() == nil {
				go c.Wait()
				return
			}
		}
	}
	exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

func reg(args ...string) error {
	c := exec.Command("reg", args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return c.Run()
}

var autostart *bool

func autostartEnabled() bool {
	if autostart == nil {
		on := reg("query", runKey, "/v", runName) == nil
		autostart = &on
	}
	return *autostart
}

func setAutostart(on bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if on {
		err = reg("add", runKey, "/v", runName, "/t", "REG_SZ", "/d", `"`+exe+`" -background`, "/f")
	} else {
		err = reg("delete", runKey, "/v", runName, "/f")
	}
	if err == nil {
		autostart = &on
	}
	return err
}

func fatal(err error) {
	t, _ := syscall.UTF16PtrFromString(err.Error())
	c, _ := syscall.UTF16PtrFromString("DeskLine Companion")
	syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), 0x10)
	os.Exit(1)
}
