package seriald

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// TODO: Move for port config
	rebootMarkers = [][]byte{
		[]byte("Secure key does not exist"),
		[]byte("EN7523DRAMC"),
	}

	ubootPattern = regexp.MustCompile(`U-Boot\s+20[0-9]{2}(?:\.[0-9]+)?`)
	modelPattern = regexp.MustCompile(`(?:^|[\r\n])Model:[ \t]*([^\r\n]+)(?:\r\n|\r|\n)`)
)

const identityScanLimit = 256 * 1024

// bootLogWriter keeps the beginning of a new boot in memory until the U-Boot
// banner and model are known. This lets {device} use the U-Boot Model value
// without losing the early DRAM/ROM output that appeared before Model:.
type bootLogWriter struct {
	port           *ManagedPort
	physicalDevice string
	file           *lazyLogFile
	path           string

	markerTail  []byte
	pending     bytes.Buffer
	pendingBoot bool
	bootStarted time.Time

	identityBuf     bytes.Buffer
	seenUBoot       bool
	model           string
	identityAt      time.Time
	identityApplied bool
}

func newBootLogWriter(port *ManagedPort, physicalDevice string, now time.Time) (*bootLogWriter, error) {
	path := port.initialLogPath(now, physicalDevice)
	w := &bootLogWriter{
		port:           port,
		physicalDevice: physicalDevice,
		path:           path,
	}
	file, err := w.newLazyFile(path)
	if err != nil {
		return nil, err
	}
	w.file = file
	return w, nil
}

func (w *bootLogWriter) newLazyFile(path string) (*lazyLogFile, error) {
	return newLazyLogFile(path, func(openedPath string) {
		w.port.setCurrentLog(openedPath)
		log.Printf("serial %s logging to %s", w.port.cfg.Name, openedPath)
	})
}

func (w *bootLogWriter) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if err := w.writeAt(data, time.Now()); err != nil {
		return 0, err
	}
	return len(data), nil
}

func (w *bootLogWriter) writeAt(data []byte, now time.Time) error {
	if w.pendingBoot {
		_, _ = w.pending.Write(data)
		w.feedIdentity(data, now)
		if w.identityReady() {
			return w.finishPendingBoot()
		}
		return nil
	}

	if !w.port.cfg.SplitLogOnReboot {
		if _, err := w.file.Write(data); err != nil {
			return err
		}
		w.feedIdentity(data, now)
		if w.identityReady() {
			return w.promoteCurrentLog()
		}
		return nil
	}

	combined := make([]byte, 0, len(w.markerTail)+len(data))
	combined = append(combined, w.markerTail...)
	combined = append(combined, data...)
	w.markerTail = w.markerTail[:0]

	if markerAt := firstRebootMarker(combined); markerAt >= 0 {
		before := combined[:markerAt]
		if len(before) > 0 {
			if _, err := w.file.Write(before); err != nil {
				return err
			}
			w.feedIdentity(before, now)
			if w.identityReady() {
				if err := w.promoteCurrentLog(); err != nil {
					return err
				}
			}
		}

		w.startPendingBoot(now)
		bootData := combined[markerAt:]
		_, _ = w.pending.Write(bootData)
		w.feedIdentity(bootData, now)
		if w.identityReady() {
			return w.finishPendingBoot()
		}
		return nil
	}

	keep := rebootMarkerPrefixSuffixLen(combined)
	safe := len(combined) - keep
	if safe > 0 {
		if _, err := w.file.Write(combined[:safe]); err != nil {
			return err
		}
		w.feedIdentity(combined[:safe], now)
		if w.identityReady() {
			if err := w.promoteCurrentLog(); err != nil {
				return err
			}
		}
	}
	w.markerTail = append(w.markerTail, combined[safe:]...)
	return nil
}

func (w *bootLogWriter) startPendingBoot(now time.Time) {
	w.pending.Reset()
	w.pendingBoot = true
	w.bootStarted = now
	w.resetIdentity()
}

func (w *bootLogWriter) resetIdentity() {
	w.identityBuf.Reset()
	w.seenUBoot = false
	w.model = ""
	w.identityAt = time.Time{}
	w.identityApplied = false
}

func (w *bootLogWriter) feedIdentity(data []byte, now time.Time) {
	if w.identityApplied || w.identityReady() || len(data) == 0 {
		return
	}
	if w.identityAt.IsZero() {
		w.identityAt = now
	}

	_, _ = w.identityBuf.Write(data)
	window := w.identityBuf.Bytes()
	if !w.seenUBoot && ubootPattern.FindIndex(window) != nil {
		w.seenUBoot = true
	}
	if w.model == "" {
		if match := modelPattern.FindSubmatch(window); len(match) == 2 {
			w.model = strings.TrimSpace(string(match[1]))
		}
	}

	if w.identityBuf.Len() > identityScanLimit {
		buf := w.identityBuf.Bytes()
		keep := identityScanLimit / 2
		copy(buf[:keep], buf[len(buf)-keep:])
		w.identityBuf.Truncate(keep)
	}
}

func (w *bootLogWriter) identityReady() bool {
	return w.seenUBoot && w.model != "" && !w.identityApplied
}

