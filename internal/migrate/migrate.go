package migrate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/gitutil"
)

var (
	patchNameRE = regexp.MustCompile(`^(\d+)(?:-(\d+))?.*\.patch$`)
	branchRE    = regexp.MustCompile(`^airoha_[ae]n7523_`)
	renameFile  = os.Rename
)

type Manager struct {
	Cfg    config.MigrationConfig
	Runner *gitutil.Runner
}

type KernelVersion struct {
	PatchVersion string
	Revision     string
	Full         string
	Testing      bool
}

func New(cfg config.MigrationConfig) *Manager {
	return &Manager{Cfg: cfg, Runner: gitutil.NewRunner()}
}

func (m *Manager) MainKernelPath() string     { return resolve(m.Cfg.RootDir, m.Cfg.MainKernel) }
func (m *Manager) BackportKernelPath() string { return resolve(m.Cfg.RootDir, m.Cfg.BackportKernel) }
func (m *Manager) OpenWrtPath() string        { return resolve(m.Cfg.RootDir, m.Cfg.OpenWrt) }
func (m *Manager) PatcherPath() string        { return resolve(m.Cfg.RootDir, m.Cfg.PatcherDir) }

func resolve(root, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(root, p)
}

func (m *Manager) DetectKernelVersion() (KernelVersion, error) {
	makefile := filepath.Join(m.OpenWrtPath(), "target/linux/airoha/Makefile")
	stable, err := readMakeAssignment(makefile, "KERNEL_PATCHVER")
	if err != nil {
		return KernelVersion{}, err
	}
	stableRev, err := readKernelRevision(m.OpenWrtPath(), stable)
	if err != nil {
		return KernelVersion{}, err
	}
	v := KernelVersion{PatchVersion: stable, Revision: stableRev, Full: stable + stableRev}

	testing, err := readMakeAssignmentOptional(makefile, "KERNEL_TESTING_PATCHVER")
	if err != nil {
		return KernelVersion{}, err
	}
	if testing != "" {
		rev, err := readKernelRevision(m.OpenWrtPath(), testing)
		if err != nil {
			return KernelVersion{}, err
		}
		v = KernelVersion{PatchVersion: testing, Revision: rev, Full: testing + rev, Testing: true}
	}
	return v, nil
}

func readMakeAssignment(path, key string) (string, error) {
	v, err := readMakeAssignmentOptional(path, key)
	if err != nil {
		return "", err
	}
	if v == "" {
		return "", fmt.Errorf("%s not found in %s", key, path)
	}
	return v, nil
}

func readMakeAssignmentOptional(path, key string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			continue
		}
		left := strings.TrimSpace(line[:idx])
		left = strings.TrimRight(left, ":+?")
		if strings.TrimSpace(left) == key {
			value := strings.TrimSpace(line[idx+1:])
			if comment := strings.Index(value, " #"); comment >= 0 {
				value = strings.TrimSpace(value[:comment])
			}
			return value, nil
		}
	}
	return "", s.Err()
}

func readKernelRevision(openwrt, version string) (string, error) {
	path := filepath.Join(openwrt, "target/linux/generic/kernel-"+version)
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	prefix := "LINUX_VERSION-"
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if strings.HasPrefix(line, prefix) {
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				return strings.TrimSpace(parts[1]), nil
			}
		}
	}
	if err := s.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("LINUX_VERSION-* not found in %s", path)
}

func (m *Manager) ApplyKernelPatch(ctx context.Context, repo, patch string) error {
	st, err := os.Stat(patch)
	if err != nil {
		return err
	}
	if st.IsDir() {
		fmt.Printf("Ignoring subdirectory %s\n", patch)
		return nil
	}
	fmt.Printf("Applying %s using git am -3\n", patch)
	if err := m.Runner.Git(ctx, repo, "am", "-3", "--", patch); err == nil {
		return nil
	}
	_ = m.Runner.Git(ctx, repo, "am", "--abort")
	fmt.Printf("git am failed; trying git apply --3way for %s\n", patch)
	if err := m.Runner.Git(ctx, repo, "apply", "-p1", "--3way", "--", patch); err != nil {
		return fmt.Errorf("patch %s failed with git am and git apply: %w", patch, err)
	}
	if err := m.Runner.Git(ctx, repo, "add", "-A"); err != nil {
		return err
	}
	return m.Runner.Git(ctx, repo, "commit", "-m", "Applied patch "+filepath.Base(patch))
}

