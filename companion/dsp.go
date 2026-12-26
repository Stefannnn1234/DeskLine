package main

import (
	"math"
	"sync"
)

// Phones speak 8 kHz; Windows devices are opened at 48 kHz. One low-pass
// filter (3.6 kHz) serves both directions.
const (
	step  = 6
	taps  = 96
	small = 160 // 20 ms at 8 kHz
)

var lowpass = func() (h [taps]float64) {
	const f = 3600.0 / 48000
	for i := range h {
		x := float64(i) - (taps-1)/2.0
		h[i] = 2 * f * math.Sin(2*math.Pi*f*x) / (2 * math.Pi * f * x) * (0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/(taps-1)))
	}
	return
}()

func clip(v float64) int16 { return int16(max(-32768, min(32767, v))) }

type upsampler struct{ hist [taps / step]float64 }

func (u *upsampler) run(in []int16) []int16 {
	out := make([]int16, 0, len(in)*step)
	for _, s := range in {
		copy(u.hist[1:], u.hist[:])
		u.hist[0] = float64(s)
		for p := range step {
			v := 0.0
			for k, h := range u.hist {
				v += h * lowpass[k*step+p]
			}
			out = append(out, clip(v*step))
		}
	}
	return out
}

type downsampler struct{ buf []float64 }

// run takes 48 kHz stereo and returns 8 kHz mono.
func (d *downsampler) run(in []int16) []int16 {
	for i := 0; i+1 < len(in); i += 2 {
		d.buf = append(d.buf, (float64(in[i])+float64(in[i+1]))/2)
	}
	var out []int16
	n := 0
	for ; n+taps <= len(d.buf); n += step {
		v := 0.0
		for k, h := range lowpass {
			v += d.buf[n+k] * h
		}
		out = append(out, clip(v))
	}
	d.buf = append(d.buf[:0], d.buf[n:]...)
	return out
}

// fifo smooths out arrival jitter: it waits for prime samples before playing
// and throws away the oldest audio if it ever builds up past max.
type fifo struct {
	mu         sync.Mutex
	buf        []int16
	prime, max int
	primed     bool
}

func (f *fifo) push(s []int16) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buf = append(f.buf, s...)
	if len(f.buf) > f.max {
		f.buf = append(f.buf[:0], f.buf[len(f.buf)-f.prime:]...)
	}
}

// pop always returns n samples; silence when nothing is ready.
func (f *fifo) pop(n int) []int16 {
	out := make([]int16, n)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.primed && len(f.buf) < f.prime {
		return out
	}
	if f.primed = len(f.buf) >= n; f.primed {
		copy(out, f.buf)
		f.buf = append(f.buf[:0], f.buf[n:]...)
	}
	return out
}

func (f *fifo) clear() { f.mu.Lock(); f.buf, f.primed = f.buf[:0], false; f.mu.Unlock() }

func loudness(s []int16) int {
	p := 0
	for _, v := range s {
		p = max(p, int(v), -int(v))
	}
	if p < 30 {
		return 0
	}
	return max(0, min(100, int(100+20*math.Log10(float64(p)/32768)*100/60)))
}
