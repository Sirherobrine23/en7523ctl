// Package modemcmd handles UART commands around a modem file transfer.
package modemcmd

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Commands struct {
	PreSend  string
	PostSend string
}

var placeholder = regexp.MustCompile(`\{([a-zA-Z][a-zA-Z0-9]*)\}`)

// Expand resolves templates using the source file's size, before UART writes.
// Hexadecimal sizes are lowercase and do not include a 0x prefix.
func (c Commands) Expand(file, remoteName string, size int64) (Commands, error) {
	values := map[string]string{
		"{fileSize}":    strconv.FormatInt(size, 10),
		"{fileSizeHex}": strconv.FormatInt(size, 16),
		"{fileName}":    filepath.Base(file),
		"{remoteName}":  remoteName,
	}
	expand := func(template, flag string) (string, error) {
		var err error
		result := placeholder.ReplaceAllStringFunc(template, func(key string) string {
			value, ok := values[key]
			if !ok && err == nil {
				err = fmt.Errorf("--%s: unknown placeholder %s", flag, key)
			}
			return value
		})
		return result, err
	}
	pre, err := expand(c.PreSend, "pre-send")
	if err != nil {
		return Commands{}, err
	}
	post, err := expand(c.PostSend, "post-send")
	if err != nil {
		return Commands{}, err
	}
	return Commands{PreSend: pre, PostSend: post}, nil
}

// Run writes commands to the UART, appending Enter when needed. The caller
// must open the transfer reader and acquire exclusive ownership beforehand.
// PostSend runs only after a successful transfer.
func (c Commands) Run(ctx context.Context, uart io.Writer, transfer func() error) error {
	write := func(command, stage string) error {
		if command == "" {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasSuffix(command, "\r") && !strings.HasSuffix(command, "\n") {
			command += "\r"
		}
		n, err := io.WriteString(uart, command)
		if err == nil && n != len(command) {
			err = io.ErrShortWrite
		}
		if err != nil {
			return fmt.Errorf("%s command: %w", stage, err)
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := write(c.PreSend, "pre-send"); err != nil {
		return err
	}
	if err := transfer(); err != nil {
		return err
	}
	if c.PostSend != "" {
		<-time.After(time.Millisecond * 500)
	}
	return write(c.PostSend, "post-send")
}
