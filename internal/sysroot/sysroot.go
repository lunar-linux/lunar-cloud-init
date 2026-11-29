// Package sysroot performs all file system access relative to a root
// directory, so the agent can run against "/" in production and against a
// temporary directory in tests or image builds.
package sysroot

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Root is a directory treated as "/".
type Root struct {
	Dir string
}

// New returns a Root for dir ("" means "/").
func New(dir string) *Root {
	if dir == "" {
		dir = "/"
	}
	return &Root{Dir: dir}
}

// Path maps an absolute guest path to the host path.
func (r *Root) Path(p string) string {
	return filepath.Join(r.Dir, p)
}

// IsHost reports whether the root is the real "/".
func (r *Root) IsHost() bool {
	return filepath.Clean(r.Dir) == "/"
}

// ReadFile reads a guest path.
func (r *Root) ReadFile(p string) ([]byte, error) {
	return os.ReadFile(r.Path(p))
}

// ReadString reads a guest file and trims surrounding whitespace; errors yield "".
func (r *Root) ReadString(p string) string {
	b, err := r.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Exists reports whether a guest path exists (a dangling symlink counts).
func (r *Root) Exists(p string) bool {
	_, err := os.Lstat(r.Path(p))
	return err == nil
}

// IsDir reports whether a guest path is a directory.
func (r *Root) IsDir(p string) bool {
	st, err := os.Stat(r.Path(p))
	return err == nil && st.IsDir()
}

// MkdirAll creates a guest directory and its parents.
func (r *Root) MkdirAll(p string, mode fs.FileMode) error {
	return os.MkdirAll(r.Path(p), mode)
}

// WriteFile atomically replaces a guest file, creating parent directories
// (0755) as needed. The final file has exactly the given mode.
func (r *Root) WriteFile(p string, data []byte, mode fs.FileMode) error {
	full := r.Path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), "."+filepath.Base(full)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, full)
}

// AppendFile appends to a guest file, creating it with mode if missing.
func (r *Root) AppendFile(p string, data []byte, mode fs.FileMode) error {
	full := r.Path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(full, os.O_APPEND|os.O_CREATE|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Remove deletes a guest file; a missing file is not an error.
func (r *Root) Remove(p string) error {
	err := os.Remove(r.Path(p))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// RemoveAll deletes a guest path recursively.
func (r *Root) RemoveAll(p string) error {
	return os.RemoveAll(r.Path(p))
}

// Glob returns sorted guest paths matching pattern.
func (r *Root) Glob(pattern string) ([]string, error) {
	matches, err := filepath.Glob(r.Path(pattern))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		rel, err := filepath.Rel(r.Dir, m)
		if err != nil {
			return nil, err
		}
		out = append(out, "/"+filepath.ToSlash(rel))
	}
	sort.Strings(out)
	return out, nil
}

// Symlink makes guest path p a symlink to target, replacing whatever is there.
func (r *Root) Symlink(target, p string) error {
	full := r.Path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".tmp-link"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, full)
}

// Readlink reads a guest symlink.
func (r *Root) Readlink(p string) (string, error) {
	return os.Readlink(r.Path(p))
}
