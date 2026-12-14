package tftpd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/config"
)

// ErrOverrideTooLarge is returned when a temporary TFTP file override exceeds
// the configured maximum size.
var ErrOverrideTooLarge = errors.New("override file exceeds maximum allowed size")

// maxWalkEntries bounds a recursive lookup so a request cannot make the daemon
// traverse an unexpectedly large tree.
const maxWalkEntries = 50000

// store maps filenames requested by clients to paths on disk. Reads are served
// from every configured directory, uploads always land in the upload directory.
type store struct {
	root       string
	uploadDir  string
	searchDirs []string
	recursive  bool
	maxDepth   int

	overrideMu sync.RWMutex
	overrides  map[string]string
}

func newStore(cfg config.TFTPConfig) (*store, error) {
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	if err := requireDirectory(root, "tftp.root", cfg.CreateDirs); err != nil {
		return nil, err
	}

	uploadDir := root
	uploadReady := true
	if cfg.UploadDir != "" {
		uploadDir = resolveConfiguredDir(root, cfg.UploadDir)
		if cfg.Writable || cfg.CreateDirs {
			// The upload directory belongs to the daemon, so it is created on
			// demand whenever write requests are enabled.
			if err := requireDirectory(uploadDir, "tftp.upload_dir", true); err != nil {
				return nil, err
			}
		} else if info, err := os.Stat(uploadDir); err != nil || !info.IsDir() {
			// A read-only server does not need the directory to exist yet.
			uploadReady = false
		}
	}

	s := &store{
		root:      root,
		uploadDir: uploadDir,
		recursive: cfg.RecursiveEnabled(),
		maxDepth:  cfg.MaxLookupDepth,
		overrides: make(map[string]string),
	}
	if s.maxDepth <= 0 {
		s.maxDepth = 8
	}

	s.searchDirs = appendUniqueDir(s.searchDirs, root)
	if uploadReady {
		s.searchDirs = appendUniqueDir(s.searchDirs, uploadDir)
	}
	for _, dir := range cfg.SearchDirs {
		if dir == "" {
			continue
		}
		resolved := resolveConfiguredDir(root, dir)
		if err := requireDirectory(resolved, "tftp.search_dirs", cfg.CreateDirs); err != nil {
			return nil, err
		}
		s.searchDirs = appendUniqueDir(s.searchDirs, resolved)
	}
	return s, nil
}

func resolveConfiguredDir(root, dir string) string {
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return filepath.Join(root, dir)
}

func requireDirectory(dir, field string, create bool) error {
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) && create {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s %q: %w", field, dir, err)
		}
		info, err = os.Stat(dir)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s %q is not a directory", field, dir)
	}
	return nil
}

func appendUniqueDir(dirs []string, dir string) []string {
	for _, existing := range dirs {
		if existing == dir {
			return dirs
		}
	}
	return append(dirs, dir)
}

func (s *store) Root() string         { return s.root }
func (s *store) UploadDir() string    { return s.uploadDir }
func (s *store) SearchDirs() []string { return append([]string(nil), s.searchDirs...) }
func (s *store) Recursive() bool      { return s.recursive }
func (s *store) MaxDepth() int        { return s.maxDepth }

// ResolveRead finds the file a client asked for. Every search directory is
// probed for the exact relative path first; when that misses and recursive
// lookup is enabled, the directories are walked and any file whose trailing
// path elements match the request is accepted. The shallowest match wins, so
// `tftpboot openwrt.bin` finds builds/2026-08/openwrt.bin without the client
// knowing the layout.
func (s *store) ResolveRead(name string) (string, error) {
	clean, err := cleanRequestName(name)
	if err != nil {
		return "", err
	}

	if overridePath, ok := s.lookupOverride(clean); ok {
		if info, err := os.Stat(overridePath); err == nil && info.Mode().IsRegular() {
			return overridePath, nil
		}
	}

	for _, dir := range s.searchDirs {
		candidate, err := resolveWithin(dir, clean)
		if err != nil {
			if errors.Is(err, errUnsafePath) {
				continue
			}
			return "", err
		}
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}
	if !s.recursive {
		return "", fmt.Errorf("%s: %w", clean, os.ErrNotExist)
	}

	var matches []string
	for _, dir := range s.searchDirs {
		matches = append(matches, s.walkMatches(dir, clean)...)
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("%s: %w", clean, os.ErrNotExist)
	}
	sortByDepth(matches)
	if len(matches) > 1 {
		log.Printf("tftp lookup %q matched %d files, using %q", clean, len(matches), matches[0])
	}
	return matches[0], nil
}

