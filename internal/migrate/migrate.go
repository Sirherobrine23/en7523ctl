package migrate

import (
	"bufio"
	"context"
	"crypto/rand"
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
	patchNameRE      = regexp.MustCompile(`^(\d+)(?:-(\d+))?.*\.patch$`)
	generatedPatchRE = regexp.MustCompile(`^\d+-\d+-airoha_(?:all|[ae]n7523_[^-]+)-`)
	renameFile       = os.Rename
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

func (m *Manager) MainKernelPath() string { return resolve(m.Cfg.RootDir, m.Cfg.MainKernel) }
func (m *Manager) OpenWrtPath() string    { return resolve(m.Cfg.RootDir, m.Cfg.OpenWrt) }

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
	fmt.Printf("git am failed; trying git apply for %s\n", patch)
	// Quilt patches may have no blob IDs, including in shallow clones.
	// Check before applying so a failed attempt leaves no partial changes.
	if err := m.Runner.Git(ctx, repo, "apply", "--check", "-p1", "--", patch); err == nil {
		if err := m.Runner.Git(ctx, repo, "apply", "--index", "-p1", "--", patch); err != nil {
			return err
		}
	} else if err := m.Runner.Git(ctx, repo, "apply", "-p1", "--3way", "--", patch); err != nil {
		return fmt.Errorf("patch %s failed with git am and git apply: %w", patch, err)
	}
	if err := m.Runner.Git(ctx, repo, "add", "-A"); err != nil {
		return err
	}
	return m.Runner.Git(ctx, repo, "commit", "-m", "Applied patch "+filepath.Base(patch))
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

// PatchBranch is the single kernel series. Topic branches are never traversed.
const PatchBranch = "airoha_all"
const kernelPatchRef = "refs/heads/" + PatchBranch

func (m *Manager) SyncKernels(ctx context.Context) error {
	repo := m.MainKernelPath()
	if err := m.requireClean(ctx, repo); err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, repo, "fetch", "--prune", "origin"); err != nil {
		return err
	}
	if err := m.syncKernelBaseTag(ctx, repo); err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, repo, "switch", "-C", PatchBranch, "origin/"+PatchBranch); err != nil {
		return err
	}
	return m.Runner.Git(ctx, repo, "branch", "--set-upstream-to=origin/"+PatchBranch, PatchBranch)
}