func (m *Manager) applyPatchToBranch(ctx context.Context, repo, branch, patch string, reset bool) error {
	if branch == "" || patch == "" {
		return errors.New("branch and patch are required")
	}
	fmt.Printf("\nApplying patch set to %s\n", branch)
	if err := m.Runner.Git(ctx, repo, "switch", branch); err != nil {
		if err := m.Runner.Git(ctx, repo, "switch", m.Cfg.BranchPrefix); err != nil {
			return err
		}
		if err := m.Runner.Git(ctx, repo, "switch", "-c", branch); err != nil {
			return err
		}
	}
	if reset {
		if err := m.Runner.Git(ctx, repo, "reset", "--hard", m.Cfg.BranchPrefix); err != nil {
			return err
		}
	}
	if err := m.ApplyKernelPatch(ctx, repo, patch); err != nil {
		_ = m.Runner.Git(ctx, repo, "reset", "--hard", "HEAD")
		_ = m.Runner.Git(ctx, repo, "clean", "-fd")
		if m.Cfg.ManualShell {
			return m.manualPatchShell(ctx, repo, patch, err)
		}
		return fmt.Errorf("manual conflict resolution required; patch is %s: %w", patch, err)
	}
	return nil
}

func (m *Manager) manualPatchShell(ctx context.Context, repo, patch string, cause error) error {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/bash"
	}
	fmt.Fprintf(os.Stderr, "Patch failed: %v\n", cause)
	fmt.Fprintf(os.Stderr, "Opening %s with FILE_PATCH=%s\n", shell, patch)
	fmt.Fprintln(os.Stderr, "Resolve and commit the patch, then exit the shell with status 0 to continue.")
	fmt.Fprintln(os.Stderr, "Exit with a non-zero status to abort the migration.")
	cmd := exec.CommandContext(ctx, shell)
	cmd.Dir = repo
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "FILE_PATCH="+patch, "PATCH_REPO="+repo)
	return cmd.Run()
}

