package progressbar

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

const defaultWidth = 28

type Bar struct {
	mu        sync.Mutex
	writer    io.Writer
	label     string
	width     int
	start     time.Time
	lastDraw  time.Time
	current   int64
	total     int64
	finished  bool
	lastFrame string
}

func New(writer io.Writer, label string, total int64) *Bar {
	bar := &Bar{
		writer: writer,
		label:  label,
		width:  defaultWidth,
		start:  time.Now(),
		total:  total,
	}
	bar.Update(0, total)
	return bar
}

// Update redraws the same terminal line. A zero total renders an indeterminate
// activity bar with a byte counter, which is useful for XMODEM receives.
func (b *Bar) Update(current, total int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.finished {
		return
	}
	if current < 0 {
		current = 0
	}
	if total > 0 && current > total {
		current = total
	}
	b.current = current
	if total >= 0 {
		b.total = total
	}
	now := time.Now()
	force := current == 0 || (b.total > 0 && current >= b.total)
	if !force && !b.lastDraw.IsZero() && now.Sub(b.lastDraw) < 80*time.Millisecond {
		return
	}
	b.drawLocked(now, false, "")
}

func (b *Bar) Finish() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.finished {
		return
	}
	if b.total > 0 {
		b.current = b.total
	}
	b.drawLocked(time.Now(), true, "")
	b.finished = true
}

func (b *Bar) Abort(message string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.finished {
		return
	}
	b.drawLocked(time.Now(), true, message)
	b.finished = true
}

func (b *Bar) drawLocked(now time.Time, newline bool, suffix string) {
	frame := b.frameLocked(now)
	if suffix != "" {
		frame += "  " + suffix
	}
	if !newline && frame == b.lastFrame {
		return
	}
	ending := ""
	if newline {
		ending = "\r\n"
	}
	_, _ = fmt.Fprintf(b.writer, "\r\x1b[2K%s%s", frame, ending)
	b.lastFrame = frame
	b.lastDraw = now
}

func (b *Bar) frameLocked(now time.Time) string {
	elapsed := now.Sub(b.start).Seconds()
	if elapsed < 0.001 {
		elapsed = 0.001
	}
	rate := float64(b.current) / elapsed

	if b.total > 0 {
		fraction := float64(b.current) / float64(b.total)
		if fraction < 0 {
			fraction = 0
		}
		if fraction > 1 {
			fraction = 1
		}
		filled := int(fraction * float64(b.width))
		bar := strings.Repeat("#", filled) + strings.Repeat("-", b.width-filled)
		remaining := time.Duration(0)
		if b.current < b.total && rate > 0 {
			remaining = time.Duration(float64(b.total-b.current) / rate * float64(time.Second))
		}
		return fmt.Sprintf("%-16s [%s] %3.0f%% %s/%s %s/s ETA %s",
			b.label, bar, fraction*100, formatBytes(b.current), formatBytes(b.total), formatBytes(int64(rate)), formatETA(remaining, rate > 0))
	}

	position := 0
	if b.width > 1 {
		position = int(b.current/1024) % (b.width - 1)
	}
	bar := make([]byte, b.width)
	for i := range bar {
		bar[i] = '-'
	}
	if len(bar) > 0 {
		bar[position] = '>'
	}
	return fmt.Sprintf("%-16s [%s] %s %s/s ETA --:--", b.label, string(bar), formatBytes(b.current), formatBytes(int64(rate)))
}

func formatETA(remaining time.Duration, known bool) string {
	if !known {
		return "--:--"
	}
	if remaining < 0 {
		remaining = 0
	}

	// Round up so an active transfer does not show zero seconds remaining just
	// because less than one second is left. A completed transfer still shows
	// 00:00 because remaining is exactly zero.
	seconds := int64(remaining / time.Second)
	if remaining > 0 && remaining%time.Second != 0 {
		seconds++
	}
	days := seconds / (24 * 60 * 60)
	seconds %= 24 * 60 * 60
	hours := seconds / (60 * 60)
	seconds %= 60 * 60
	minutes := seconds / 60
	seconds %= 60

	if days > 0 {
		return fmt.Sprintf("%dd %02d:%02d:%02d", days, hours, minutes, seconds)
	}
	if hours > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", hours, minutes, seconds)
	}
	return fmt.Sprintf("%02d:%02d", minutes, seconds)
}

func formatBytes(value int64) string {
	if value < 0 {
		value = 0
	}
	const unit = 1024
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	div, exp := int64(unit), 0
	for n := value / unit; n >= unit && exp < 5; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(value)/float64(div), "KMGTPE"[exp])
}
