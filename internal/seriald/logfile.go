package seriald

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

// formatLogFile expands the placeholders supported by daemon.ports[].log_file.
// Time values use the daemon host's local timezone.
func formatLogFile(pattern string, now time.Time, port config.SerialPort, device string) string {
	if pattern == "" {
		pattern = "{name}.log"
	}

	now = now.Local()
	replacer := strings.NewReplacer(
		"{yyyy}", now.Format("2006"),
		"{yy}", now.Format("06"),
		"{MM}", now.Format("01"),
		"{dd}", now.Format("02"),
		"{hh}", now.Format("15"),
		"{mm}", now.Format("04"),
		"{ss}", now.Format("05"),
		"{unix}", strconv.FormatInt(now.Unix(), 10),
		"{name}", sanitizeLogToken(port.Name),
		"{device}", sanitizeDeviceToken(device),
		"{baud}", strconv.Itoa(port.Baud),
	)

	return replacer.Replace(pattern)
}

func sanitizeDeviceToken(device string) string {
	device = strings.TrimSpace(device)
	if device == "" {
		return "unknown"
	}
	return sanitizeLogToken(filepath.Base(filepath.Clean(device)))
}

func sanitizeLogToken(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}

	var out strings.Builder
	out.Grow(len(value))
	for _, r := range value {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_', r == '.':
			out.WriteRune(r)
		default:
			if out := out.String(); len(out) > 1 && out[len(out)-1] == '_' {
				continue
			}
			out.WriteByte('_')
		}
	}

	result := strings.Trim(out.String(), ".")
	if result == "" || result == ".." {
		return "unknown"
	}
	if last := rune(result[len(result)-1]); !(unicode.IsLetter(last) || unicode.IsDigit(last)) {
		result = result[:len(result)-1]
	}
	return result
}

// globalLogPath returns the already materialized global path or calculates the
// candidate path for a new lazy log. Unlike per-boot logs, it is never renamed
// when U-Boot identifies the board and it is never rotated by reboot markers.
func (p *ManagedPort) globalLogPath(now time.Time, physicalDevice string) string {
	p.mu.RLock()
	current := p.globalLog
	p.mu.RUnlock()
	if current != "" {
		return current
	}
	path := formatLogFile(p.cfg.GlobalLogFile, now, p.cfg, physicalDevice)
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.logDir, path)
	}
	return filepath.Clean(path)
}

func (p *ManagedPort) setGlobalLog(path string) {
	p.mu.Lock()
	p.globalLog = filepath.Clean(path)
	p.mu.Unlock()
}

func (p *ManagedPort) currentGlobalLog() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.globalLog
}
