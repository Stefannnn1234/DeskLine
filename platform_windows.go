package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	osName         = "windows"
	defaultSIPPort = 5060
	runKey         = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
)

func browserPaths() (out []string) {
	for _, p := range []string{`Google\Chrome\Application\chrome.exe`, `Microsoft\Edge\Application\msedge.exe`} {
		for _, root := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if r := os.Getenv(root); r != "" {
				out = append(out, filepath.Join(r, p))
			}
		}
	}
	return
}

func openURL(u string) { start(exec.Command("rundll32", "url.dll,FileProtocolHandler", u)) }

func openFolder(p string) error { return start(exec.Command("explorer", p)) }

func reg(args ...string) error {
	c := exec.Command("reg", args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return c.Run()
}

func autostartEnabled() bool { return reg("query", runKey, "/v", "DeskLine") == nil }

func setAutostart(on bool) error {
	if !on {
		if !autostartEnabled() {
			return nil
		}
		return reg("delete", runKey, "/v", "DeskLine", "/f")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return reg("add", runKey, "/v", "DeskLine", "/t", "REG_SZ", "/d", `"`+exe+`"`, "/f")
}

var awake chan bool

// keepAwake stops the PC sleeping (the screen may still turn off). Windows
// ties the request to a thread, so one locked goroutine owns it.
func keepAwake(on bool) {
	if awake == nil {
		awake = make(chan bool)
		go func() {
			runtime.LockOSThread()
			f := syscall.NewLazyDLL("kernel32.dll").NewProc("SetThreadExecutionState")
			for v := range awake {
				if v {
					f.Call(0x80000001) // ES_CONTINUOUS | ES_SYSTEM_REQUIRED
				} else {
					f.Call(0x80000000)
				}
			}
		}()
	}
	awake <- on
}

func fatal(err error) {
	t, _ := syscall.UTF16PtrFromString(err.Error())
	c, _ := syscall.UTF16PtrFromString("DeskLine")
	syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), 0x10)
	os.Exit(1)
}

// Server mode is for Linux; these keep the shared code building.
type voiceBrowser struct{}

func startVoiceBrowser(*engine, string) *voiceBrowser {
	fatal(errors.New("server mode is only available on Linux"))
	return nil
}
func (*voiceBrowser) restart() {}
func (*voiceBrowser) stop()    {}