func (w *bootLogWriter) finishPendingBoot() error {
	if !w.pendingBoot {
		return nil
	}
	identity := w.model
	if identity == "" {
		identity = w.physicalDevice
	}
	started := w.bootStarted
	if started.IsZero() {
		started = time.Now()
	}

	target := w.port.formattedLogPath(started, identity)
	target = uniqueLogPath(target, w.path, w.port.currentGlobalLog())
	if err := w.switchToNewLog(target); err != nil {
		return err
	}
	if _, err := w.file.Write(w.pending.Bytes()); err != nil {
		return err
	}

	w.pending.Reset()
	w.pendingBoot = false
	w.markerTail = w.markerTail[:0]
	w.identityApplied = true
	log.Printf("serial %s started boot log %s (U-Boot model %q)", w.port.cfg.Name, target, w.model)
	return nil
}

// promoteCurrentLog handles a daemon that starts after the ROM/DRAM reboot
// marker has already passed. Once U-Boot and Model are observed, the existing
// physical-device log is renamed/merged into the model-derived path so all
// bytes received before Model: remain in the final file.
func (w *bootLogWriter) promoteCurrentLog() error {
	if !w.identityReady() || w.pendingBoot {
		return nil
	}
	when := w.identityAt
	if when.IsZero() {
		when = time.Now()
	}
	target := w.port.formattedLogPath(when, w.model)
	if globalPath := w.port.currentGlobalLog(); globalPath != "" && filepath.Clean(target) == filepath.Clean(globalPath) {
		target = uniqueLogPath(target, w.path, globalPath)
	}
	if filepath.Clean(target) == filepath.Clean(w.path) {
		w.port.setCurrentLog(target)
		w.identityApplied = true
		return nil
	}

	if err := w.file.Relocate(target); err != nil {
		return err
	}
	w.path = target
	w.identityApplied = true
	log.Printf("serial %s identified U-Boot model %q; log renamed to %s", w.port.cfg.Name, w.model, target)
	return nil
}

func (w *bootLogWriter) switchToNewLog(path string) error {
	if err := w.file.Close(); err != nil {
		return err
	}
	file, err := w.newLazyFile(path)
	if err != nil {
		return err
	}
	w.file = file
	w.path = path
	return nil
}

func (w *bootLogWriter) Close() error {
	if w.file == nil {
		return nil
	}

	if w.pendingBoot {
		// Never discard an incomplete boot. If Model: was not reached before a
		// disconnect/shutdown, create a split file using the physical TTY token.
		if err := w.finishPendingBoot(); err != nil {
			_ = w.file.Close()
			return err
		}
	} else if len(w.markerTail) > 0 {
		tail := append([]byte(nil), w.markerTail...)
		w.markerTail = w.markerTail[:0]
		if _, err := w.file.Write(tail); err != nil {
			_ = w.file.Close()
			return err
		}
		w.feedIdentity(tail, time.Now())
		if w.identityReady() {
			if err := w.promoteCurrentLog(); err != nil {
				_ = w.file.Close()
				return err
			}
		}
	}
	return w.file.Close()
}

func firstRebootMarker(data []byte) int {
	first := -1
	for _, marker := range rebootMarkers {
		if at := bytes.Index(data, marker); at >= 0 && (first < 0 || at < first) {
			first = at
		}
	}
	return first
}

func rebootMarkerPrefixSuffixLen(data []byte) int {
	max := 0
	for _, marker := range rebootMarkers {
		limit := len(marker) - 1
		if len(data) < limit {
			limit = len(data)
		}
		for size := limit; size > max; size-- {
			if bytes.Equal(data[len(data)-size:], marker[:size]) {
				max = size
				break
			}
		}
	}
	return max
}

func openAppendLog(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
}

func moveOrMergeLog(source, target string) error {
	if filepath.Clean(source) == filepath.Clean(target) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return err
	}
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(source, target); err == nil {
			return nil
		}
	}

	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(target, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Remove(source)
}

func uniqueLogPath(path string, reserved ...string) string {
	clean := filepath.Clean(path)
	isReserved := func(candidate string) bool {
		candidate = filepath.Clean(candidate)
		for _, item := range reserved {
			if item != "" && candidate == filepath.Clean(item) {
				return true
			}
		}
		return false
	}

	if !isReserved(clean) {
		if _, err := os.Stat(clean); errors.Is(err, os.ErrNotExist) {
			return clean
		}
	}

	ext := filepath.Ext(clean)
	base := strings.TrimSuffix(clean, ext)
	for sequence := 2; ; sequence++ {
		candidate := base + "_" + strconv.Itoa(sequence) + ext
		if isReserved(candidate) {
			continue
		}
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
}

func (p *ManagedPort) formattedLogPath(now time.Time, identity string) string {
	path := formatLogFile(p.cfg.LogFile, now, p.cfg, identity)
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.logDir, path)
	}
	return filepath.Clean(path)
}

func (p *ManagedPort) initialLogPath(now time.Time, physicalDevice string) string {
	p.mu.RLock()
	current := p.currentLog
	p.mu.RUnlock()
	if current != "" {
		return current
	}
	return p.formattedLogPathUnlocked(now, physicalDevice)
}

func (p *ManagedPort) formattedLogPathUnlocked(now time.Time, identity string) string {
	path := formatLogFile(p.cfg.LogFile, now, p.cfg, identity)
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.logDir, path)
	}
	return filepath.Clean(path)
}

func (p *ManagedPort) setCurrentLog(path string) {
	p.mu.Lock()
	p.currentLog = filepath.Clean(path)
	p.mu.Unlock()
}
