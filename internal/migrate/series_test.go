package migrate

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

func initSeriesRepo(t *testing.T, repo string) {
	t.Helper()
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "init", "-q")
	runGitTest(t, repo, "config", "user.name", "Test")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	writeSeriesFile(t, filepath.Join(repo, "value"), []byte("upstream\n"))
	runGitTest(t, repo, "add", "value")
	runGitTest(t, repo, "commit", "-qm", "upstream")
}

func writeSeriesFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func testManager(cfg config.MigrationConfig) *Manager {
	c := config.Config{Migration: cfg}
	c.Normalize()
	m := New(c.Migration)
	m.Runner.Stdout, m.Runner.Stderr = io.Discard, io.Discard
	m.Runner.Env = gitTestConfigEnv()
	return m
}

func TestUBootShallowImportExportRoundTrip(t *testing.T) {
	root := t.TempDir()
	upstream := filepath.Join(root, "upstream")
	initSeriesRepo(t, upstream)
	runGitTest(t, upstream, "tag", "v2026.07")
	patchDir := filepath.Join(root, "openwrt/package/boot/uboot-airoha/patches")
	writeSeriesFile(t, filepath.Join(root, "openwrt/package/boot/uboot-airoha/Makefile"), []byte("PKG_VERSION:=2026.07\n"))
	writeSeriesFile(t, filepath.Join(upstream, "value"), []byte("OpenWrt base\n"))
	runGitTest(t, upstream, "add", "value")
	runGitTest(t, upstream, "commit", "-qm", "OpenWrt base")
	baseTree := runGitTest(t, upstream, "rev-parse", "HEAD^{tree}")
	writeSeriesFile(t, filepath.Join(patchDir, "100-base.patch"), []byte(runGitTest(t, upstream, "format-patch", "-1", "--stdout")+"\n"))
	writeSeriesFile(t, filepath.Join(upstream, "value"), []byte("project\n"))
	binary := []byte{0, 1, 2, 255, 0, 4}
	writeSeriesFile(t, filepath.Join(upstream, "ddr.bin"), binary)
	runGitTest(t, upstream, "add", "-A")
	runGitTest(t, upstream, "commit", "-qm", "project change\n\nSigned-off-by: Original <original@example.com>")
	wantTree := runGitTest(t, upstream, "rev-parse", "HEAD^{tree}")
	writeSeriesFile(t, filepath.Join(patchDir, "1000-project.patch"), []byte(runGitTest(t, upstream, "format-patch", "-1", "--binary", "--stdout")+"\n"))
	cfg := config.MigrationConfig{RootDir: root, UBoot: "imported", UBootRepositoryUpstream: "file://" + upstream, UBootBranch: "airoha_en7580"}
	m := testManager(cfg)
	if err := m.RunUBoot(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	repo := m.UBootPath()
	if got := runGitTest(t, repo, "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("shallow=%s", got)
	}
	if got := runGitTest(t, repo, "rev-parse", "refs/tags/v2026.07-openwrt^{tree}"); got != baseTree {
		t.Fatalf("base tree=%s want=%s", got, baseTree)
	}
	if got := runGitTest(t, repo, "rev-parse", "HEAD^{tree}"); got != wantTree {
		t.Fatalf("tree=%s want=%s", got, wantTree)
	}
	if err := m.ExportUBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(patchDir, "1000-project.patch")); !os.IsNotExist(err) {
		t.Fatalf("old export remains: %v", err)
	}
	patch := filepath.Join(patchDir, "1000-0001-airoha_all-project-change.patch")
	data, err := os.ReadFile(patch)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("GIT binary patch")) || !bytes.Contains(data, []byte("Signed-off-by: Original")) {
		t.Fatalf("lost binary or trailers: %s", data)
	}
	if bytes.Contains(data, []byte("\n-- \n")) {
		t.Fatal("Git version signature remains")
	}
	// The new checkout knows only the upstream tag, not project blob IDs.
	cfg.UBoot = "reimported"
	again := testManager(cfg)
	if err := again.RunUBoot(context.Background(), "2026.07"); err != nil {
		t.Fatal(err)
	}
	if got := runGitTest(t, again.UBootPath(), "rev-parse", "HEAD^{tree}"); got != wantTree {
		t.Fatalf("round-trip tree=%s want=%s", got, wantTree)
	}
	if got := runGitTest(t, again.UBootPath(), "log", "-1", "--format=%an <%ae>%n%B"); !strings.Contains(got, "Test <test@example.com>\nproject change") || !strings.Contains(got, "Signed-off-by: Original") {
		t.Fatalf("metadata=%s", got)
	}
	// Repeated exports use the same names and contents.
	if err := m.ExportUBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(patch)
	if err != nil || !bytes.Equal(data, second) {
		t.Fatalf("unstable export: %v", err)
	}
}

