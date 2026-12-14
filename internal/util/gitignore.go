package util

import (
	"os"
	"path/filepath"
	"strings"
)

// EnsureIgnoreEntries appends any missing entries to the ignore file at path
// (such as a repository's info/exclude) under a "# Semantica" section,
// creating the file and its folder when needed. Entries that already appear
// (with or without a trailing slash for directories) are skipped.
func EnsureIgnoreEntries(path string, entries []string) error {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	existing := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		existing[strings.TrimSpace(line)] = true
	}

	var missing []string
	for _, e := range entries {
		trimmed := strings.TrimSuffix(e, "/")
		if !existing[e] && !existing[trimmed] {
			missing = append(missing, e)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	section := "# Semantica\n" + strings.Join(missing, "\n") + "\n"
	switch {
	case len(data) == 0:
	case strings.HasSuffix(string(data), "\n"):
		section = "\n" + section
	default:
		section = "\n\n" + section
	}
	_, err = f.WriteString(section)
	return err
}
