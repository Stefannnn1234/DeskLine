package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestRecorder(t *testing.T) {
	dir := t.TempDir()
	r, err := startRecording(dir, `../../Mom: "+1 (415)" <x>`)
	if err != nil {
		t.Fatal(err)
	}
	a, b := make([]int16, 160), make([]int16, 160)
	a[0], b[0], a[1], b[1] = 100, 23, 30000, 30000
	for range 51 {
		r.add(a, b)
	}
	f, _ := os.ReadFile(filepath.Join(dir, r.name))
	if got := binary.LittleEndian.Uint32(f[40:]); int(got) != len(f)-44 || got == 0 {
		t.Fatalf("header says %d of %d while recording", got, len(f)-44)
	}
	r.close()
	r.close()
	r.add(a, b)
	f, _ = os.ReadFile(filepath.Join(dir, r.name))
	if len(f) != 44+51*320 || int(binary.LittleEndian.Uint32(f[40:])) != 51*320 {
		t.Fatal(len(f))
	}
	if v := int16(binary.LittleEndian.Uint16(f[44:])); v != 123 {
		t.Fatal(v)
	}
	if v := int16(binary.LittleEndian.Uint16(f[46:])); v != 32767 {
		t.Fatal("not clipped", v)
	}
	if l := listRecordings(dir, ""); len(l) != 1 || !validRecording(l[0].Name) || l[0].Seconds != 1 {
		t.Fatal(l)
	}
	for _, n := range []string{"../config.json", "../x.wav", `..\x.wav`, "C:x.wav", "/etc/x.wav", "config.json"} {
		if validRecording(n) {
			t.Error(n)
		}
	}
}

func TestPairingCode(t *testing.T) {
	var p pairing
	if p.use("") {
		t.Fatal("empty code worked")
	}
	c := p.start()
	if p.use("x") || !p.use(c) || p.use(c) {
		t.Fatal("code should work exactly once")
	}
	c = p.start()
	for range 5 {
		p.use("nope")
	}
	if p.use(c) {
		t.Fatal("still valid after five wrong tries")
	}
}