func TestKernelSingleSeriesImportsAndOpenWrtPatchApplication(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "linux")
	initSeriesRepo(t, source)
	runGitTest(t, source, "branch", "-M", "airoha_en7523")
	runGitTest(t, source, "tag", "v6.18.55-openwrt")
	runGitTest(t, source, "switch", "-qc", PatchBranch)
	// Include create, edit, delete and rename; export disables rename detection
	// so OpenWrt's ordinary patch command can consume all of them.
	writeSeriesFile(t, filepath.Join(source, "created"), []byte("created\n"))
	runGitTest(t, source, "add", "created")
	runGitTest(t, source, "commit", "-qm", "create")
	runGitTest(t, source, "mv", "value", "renamed")
	writeSeriesFile(t, filepath.Join(source, "renamed"), []byte("changed\n"))
	runGitTest(t, source, "rm", "created")
	runGitTest(t, source, "add", "-A")
	runGitTest(t, source, "commit", "-qm", "rename and delete")
	wantTree := runGitTest(t, source, "rev-parse", "HEAD^{tree}")
	// Legacy branches exist but must never be replayed or exported.
	runGitTest(t, source, "branch", "airoha_en7523_obsolete", "airoha_en7523")
	out := filepath.Join(root, "openwrt/target/linux/airoha/patches-6.18")
	writeSeriesFile(t, filepath.Join(out, "929-baseline.patch"), []byte("baseline preserved\n"))
	writeSeriesFile(t, filepath.Join(out, "930-01-airoha_an7523_old-stale.patch"), []byte("obsolete\n"))
	m := testManager(config.MigrationConfig{RootDir: root})
	if err := m.Export(context.Background(), source, out); err != nil {
		t.Fatal(err)
	}
	patches, err := sortedPatches(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) != 3 {
		t.Fatalf("patches=%v", patches)
	}
	for _, p := range patches[1:] {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("\nindex ")) {
			t.Fatal("text blob index remains")
		}
	}
	writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/airoha/Makefile"), []byte("KERNEL_PATCHVER:=6.18\n"))
	writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/generic/kernel-6.18"), []byte("LINUX_VERSION-6.18 = .55\n"))
	for _, fromOpenWrt := range []bool{false, true} {
		dest := filepath.Join(root, "dest-"+map[bool]string{false: "kernel", true: "openwrt"}[fromOpenWrt])
		runGitTest(t, root, "clone", "-q", source, dest)
		m.Cfg.MainKernel = dest
		m.Cfg.IgnoreGeneric = true
		m.Cfg.PatcherSource = 0
		if fromOpenWrt {
			m.Cfg.PatcherSource = 1
		}
		if err := m.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := runGitTest(t, dest, "rev-parse", "HEAD^{tree}"); got != wantTree {
			t.Fatalf("tree=%s want=%s", got, wantTree)
		}
		if got := runGitTest(t, dest, "branch", "--show-current"); got != PatchBranch {
			t.Fatalf("branch=%s", got)
		}
	}
	if _, err := exec.LookPath("patch"); err != nil {
		t.Skip("patch command unavailable")
	}
	plain := filepath.Join(root, "plain")
	runGitTest(t, root, "clone", "-q", "-b", "airoha_en7523", source, plain)
	for _, p := range patches[1:] {
		cmd := exec.Command("patch", "--batch", "-p1", "-i", p)
		cmd.Dir = plain
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("OpenWrt-style application: %v\n%s", err, data)
		}
	}
	runGitTest(t, plain, "add", "-A")
	if got := runGitTest(t, plain, "write-tree"); got != wantTree {
		t.Fatalf("plain patch tree=%s want=%s", got, wantTree)
	}
}

