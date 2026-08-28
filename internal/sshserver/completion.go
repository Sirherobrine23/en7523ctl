package sshserver

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

var shellCommands = []string{
	"help",
	"status",
	"list",
	"tail",
	"log",
	"global-log",
	"all-log",
	"unified-global-log",
	"tftp",
	"attach",
	"console",
	"xmodem-send",
	"xmodem-receive",
	"ymodem-send",
	"ymodem-receive",
	"exit",
	"quit",
}

var consoleCommands = []string{
	"help",
	"resume",
	"close",
	"xmodem-send",
	"ymodem-send",
}

var tftpCommands = []string{"status", "ls", "find", "help"}

var followOptions = []string{"-f", "--follow"}
var consoleOptions = []string{"-t", "--takeover"}

type commandToken struct {
	Value string
	Start int
	End   int
}

type completionContext struct {
	line    string
	tokens  []commandToken
	index   int
	current commandToken
}

func newCompletionContext(line string) completionContext {
	tokens, _ := scanCommandLine(line, false)
	ctx := completionContext{line: line, tokens: tokens}
	if len(line) == 0 || isCommandSpace(line[len(line)-1]) {
		ctx.index = len(tokens)
		ctx.current = commandToken{Start: len(line), End: len(line)}
		return ctx
	}
	if len(tokens) == 0 {
		ctx.current = commandToken{Start: len(line), End: len(line)}
		return ctx
	}
	ctx.index = len(tokens) - 1
	ctx.current = tokens[len(tokens)-1]
	return ctx
}

func splitCommandLine(line string) ([]string, error) {
	tokens, err := scanCommandLine(line, true)
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, len(tokens))
	for _, token := range tokens {
		args = append(args, token.Value)
	}
	return args, nil
}

func scanCommandLine(line string, strict bool) ([]commandToken, error) {
	var tokens []commandToken
	for i := 0; i < len(line); {
		for i < len(line) && isCommandSpace(line[i]) {
			i++
		}
		if i >= len(line) {
			break
		}

		start := i
		var value strings.Builder
		var quote byte
		escaped := false
		for i < len(line) {
			b := line[i]
			if escaped {
				value.WriteByte(b)
				escaped = false
				i++
				continue
			}
			if quote != 0 {
				switch b {
				case quote:
					quote = 0
					i++
				case '\\':
					if quote == '"' {
						escaped = true
						i++
					} else {
						value.WriteByte(b)
						i++
					}
				default:
					value.WriteByte(b)
					i++
				}
				continue
			}

			switch {
			case isCommandSpace(b):
				goto tokenDone
			case b == '\\':
				escaped = true
				i++
			case b == '\'' || b == '"':
				quote = b
				i++
			default:
				value.WriteByte(b)
				i++
			}
		}

	tokenDone:
		if escaped {
			if strict {
				return nil, errors.New("unfinished escape sequence")
			}
			value.WriteByte('\\')
		}
		if quote != 0 && strict {
			return nil, errors.New("unterminated quoted string")
		}
		tokens = append(tokens, commandToken{Value: value.String(), Start: start, End: i})
	}
	return tokens, nil
}

func isCommandSpace(b byte) bool {
	return unicode.IsSpace(rune(b))
}

func (s *Server) completeShellLine(line string) completionResult {
	ctx := newCompletionContext(line)
	if ctx.index == 0 {
		return completeContextToken(ctx, shellCommands, true)
	}
	if len(ctx.tokens) == 0 {
		return completionResult{}
	}

	cmd := strings.ToLower(ctx.tokens[0].Value)
	switch cmd {
	case "help", "?":
		return completeContextToken(ctx, shellCommands, false)
	case "tail", "log", "global-log", "all-log", "attach", "console", "monitor",
		"xmodem-send", "xmodem-receive", "ymodem-send", "ymodem-receive":
		if ctx.index == 1 {
			return completeContextToken(ctx, s.hub.Names(), true)
		}
	}

	switch cmd {
	case "tftp":
		if ctx.index == 1 {
			return completeContextToken(ctx, tftpCommands, true)
		}
		if ctx.index == 2 && len(ctx.tokens) >= 2 {
			switch strings.ToLower(ctx.tokens[1].Value) {
			case "ls", "list", "files":
				return completePathToken(ctx, pathDirectoriesOnly)
			}
		}
	case "log", "global-log", "all-log":
		if ctx.index >= 2 && (ctx.current.Value == "" || strings.HasPrefix(ctx.current.Value, "-")) {
			return completeContextToken(ctx, followOptions, true)
		}
	case "unified-global-log", "daemon-global-log":
		if ctx.index >= 1 && (ctx.current.Value == "" || strings.HasPrefix(ctx.current.Value, "-")) {
			return completeContextToken(ctx, followOptions, true)
		}
	case "console", "monitor":
		if ctx.index == 2 {
			return completeContextToken(ctx, consoleOptions, true)
		}
	case "xmodem-send":
		if ctx.index == 2 {
			return completePathToken(ctx, pathRegularFiles)
		}
		if ctx.index == 3 {
			return completeContextToken(ctx, []string{"1k"}, true)
		}
	case "xmodem-receive":
		if ctx.index == 2 {
			return completePathToken(ctx, pathFilesAndDirectories)
		}
	case "ymodem-send":
		if ctx.index == 2 {
			return completePathToken(ctx, pathRegularFiles)
		}
		if ctx.index == 3 && len(ctx.tokens) >= 3 {
			return completeContextToken(ctx, []string{filepath.Base(ctx.tokens[2].Value)}, true)
		}
	case "ymodem-receive":
		if ctx.index == 2 {
			return completePathToken(ctx, pathDirectoriesOnly)
		}
	}
	return completionResult{}
}

