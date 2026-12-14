package seriald

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	rebootMarkerSecureKey = iota
	rebootMarkerDramType
	rebootMarkerDRAMC
	rebootMarkerDRAMCSpaced
)

var (
	// TODO: Move to the serial port configuration.
	rebootMarkers = [][]byte{
		rebootMarkerSecureKey:   []byte("Secure key does not exist"),
		rebootMarkerDramType:    []byte("dram_type = 4, speed = 1866"),
		rebootMarkerDRAMC:       []byte("EN7523DRAMC"),
		rebootMarkerDRAMCSpaced: []byte("EN7523 DRAMC"),
		[]byte("NOTICE:  BL21: v2.10.0  (release):OpenWrt v2.10-5 (en7523-bl2)"),
		[]byte("BGA IC"),
		[]byte("QFP IC"),
	}
)

// The EN7523 ROM commonly prints the secure-key marker and then the DRAM
// controller marker during the same startup. Only that ordered companion
// marker is suppressed; another secure-key marker still starts a new file even
// during a rapid reboot loop.
const rebootCompanionWindow = 30 * time.Second

// bootLogWriter rotates the per-boot log as soon as an EN7523 reboot marker is
// observed. File names are derived only from the configured template and the
// physical serial device; UART output such as U-Boot's "Model:" line is never
// inspected or used to rename a log.
type bootLogWriter struct {
	port           *ManagedPort
	physicalDevice string
	file           *lazyLogFile
	path           string

	markerTail   []byte
	lastMarker   int
	lastMarkerAt time.Time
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
		log.Printf("serial port=%q serial_device=%q boot_log=%s", w.port.cfg.Name, serialDeviceID(w.physicalDevice), openedPath)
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
	if len(data) == 0 {
		return nil
	}
	if !w.port.cfg.SplitLogOnReboot {
		_, err := w.file.Write(data)
		return err
	}

	combined := make([]byte, 0, len(w.markerTail)+len(data))
	combined = append(combined, w.markerTail...)
	combined = append(combined, data...)
	w.markerTail = w.markerTail[:0]

	markerAt, markerIndex := findRebootMarker(combined)
	if markerAt < 0 {
		keep := rebootMarkerPrefixSuffixLen(combined)
		safe := len(combined) - keep
		if safe > 0 {
			if _, err := w.file.Write(combined[:safe]); err != nil {
				return err
			}
		}
		w.markerTail = append(w.markerTail, combined[safe:]...)
		return nil
	}

	if markerAt > 0 {
		if _, err := w.file.Write(combined[:markerAt]); err != nil {
			return err
		}
	}

	if w.shouldSplit(markerIndex, now) {
		if err := w.split(now); err != nil {
			return err
		}
	}
	w.lastMarker = markerIndex
	w.lastMarkerAt = now

	// Write the complete remainder without scanning it again. A companion marker
	// already present in this chunk therefore remains in the same boot log.
	_, err := w.file.Write(combined[markerAt:])
	return err
}

func (w *bootLogWriter) shouldSplit(markerIndex int, now time.Time) bool {
	isDRAMCCompanion := markerIndex == rebootMarkerDRAMC || markerIndex == rebootMarkerDRAMCSpaced || markerIndex == rebootMarkerDramType
	if !isDRAMCCompanion || w.lastMarker != rebootMarkerSecureKey || w.lastMarkerAt.IsZero() {
		return true
	}
	if now.Before(w.lastMarkerAt) {
		return true
	}
	return now.Sub(w.lastMarkerAt) > rebootCompanionWindow
}

func (w *bootLogWriter) split(now time.Time) error {
	target := w.port.formattedLogPath(now, w.physicalDevice)
	current := filepath.Clean(w.path)
	global := w.port.currentGlobalLog()

	// At daemon startup the provisional path may already be exactly the path
	// wanted for a boot marker received as the first useful UART data. Reuse it
	// only while it is still empty; otherwise a same-second reboot gets a unique
	// sequence suffix instead of appending to the previous boot.
	hasCurrentData := w.file.file != nil || w.file.pending.Len() > 0
	if filepath.Clean(target) == current && !hasCurrentData {
		return nil
	}

	if filepath.Clean(target) == current {
		target = uniqueLogPath(target, current, global)
	} else {
		target = uniqueLogPath(target, global)
	}

	if err := w.switchToNewLog(target); err != nil {
		return err
	}
	log.Printf("serial port=%q serial_device=%q boot_log=%s reboot_detected", w.port.cfg.Name, serialDeviceID(w.physicalDevice), target)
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
	w.path = filepath.Clean(path)
	return nil
}

func (w *bootLogWriter) Close() error {
	if w == nil || w.file == nil {
		return nil
	}
	if len(w.markerTail) > 0 {
		tail := append([]byte(nil), w.markerTail...)
		w.markerTail = w.markerTail[:0]
		if _, err := w.file.Write(tail); err != nil {
			_ = w.file.Close()
			return err
		}
	}
	return w.file.Close()
}

func findRebootMarker(data []byte) (int, int) {
	firstAt := -1
	firstIndex := -1
	for index, marker := range rebootMarkers {
		if at := bytes.Index(data, marker); at >= 0 && (firstAt < 0 || at < firstAt) {
			firstAt = at
			firstIndex = index
		}
	}
	return firstAt, firstIndex
}

func firstRebootMarker(data []byte) int {
	at, _ := findRebootMarker(data)
	return at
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

func (p *ManagedPort) formattedLogPath(now time.Time, device string) string {
	path := formatLogFile(p.cfg.LogFile, now, p.cfg, device)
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
	return p.formattedLogPath(now, physicalDevice)
}

func (p *ManagedPort) setCurrentLog(path string) {
	p.mu.Lock()
	p.currentLog = filepath.Clean(path)
	p.mu.Unlock()
}