func TestExportMissingSingleBranchPreservesExistingPatches(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	initSeriesRepo(t, repo)
	runGitTest(t, repo, "branch", "-M", "airoha_en7523")
	runGitTest(t, repo, "branch", "airoha_en7523_old")
	out := filepath.Join(root, "out")
	old := filepath.Join(out, "930-01-airoha_en7523_old-keep.patch")
	writeSeriesFile(t, old, []byte("keep\n"))
	m := testManager(config.MigrationConfig{RootDir: root})
	if err := m.Export(context.Background(), repo, out); err == nil {
		t.Fatal("missing airoha_all accepted")
	}
	data, err := os.ReadFile(old)
	if err != nil || string(data) != "keep\n" {
		t.Fatalf("previous export lost: %v", err)
	}
}

func TestUBootImportRefusesLocalChanges(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "u-boot")
	initSeriesRepo(t, repo)
	runGitTest(t, repo, "tag", "v2026.07")
	writeSeriesFile(t, filepath.Join(repo, "value"), []byte("local work\n"))
	if err := os.MkdirAll(filepath.Join(root, "openwrt/package/boot/uboot-airoha/patches"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := testManager(config.MigrationConfig{RootDir: root})
	if err := m.RunUBoot(context.Background(), "v2026.07"); err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("error=%v", err)
	}
	data, _ := os.ReadFile(filepath.Join(repo, "value"))
	if string(data) != "local work\n" {
		t.Fatal("local changes overwritten")
	}
}

