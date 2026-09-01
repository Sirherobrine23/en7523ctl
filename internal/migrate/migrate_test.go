package migrate

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"testing"
)

func TestMoveFileAtomicFallsBackOnCrossDeviceRename(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "staging", "0001-test.patch")
	target := filepath.Join(root, "patches", "100-01-test.patch")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte("patch payload\n")
	if err := os.WriteFile(source, want, 0o640); err != nil {
		t.Fatal(err)
	}

	originalRename := renameFile
	renameFile = func(oldPath, newPath string) error {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: syscall.EXDEV}
	}
	t.Cleanup(func() { renameFile = originalRename })

	if err := moveFileAtomic(source, target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("source still exists or stat failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("target content=%q want=%q", got, want)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("target mode=%#o want=%#o", info.Mode().Perm(), os.FileMode(0o640))
	}
}

func TestNextPatchBase(t *testing.T) {
	d := t.TempDir()
	for _, name := range []string{"001-foo.patch", "099-other.patch", "105-01-airoha_en7523_x-a.patch"} {
		if err := os.WriteFile(filepath.Join(d, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base, highest, err := nextPatchBase(d)
	if err != nil {
		t.Fatal(err)
	}
	if highest != 99 || base != 99 {
		t.Fatalf("highest=%d base=%d", highest, base)
	}
}

func TestSplitFormatPatchName(t *testing.T) {
	seq, name, err := splitFormatPatchName("0003-net-fix.patch")
	if err != nil {
		t.Fatal(err)
	}
	if seq != 3 || name != "net-fix.patch" {
		t.Fatalf("seq=%d name=%q", seq, name)
	}
}

func TestReadMakeAssignmentOperators(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Makefile")
	data := []byte("KERNEL_PATCHVER:=6.12\nKERNEL_TESTING_PATCHVER = 6.18 # test\n")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	stable, err := readMakeAssignment(path, "KERNEL_PATCHVER")
	if err != nil {
		t.Fatal(err)
	}
	if stable != "6.12" {
		t.Fatalf("stable=%q", stable)
	}
	testing, err := readMakeAssignment(path, "KERNEL_TESTING_PATCHVER")
	if err != nil {
		t.Fatal(err)
	}
	if testing != "6.18" {
		t.Fatalf("testing=%q", testing)
	}
}

func TestExportPatchSeries(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, "linux")
	out := filepath.Join(root, "patches")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = gitTestEnv()
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	run("init", "-q")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "base"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "base")
	run("commit", "-q", "-m", "base")
	run("branch", "-M", "airoha_en7523")
	run("switch", "-q", "-c", "airoha_en7523_net")
	if err := os.WriteFile(filepath.Join(repo, "net"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "net")
	run("commit", "-q", "-m", "net one")
	if err := os.WriteFile(filepath.Join(repo, "net"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "net")
	run("commit", "-q", "-m", "net two")
	if err := os.WriteFile(filepath.Join(out, "099-generic.patch"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "105-01-airoha_en7523_old-old.patch"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	m := New(config.MigrationConfig{RootDir: root, MainKernel: "linux", BranchPrefix: "airoha_en7523"})
	m.Runner.Stdout = io.Discard
	m.Runner.Stderr = io.Discard
	if err := m.Export(ctx, repo, out); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	want := []string{
		"099-generic.patch",
		"100-01-airoha_en7523_net-net-one.patch",
		"100-02-airoha_en7523_net-net-two.patch",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("names=%v want=%v", names, want)
	}
}

func TestExportPatchSeriesPrefersAllBranch(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, "linux")
	out := filepath.Join(root, "patches")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = gitTestEnv()
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	run("init", "-q")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "base"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "base")
	run("commit", "-q", "-m", "base")
	run("branch", "-M", "airoha_en7523")

	run("switch", "-q", "-c", "airoha_en7523_net")
	if err := os.WriteFile(filepath.Join(repo, "net"), []byte("net\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "net")
	run("commit", "-q", "-m", "net topic")

	run("switch", "-q", "airoha_en7523")
	run("switch", "-q", "-c", "airoha_en7523_all")
	if err := os.WriteFile(filepath.Join(repo, "all"), []byte("all\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "all")
	run("commit", "-q", "-m", "all series")

	m := New(config.MigrationConfig{RootDir: root, MainKernel: "linux", BranchPrefix: "airoha_en7523"})
	m.Runner.Stdout = io.Discard
	m.Runner.Stderr = io.Discard
	if err := m.Export(ctx, repo, out); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	want := []string{
		"001-01-airoha_en7523_all-all-series.patch",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("names=%v want=%v", names, want)
	}
}

func TestPrepareBaseBranchUsesExactTag(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	runGitTest(t, repo, "init", "-q")
	runGitTest(t, repo, "config", "user.name", "Test")
	runGitTest(t, repo, "config", "user.email", "test@example.com")

	if err := os.WriteFile(filepath.Join(repo, "version"), []byte("tagged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "version")
	runGitTest(t, repo, "commit", "-q", "-m", "tagged")
	tagged := runGitTest(t, repo, "rev-parse", "HEAD")
	runGitTest(t, repo, "tag", "v6.12.1")

	if err := os.WriteFile(filepath.Join(repo, "version"), []byte("newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "version")
	runGitTest(t, repo, "commit", "-q", "-m", "newer")

	m := New(config.MigrationConfig{BranchPrefix: "airoha_en7523"})
	m.Runner.Stdout = io.Discard
	m.Runner.Stderr = io.Discard
	if err := m.prepareBaseBranch(ctx, repo, "v6.12.1"); err != nil {
		t.Fatal(err)
	}

	if got := runGitTest(t, repo, "branch", "--show-current"); got != "airoha_en7523" {
		t.Fatalf("branch=%q", got)
	}
	if got := runGitTest(t, repo, "rev-parse", "HEAD"); got != tagged {
		t.Fatalf("HEAD=%s tagged=%s", got, tagged)
	}
}

func TestApplyKernelPatchUsesGitAM(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	patch := filepath.Join(t.TempDir(), "change.patch")
	runGitTest(t, repo, "init", "-q")
	runGitTest(t, repo, "config", "user.name", "Test")
	runGitTest(t, repo, "config", "user.email", "test@example.com")

	path := filepath.Join(repo, "value")
	if err := os.WriteFile(path, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "value")
	runGitTest(t, repo, "commit", "-q", "-m", "base")

	if err := os.WriteFile(path, []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "value")
	runGitTest(t, repo, "commit", "-q", "-m", "change value")

	cmd := exec.Command("git", "format-patch", "-1", "--stdout")
	cmd.Dir = repo
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(patch, data, 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "reset", "--hard", "HEAD^")

	m := New(config.MigrationConfig{})
	m.Runner.Stdout = io.Discard
	m.Runner.Stderr = io.Discard
	m.Runner.Env = gitTestConfigEnv()
	if err := m.ApplyKernelPatch(ctx, repo, patch); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "two\n" {
		t.Fatalf("content=%q", content)
	}
	if got := runGitTest(t, repo, "log", "-1", "--format=%s"); got != "change value" {
		t.Fatalf("subject=%q", got)
	}
}

func TestApplyPatchDirOpensManualShellOnFailure(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	patchDir := t.TempDir()
	runGitTest(t, repo, "init", "-q")
	runGitTest(t, repo, "config", "user.name", "Test")
	runGitTest(t, repo, "config", "user.email", "test@example.com")

	if err := os.WriteFile(filepath.Join(repo, "value"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "value")
	runGitTest(t, repo, "commit", "-q", "-m", "base")

	patch := filepath.Join(patchDir, "001-broken.patch")
	data := []byte("diff --git a/value b/value\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/value\n" +
		"+++ b/value\n" +
		"@@ -1 +1 @@\n" +
		"-not-the-current-value\n" +
		"+two\n")
	if err := os.WriteFile(patch, data, 0o644); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(t.TempDir(), "shell-opened")
	shell := filepath.Join(t.TempDir(), "manual-shell")
	script := `#!/bin/sh
[ "$FILE_PATCH" = "$EXPECTED_PATCH" ] || exit 31
[ "$PATCH_REPO" = "$EXPECTED_REPO" ] || exit 32
printf opened > "$MARKER"
exit 0
`
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	t.Setenv("EXPECTED_PATCH", patch)
	t.Setenv("EXPECTED_REPO", repo)
	t.Setenv("MARKER", marker)

	m := New(config.MigrationConfig{ManualShell: true})
	m.Runner.Stdout = io.Discard
	m.Runner.Stderr = io.Discard
	m.Runner.Env = gitTestConfigEnv()
	if err := m.applyPatchDir(ctx, repo, patchDir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("manual shell was not opened: %v", err)
	}
}

func runGitTest(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = gitTestEnv()
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func gitTestEnv() []string {
	return append(os.Environ(), gitTestConfigEnv()...)
}

func gitTestConfigEnv() []string {
	return []string{
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=commit.gpgsign",
		"GIT_CONFIG_VALUE_0=false",
	}
}
