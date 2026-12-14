package hookconfig

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/semanticash/cli/internal/platform"
)

// BackupSuffix names the copy of a config file saved before Semantica edits it.
const BackupSuffix = ".semantica-backup"

// Change reports what an edit did to one file.
type Change struct {
	Path    string `json:"path"`
	Changed bool   `json:"changed"`
	Backup  string `json:"backup,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

// Install writes want into the file at path. The previous file, if any, is
// copied to path+BackupSuffix first. An unchanged file is not rewritten.
func Install(ctx context.Context, path string, l Layout, marker string, want []Hook) (Change, error) {
	ch := Change{Path: path}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return ch, fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	err := platform.WithFileLock(ctx, path, func() error {
		current, err := readOptional(path)
		if err != nil {
			return err
		}
		next, err := Apply(current, l, marker, want)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if next == nil {
			return nil
		}
		if current != nil {
			if ch.Backup, err = backup(path, current); err != nil {
				return err
			}
		}
		if err := platform.WriteFileAtomic(path, next, 0o644); err != nil {
			return err
		}
		ch.Changed = true
		return nil
	})
	return ch, err
}

// Uninstall removes Semantica's hooks from the file at path, deleting the
// file when nothing else is left. The previous file is backed up. A missing
// file is not an error.
func Uninstall(ctx context.Context, path string, l Layout, marker string) (Change, error) {
	return remove(ctx, path, l, marker, true)
}

// Prune is Uninstall without a backup, for config files inside a
// repository, where a backup would show up as an untracked file.
func Prune(ctx context.Context, path string, l Layout, marker string) (Change, error) {
	return remove(ctx, path, l, marker, false)
}

func remove(ctx context.Context, path string, l Layout, marker string, keepBackup bool) (Change, error) {
	ch := Change{Path: path}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return ch, nil
	}
	err := platform.WithFileLock(ctx, path, func() error {
		current, err := readOptional(path)
		if err != nil || current == nil {
			return err
		}
		next, empty, err := Remove(current, l, marker)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if next == nil {
			return nil
		}
		if keepBackup {
			if ch.Backup, err = backup(path, current); err != nil {
				return err
			}
		}
		ch.Changed = true
		if empty {
			ch.Deleted = true
			return os.Remove(path)
		}
		return platform.WriteFileAtomic(path, next, 0o644)
	})
	return ch, err
}

// SamePath reports whether a and b name the same file, following symlinks
// in their folders.
func SamePath(a, b string) bool {
	canon := func(p string) string {
		p = filepath.Clean(p)
		if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
			return filepath.Join(dir, filepath.Base(p))
		}
		return p
	}
	return canon(a) == canon(b)
}

// Status compares the file at path with want. A missing file is Missing.
func Status(path string, l Layout, marker string, want []Hook) (State, error) {
	data, err := readOptional(path)
	if err != nil {
		return Missing, err
	}
	return Compare(data, l, marker, want)
}

func readOptional(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

// backup copies data next to path with the file's permissions.
func backup(path string, data []byte) (string, error) {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	dst := path + BackupSuffix
	if err := platform.WriteFileAtomic(dst, data, mode); err != nil {
		return "", fmt.Errorf("back up %s: %w", path, err)
	}
	// WriteFileAtomic keeps an existing backup's mode; match the source.
	if err := os.Chmod(dst, mode); err != nil {
		return "", fmt.Errorf("back up %s: %w", path, err)
	}
	return dst, nil
}
