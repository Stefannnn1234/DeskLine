package main

import (
	"math"
	"os"
	"sync"
	"testing"
	"time"
)

// Plays a tone on a real Windows device while capturing what the device plays.
func TestWindowsAudio(t *testing.T) {
	if os.Getenv("DESKLINE_AUDIO_TEST") == "" {
		t.Skip("needs a sound device")
	}
	ds, err := devices()
	if err != nil || len(ds) == 0 {
		t.Fatal(ds, err)
	}
	for _, d := range ds {
		t.Logf("%+v", d)
	}
	mic, _ := pick(ds, settings{})
	if mic == nil {
		t.Fatal("no cable found")
	}
	stop, n := make(chan struct{}), 0
	var up upsampler
	var down downsampler
	var mu sync.Mutex
	var heard []int16
	errs := make(chan error, 2)
	go func() {
		errs <- capture(mic.ID, stop, func(s []int16) { mu.Lock(); heard = append(heard, down.run(s)...); mu.Unlock() })
	}()
	go func() {
		errs <- play(mic.ID, stop, func() []int16 {
			s := make([]int16, small)
			for i := range s {
				s[i] = int16(8000 * math.Sin(2*math.Pi*700*float64(n)/8000))
				n++
			}
			return up.run(s)
		})
	}()
	time.Sleep(4 * time.Second)
	close(stop)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if len(heard) < 24000 {
		t.Fatalf("captured only %d samples", len(heard))
	}
	mid := heard[len(heard)/2-4000 : len(heard)/2+4000]
	if g := strength(mid, 700, 8000); g < 4000 {
		t.Fatalf("tone captured at %.0f, wanted about 8000", g)
	} else {
		t.Logf("captured %d samples, tone at %.0f", len(heard), g)
	}
}