func (m *Manager) SyncKernels(ctx context.Context) error {
	repo := m.MainKernelPath()
	if err := m.Runner.Git(ctx, repo, "fetch", "-a", "-p"); err != nil {
		return err
	}
	branches, err := localBranches(ctx, m.Runner, repo)
	if err != nil {
		return err
	}
	for _, branch := range branches {
		if !strings.Contains(branch, m.Cfg.BranchPrefix) || strings.Contains(branch, "_backup") {
			continue
		}
		if err := m.Runner.Git(ctx, repo, "checkout", branch); err != nil {
			return err
		}
		if err := m.Runner.Git(ctx, repo, "branch", "--set-upstream-to=origin/"+branch, branch); err != nil {
			return err
		}
		if err := m.Runner.Git(ctx, repo, "reset", "--hard", "remotes/origin/"+branch); err != nil {
			return err
		}
		if err := m.Runner.Git(ctx, repo, "pull", "--ff-only"); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) Export(ctx context.Context, kernel, output string) error {
	if kernel == "" || output == "" {
		return errors.New("kernel and output are required")
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	maxPatch, highest, err := nextPatchBase(output)
	if err != nil {
		return err
	}
	fmt.Printf("Start patch prefix: %d, highest non-EN7523 patch: %d\n", maxPatch+1, highest)

	entries, err := os.ReadDir(output)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".patch") {
			continue
		}
		if patchNameRE.MatchString(e.Name()) && branchRE.MatchString(thirdDashField(e.Name())) {
			path := filepath.Join(output, e.Name())
			fmt.Printf("Removing old generated patch %s\n", path)
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}

	branches, err := localBranches(ctx, m.Runner, kernel)
	if err != nil {
		return err
	}
	branches = exportBranches(branches, m.Cfg.BranchPrefix)
	tmpRoot, err := os.MkdirTemp("", "en7523ctl-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpRoot)

	for _, branch := range branches {
		if !branchRE.MatchString(branch) || strings.Contains(branch, "_backup") {
			continue
		}
		clean := branchRE.ReplaceAllString(branch, "")
		tmp := filepath.Join(tmpRoot, strings.ReplaceAll(branch, "/", "_"))
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			return err
		}
		revRange := m.Cfg.BranchPrefix + "..." + branch
		if branch == m.Cfg.BranchPrefix+"_all" {
			revRange = m.Cfg.BranchPrefix + ".." + branch
		}
		if err := m.Runner.Git(ctx, kernel, "format-patch", "--no-numbered", "-s", "-o", tmp, revRange); err != nil {
			return err
		}
		patches, err := sortedPatches(tmp)
		if err != nil {
			return err
		}
		if len(patches) == 0 {
			continue
		}
		maxPatch++
		for _, patch := range patches {
			base := filepath.Base(patch)
			seq, commitName, err := splitFormatPatchName(base)
			if err != nil {
				return err
			}
			newName := fmt.Sprintf("%03d-%02d-airoha_en7523_%s-%s", maxPatch, seq, clean, commitName)
			target := filepath.Join(output, newName)
			if err := moveFileAtomic(patch, target); err != nil {
				return fmt.Errorf("install exported patch %s: %w", newName, err)
			}
		}
	}
	return nil
}

func exportBranches(branches []string, base string) []string {
	all := base + "_all"
	for _, branch := range branches {
		if branch == all {
			fmt.Printf("Found %s; exporting only %s..%s\n", all, base, all)
			return []string{all}
		}
	}
	return branches
}

func moveFileAtomic(source, target string) error {
	if err := renameFile(source, target); err == nil {
		return nil
	} else if !errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("rename %s to %s: %w", source, target, err)
	}

	src, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open source %s: %w", source, err)
	}
	defer src.Close()

	info, err := src.Stat()
	if err != nil {
		return fmt.Errorf("stat source %s: %w", source, err)
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("create target directory: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary target: %w", err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return fmt.Errorf("set temporary target mode: %w", err)
	}
	if _, err := io.Copy(tmp, src); err != nil {
		return fmt.Errorf("copy %s to %s: %w", source, tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync temporary target %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary target %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("commit temporary target %s: %w", target, err)
	}
	committed = true

	if err := os.Remove(source); err != nil {
		return fmt.Errorf("remove copied source %s: %w", source, err)
	}
	return nil
}

func nextPatchBase(output string) (base, highest int, err error) {
	entries, err := os.ReadDir(output)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".patch") || strings.Contains(e.Name(), "airoha_en7523_") || strings.Contains(e.Name(), "airoha_an7523_") {
			continue
		}
		m := patchNameRE.FindStringSubmatch(e.Name())
		if len(m) == 0 {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if n > highest {
			highest = n
		}
	}
	if highest > 0 {
		base = ((highest/10)+1)*10 - 1
	}
	return base, highest, nil
}

func splitFormatPatchName(name string) (int, string, error) {
	idx := strings.IndexByte(name, '-')
	if idx < 1 {
		return 0, "", fmt.Errorf("unexpected format-patch name %q", name)
	}
	n, err := strconv.Atoi(name[:idx])
	if err != nil {
		return 0, "", err
	}
	return n, name[idx+1:], nil
}

func localBranches(ctx context.Context, r *gitutil.Runner, repo string) ([]string, error) {
	out, err := r.GitOutput(ctx, repo, "branch", "--format=%(refname:short)")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	lines := strings.Split(out, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	sort.Strings(lines)
	return lines, nil
}

func sortedPatches(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type item struct {
		path string
		a, b int
	}
	var items []item
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := patchNameRE.FindStringSubmatch(e.Name())
		if len(m) == 0 {
			continue
		}
		a, _ := strconv.Atoi(m[1])
		b := 0
		if m[2] != "" {
			b, _ = strconv.Atoi(m[2])
		}
		items = append(items, item{filepath.Join(dir, e.Name()), a, b})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].a != items[j].a {
			return items[i].a < items[j].a
		}
		if items[i].b != items[j].b {
			return items[i].b < items[j].b
		}
		return items[i].path < items[j].path
	})
	out := make([]string, len(items))
	for i := range items {
		out[i] = items[i].path
	}
	return out, nil
}

