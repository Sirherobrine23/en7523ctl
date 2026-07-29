package sshserver

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

var errLineInterrupted = errors.New("interactive line interrupted")

type completionFunc func(line string) completionResult

type completionResult struct {
	Line         string
	Candidates   []string
	ReplaceStart int
	ReplaceEnd   int
	AppendSpace  bool
}

type tabCompletion struct {
	active      bool
	baseLine    string
	replaceFrom int
	replaceTo   int
	candidates  []string
	appendSpace bool
	index       int
}

func (c *tabCompletion) reset() {
	*c = tabCompletion{}
}

func (c *tabCompletion) complete(line string, completer completionFunc, reverse bool) (newLine string, candidates []string, changed bool) {
	if completer == nil {
		return line, nil, false
	}

	if c.active && len(c.candidates) > 0 {
		if reverse {
			if c.index <= 0 {
				c.index = len(c.candidates) - 1
			} else {
				c.index--
			}
		} else {
			c.index = (c.index + 1) % len(c.candidates)
		}
		candidate := c.candidates[c.index]
		addSpace := c.appendSpace && !strings.HasSuffix(candidate, "/")
		newLine = replaceCompletionRange(c.baseLine, c.replaceFrom, c.replaceTo, candidate, addSpace)
		return newLine, nil, newLine != line
	}

	result := completer(line)
	if len(result.Candidates) == 0 {
		c.reset()
		return line, nil, false
	}

	newLine = line
	if result.Line != "" {
		newLine = result.Line
	}
	if len(result.Candidates) == 1 {
		if result.Line == "" {
			candidate := result.Candidates[0]
			newLine = replaceCompletionRange(line, result.ReplaceStart, result.ReplaceEnd, candidate, result.AppendSpace && !strings.HasSuffix(candidate, "/"))
		}
		c.reset()
		return newLine, nil, newLine != line
	}

	replaceFrom := result.ReplaceStart
	replaceTo := result.ReplaceEnd
	if replaceFrom < 0 || replaceTo < replaceFrom || replaceTo > len(line) {
		replaceFrom, replaceTo = lastCompletionTokenRange(line)
	}
	if result.Line != "" {
		suffixLen := len(line) - replaceTo
		replaceTo = len(newLine) - suffixLen
	}
	c.active = true
	c.baseLine = newLine
	c.replaceFrom = replaceFrom
	c.replaceTo = replaceTo
	c.candidates = append([]string(nil), result.Candidates...)
	c.appendSpace = result.AppendSpace
	c.index = -1

	if reverse {
		c.index = len(c.candidates) - 1
		candidate := c.candidates[c.index]
		newLine = replaceCompletionRange(c.baseLine, c.replaceFrom, c.replaceTo, candidate, c.appendSpace && !strings.HasSuffix(candidate, "/"))
	}
	return newLine, result.Candidates, newLine != line
}

func lastCompletionTokenRange(line string) (int, int) {
	ctx := newCompletionContext(line)
	return ctx.current.Start, ctx.current.End
}

type lineReader struct {
	reader     *bufio.Reader
	output     io.Writer
	echo       bool
	skipLF     bool
	prompt     string
	completer  completionFunc
	completion tabCompletion
	history    []string
	histIndex  int
}

func newLineReader(reader *bufio.Reader, output io.Writer, echo bool) *lineReader {
	return &lineReader{reader: reader, output: output, echo: echo, histIndex: -1}
}

func (r *lineReader) SetCompleter(completer completionFunc) {
	r.completer = completer
	r.completion.reset()
}

func (r *lineReader) ReadLine() (string, error) {
	return r.ReadLinePrompt("")
}

