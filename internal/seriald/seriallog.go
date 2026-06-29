package seriald

import (
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"time"
)

// serialLogWriter writes every UART byte to two independent sinks:
//
//   - global: one append-only stream for the logical UART;
//   - boot: the current content-split log managed by bootLogWriter.
//
// Both sinks are lazy: a missing file is created only after at least 10 bytes
// have accumulated or a newline is received. The global sink is written first
// so the raw UART stream remains preserved even if identification or rotation
// of the per-boot sink fails.
type serialLogWriter struct {
	global *lazyLogFile
	boot   *bootLogWriter
}

func newSerialLogWriter(port *ManagedPort, physicalDevice string, now time.Time) (*serialLogWriter, error) {
	globalPath := port.globalLogPath(now, physicalDevice)
	bootPath := port.initialLogPath(now, physicalDevice)
	if filepath.Clean(globalPath) == filepath.Clean(bootPath) {
		return nil, fmt.Errorf("global_log_file and log_file resolve to the same path %q", globalPath)
	}

	globalFile, err := newLazyLogFile(globalPath, func(path string) {
		port.setGlobalLog(path)
		log.Printf("serial %s global log %s", port.cfg.Name, path)
	})
	if err != nil {
		return nil, fmt.Errorf("open global serial log: %w", err)
	}

	boot, err := newBootLogWriter(port, physicalDevice, now)
	if err != nil {
		_ = globalFile.Close()
		return nil, err
	}

	return &serialLogWriter{global: globalFile, boot: boot}, nil
}

func (w *serialLogWriter) Write(data []byte) (int, error) {
	if err := w.writeAt(data, time.Now()); err != nil {
		return 0, err
	}
	return len(data), nil
}

func (w *serialLogWriter) writeAt(data []byte, now time.Time) error {
	if len(data) == 0 {
		return nil
	}
	if _, err := w.global.Write(data); err != nil {
		return fmt.Errorf("write global serial log: %w", err)
	}
	if err := w.boot.writeAt(data, now); err != nil {
		return fmt.Errorf("write per-boot serial log: %w", err)
	}
	return nil
}

func (w *serialLogWriter) Close() error {
	if w == nil {
		return nil
	}
	var bootErr, globalErr error
	if w.boot != nil {
		bootErr = w.boot.Close()
	}
	if w.global != nil {
		globalErr = w.global.Close()
	}
	return errors.Join(bootErr, globalErr)
}
