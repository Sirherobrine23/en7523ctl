package migrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func (m *Manager) UBootPath() string { return resolve(m.Cfg.RootDir, m.Cfg.UBoot) }
func (m *Manager) UBootPatchPath() string {
	return filepath.Join(m.OpenWrtPath(), "package/boot/uboot-airoha/patches")
}

// The pre-existing U-Boot exports start at 1000. Lower numbered patches
// belong to the OpenWrt base and must not be removed or exported again.
func isUBootGeneratedPatch(path string) bool {
	name := filepath.Base(path)
	if isGeneratedPatch(name) {
		return true
	}
	match := patchNameRE.FindStringSubmatch(name)
	if len(match) == 0 {
		return false
	}
	n, _ := strconv.Atoi(match[1])
	return n >= 1000
}

func (m *Manager) ExportUBoot(ctx context.Context) error {
	repo := m.UBootPath()
	branch := m.Cfg.UBootBranch
	var err error
	if branch == "" {
		branch, err = m.Runner.GitOutput(ctx, repo, "symbolic-ref", "--quiet", "HEAD")
		if err != nil {
			return fmt.Errorf("cannot determine the current U-Boot branch in %s; use --branch or u_boot_branch: %w", repo, err)
		}
	}
	branch, err = m.resolveUBootExportRef(ctx, repo, branch)
	if err != nil {
		return err
	}
	base, err := m.versionedBase(ctx, repo, branch)
	if err != nil {
		return err
	}
	return m.exportSeries(ctx, repo, m.UBootPatchPath(), base, branch, true)
}

