package migrate

import (
	"context"
	"fmt"
	"io"
	"strings"
)

const baseTagPattern = "v[0-9]*-openwrt"

// Keep the upstream tag name and append a fixed suffix, e.g.
// v6.18.55-openwrt or v2026.07-openwrt.
func openWrtBaseRef(version string) string {
	return "refs/tags/v" + strings.TrimPrefix(version, "v") + "-openwrt"
}

// The nearest first-parent marker identifies the source version, including
// when U-Boot was imported with --tag or the main kernel differs from OpenWrt.
func (m *Manager) versionedBase(ctx context.Context, repo, series string) (string, error) {
	runner := *m.Runner
	runner.Stderr = io.Discard
	tag, err := runner.GitOutput(ctx, repo, "describe", "--tags", "--first-parent", "--match", baseTagPattern, "--abbrev=0", series)
	if err != nil {
		return "", fmt.Errorf("cannot find a <version>-openwrt base tag on %s in %s; tag the last commit before the project patches: %w", series, repo, err)
	}
	return "refs/tags/" + tag, nil
}

// Synchronize only versioned OpenWrt markers, leaving upstream tags intact.
func (m *Manager) syncKernelBaseTag(ctx context.Context, repo string) error {
	pattern := "refs/tags/" + baseTagPattern
	advertised, err := m.Runner.GitOutput(ctx, repo, "ls-remote", "--tags", "origin", pattern)
	if err != nil {
		return err
	}
	if advertised == "" {
		return nil
	}
	args := []string{"fetch", "--no-tags", "origin"}
	for _, line := range strings.Split(advertised, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasPrefix(fields[1], "refs/tags/v") || !strings.HasSuffix(fields[1], "-openwrt") {
			continue
		}
		ref := fields[1]
		args = append(args, "+"+ref+":"+ref)
	}
	if len(args) == 3 {
		return nil
	}
	return m.Runner.Git(ctx, repo, args...)
}
