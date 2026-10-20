package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func TestVersionedBaseTags(t *testing.T) {
	for _, annotated := range []bool{false, true} {
		t.Run(map[bool]string{false: "lightweight", true: "annotated"}[annotated], func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, "u-boot")
			initSeriesRepo(t, repo)
			runGitTest(t, repo, "branch", "-M", "main")
			runGitTest(t, repo, "tag", "v2026.01-openwrt")
			writeSeriesFile(t, filepath.Join(repo, "value"), []byte("new baseline\n"))
			runGitTest(t, repo, "add", "-A")
			runGitTest(t, repo, "commit", "-qm", "new baseline")
			if annotated {
				runGitTest(t, repo, "-c", "tag.gpgSign=false", "tag", "-a", "v2026.07-openwrt", "-m", "baseline")
			} else {
				runGitTest(t, repo, "tag", "v2026.07-openwrt")
			}
			writeSeriesFile(t, filepath.Join(repo, "value"), []byte("project\n"))
			runGitTest(t, repo, "add", "-A")
			runGitTest(t, repo, "commit", "-qm", "project")
			// An obsolete branch cannot shadow the nearest versioned tag.
			runGitTest(t, repo, "branch", "v2026.07-openwrt")
			m := testManager(config.MigrationConfig{RootDir: root})
			base, err := m.versionedBase(context.Background(), repo, "refs/heads/main")
			if err != nil || base != openWrtBaseRef("v2026.07") {
				t.Fatalf("base=%s error=%v", base, err)
			}
			if err := m.ExportUBoot(context.Background()); err != nil {
				t.Fatal(err)
			}
			patches, err := sortedPatches(m.UBootPatchPath())
			if err != nil || len(patches) != 1 {
				t.Fatalf("patches=%v error=%v", patches, err)
			}
		})
	}
}

func TestUBootImportUsesUpstreamVersionForMarker(t *testing.T) {
	root := t.TempDir()
	upstream := filepath.Join(root, "upstream")
	initSeriesRepo(t, upstream)
	runGitTest(t, upstream, "tag", "v2026.01")
	writeSeriesFile(t, filepath.Join(upstream, "value"), []byte("base\n"))
	runGitTest(t, upstream, "add", "-A")
	runGitTest(t, upstream, "commit", "-qm", "OpenWrt base")
	baseTree := runGitTest(t, upstream, "rev-parse", "HEAD^{tree}")
	dir := filepath.Join(root, "openwrt/package/boot/uboot-airoha/patches")
	writeSeriesFile(t, filepath.Join(root, "openwrt/package/boot/uboot-airoha/Makefile"), []byte("PKG_VERSION:=2026.07\n"))
	writeSeriesFile(t, filepath.Join(dir, "100-base.patch"), []byte(runGitTest(t, upstream, "format-patch", "-1", "--stdout")+"\n"))
	writeSeriesFile(t, filepath.Join(upstream, "value"), []byte("project\n"))
	runGitTest(t, upstream, "add", "-A")
	runGitTest(t, upstream, "commit", "-qm", "project")
	writeSeriesFile(t, filepath.Join(dir, "1000-project.patch"), []byte(runGitTest(t, upstream, "format-patch", "-1", "--stdout")+"\n"))
	m := testManager(config.MigrationConfig{RootDir: root, UBootRepositoryUpstream: "file://" + upstream})
	// --tag selects an upstream version independently of PKG_VERSION.
	if err := m.RunUBoot(context.Background(), "v2026.01"); err != nil {
		t.Fatal(err)
	}
	if got := runGitTest(t, m.UBootPath(), "branch", "--format=%(refname:short)"); got != PatchBranch {
		t.Fatalf("extra branches: %s", got)
	}
	if got := runGitTest(t, m.UBootPath(), "rev-parse", "refs/tags/v2026.01-openwrt^{tree}"); got != baseTree {
		t.Fatalf("base tag tree=%s want=%s", got, baseTree)
	}
	if err := m.ExportUBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, m.UBootPath(), "tag", "-d", "v2026.01-openwrt")
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ExportUBoot(context.Background()); err == nil || !strings.Contains(err.Error(), "<version>-openwrt") {
		t.Fatalf("missing tag error=%v", err)
	}
	after, _ := os.ReadDir(dir)
	if len(before) != len(after) {
		t.Fatal("failed export changed patch directory")
	}
}

func TestSyncKernelsUpdatesVersionedMarkersOnly(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote")
	initSeriesRepo(t, remote)
	runGitTest(t, remote, "branch", "-M", PatchBranch)
	runGitTest(t, remote, "tag", "v6.18.55-openwrt")
	runGitTest(t, remote, "tag", "unrelated")
	local := filepath.Join(root, "linux")
	runGitTest(t, root, "clone", "-q", remote, local)
	original := runGitTest(t, local, "rev-parse", "refs/tags/unrelated")
	writeSeriesFile(t, filepath.Join(remote, "value"), []byte("new baseline\n"))
	runGitTest(t, remote, "add", "-A")
	runGitTest(t, remote, "commit", "-qm", "new baseline")
	runGitTest(t, remote, "tag", "-f", "v6.18.55-openwrt")
	runGitTest(t, remote, "tag", "-f", "unrelated")
	want := runGitTest(t, remote, "rev-parse", "HEAD")
	m := testManager(config.MigrationConfig{RootDir: root})
	if err := m.SyncKernels(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := runGitTest(t, local, "rev-parse", "refs/tags/v6.18.55-openwrt^{commit}"); got != want {
		t.Fatalf("tag=%s want=%s", got, want)
	}
	if got := runGitTest(t, local, "rev-parse", "refs/tags/unrelated"); got != original {
		t.Fatal("unrelated tag was moved")
	}
}