func (m *Manager) Export(ctx context.Context, kernel, output string) error {
	if kernel == "" || output == "" {
		return errors.New("repository and output are required")
	}
	base, err := m.versionedBase(ctx, kernel, kernelPatchRef)
	if err != nil {
		return err
	}
	return m.exportSeries(ctx, kernel, output, base, kernelPatchRef, false)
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
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".patch") || isGeneratedPatch(e.Name()) {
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

func isGeneratedPatch(path string) bool {
	return generatedPatchRE.MatchString(filepath.Base(path))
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

func (m *Manager) Run(ctx context.Context) (runErr error) {
	if m.Cfg.PatcherSource != 0 && m.Cfg.PatcherSource != 1 {
		return fmt.Errorf("unknown patcher_source %d", m.Cfg.PatcherSource)
	}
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

	repo := m.MainKernelPath()
	if _, err := os.Stat(repo); errors.Is(err, os.ErrNotExist) {
		if m.Cfg.PatcherSource == 0 {
			return fmt.Errorf("main kernel %s is missing; use --from-openwrt for the initial import", repo)
		}
		if err := os.MkdirAll(repo, 0o755); err != nil {
			return err
		}
		if err := m.Runner.Git(ctx, repo, "init"); err != nil {
			return err
		}
		origin := m.Cfg.KernelRepository
		if origin == "" {
			origin = m.Cfg.KernelRepositoryUpstream
		}
		if err := m.Runner.Git(ctx, repo, "remote", "add", "origin", origin); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := m.requireClean(ctx, repo); err != nil {
		return err
	}

	// Save the source series before replacing its branch or base tag in place.
	tmp, err := os.MkdirTemp("", "en7523ctl-migrate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	var patches []string
	if m.Cfg.PatcherSource == 0 {
		base, err := m.versionedBase(ctx, repo, kernelPatchRef)
		if err != nil {
			return err
		}
		patches, err = m.stageSeries(ctx, repo, base, kernelPatchRef, tmp)
		if err != nil {
			return err
		}
	}
	// Unlike the former separate checkout, an in-place rebuild replaces the
	// source branch. Keep it reachable if a later patch or push fails.
	quiet := *m.Runner
	quiet.Stderr = io.Discard
	if tip, err := quiet.GitOutput(ctx, repo, "rev-parse", "--verify", kernelPatchRef); err == nil {
		backup := "refs/en7523ctl/previous-" + rand.Text()
		if err := m.Runner.Git(ctx, repo, "update-ref", backup, tip); err != nil {
			return err
		}
		defer func() {
			if runErr != nil {
				fmt.Fprintf(os.Stderr, "Migration failed; previous %s retained at %s\n", PatchBranch, backup)
			} else {
				runErr = m.Runner.Git(ctx, repo, "update-ref", "-d", backup)
			}
		}()
	}

	if !m.Cfg.IgnoreGeneric {
		if err := m.prepareBaseBranch(ctx, repo, "v"+v.Full); err != nil {
			return err
		}
		for _, kind := range []string{"backport", "pending", "hack"} {
			dir := filepath.Join(m.OpenWrtPath(), "target/linux/generic", kind+"-"+v.PatchVersion)
			if err := m.applyPatchDir(ctx, repo, dir, true); err != nil {
				return err
			}
		}
		filesDir := filepath.Join(m.OpenWrtPath(), "target/linux/generic/files")
		if _, err := os.Stat(filesDir); err == nil {
			if err := copyTree(filesDir, repo); err != nil {
				return err
			}
			if err := m.Runner.Git(ctx, repo, "add", "-A"); err != nil {
				return err
			}
			staged, err := m.Runner.GitOutput(ctx, repo, "diff", "--cached", "--name-only")
			if err != nil {
				return err
			}
			if staged != "" {
				if err := m.Runner.Git(ctx, repo, "commit", "-m", "Generic Files"); err != nil {
					return err
				}
			}
		}
		targetDir := filepath.Join(m.OpenWrtPath(), "target/linux/airoha", "patches-"+v.PatchVersion)
		if err := m.applyPatchDir(ctx, repo, targetDir, true); err != nil {
			return err
		}
	}

	marker := openWrtBaseRef("v" + v.Full)
	if !m.Cfg.IgnoreGeneric {
		if err := m.Runner.Git(ctx, repo, "update-ref", marker, "HEAD"); err != nil {
			return err
		}
	} else {
		marker, err = m.versionedBase(ctx, repo, kernelPatchRef)
		if err != nil {
			return err
		}
	}

	switch m.Cfg.PatcherSource {
	case 0:
		if err := m.Runner.Git(ctx, repo, "switch", "-C", PatchBranch, marker); err != nil {
			return err
		}
		for _, patch := range patches {
			if err := m.applyPatch(ctx, repo, patch); err != nil {
				return err
			}
		}
	case 1:
		if err := m.migrateFromOpenWrtPatches(ctx, repo, v.PatchVersion); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown patcher_source %d", m.Cfg.PatcherSource)
	}

	if m.Cfg.KernelRepository != "" {
		if err := m.Runner.Git(ctx, repo, "remote", "set-url", "origin", m.Cfg.KernelRepository); err != nil {
			return err
		}
	}
	if m.Cfg.Push {
		if err := m.Runner.Git(ctx, repo, "push", "-f", "origin", kernelPatchRef, marker); err != nil {
			return err
		}
		if err := m.Runner.Git(ctx, repo, "push", "--tags"); err != nil {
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
	// A private fetch ref leaves upstream tags intact, including signed tags.
	// Fetch even in existing checkouts so switching OpenWrt versions works.
	fetched := "refs/en7523ctl/upstream-" + rand.Text()
	if err := m.Runner.Git(ctx, repo, "fetch", "-u", "--no-tags", m.Cfg.KernelRepositoryUpstream, "refs/tags/"+tag+":"+fetched, "--depth", "2"); err != nil {
		return err
	}
	parent := fetched + "~1"
	if _, err := m.Runner.GitOutput(ctx, repo, "rev-parse", "--verify", parent+"^{commit}"); err != nil {
		return fmt.Errorf("kernel tag %s must have a parent for the orphan base: %w", tag, err)
	}
	branch := "en7523ctl-base-" + rand.Text()
	if err := m.Runner.Git(ctx, repo, "checkout", "--orphan", branch, parent); err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, repo, "commit", "-C", parent); err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, repo, "cherry-pick", fetched+"^{commit}"); err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, repo, "branch", "-M", PatchBranch); err != nil {
		return err
	}
	return m.Runner.Git(ctx, repo, "update-ref", "-d", fetched)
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
		if skipGenerated && isGeneratedPatch(patch) {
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

func (m *Manager) migrateFromOpenWrtPatches(ctx context.Context, repo, version string) error {
	dir := filepath.Join(m.OpenWrtPath(), "target/linux/airoha", "patches-"+version)
	marker, err := m.versionedBase(ctx, repo, kernelPatchRef)
	if err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, repo, "switch", "-C", PatchBranch, marker); err != nil {
		return err
	}
	return m.applySelectedPatches(ctx, repo, dir, isGeneratedPatch)
}