// walkMatches collects files below dir whose path ends with the requested
// elements. Symbolic links are not followed, so the walk cannot leave dir.
func (s *store) walkMatches(dir, clean string) []string {
	suffix := "/" + clean
	var matches []string
	visited := 0

	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable subtree is skipped instead of failing the request.
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path == dir {
			return nil
		}
		visited++
		if visited > maxWalkEntries {
			return filepath.SkipAll
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		depth := strings.Count(relSlash, "/") + 1

		if entry.IsDir() {
			if depth >= s.maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if relSlash == clean || strings.HasSuffix(relSlash, suffix) {
			matches = append(matches, path)
		}
		return nil
	})
	return matches
}

func sortByDepth(paths []string) {
	sort.Slice(paths, func(i, j int) bool {
		di := strings.Count(filepath.ToSlash(paths[i]), "/")
		dj := strings.Count(filepath.ToSlash(paths[j]), "/")
		if di != dj {
			return di < dj
		}
		return paths[i] < paths[j]
	})
}

// ResolveWrite maps an upload to a path inside the upload directory. Only the
// requested subdirectories below it are kept, so a client cannot write into an
// arbitrary search directory.
func (s *store) ResolveWrite(name string) (string, error) {
	clean, err := cleanRequestName(name)
	if err != nil {
		return "", err
	}
	return resolveWithin(s.uploadDir, clean)
}

// Display renders a path relative to the directory that contains it.
func (s *store) Display(path string) string {
	for _, dir := range s.searchDirs {
		rel, err := filepath.Rel(dir, path)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		if dir == s.root {
			return rel
		}
		return filepath.Join(filepath.Base(dir), rel)
	}
	return path
}

func (s *store) lookupOverride(clean string) (string, bool) {
	s.overrideMu.RLock()
	defer s.overrideMu.RUnlock()
	p, ok := s.overrides[clean]
	return p, ok
}

// SetTempOverride writes r to a daemon-owned temporary file and registers it to
// be served when a TFTP client requests name, without touching tftp.root or
// search_dirs. Any previous temporary override for the same name is removed.
func (s *store) SetTempOverride(name string, r io.Reader, maxBytes int64) (string, int64, error) {
	clean, err := cleanRequestName(name)
	if err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp("", "en7523ctl-tftp-*")
	if err != nil {
		return "", 0, fmt.Errorf("create temporary tftp file: %w", err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	src := r
	if maxBytes > 0 {
		src = io.LimitReader(r, maxBytes+1)
	}
	written, err := io.Copy(tmp, src)
	if err != nil {
		return "", 0, fmt.Errorf("write temporary tftp file: %w", err)
	}
	if maxBytes > 0 && written > maxBytes {
		return "", 0, fmt.Errorf("%w (%d bytes)", ErrOverrideTooLarge, maxBytes)
	}
	if err := tmp.Close(); err != nil {
		return "", 0, fmt.Errorf("close temporary tftp file: %w", err)
	}

	s.overrideMu.Lock()
	oldPath := s.overrides[clean]
	s.overrides[clean] = tmpPath
	s.overrideMu.Unlock()
	keep = true

	if oldPath != "" && oldPath != tmpPath {
		_ = os.Remove(oldPath)
	}
	return clean, written, nil
}

// ClearOverride removes a temporary override for name and deletes its backing
// temp file.
func (s *store) ClearOverride(name string) {
	clean, err := cleanRequestName(name)
	if err != nil {
		return
	}
	s.overrideMu.Lock()
	oldPath, ok := s.overrides[clean]
	if ok {
		delete(s.overrides, clean)
	}
	s.overrideMu.Unlock()
	if ok && oldPath != "" {
		_ = os.Remove(oldPath)
	}
}

// ClearAllOverrides removes every temporary override and deletes its backing
// temp file.
func (s *store) ClearAllOverrides() {
	s.overrideMu.Lock()
	paths := make([]string, 0, len(s.overrides))
	for k, p := range s.overrides {
		paths = append(paths, p)
		delete(s.overrides, k)
	}
	s.overrideMu.Unlock()
	for _, p := range paths {
		if p != "" {
			_ = os.Remove(p)
		}
	}
}