func TestKernelVersionedBoundaryAndFullImport(t *testing.T) {
	for _, sourceKind := range []int{0, 1} {
		t.Run(map[int]string{0: "kernel", 1: "openwrt"}[sourceKind], func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "linux")
			initSeriesRepo(t, source)
			runGitTest(t, source, "branch", "-M", PatchBranch)
			writeSeriesFile(t, filepath.Join(source, "release"), []byte("6.18.55\n"))
			runGitTest(t, source, "add", "release")
			runGitTest(t, source, "commit", "-qm", "Linux 6.18.55")
			runGitTest(t, source, "tag", "v6.18.55")
			upstream := filepath.Join(root, "upstream")
			runGitTest(t, root, "clone", "-q", source, upstream)
			writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/airoha/Makefile"), []byte("KERNEL_PATCHVER:=6.18\n"))
			writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/generic/kernel-6.18"), []byte("LINUX_VERSION-6.18 = .55\n"))
			writeSeriesFile(t, filepath.Join(source, "value"), []byte("baseline\n"))
			runGitTest(t, source, "add", "value")
			runGitTest(t, source, "commit", "-qm", "last OpenWrt base patch")
			base := runGitTest(t, source, "rev-parse", "HEAD")
			runGitTest(t, source, "tag", "v6.18.55-openwrt")
			out := filepath.Join(root, "openwrt/target/linux/airoha/patches-6.18")
			basePatch := runGitTest(t, source, "format-patch", "-1", "--stdout") + "\n"
			var quiltLines []string
			for _, line := range strings.Split(basePatch, "\n") {
				if !strings.HasPrefix(line, "diff --git ") && !strings.HasPrefix(line, "index ") {
					quiltLines = append(quiltLines, line)
				}
			}
			writeSeriesFile(t, filepath.Join(out, "924-base.patch"), []byte(strings.Join(quiltLines, "\n")))
			writeSeriesFile(t, filepath.Join(source, "value"), []byte("project\n"))
			runGitTest(t, source, "add", "value")
			runGitTest(t, source, "commit", "-qm", "project change")
			wantTree := runGitTest(t, source, "rev-parse", "HEAD^{tree}")
			m := testManager(config.MigrationConfig{RootDir: root, KernelRepositoryUpstream: "file://" + upstream, PatcherSource: sourceKind})
			got, err := m.versionedBase(context.Background(), source, kernelPatchRef)
			if err != nil || got != openWrtBaseRef("v6.18.55") {
				t.Fatalf("base=%s want=%s error=%v", got, base, err)
			}
			if err := m.Export(context.Background(), source, out); err != nil {
				t.Fatal(err)
			}
			if err := m.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			repo := m.MainKernelPath()
			if got := runGitTest(t, repo, "rev-parse", "HEAD^{tree}"); got != wantTree {
				t.Fatalf("tree=%s want=%s", got, wantTree)
			}
			if got := runGitTest(t, repo, "branch", "--format=%(refname:short)"); got != PatchBranch {
				t.Fatalf("unexpected branches: %s", got)
			}
			if _, err := m.versionedBase(context.Background(), repo, kernelPatchRef); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, "linux_backport")); !os.IsNotExist(err) {
				t.Fatalf("unexpected backport checkout: %v", err)
			}
			// Fetch a new version not present in the destination and preserve the series.
			writeSeriesFile(t, filepath.Join(upstream, "release"), []byte("6.18.56\n"))
			runGitTest(t, upstream, "add", "release")
			runGitTest(t, upstream, "commit", "-qm", "Linux 6.18.56")
			runGitTest(t, upstream, "tag", "v6.18.56")
			writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/generic/kernel-6.18"), []byte("LINUX_VERSION-6.18 = .56\n"))
			if err := m.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := runGitTest(t, repo, "show", "HEAD:value"); got != "project" {
				t.Fatalf("project series lost during version update: %s", got)
			}
			if got := runGitTest(t, repo, "show", "HEAD:release"); got != "6.18.56" {
				t.Fatalf("wrong upstream version: %s", got)
			}
			if got := runGitTest(t, repo, "rev-list", "--count", "refs/tags/v6.18.56-openwrt"); got != "3" {
				t.Fatalf("base history has %s commits, want root + release + base patch", got)
			}
			if got := runGitTest(t, repo, "for-each-ref", "--format=%(refname)", "refs/en7523ctl/"); got != "" {
				t.Fatalf("temporary refs remain: %s", got)
			}

			// Export uses the versioned tag even if the OpenWrt baseline patch changed.
			writeSeriesFile(t, filepath.Join(out, "924-base.patch"), []byte("changed baseline patch\n"))
			if got, err := m.versionedBase(context.Background(), source, kernelPatchRef); err != nil || got != openWrtBaseRef("v6.18.56") {
				t.Fatalf("base=%s error=%v", got, err)
			}
		})
	}
}

