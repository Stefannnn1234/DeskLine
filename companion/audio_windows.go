package main

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// Windows audio (WASAPI) through its COM interfaces. Every function here runs
// its COM work on one locked thread. Streams are 48 kHz 16-bit stereo; Windows
// converts to whatever the device really uses.

type com = unsafe.Pointer

var (
	ole32            = syscall.NewLazyDLL("ole32.dll")
	coInitializeEx   = ole32.NewProc("CoInitializeEx")
	coUninitialize   = ole32.NewProc("CoUninitialize")
	coCreateInstance = ole32.NewProc("CoCreateInstance")
	coTaskMemFree    = ole32.NewProc("CoTaskMemFree")

	clsidEnumerator   = syscall.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidEnumerator     = syscall.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidAudioClient    = syscall.GUID{Data1: 0x1CB9AD4C, Data2: 0xDBFA, Data3: 0x4C32, Data4: [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidRenderClient   = syscall.GUID{Data1: 0xF294ACFC, Data2: 0x3146, Data3: 0x4483, Data4: [8]byte{0xA7, 0xBF, 0xAD, 0xDC, 0xA7, 0xC2, 0x60, 0xE2}}
	iidCaptureClient  = syscall.GUID{Data1: 0xC8ADBD64, Data2: 0xE71E, Data3: 0x48A0, Data4: [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
	fmtidFriendlyName = syscall.GUID{Data1: 0xA45C254E, Data2: 0xDF1C, Data3: 0x4EFD, Data4: [8]byte{0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0}}
)

// invoke calls method n of a COM object. Pointer arguments come from ptr, and
// stay alive until the call is over because args holds them.
func invoke(o com, n int, args ...any) error {
	f := (*(**[32]uintptr)(o))[n]
	raw := []uintptr{uintptr(o)}
	for _, a := range args {
		switch v := a.(type) {
		case unsafe.Pointer:
			raw = append(raw, uintptr(v))
		case int:
			raw = append(raw, uintptr(v))
		case uint32:
			raw = append(raw, uintptr(v))
		}
	}
	hr, _, _ := syscall.SyscallN(f, raw...)
	runtime.KeepAlive(args)
	if int32(hr) < 0 {
		return hresult(hr)
	}
	return nil
}

var sink atomic.Pointer[byte]

// ptr passes the address of p to Windows. Storing it globally makes Go place p
// on the heap, whose addresses never move; stacks can.
func ptr[T any](p *T) unsafe.Pointer {
	sink.Store((*byte)(unsafe.Pointer(p)))
	return unsafe.Pointer(p)
}

type hresult uint32

func (h hresult) Error() string {
	switch h {
	case 0x88890004:
		return "The sound device was unplugged or changed."
	case 0x8889000A:
		return "Another program has taken over that sound device."
	}
	return fmt.Sprintf("Windows couldn't use that sound device (error %08X).", uint32(h))
}

func release(o com) {
	if o != nil {
		invoke(o, 2)
	}
}

func onAudioThread(f func(enum com) error) error {
	out := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if hr, _, _ := coInitializeEx.Call(0, 0); int32(hr) < 0 {
			out <- hresult(hr)
			return
		}
		defer coUninitialize.Call()
		var enum com
		if hr, _, _ := coCreateInstance.Call(uintptr(ptr(&clsidEnumerator)), 0, 23, uintptr(ptr(&iidEnumerator)), uintptr(ptr(&enum))); int32(hr) < 0 {
			out <- hresult(hr)
			return
		}
		defer release(enum)
		out <- f(enum)
	}()
	return <-out
}

func wide(p *uint16) string {
	if p == nil {
		return ""
	}
	n := 0
	for *(*uint16)(unsafe.Add(unsafe.Pointer(p), n*2)) != 0 {
		n++
	}
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

func deviceID(dev com) string {
	var p *uint16
	if invoke(dev, 5, ptr(&p)) != nil {
		return ""
	}
	defer coTaskMemFree.Call(uintptr(unsafe.Pointer(p)))
	return wide(p)
}

func deviceName(dev com) string {
	var store com
	if invoke(dev, 4, 0, ptr(&store)) != nil {
		return ""
	}
	defer release(store)
	key := struct {
		id  syscall.GUID
		pid uint32
	}{fmtidFriendlyName, 14}
	var v struct {
		vt      uint16
		_       [6]byte
		str     *uint16
		padding uintptr
	}
	if invoke(store, 5, ptr(&key), ptr(&v)) != nil || v.vt != 31 {
		return ""
	}
	defer coTaskMemFree.Call(uintptr(unsafe.Pointer(v.str)))
	return wide(v.str)
}

// devices lists the active playback devices.
func devices() (out []device, err error) {
	err = onAudioThread(func(enum com) error {
		def := ""
		var d com
		if invoke(enum, 4, 0, 0, ptr(&d)) == nil {
			def = deviceID(d)
			release(d)
		}
		var list com
		if err := invoke(enum, 3, 0, 1, ptr(&list)); err != nil {
			return err
		}
		defer release(list)
		var n uint32
		if err := invoke(list, 3, ptr(&n)); err != nil {
			return err
		}
		for i := range n {
			var d com
			if invoke(list, 4, i, ptr(&d)) != nil {
				continue
			}
			id := deviceID(d)
			out = append(out, device{id, deviceName(d), id == def})
			release(d)
		}
		return nil
	})
	return
}

type waveFormat struct {
	tag, channels         uint16
	rate, bytesPerSec     uint32
	blockAlign, bits, ext uint16
}

const (
	loopback    = 0x00020000
	autoConvert = 0x80000000 | 0x08000000
	bufferTime  = 200 * 10000 // 200 ms in 100 ns units
)

// open starts a shared stream on a playback device and returns its service.
func open(enum com, id string, flags int, iid *syscall.GUID) (client, service com, err error) {
	w, err := syscall.UTF16PtrFromString(id)
	if err != nil {
		return
	}
	var dev com
	if err = invoke(enum, 5, ptr(w), ptr(&dev)); err != nil {
		return
	}
	defer release(dev)
	if err = invoke(dev, 3, ptr(&iidAudioClient), 23, 0, ptr(&client)); err != nil {
		return
	}
	f := waveFormat{1, 2, 48000, 192000, 4, 16, 0}
	if err = invoke(client, 3, 0, flags|autoConvert, bufferTime, 0, ptr(&f), 0); err == nil {
		err = invoke(client, 14, ptr(iid), ptr(&service))
	}
	if err != nil {
		release(client)
	}
	return
}

// play keeps a device fed with 20 ms mono blocks from next until stop closes.
func play(id string, stop chan struct{}, next func() []int16) error {
	return onAudioThread(func(enum com) error {
		client, render, err := open(enum, id, 0, &iidRenderClient)
		if err != nil {
			return err
		}
		defer release(client)
		defer release(render)
		var size uint32
		if err := invoke(client, 4, ptr(&size)); err != nil {
			return err
		}
		if size < 2*small*step {
			return errors.New("That sound device's buffer is too small.")
		}
		started := false
		for {
			var queued uint32
			if err := invoke(client, 6, ptr(&queued)); err != nil {
				return err
			}
			// Keep 40 to 60 ms queued: enough to ride out a busy moment.
			for ; queued < 3*small*step && queued+small*step <= size; queued += small * step {
				s := next()
				var p *int16
				if err := invoke(render, 3, len(s), ptr(&p)); err != nil {
					return err
				}
				b := unsafe.Slice(p, len(s)*2)
				for i, v := range s {
					b[2*i], b[2*i+1] = v, v
				}
				if err := invoke(render, 4, len(s), 0); err != nil {
					return err
				}
			}
			if !started {
				started = true
				if err := invoke(client, 10); err != nil {
					return err
				}
				defer invoke(client, 11)
			}
			select {
			case <-stop:
				return nil
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
}

// capture hands over whatever other programs play on a device. Windows sends
// nothing at all while the device is silent.
func capture(id string, stop chan struct{}, got func([]int16)) error {
	return onAudioThread(func(enum com) error {
		client, cap, err := open(enum, id, loopback, &iidCaptureClient)
		if err != nil {
			return err
		}
		defer release(client)
		defer release(cap)
		if err := invoke(client, 10); err != nil {
			return err
		}
		defer invoke(client, 11)
		for {
			for {
				var n, frames, flags uint32
				if err := invoke(cap, 5, ptr(&n)); err != nil {
					return err
				}
				if n == 0 {
					break
				}
				var p *int16
				if err := invoke(cap, 3, ptr(&p), ptr(&frames), ptr(&flags), 0, 0); err != nil {
					return err
				}
				s := make([]int16, frames*2)
				if flags&2 == 0 && p != nil { // not marked silent
					copy(s, unsafe.Slice(p, len(s)))
				}
				if err := invoke(cap, 4, frames); err != nil {
					return err
				}
				got(s)
			}
			select {
			case <-stop:
				return nil
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
}