func (r *lineReader) ReadLinePrompt(prompt string) (string, error) {
	r.prompt = prompt
	r.completion.reset()
	if prompt != "" {
		_, _ = io.WriteString(r.output, prompt)
	}
	line := make([]byte, 0, 128)
	escapeState := 0
	escapeBuf := make([]byte, 0, 8)
	r.histIndex = len(r.history)

	for {
		b, err := r.reader.ReadByte()
		if err != nil {
			return string(line), err
		}

		// Some clients send CRLF while PTY clients generally send CR only.
		// Ignore the LF belonging to the previous CR without blocking for it.
		if r.skipLF {
			r.skipLF = false
			if b == '\n' {
				continue
			}
		}

		// ANSI escape sequences are used for history and reverse completion.
		if escapeState != 0 {
			escapeBuf = append(escapeBuf, b)
			switch escapeState {
			case 1:
				if b == '[' || b == 'O' {
					escapeState = 2
				} else {
					escapeState = 0
					escapeBuf = escapeBuf[:0]
					r.completion.reset()
				}
			case 2:
				if b >= 0x40 && b <= 0x7e {
					line = r.handleEscape(line, escapeBuf)
					escapeState = 0
					escapeBuf = escapeBuf[:0]
				}
			}
			continue
		}

		switch b {
		case '\r':
			r.completion.reset()
			r.skipLF = true
			r.writeEcho("\r\n")
			text := string(line)
			r.remember(text)
			return text, nil
		case '\n':
			r.completion.reset()
			r.writeEcho("\r\n")
			text := string(line)
			r.remember(text)
			return text, nil
		case 0x03: // Ctrl-C
			r.completion.reset()
			r.writeEcho("^C\r\n")
			return "", errLineInterrupted
		case 0x04: // Ctrl-D
			r.completion.reset()
			if len(line) == 0 {
				r.writeEcho("\r\n")
				return "", io.EOF
			}
		case 0x08, 0x7f: // Backspace / DEL
			r.completion.reset()
			if removeLastRune(&line) {
				r.writeEcho("\b \b")
			}
		case 0x15: // Ctrl-U
			r.completion.reset()
			for removeLastRune(&line) {
				r.writeEcho("\b \b")
			}
		case 0x1b: // ESC, beginning of an ANSI sequence
			escapeState = 1
			escapeBuf = escapeBuf[:0]
		case '\t':
			line = r.complete(line, false)
		default:
			r.completion.reset()
			if b >= 0x20 {
				line = append(line, b)
				if r.echo {
					_, _ = r.output.Write([]byte{b})
				}
			}
		}
	}
}

func (r *lineReader) complete(line []byte, reverse bool) []byte {
	newLine, candidates, changed := r.completion.complete(string(line), r.completer, reverse)
	line = []byte(newLine)
	if changed {
		r.redraw(line)
	}
	if len(candidates) > 1 {
		r.writeEcho("\r\n")
		r.writeEcho(formatCompletionCandidates(candidates))
		r.redraw(line)
	}
	return line
}

func (r *lineReader) handleEscape(line []byte, seq []byte) []byte {
	if len(seq) == 0 {
		return line
	}
	switch seq[len(seq)-1] {
	case 'A': // Up
		r.completion.reset()
		if len(r.history) == 0 {
			return line
		}
		if r.histIndex > 0 {
			r.histIndex--
		}
		line = []byte(r.history[r.histIndex])
		r.redraw(line)
	case 'B': // Down
		r.completion.reset()
		if len(r.history) == 0 {
			return line
		}
		if r.histIndex < len(r.history)-1 {
			r.histIndex++
			line = []byte(r.history[r.histIndex])
		} else {
			r.histIndex = len(r.history)
			line = line[:0]
		}
		r.redraw(line)
	case 'Z': // Shift-Tab: cycle completion backwards.
		line = r.complete(line, true)
	default:
		r.completion.reset()
	}
	return line
}

func (r *lineReader) redraw(line []byte) {
	if !r.echo {
		return
	}
	_, _ = io.WriteString(r.output, "\r\x1b[2K")
	_, _ = io.WriteString(r.output, r.prompt)
	_, _ = r.output.Write(line)
}

func (r *lineReader) remember(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	if len(r.history) > 0 && r.history[len(r.history)-1] == line {
		return
	}
	r.history = append(r.history, line)
	if len(r.history) > 100 {
		copy(r.history, r.history[len(r.history)-100:])
		r.history = r.history[:100]
	}
}

func formatCompletionCandidates(candidates []string) string {
	if len(candidates) == 0 {
		return ""
	}
	maxWidth := 0
	for _, candidate := range candidates {
		if len(candidate) > maxWidth {
			maxWidth = len(candidate)
		}
	}
	columnWidth := maxWidth + 2
	columns := 1
	if columnWidth > 0 {
		columns = 80 / columnWidth
		if columns < 1 {
			columns = 1
		}
		if columns > 4 {
			columns = 4
		}
	}

	var out strings.Builder
	for i, candidate := range candidates {
		out.WriteString(candidate)
		if (i+1)%columns == 0 || i == len(candidates)-1 {
			out.WriteString("\r\n")
			continue
		}
		for padding := len(candidate); padding < columnWidth; padding++ {
			out.WriteByte(' ')
		}
	}
	return out.String()
}

func (r *lineReader) writeEcho(text string) {
	if r.echo {
		_, _ = io.WriteString(r.output, text)
	}
}

func removeLastRune(line *[]byte) bool {
	if len(*line) == 0 {
		return false
	}
	_, size := utf8.DecodeLastRune(*line)
	if size <= 0 {
		size = 1
	}
	*line = (*line)[:len(*line)-size]
	return true
}
