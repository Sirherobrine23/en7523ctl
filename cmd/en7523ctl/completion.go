package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/urfave/cli/v3"
)

const completionWordEnv = "EN7523CTL_COMPLETION_WORD"

// The upstream scripts omit the current positional word. Pass it separately
// so Args still contains only completed arguments, including paths with spaces.
func configureShellCompletionCommand(c *cli.Command) {
	for _, shell := range c.Commands {
		if shell.Name == "pwsh" {
			continue
		}
		action := shell.Action
		shell.Action = func(ctx context.Context, c *cli.Command) error {
			var script bytes.Buffer
			writer := c.Root().Writer
			c.Root().Writer = &script
			defer func() { c.Root().Writer = writer }()
			if err := action(ctx, c); err != nil {
				return err
			}
			output := script.String()
			switch c.Name {
			case "bash":
				// Quote every word before the upstream eval, preserving spaces
				// and preventing paths from being interpreted as shell code.
				output = strings.ReplaceAll(output,
					`printf '%s %s --generate-shell-completion' "${words_before_cursor[*]}" "${current_word}"`,
					`printf '%q ' "${words_before_cursor[@]}" "${current_word}"; printf '%s' '--generate-shell-completion'`)
				output = strings.ReplaceAll(output,
					`printf '%s --generate-shell-completion' "${words_before_cursor[*]}"`,
					`printf '%q ' "${words_before_cursor[@]}"; printf '%s' '--generate-shell-completion'`)
				output = strings.ReplaceAll(output, `opts=$(eval `,
					`opts=$(export `+completionWordEnv+`="${cur}"; eval `)
				// Read each candidate as one line instead of splitting spaces
				// or expanding glob characters in local filenames.
				output = strings.ReplaceAll(output,
					`local matches=( $(compgen -W "${__cli_completion_tokens[*]}" -- "${cur}") )`,
					`local matches=()
    local candidate
    for candidate in "${__cli_completion_tokens[@]}"; do
      if [[ "${candidate}" == "${cur}"* ]]; then
        matches+=("${candidate}")
      fi
    done`)
				output = strings.ReplaceAll(output, `complete -o bashdefault`, `complete -o filenames -o bashdefault`)
			case "zsh":
				output = strings.ReplaceAll(output, `opts=("${(@f)$(`,
					`opts=("${(@f)$(`+completionWordEnv+`="$current" `)
				output = strings.ReplaceAll(output, `_describe 'values' opts`, `local -a directories values
        local candidate
        for candidate in "${opts[@]}"; do
            if [[ "$candidate" == */ ]]; then
                directories+=("$candidate")
            else
                values+=("$candidate")
            fi
        done
        (( ${#directories} )) && _describe 'directories' directories -S ''
        (( ${#values} )) && _describe 'values' values
        return 0`)
			case "fish":
				output = strings.ReplaceAll(output, `set -l lastArg (commandline -ct)`,
					`set -l lastArg (commandline -ct)
    set -lx `+completionWordEnv+` "$lastArg"`)
			}
			_, err := fmt.Fprint(writer, output)
			return err
		}
	}
}

func completeModemCommand(ctx context.Context, c *cli.Command) {
	prefix := os.Getenv(completionWordEnv)
	if strings.HasPrefix(prefix, "-") {
		flags := append(append([]cli.Flag{}, c.Flags...), c.Root().Flags...)
		for _, flag := range flags {
			if visible, ok := flag.(cli.VisibleFlag); ok && !visible.IsVisible() {
				continue
			}
			for _, name := range flag.Names() {
				option := "--" + name
				if len(name) == 1 {
					option = "-" + name
				}
				if strings.HasPrefix(option, prefix) {
					fmt.Fprintln(c.Root().Writer, option)
				}
			}
		}
		return
	}

	switch c.Args().Len() {
	case 0:
		client, err := daemonClient(ctx, c)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		ports, err := client.Ports(ctx)
		if err != nil {
			return
		}
		for _, port := range ports {
			if strings.HasPrefix(port.Name, prefix) {
				fmt.Fprintln(c.Root().Writer, port.Name)
			}
		}
	case 1:
		for _, path := range localPathCandidates(prefix, c.Name == "ymodem-receive") {
			fmt.Fprintln(c.Root().Writer, path)
		}
	}
}

func localPathCandidates(prefix string, directoriesOnly bool) []string {
	if prefix == "." || prefix == ".." || prefix == "~" {
		return []string{prefix + "/"}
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
	var candidates []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, base) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			continue
		}
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".") {
			continue
		}
		info, err := os.Stat(filepath.Join(lookupDir, name))
		if err != nil || (!info.IsDir() && (directoriesOnly || !info.Mode().IsRegular())) {
			continue
		}
		candidate := displayDir + name
		if info.IsDir() {
			candidate += "/"
		}
		candidates = append(candidates, candidate)
	}
	return candidates
}
