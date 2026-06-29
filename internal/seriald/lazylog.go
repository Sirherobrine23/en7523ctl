package seriald

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

const logCreationThreshold = 10

// lazyLogFile delays creating a new log until useful UART data exists. A new
// file is materialized only after at least logCreationThreshold bytes have
// accumulated or a newline is observed. Existing files are opened immediately
// in append mode because that does not create another file.
type lazyLogFile struct {
	path    string
	file    *os.File
	pending bytes.Buffer
	onOpen  func(string)
}

func newLazyLogFile(path string, onOpen func(string)) (*lazyLogFile, error) {
	l := &lazyLogFile{path: filepath.Clean(path), onOpen: onOpen}

	info, err := os.Stat(l.path)
	switch {
	case err == nil:
		if info.IsDir() {
			return nil, errors.New("log path is a directory: " + l.path)
		}
		file, openErr := os.OpenFile(l.path, os.O_APPEND|os.O_WRONLY, 0o640)
		if openErr != nil {
			return nil, openErr
		}
		l.file = file
		l.notifyOpen()
	case errors.Is(err, os.ErrNotExist):
		// Keep the path lazy. The directory and file are created on first
		// meaningful data.
	default:
		return nil, err
	}

	return l, nil
}

func (l *lazyLogFile) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if l.file != nil {
		return l.file.Write(data)
	}

	_, _ = l.pending.Write(data)
	if l.pending.Len() < logCreationThreshold && !bytes.Contains(l.pending.Bytes(), []byte{'\n'}) {
		return len(data), nil
	}
	if err := l.materialize(); err != nil {
		return 0, err
	}
	return len(data), nil
}

func (l *lazyLogFile) materialize() error {
	if l.file != nil {
		return nil
	}
	file, err := openAppendLog(l.path)
	if err != nil {
		return err
	}
	if l.pending.Len() > 0 {
		if _, err := file.Write(l.pending.Bytes()); err != nil {
			_ = file.Close()
			return err
		}
		l.pending.Reset()
	}
	l.file = file
	l.notifyOpen()
	return nil
}

func (l *lazyLogFile) notifyOpen() {
	if l.onOpen != nil {
		l.onOpen(l.path)
	}
}

func (l *lazyLogFile) Relocate(target string) error {
	target = filepath.Clean(target)
	if target == l.path {
		return nil
	}

	oldPath := l.path
	wasOpen := l.file != nil
	if l.file != nil {
		if err := l.file.Close(); err != nil {
			return err
		}
		l.file = nil
	}

	if wasOpen {
		if err := moveOrMergeLog(oldPath, target); err != nil {
			return err
		}
	}
	l.path = target

	// If the source existed or the target already exists, keep appending
	// immediately. Otherwise preserve the lazy state and any pending bytes.
	if wasOpen {
		file, err := os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			return err
		}
		l.file = file
		if l.pending.Len() > 0 {
			if _, err := l.file.Write(l.pending.Bytes()); err != nil {
				_ = l.file.Close()
				l.file = nil
				return err
			}
			l.pending.Reset()
		}
		l.notifyOpen()
		return nil
	}

	if _, err := os.Stat(target); err == nil {
		file, openErr := os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0o640)
		if openErr != nil {
			return openErr
		}
		l.file = file
		if l.pending.Len() > 0 {
			if _, writeErr := l.file.Write(l.pending.Bytes()); writeErr != nil {
				_ = l.file.Close()
				l.file = nil
				return writeErr
			}
			l.pending.Reset()
		}
		l.notifyOpen()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (l *lazyLogFile) Close() error {
	if l == nil || l.file == nil {
		// Sub-threshold noise is intentionally discarded so it does not create
		// a new log during disconnect or daemon shutdown.
		return nil
	}
	return l.file.Close()
}
