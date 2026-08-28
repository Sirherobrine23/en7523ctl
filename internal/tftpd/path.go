package tftpd

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

var errUnsafePath = errors.New("filename escapes the served directories")

// cleanRequestName validates a filename sent by a client and returns it as a
// slash separated relative path. Parent-directory elements are refused instead
// of being collapsed, so a client never receives a different file than the one
// it asked for.
func cleanRequestName(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("filename is empty")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("filename contains control characters")
		}
	}
	// Windows-style separators are normalized so traversal cannot hide behind
	// a backslash on a Unix host.
	slashed := strings.ReplaceAll(name, `\`, "/")
	for _, element := range strings.Split(slashed, "/") {
		if element == ".." {
			return "", errUnsafePath
		}
	}
	clean := strings.TrimPrefix(path.Clean("/"+slashed), "/")
	if clean == "" || clean == "." {
		return "", errors.New("filename refers to the root directory")
	}
	return clean, nil
}

// resolveWithin joins a cleaned relative name to base and rejects the result
// when it, or any existing parent, points outside base through a symbolic link.
func resolveWithin(base, clean string) (string, error) {
	full := filepath.Join(base, filepath.FromSlash(clean))
	rel, err := filepath.Rel(base, full)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errUnsafePath
	}
	if err := checkSymlinkEscape(base, full); err != nil {
		return "", err
	}
	return full, nil
}

// resolvePath maps a filename requested by a client to an absolute path inside
// root.
func resolvePath(root, name string) (string, error) {
	clean, err := cleanRequestName(name)
	if err != nil {
		return "", err
	}
	return resolveWithin(root, clean)
}

// checkSymlinkEscape resolves the deepest existing ancestor of target and
// verifies that it still lives inside base.
func checkSymlinkEscape(base, target string) error {
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return fmt.Errorf("resolve served directory: %w", err)
	}
	current := target
	for {
		real, err := filepath.EvalSymlinks(current)
		if err == nil {
			rel, relErr := filepath.Rel(realBase, real)
			if relErr != nil {
				return relErr
			}
			if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return errUnsafePath
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return errUnsafePath
		}
		current = parent
	}
}