func thirdDashField(name string) string {
	parts := strings.Split(name, "-")
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

func isGeneratedEN7523Patch(path string) bool {
	field := thirdDashField(filepath.Base(path))
	return strings.HasPrefix(field, "airoha_en7523_") || strings.HasPrefix(field, "airoha_an7523_")
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			_ = in.Close()
			return err
		}
		_, cpErr := io.Copy(out, in)
		inErr := in.Close()
		outErr := out.Close()
		if cpErr != nil {
			return cpErr
		}
		if inErr != nil {
			return inErr
		}
		return outErr
	})
}

func (m *Manager) Run(ctx context.Context) error {
	v, err := m.DetectKernelVersion()
	if err != nil {
		return err
	}
	fmt.Printf("Root dir: %s\n", m.Cfg.RootDir)
	fmt.Printf("Kernel version selected: v%s", v.Full)
	if v.Testing {
		fmt.Print(" (testing)")
	}
	fmt.Println()

	backport := m.BackportKernelPath()
	if _, err := os.Stat(backport); errors.Is(err, os.ErrNotExist) {
		fmt.Println("Cloning upstream kernel repository...")
		if err := m.Runner.Run(ctx, m.Cfg.RootDir, "git", "clone", "--depth", "1", "-b", "v"+v.Full, m.Cfg.KernelRepositoryUpstream, backport); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	_ = m.Runner.Git(ctx, backport, "am", "--abort")
	if err := m.Runner.Git(ctx, backport, "reset", "--hard"); err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, backport, "clean", "-fd"); err != nil {
		return err
	}

	if !m.Cfg.IgnoreGeneric {
		if err := m.prepareBaseBranch(ctx, backport, "v"+v.Full); err != nil {
			return err
		}
		for _, kind := range []string{"backport", "pending", "hack"} {
			dir := filepath.Join(m.OpenWrtPath(), "target/linux/generic", kind+"-"+v.PatchVersion)
			if err := m.applyPatchDir(ctx, backport, dir, true); err != nil {
				return err
			}
		}
		filesDir := filepath.Join(m.OpenWrtPath(), "target/linux/generic/files")
		if _, err := os.Stat(filesDir); err == nil {
			if err := copyTree(filesDir, backport); err != nil {
				return err
			}
			if err := m.Runner.Git(ctx, backport, "add", "-A"); err != nil {
				return err
			}
			staged, err := m.Runner.GitOutput(ctx, backport, "diff", "--cached", "--name-only")
			if err != nil {
				return err
			}
			if staged != "" {
				if err := m.Runner.Git(ctx, backport, "commit", "-m", "Generic Files"); err != nil {
					return err
				}
			}
		}
		targetDir := filepath.Join(m.OpenWrtPath(), "target/linux/airoha", "patches-"+v.PatchVersion)
		if err := m.applyPatchDir(ctx, backport, targetDir, true); err != nil {
			return err
		}
	}

	switch m.Cfg.PatcherSource {
	case 0:
		if err := m.migrateFromKernelBranches(ctx, backport); err != nil {
			return err
		}
	case 1:
		if err := m.migrateFromOpenWrtPatches(ctx, backport, v.PatchVersion); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown patcher_source %d", m.Cfg.PatcherSource)
	}

	if m.Cfg.KernelRepository != "" {
		if err := m.Runner.Git(ctx, backport, "remote", "set-url", "origin", m.Cfg.KernelRepository); err != nil {
			return err
		}
	}
	if m.Cfg.RewriteHistory {
		r := *m.Runner
		r.Env = append(r.Env, "FILTER_BRANCH_SQUELCH_WARNING=1")
		if err := r.Git(ctx, backport, "filter-branch", "-f", "--tag-name-filter", "cat", "--", "--all"); err != nil {
			return err
		}
	}
	if m.Cfg.Push {
		if err := m.Runner.Git(ctx, backport, "push", "-f", "--all"); err != nil {
			return err
		}
		if err := m.Runner.Git(ctx, backport, "push", "--tags"); err != nil {
			return err
		}
		if err := m.SyncKernels(ctx); err != nil {
			return err
		}
		out := filepath.Join(m.OpenWrtPath(), "target/linux/airoha", "patches-"+v.PatchVersion)
		if err := m.Export(ctx, m.MainKernelPath(), out); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) prepareBaseBranch(ctx context.Context, repo, tag string) error {
	if tag == "" {
		return errors.New("kernel tag is empty")
	}
	if _, err := m.Runner.GitOutput(ctx, repo, "rev-parse", "--verify", "refs/tags/"+tag+"^{commit}"); err != nil {
		return fmt.Errorf("required kernel tag %s is unavailable: %w", tag, err)
	}

	// -C creates the branch when absent or resets the existing branch to the
	// exact kernel tag. This avoids inheriting whichever HEAD happened to be
	// checked out in an already existing backport repository.
	return m.Runner.Git(ctx, repo, "switch", "-C", m.Cfg.BranchPrefix, tag)
}

func (m *Manager) applyPatchDir(ctx context.Context, repo, dir string, skipGenerated bool) error {
	patches, err := sortedPatches(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, patch := range patches {
		if skipGenerated && isGeneratedEN7523Patch(patch) {
			continue
		}
		if err := m.ApplyKernelPatch(ctx, repo, patch); err != nil {
			if !m.Cfg.ManualShell {
				return err
			}
			if shellErr := m.manualPatchShell(ctx, repo, patch, err); shellErr != nil {
				return fmt.Errorf("manual resolution for patch %s failed: %w", patch, shellErr)
			}
		}
	}
	return nil
}

func (m *Manager) migrateFromKernelBranches(ctx context.Context, backport string) error {
	fmt.Println("Migrating patch series from main kernel branches")
	patcher := m.PatcherPath()
	if err := os.RemoveAll(patcher); err != nil {
		return err
	}
	if err := os.MkdirAll(patcher, 0o755); err != nil {
		return err
	}
	branches, err := localBranches(ctx, m.Runner, m.MainKernelPath())
	if err != nil {
		return err
	}
	for _, branch := range branches {
		if branch == m.Cfg.BranchPrefix || !strings.Contains(branch, m.Cfg.BranchPrefix) || strings.Contains(branch, "_backup") {
			continue
		}
		patch := filepath.Join(patcher, strings.ReplaceAll(branch, "/", "_")+".am")
		if err := m.Runner.GitToFile(ctx, m.MainKernelPath(), patch, "format-patch", "--no-numbered", "--stdout", m.Cfg.BranchPrefix+"..."+branch); err != nil {
			return err
		}
		info, err := os.Stat(patch)
		if err != nil {
			return err
		}
		if info.Size() == 0 {
			if err := ensureBranch(ctx, m.Runner, backport, m.Cfg.BranchPrefix, branch); err != nil {
				return err
			}
			continue
		}
		if err := m.applyPatchToBranch(ctx, backport, branch, patch, true); err != nil {
			return err
		}
	}
	return nil
}

func ensureBranch(ctx context.Context, r *gitutil.Runner, repo, base, branch string) error {
	if err := r.Git(ctx, repo, "switch", branch); err == nil {
		return nil
	}
	if err := r.Git(ctx, repo, "switch", base); err != nil {
		return err
	}
	return r.Git(ctx, repo, "switch", "-c", branch)
}

func (m *Manager) migrateFromOpenWrtPatches(ctx context.Context, backport, version string) error {
	fmt.Println("Migrating EN7523 patches from OpenWrt")
	dir := filepath.Join(m.OpenWrtPath(), "target/linux/airoha", "patches-"+version)
	patches, err := sortedPatches(dir)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, patch := range patches {
		branch := thirdDashField(filepath.Base(patch))
		if !branchRE.MatchString(branch) {
			continue
		}
		if !seen[branch] {
			if err := ensureBranch(ctx, m.Runner, backport, m.Cfg.BranchPrefix, branch); err != nil {
				return err
			}
			if err := m.Runner.Git(ctx, backport, "reset", "--hard", m.Cfg.BranchPrefix); err != nil {
				return err
			}
			seen[branch] = true
		}
		if err := m.applyPatchToBranch(ctx, backport, branch, patch, false); err != nil {
			return err
		}
	}
	return nil
}
