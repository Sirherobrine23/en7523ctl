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
// so the raw UART stream remains preserved even if rotation of the per-boot
// sink fails.
type serialLogWriter struct {
	port           *ManagedPort
	physicalDevice string
	global         *lazyLogFile
	boot           *bootLogWriter
	unified        *unifiedGlobalLog
}

func newSerialLogWriter(port *ManagedPort, physicalDevice string, now time.Time) (*serialLogWriter, error) {
	globalPath := port.globalLogPath(now, physicalDevice)
	bootPath := port.initialLogPath(now, physicalDevice)
	if filepath.Clean(globalPath) == filepath.Clean(bootPath) {
		return nil, fmt.Errorf("global_log_file and log_file resolve to the same path %q", globalPath)
	}

	globalFile, err := newLazyLogFile(globalPath, func(path string) {
		port.setGlobalLog(path)
		log.Printf("serial port=%q serial_device=%q global_log=%s", port.cfg.Name, serialDeviceID(physicalDevice), path)
	})
	if err != nil {
		return nil, fmt.Errorf("open global serial log: %w", err)
	}

	boot, err := newBootLogWriter(port, physicalDevice, now)
	if err != nil {
		_ = globalFile.Close()
		return nil, err
	}

	return &serialLogWriter{
		port:           port,
		physicalDevice: physicalDevice,
		global:         globalFile,
		boot:           boot,
		unified:        port.unified,
	}, nil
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
	if w.unified != nil {
		if err := w.unified.Write(w.port.cfg.Name, w.physicalDevice, data, now); err != nil {
			return fmt.Errorf("write unified global serial log: %w", err)
		}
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
	if w.unified != nil {
		globalErr = errors.Join(globalErr, w.unified.Flush(w.port.cfg.Name, w.physicalDevice, time.Now()))
	}
	if w.global != nil {
		globalErr = w.global.Close()
	}
	return errors.Join(bootErr, globalErr)
}
