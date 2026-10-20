package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func TestUBootExportUsesVersionedTagAndCurrentBranch(t *testing.T) {
	root := t.TempDir()
	upstream := filepath.Join(root, "upstream")
	initSeriesRepo(t, upstream)
	runGitTest(t, upstream, "branch", "-M", "openwrt")
	runGitTest(t, upstream, "tag", "v2026.07-openwrt")
	runGitTest(t, upstream, "switch", "-qc", "main")
	writeSeriesFile(t, filepath.Join(upstream, "value"), []byte("main project\n"))
	runGitTest(t, upstream, "add", "-A")
	runGitTest(t, upstream, "commit", "-qm", "main project")
	repo := filepath.Join(root, "u-boot")
	runGitTest(t, root, "clone", "-q", "-b", "main", upstream, repo)
	// A normal clone has only main locally; openwrt is a tracking ref.
	if got := runGitTest(t, repo, "branch", "--format=%(refname:short)"); got != "main" {
		t.Fatalf("branches=%s", got)
	}
	beforeRefs := runGitTest(t, repo, "show-ref")
	beforeHead := runGitTest(t, repo, "rev-parse", "HEAD")
	m := testManager(config.MigrationConfig{RootDir: root})
	if err := m.ExportUBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	patches, err := sortedPatches(m.UBootPatchPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) != 1 || filepath.Base(patches[0]) != "1000-0001-airoha_all-main-project.patch" {
		t.Fatalf("patches=%v", patches)
	}
	if got := runGitTest(t, repo, "show-ref"); got != beforeRefs {
		t.Fatalf("export changed refs: %s", got)
	}
	if got := runGitTest(t, repo, "rev-parse", "HEAD"); got != beforeHead {
		t.Fatal("export moved HEAD")
	}
	if got := runGitTest(t, repo, "status", "--porcelain"); got != "" {
		t.Fatalf("export changed worktree: %s", got)
	}
	// Explicit branch names also work with tracking refs only.
	m.Cfg.UBootBranch = "main"
	if err := m.ExportUBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.Cfg.UBootBranch = "missing"
	if err := m.ExportUBoot(context.Background()); err == nil || !strings.Contains(err.Error(), repo) {
		t.Fatalf("missing ref error=%v", err)
	}
	if _, err := os.Stat(patches[0]); err != nil {
		t.Fatalf("failed export lost old patch: %v", err)
	}
	runGitTest(t, repo, "checkout", "-q", "--detach")
	m.Cfg.UBootBranch = ""
	if err := m.ExportUBoot(context.Background()); err == nil || !strings.Contains(err.Error(), "--branch") {
		t.Fatalf("detached error=%v", err)
	}
	// Detached checkouts may export an explicitly selected remote branch.
	runGitTest(t, repo, "branch", "-D", "main")
	m.Cfg.UBootBranch = "main"
	if err := m.ExportUBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUBootProjectBranchPrefersLocalRef(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "u-boot")
	initSeriesRepo(t, repo)
	runGitTest(t, repo, "branch", "-M", "openwrt")
	runGitTest(t, repo, "update-ref", "refs/remotes/origin/openwrt", "HEAD")
	m := testManager(config.MigrationConfig{RootDir: root})
	got, err := m.resolveUBootExportRef(context.Background(), repo, "openwrt")
	if err != nil || got != "refs/heads/openwrt" {
		t.Fatalf("ref=%s error=%v", got, err)
	}
}
