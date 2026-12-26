package main

import (
	"math"
	"testing"
)

// strength measures how much of a tone is in s, as a peak amplitude.
func strength(s []int16, hz, rate float64) float64 {
	re, im := 0.0, 0.0
	for i, v := range s {
		p := 2 * math.Pi * hz * float64(i) / rate
		re += float64(v) * math.Cos(p)
		im += float64(v) * math.Sin(p)
	}
	return 2 * math.Hypot(re, im) / float64(len(s))
}

func TestResampling(t *testing.T) {
	in := make([]int16, 8000)
	for i := range in {
		in[i] = int16(10000 * math.Sin(2*math.Pi*1000*float64(i)/8000))
	}
	var u upsampler
	up := u.run(in)
	if len(up) != 48000 {
		t.Fatal(len(up))
	}
	if g := strength(up[4800:], 1000, 48000); math.Abs(g-10000) > 300 {
		t.Errorf("tone came out at %.0f", g)
	}
	if g := strength(up[4800:], 7000, 48000); g > 60 {
		t.Errorf("image at %.0f", g)
	}
	// Back down in uneven pieces, with a 5 kHz tone that must not alias to 3 kHz.
	st := make([]int16, 0, 96000)
	for i, v := range up {
		x := v + int16(8000*math.Sin(2*math.Pi*5000*float64(i)/48000))
		st = append(st, x, x)
	}
	var d downsampler
	var down []int16
	for i := 0; i < len(st); {
		n := min(len(st)-i, 2*(441+i%77))
		down = append(down, d.run(st[i:i+n])...)
		i += n
	}
	if g := strength(down[800:7800], 1000, 8000); math.Abs(g-10000) > 400 {
		t.Errorf("tone came back at %.0f", g)
	}
	if g := strength(down[800:7800], 3000, 8000); g > 60 {
		t.Errorf("alias at %.0f", g)
	}
}

func TestPick(t *testing.T) {
	ds := []device{{"a", "Speakers (Realtek)", true}, {"b", "CABLE Input (VB-Audio Virtual Cable)", false}, {"c", "CABLE In 16ch (VB-Audio Virtual Cable)", false}}
	if m, h := pick(ds, settings{}); m.ID != "b" || h.ID != "a" {
		t.Fatal(m, h)
	}
	ds = append(ds, device{"d", "Hi-Fi Cable Input (VB-Audio Hi-Fi Cable)", false})
	if m, h := pick(ds, settings{}); m.ID != "b" || h.ID != "d" {
		t.Fatal(m, h)
	}
	if m, h := pick(ds, settings{Mic: "c", Hear: "gone"}); m.ID != "c" || h.ID != "d" {
		t.Fatal(m, h)
	}
	if m, h := pick(nil, settings{}); m != nil || h != nil {
		t.Fatal(m, h)
	}
}

func TestFifo(t *testing.T) {
	f := &fifo{prime: 320, max: 800}
	f.push(make([]int16, 160))
	f.buf[0] = 5
	if f.pop(160)[0] != 0 {
		t.Fatal("played before it was primed")
	}
	f.push(make([]int16, 160))
	if f.pop(160)[0] != 5 {
		t.Fatal("lost the start")
	}
	f.push(make([]int16, 5000))
	if len(f.buf) != 320 {
		t.Fatal(len(f.buf))
	}
	f.clear()
	if len(f.buf) != 0 {
		t.Fatal("not cleared")
	}
}
