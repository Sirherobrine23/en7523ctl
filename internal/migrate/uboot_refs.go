package migrate

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// Resolve the project branch read-only; exporting must not change the checkout.
func (m *Manager) resolveUBootExportRef(ctx context.Context, repo, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("U-Boot export ref is empty in %s", repo)
	}
	candidates := []string{name}
	if !strings.HasPrefix(name, "refs/") {
		candidates = []string{"refs/heads/" + name, "refs/remotes/origin/" + name, name}
	}
	runner := *m.Runner
	runner.Stderr = io.Discard
	for _, candidate := range candidates {
		if _, err := runner.GitOutput(ctx, repo, "rev-parse", "--verify", "--quiet", candidate+"^{commit}"); err == nil {
			return candidate, nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("cannot find U-Boot ref %q in %s (checked local and origin tracking refs); fetch the branch or correct u_boot_branch", name, repo)
}
