package seriald

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type unifiedLogSource struct {
	name   string
	device string
}

type unifiedLogRecord struct {
	Time         string `json:"time"`
	Port         string `json:"port"`
	SerialDevice string `json:"serial_device"`
	Device       string `json:"device"`
	Line         string `json:"line"`
}

// unifiedGlobalLog writes a daemon-wide, line-oriented UART log shared by all
// managed serial ports. Per-port global logs remain raw byte streams; this log
// is intentionally annotated so lines from different devices can be correlated
// safely.
type unifiedGlobalLog struct {
	mu      sync.Mutex
	path    string
	file    *lazyLogFile
	pending map[unifiedLogSource][]byte
	subs    map[chan []byte]struct{}
}

func newUnifiedGlobalLog(path string, onOpen func(string)) (*unifiedGlobalLog, error) {
	file, err := newLazyLogFile(path, onOpen)
	if err != nil {
		return nil, err
	}
	return &unifiedGlobalLog{
		path:    filepath.Clean(path),
		file:    file,
		pending: make(map[unifiedLogSource][]byte),
		subs:    make(map[chan []byte]struct{}),
	}, nil
}

func (l *unifiedGlobalLog) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *unifiedGlobalLog) Write(portName, device string, data []byte, now time.Time) error {
	if l == nil || len(data) == 0 {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	source := unifiedLogSource{name: portName, device: device}
	buf := append(l.pending[source], data...)
	for {
		line, rest, found := bytes.Cut(buf, []byte("\n"))
		if !found {
			break
		}
		buf = rest
		line = bytes.TrimSuffix(line, []byte("\r"))
		if err := l.writeLineLocked(source, line, now); err != nil {
			l.pending[source] = buf
			return err
		}
	}
	if len(buf) == 0 {
		delete(l.pending, source)
	} else {
		l.pending[source] = buf
	}
	return nil
}

func (l *unifiedGlobalLog) Flush(portName, device string, now time.Time) error {
	if l == nil {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	source := unifiedLogSource{name: portName, device: device}
	buf := l.pending[source]
	if len(buf) == 0 {
		return nil
	}
	delete(l.pending, source)
	return l.writeLineLocked(source, bytes.TrimSuffix(buf, []byte("\r")), now)
}

func (l *unifiedGlobalLog) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for ch := range l.subs {
		close(ch)
		delete(l.subs, ch)
	}
	return l.file.Close()
}

func (l *unifiedGlobalLog) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 64)
	l.mu.Lock()
	l.subs[ch] = struct{}{}
	l.mu.Unlock()
	return ch, func() {
		l.mu.Lock()
		if _, ok := l.subs[ch]; ok {
			delete(l.subs, ch)
			close(ch)
		}
		l.mu.Unlock()
	}
}

func (l *unifiedGlobalLog) writeLineLocked(source unifiedLogSource, line []byte, now time.Time) error {
	record := unifiedLogRecord{
		Time:         now.Local().Format(time.RFC3339Nano),
		Port:         sanitizeLogToken(source.name),
		SerialDevice: serialDeviceID(source.device),
		Device:       source.device,
		Line:         string(line),
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = l.file.Write(data)
	if err != nil {
		return err
	}
	for ch := range l.subs {
		copyData := append([]byte(nil), data...)
		select {
		case ch <- copyData:
		default:
		}
	}
	return err
}

func serialDeviceID(device string) string {
	return sanitizeDeviceToken(device)
}

func RenderUnifiedGlobalLogCompose(data []byte) ([]byte, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, nil
	}
	var record unifiedLogRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	port := sanitizeLogToken(record.Port)
	line := strings.TrimSuffix(record.Line, "\r")
	return []byte(fmt.Sprintf("%-12s | %s\r\n", port, line)), nil
}