func (m *Manager) validateSeries(ctx context.Context, repo, base, branch string) error {
	if base == "" || branch == "" || base == branch {
		return errors.New("distinct base and patch branches are required")
	}
	for _, ref := range []string{base, branch} {
		if _, err := m.Runner.GitOutput(ctx, repo, "rev-parse", "--verify", ref+"^{commit}"); err != nil {
			return fmt.Errorf("required ref %s: %w", ref, err)
		}
	}
	// The base must lie on the first-parent chain: merges are exported as
	// their changes relative to that parent, preserving the final tree.
	chain, err := m.Runner.GitOutput(ctx, repo, "rev-list", "--first-parent", branch)
	if err != nil {
		return err
	}
	hash, err := m.Runner.GitOutput(ctx, repo, "rev-parse", base+"^{commit}")
	if err != nil {
		return err
	}
	found := false
	for _, commit := range strings.Fields(chain) {
		if commit == hash {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("base %s must be on the first-parent history of %s", base, branch)
	}
	return nil
}

func (m *Manager) exportSeries(ctx context.Context, repo, output, base, branch string, uboot bool) error {
	if repo == "" || output == "" {
		return errors.New("repository and output are required")
	}
	// Validate and stage everything before replacing any existing patches.
	if err := m.validateSeries(ctx, repo, base, branch); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "en7523ctl-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	patches, err := m.stageSeries(ctx, repo, base, branch, tmp)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	group, _, err := nextPatchBase(output)
	if err != nil {
		return err
	}
	group++
	generated := isGeneratedPatch
	if uboot {
		group = 1000
		generated = isUBootGeneratedPatch
	}
	names := make([]string, len(patches))
	for i, patch := range patches {
		seq, subject, err := splitFormatPatchName(filepath.Base(patch))
		if err != nil {
			return err
		}
		// Fixed-width sequence numbers also work with lexical patch ordering.
		names[i] = fmt.Sprintf("%03d-%04d-airoha_all-%s", group, seq, subject)
		data, err := os.ReadFile(patch)
		if err != nil {
			return err
		}
		if err := os.WriteFile(patch, normalizeOpenWrtPatch(data), 0o644); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(output)
	if err != nil {
		return err
	}
	// Install the new generation before deleting stale files. A failed format
	// or normalization therefore never destroys the previous generation.
	for i, patch := range patches {
		if err := moveFileAtomic(patch, filepath.Join(output, names[i])); err != nil {
			return err
		}
	}
	keep := make(map[string]bool, len(names))
	for _, name := range names {
		keep[name] = true
	}
	for _, entry := range entries {
		if !entry.IsDir() && generated(entry.Name()) && !keep[entry.Name()] {
			if err := os.Remove(filepath.Join(output, entry.Name())); err != nil {
				return err
			}
		}
	}
	fmt.Printf("Exported %d patches from %s..%s to %s\n", len(patches), base, branch, output)
	return nil
}

// Keep mail headers, commit messages, trailers and hunk contents intact.
// Text diffs do not need Git blob IDs for OpenWrt's patch/quilt workflow.
// Binary sections retain their full indices, which git apply requires.
func normalizeOpenWrtPatch(data []byte) []byte {
	parts := strings.Split(string(data), "\ndiff --git ")
	for i := 1; i < len(parts); i++ {
		if strings.Contains(parts[i], "\nGIT binary patch\n") {
			continue
		}
		lines := strings.Split(parts[i], "\n")
		out := lines[:0]
		inHunk := false
		for _, line := range lines {
			if strings.HasPrefix(line, "@@ ") {
				inHunk = true
			}
			if !inHunk && strings.HasPrefix(line, "index ") {
				continue
			}
			out = append(out, line)
		}
		parts[i] = strings.Join(out, "\n")
	}
	return []byte(strings.Join(parts, "\ndiff --git "))
}

func (m *Manager) requireClean(ctx context.Context, repo string) error {
	status, err := m.Runner.GitOutput(ctx, repo, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		return fmt.Errorf("%s has local changes; commit or stash them before importing", repo)
	}
	for _, state := range []string{"rebase-apply", "rebase-merge", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD"} {
		path, err := m.Runner.GitOutput(ctx, repo, "rev-parse", "--git-path", state)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(repo, path)
		}
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s has an unfinished Git operation (%s)", repo, state)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (m *Manager) applyPatch(ctx context.Context, repo, patch string) error {
	if err := m.ApplyKernelPatch(ctx, repo, patch); err != nil {
		if !m.Cfg.ManualShell {
			return err
		}
		return m.manualPatchShell(ctx, repo, patch, err)
	}
	return nil
}

func (m *Manager) applySelectedPatches(ctx context.Context, repo, dir string, selectPatch func(string) bool) error {
	patches, err := sortedPatches(dir)
	if err != nil {
		return err
	}
	for _, patch := range patches {
		if selectPatch(patch) {
			if err := m.applyPatch(ctx, repo, patch); err != nil {
				return err
			}
		}
	}
	return nil
}

// RunUBoot imports the entire OpenWrt stack, recording the base below 1000
// at a base tag and all project patches on the configured single series branch.
func (m *Manager) RunUBoot(ctx context.Context, tag string) error {
	if m.Cfg.Push {
		return errors.New("push is not supported for U-Boot imports")
	}
	branch := m.Cfg.UBootBranch
	if branch == "" {
		branch = PatchBranch
	}

	if tag == "" {
		version, err := readMakeAssignment(filepath.Join(m.OpenWrtPath(), "package/boot/uboot-airoha/Makefile"), "PKG_VERSION")
		if err != nil {
			return err
		}
		tag = "v" + version
	}
	if !strings.HasPrefix(tag, "v") {
		tag = "v" + tag
	}
	marker := openWrtBaseRef(tag)
	// Read the patch directory before modifying the checkout.
	if _, err := sortedPatches(m.UBootPatchPath()); err != nil {
		return err
	}
	repo := m.UBootPath()
	if _, err := os.Stat(repo); errors.Is(err, os.ErrNotExist) {
		if err := m.Runner.Run(ctx, m.Cfg.RootDir, "git", "clone", "--depth", "1", "--branch", tag, m.Cfg.UBootRepositoryUpstream, repo); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := m.requireClean(ctx, repo); err != nil {
		return err
	}
	if _, err := m.Runner.GitOutput(ctx, repo, "rev-parse", "--verify", "refs/tags/"+tag+"^{commit}"); err != nil {
		if err := m.Runner.Git(ctx, repo, "fetch", "--depth", "1", m.Cfg.UBootRepositoryUpstream, "refs/tags/"+tag+":refs/tags/"+tag); err != nil {
			return err
		}
	}
	if err := m.Runner.Git(ctx, repo, "switch", "-C", branch, "refs/tags/"+tag); err != nil {
		return err
	}
	if err := m.applySelectedPatches(ctx, repo, m.UBootPatchPath(), func(p string) bool { return !isUBootGeneratedPatch(p) }); err != nil {
		return err
	}
	if err := m.Runner.Git(ctx, repo, "update-ref", marker, "HEAD"); err != nil {
		return err
	}
	return m.applySelectedPatches(ctx, repo, m.UBootPatchPath(), isUBootGeneratedPatch)
}
