package tui

import (
	"slices"
	"time"
)

const sparklineCap = 60

var sparkRunes = []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

type ringBuffer struct {
	data [sparklineCap]float64
	head int
	len  int
}

func (r *ringBuffer) push(v float64) {
	r.data[r.head] = v
	r.head = (r.head + 1) % sparklineCap
	if r.len < sparklineCap {
		r.len++
	}
}

// values returns samples in chronological order (oldest -> newest).
func (r *ringBuffer) values() []float64 {
	if r.len == 0 {
		return nil
	}
	out := make([]float64, r.len)
	start := (r.head - r.len + sparklineCap) % sparklineCap
	for i := 0; i < r.len; i++ {
		out[i] = r.data[(start+i)%sparklineCap]
	}
	return out
}

type nodeHistory struct {
	cpu         ringBuffer
	net         ringBuffer
	lastSampled time.Time
}

// sparkline renders vals as Unicode block characters scaled to fixedMax
// (or auto-scaled to max(vals) when fixedMax <= 0), truncated to the most
// recent width samples.
func sparkline(vals []float64, fixedMax float64, width int) string {
	if len(vals) == 0 || width <= 0 {
		return ""
	}
	if len(vals) > width {
		vals = vals[len(vals)-width:]
	}
	maxVal := fixedMax
	if maxVal <= 0 {
		maxVal = slices.Max(vals)
	}
	out := make([]rune, len(vals))
	for i, v := range vals {
		if v <= 0 || maxVal <= 0 {
			out[i] = sparkRunes[0]
			continue
		}
		ratio := v / maxVal
		if ratio > 1 {
			ratio = 1
		}
		idx := int(ratio * float64(len(sparkRunes)-1))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sparkRunes) {
			idx = len(sparkRunes) - 1
		}
		out[i] = sparkRunes[idx]
	}
	return string(out)
}
