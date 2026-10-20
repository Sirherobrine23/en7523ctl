package migrate

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Git format-patch skips merge commits. Git's mboxrd log format also emits
// their first-parent diffs, so replaying this series reproduces the tip tree.
func (m *Manager) stageSeries(ctx context.Context, repo, base, branch, tmp string) ([]string, error) {
	if err := m.validateSeries(ctx, repo, base, branch); err != nil {
		return nil, err
	}
	mailbox := filepath.Join(tmp, "series.am")
	if err := m.Runner.GitToFile(ctx, repo, mailbox, "log", "--reverse", "--first-parent", "--format=mboxrd", "--no-notes", "--no-show-signature", "--no-decorate", "--stat", "--patch", "--diff-merges=first-parent", "--no-renames", "--binary", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/", base+".."+branch); err != nil {
		return nil, err
	}
	info, err := os.Stat(mailbox)
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return nil, nil
	}
	split := filepath.Join(tmp, "split")
	if err := os.MkdirAll(split, 0o755); err != nil {
		return nil, err
	}
	splitRunner := *m.Runner
	splitRunner.Stdout = io.Discard
	if err := splitRunner.Git(ctx, repo, "mailsplit", "--mboxrd", "-o"+split, mailbox); err != nil {
		return nil, err
	}
	subjects, err := m.Runner.GitOutput(ctx, repo, "log", "--reverse", "--first-parent", "--format=%f", base+".."+branch)
	if err != nil {
		return nil, err
	}
	names := strings.Split(subjects, "\n")
	entries, err := os.ReadDir(split)
	if err != nil {
		return nil, err
	}
	if len(names) != len(entries) {
		return nil, fmt.Errorf("patch mailbox has %d messages for %d commits", len(entries), len(names))
	}
	var patches []string
	for i, entry := range entries {
		old := filepath.Join(split, entry.Name())
		data, err := os.ReadFile(old)
		if err != nil {
			return nil, err
		}
		// As with format-patch, commits with no tree changes produce no patch.
		if !strings.Contains(string(data), "\ndiff --git ") {
			continue
		}
		name := names[i]
		if name == "" {
			name = "patch"
		}
		if len(name) > 100 {
			name = name[:100]
		}
		path := filepath.Join(tmp, fmt.Sprintf("%04d-%s.patch", len(patches)+1, name))
		if err := os.Rename(old, path); err != nil {
			return nil, err
		}
		patches = append(patches, path)
	}
	return patches, nil
}