func TestKernelInitialImportInMainCheckout(t *testing.T) {
	root := t.TempDir()
	upstream := filepath.Join(root, "upstream")
	initSeriesRepo(t, upstream)
	writeSeriesFile(t, filepath.Join(upstream, "release"), []byte("6.18.55\n"))
	runGitTest(t, upstream, "add", "release")
	runGitTest(t, upstream, "commit", "-qm", "Linux 6.18.55")
	runGitTest(t, upstream, "tag", "v6.18.55")
	wantTree := runGitTest(t, upstream, "rev-parse", "HEAD^{tree}")
	writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/airoha/Makefile"), []byte("KERNEL_PATCHVER:=6.18\n"))
	writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/generic/kernel-6.18"), []byte("LINUX_VERSION-6.18 = .55\n"))
	if err := os.MkdirAll(filepath.Join(root, "openwrt/target/linux/airoha/patches-6.18"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := testManager(config.MigrationConfig{RootDir: root, KernelRepositoryUpstream: "file://" + upstream})
	if err := m.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "--from-openwrt") {
		t.Fatalf("missing source error=%v", err)
	}
	m.Cfg.PatcherSource = 1
	if err := m.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := runGitTest(t, m.MainKernelPath(), "rev-parse", "HEAD^{tree}"); got != wantTree {
		t.Fatalf("initial import tree=%s want=%s", got, wantTree)
	}
}

func TestKernelImportPreservesPreviousSeriesOnFailure(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "linux")
	initSeriesRepo(t, repo)
	runGitTest(t, repo, "branch", "-M", PatchBranch)
	runGitTest(t, repo, "tag", "v6.18.55-openwrt")
	writeSeriesFile(t, filepath.Join(repo, "value"), []byte("project\n"))
	runGitTest(t, repo, "add", "value")
	runGitTest(t, repo, "commit", "-qm", "project")
	previous := runGitTest(t, repo, "rev-parse", "HEAD")
	writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/airoha/Makefile"), []byte("KERNEL_PATCHVER:=6.18\n"))
	writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/generic/kernel-6.18"), []byte("LINUX_VERSION-6.18 = .55\n"))
	writeSeriesFile(t, filepath.Join(root, "openwrt/target/linux/airoha/patches-6.18/930-0001-airoha_all-broken.patch"), []byte("broken patch\n"))
	m := testManager(config.MigrationConfig{RootDir: root, PatcherSource: 1, IgnoreGeneric: true})
	writeSeriesFile(t, filepath.Join(repo, "value"), []byte("local work\n"))
	if err := m.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("dirty checkout error=%v", err)
	}
	if got := runGitTest(t, repo, "rev-parse", "HEAD"); got != previous {
		t.Fatal("dirty checkout was reset")
	}
	writeSeriesFile(t, filepath.Join(repo, "value"), []byte("project\n"))
	if err := m.Run(context.Background()); err == nil {
		t.Fatal("broken patch accepted")
	}
	if got := runGitTest(t, repo, "for-each-ref", "--format=%(objectname)", "refs/en7523ctl/previous-*"); got != previous {
		t.Fatalf("previous series lost: %s want=%s", got, previous)
	}
}

func TestUBootMergeDiffIsReplayed(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "u-boot")
	initSeriesRepo(t, repo)
	runGitTest(t, repo, "branch", "-M", "openwrt")
	runGitTest(t, repo, "tag", "v2026.07-openwrt")
	runGitTest(t, repo, "tag", "v2026.07")
	runGitTest(t, repo, "switch", "-qc", PatchBranch)
	writeSeriesFile(t, filepath.Join(repo, "project"), []byte("project\n"))
	runGitTest(t, repo, "add", "-A")
	runGitTest(t, repo, "commit", "-qm", "project")
	runGitTest(t, repo, "switch", "-qc", "side")
	writeSeriesFile(t, filepath.Join(repo, "side"), []byte("side\n"))
	runGitTest(t, repo, "add", "-A")
	runGitTest(t, repo, "commit", "-qm", "side change")
	runGitTest(t, repo, "switch", "-q", PatchBranch)
	writeSeriesFile(t, filepath.Join(repo, "main"), []byte("main\n"))
	runGitTest(t, repo, "add", "-A")
	runGitTest(t, repo, "commit", "-qm", "main change")
	runGitTest(t, repo, "merge", "--no-ff", "-qm", "merge side", "side")
	writeSeriesFile(t, filepath.Join(repo, "value"), []byte("merge resolution\n"))
	runGitTest(t, repo, "add", "-A")
	runGitTest(t, repo, "commit", "--amend", "--no-edit", "-q")
	wantTree := runGitTest(t, repo, "rev-parse", "HEAD^{tree}")
	m := testManager(config.MigrationConfig{RootDir: root, UBootRepositoryUpstream: "file://" + repo})
	if err := m.ExportUBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	patches, err := sortedPatches(m.UBootPatchPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) != 3 {
		t.Fatalf("patches=%v", patches)
	}
	m.Cfg.UBoot = "replayed"
	if err := m.RunUBoot(context.Background(), "v2026.07"); err != nil {
		t.Fatal(err)
	}
	if got := runGitTest(t, m.UBootPath(), "rev-parse", "HEAD^{tree}"); got != wantTree {
		t.Fatalf("merge changes lost: tree=%s want=%s", got, wantTree)
	}
}