func completeConsoleLine(line string) completionResult {
	ctx := newCompletionContext(line)
	if ctx.index == 0 {
		return completeContextToken(ctx, consoleCommands, true)
	}
	if len(ctx.tokens) == 0 {
		return completionResult{}
	}

	switch strings.ToLower(ctx.tokens[0].Value) {
	case "xmodem-send", "xsend", "x":
		if ctx.index == 1 {
			return completePathToken(ctx, pathRegularFiles)
		}
		if ctx.index == 2 {
			return completeContextToken(ctx, []string{"1k"}, true)
		}
	case "ymodem-send", "ysend", "y":
		if ctx.index == 1 {
			return completePathToken(ctx, pathRegularFiles)
		}
		if ctx.index == 2 && len(ctx.tokens) >= 2 {
			return completeContextToken(ctx, []string{filepath.Base(ctx.tokens[1].Value)}, true)
		}
	}
	return completionResult{}
}

func completeContextToken(ctx completionContext, candidates []string, addSpace bool) completionResult {
	matches := matchingCandidates(ctx.current.Value, candidates)
	if len(matches) == 0 {
		return completionResult{}
	}

	insertions := make([]string, len(matches))
	for i, match := range matches {
		insertions[i] = escapeCompletionValue(match)
	}

	result := completionResult{
		Candidates:   insertions,
		ReplaceStart: ctx.current.Start,
		ReplaceEnd:   ctx.current.End,
		AppendSpace:  addSpace,
	}
	completed := longestCommonPrefix(matches)
	if len(matches) == 1 {
		completed = matches[0]
	}
	if completed != "" && completed != ctx.current.Value {
		result.Line = replaceCompletionRange(ctx.line, ctx.current.Start, ctx.current.End, escapeCompletionValue(completed), addSpace && len(matches) == 1 && !strings.HasSuffix(completed, "/"))
	} else if len(matches) == 1 && addSpace && !strings.HasSuffix(ctx.line, " ") && !strings.HasSuffix(matches[0], "/") {
		result.Line = replaceCompletionRange(ctx.line, ctx.current.Start, ctx.current.End, insertions[0], true)
	}
	return result
}

type pathCompletionMode int

const (
	pathFilesAndDirectories pathCompletionMode = iota
	pathRegularFiles
	pathDirectoriesOnly
)

func completePathToken(ctx completionContext, mode pathCompletionMode) completionResult {
	return completeContextToken(ctx, pathCandidates(ctx.current.Value, mode), true)
}

func pathCandidates(prefix string, mode pathCompletionMode) []string {
	switch prefix {
	case ".":
		return []string{"./"}
	case "..":
		return []string{"../"}
	}
	if prefix == "~" {
		if _, err := os.UserHomeDir(); err != nil {
			return nil
		}
		return []string{"~/"}
	}
	if strings.HasPrefix(prefix, "~") && !strings.HasPrefix(prefix, "~/") {
		return nil
	}

	displayDir, base := filepath.Split(prefix)
	lookupDir := displayDir
	if lookupDir == "" {
		lookupDir = "."
	} else if strings.HasPrefix(lookupDir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		lookupDir = filepath.Join(home, strings.TrimPrefix(lookupDir, "~/"))
	}

	entries, err := os.ReadDir(lookupDir)
	if err != nil {
		return nil
	}
	showHidden := strings.HasPrefix(base, ".")
	matches := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !safeCompletionFilename(name) {
			continue
		}
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if !strings.HasPrefix(name, base) {
			continue
		}

		fullPath := filepath.Join(lookupDir, name)
		info, err := os.Stat(fullPath)
		if err != nil {
			continue
		}
		isDir := info.IsDir()
		if mode == pathDirectoriesOnly && !isDir {
			continue
		}
		if mode == pathRegularFiles && !isDir && !info.Mode().IsRegular() {
			continue
		}

		candidate := displayDir + name
		if isDir {
			candidate += string(filepath.Separator)
		}
		matches = append(matches, candidate)
	}
	sort.Slice(matches, func(i, j int) bool {
		iDir := strings.HasSuffix(matches[i], string(filepath.Separator))
		jDir := strings.HasSuffix(matches[j], string(filepath.Separator))
		if iDir != jDir {
			return iDir
		}
		return matches[i] < matches[j]
	})
	return matches
}

func safeCompletionFilename(name string) bool {
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func matchingCandidates(prefix string, candidates []string) []string {
	out := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if !strings.HasPrefix(candidate, prefix) {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		out = append(out, candidate)
	}
	sort.Strings(out)
	return out
}

func longestCommonPrefix(values []string) string {
	if len(values) == 0 {
		return ""
	}
	prefix := values[0]
	for _, value := range values[1:] {
		for !strings.HasPrefix(value, prefix) {
			if prefix == "" {
				return ""
			}
			prefix = prefix[:len(prefix)-1]
		}
	}
	return prefix
}

func escapeCompletionValue(value string) string {
	var out strings.Builder
	for _, r := range value {
		if unicode.IsSpace(r) || r == '\\' || r == '\'' || r == '"' {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}

func replaceCompletionRange(line string, start, end int, value string, addSpace bool) string {
	if start < 0 || end < start || end > len(line) {
		return line
	}
	out := line[:start] + value + line[end:]
	if addSpace && !strings.HasSuffix(out, " ") {
		out += " "
	}
	return out
}
