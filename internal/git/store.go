package git

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// StoreDirName is the folder that holds a repository's Semantica data.
const StoreDirName = ".semantica"

// StoreRoot returns the path that identifies the repository containing start.
// Its .semantica folder is the repository's store, and the same path keys the
// repository's database row and its entry in the repo list.
//
// For a main working tree this is the working tree itself. A linked worktree
// resolves to its main working tree, or to the common git folder of a bare
// repository, so every worktree shares one store.
//
// The result matches what `git rev-parse --git-common-dir` resolves, read from
// the .git and commondir files directly so hooks start no extra git process.
func StoreRoot(start string) (string, error) {
	root, err := findGitRoot(start)
	if err != nil {
		if bare, ok := bareGitDir(start); ok {
			return bare, nil
		}
		return "", err
	}
	return storeRootFor(root), nil
}

// StoreDir returns the store folder of the repository containing start.
func StoreDir(start string) (string, error) {
	root, err := StoreRoot(start)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, StoreDirName), nil
}

// storeRootFor maps a working tree root to its repository's store root.
func storeRootFor(worktree string) string {
	common, linked := commonDirFor(worktree)
	if !linked {
		return worktree
	}
	if filepath.Base(common) == ".git" {
		main := filepath.Dir(common)
		if st, err := os.Stat(filepath.Join(main, ".git")); err == nil && st.IsDir() {
			return canonical(main)
		}
	}
	if isBareConfig(filepath.Join(common, "config")) {
		return canonical(common)
	}
	// A linked worktree of a repository whose main working tree keeps its git
	// folder elsewhere: the main working tree is not recorded, so the
	// worktree stays its own repository.
	return worktree
}

// commonDirFor returns the common git folder of a linked worktree and true,
// or false for a main working tree.
// CommonDir returns the git folder shared by every worktree of the repository
// whose working tree top is worktree, reading git's files without running git.
// It returns "" when worktree has no readable .git.
func CommonDir(worktree string) string {
	if common, linked := commonDirFor(worktree); linked {
		return common
	}
	dotgit := filepath.Join(worktree, ".git")
	st, err := os.Stat(dotgit)
	if err != nil {
		return ""
	}
	if st.IsDir() {
		return dotgit
	}
	// A submodule or --separate-git-dir checkout: its git folder is its own.
	gitDir, err := readPathFile(dotgit, "gitdir:")
	if err != nil {
		return ""
	}
	return gitDir
}

func commonDirFor(worktree string) (string, bool) {
	dotgit := filepath.Join(worktree, ".git")
	st, err := os.Stat(dotgit)
	if err != nil || st.IsDir() {
		return "", false
	}
	gitDir, err := readPathFile(dotgit, "gitdir:")
	if err != nil {
		return "", false
	}
	// Only linked worktrees have a commondir file; a submodule or a
	// --separate-git-dir checkout is a main working tree.
	common, err := readPathFile(filepath.Join(gitDir, "commondir"), "")
	if err != nil {
		return "", false
	}
	return common, true
}

// readPathFile reads a one-line path file such as .git ("gitdir: <path>") or
// commondir ("<path>"). A relative path is resolved against the file's folder.
// Git for Windows writes forward slashes, which are converted.
func readPathFile(path, prefix string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), prefix))
	if line == "" {
		return "", os.ErrNotExist
	}
	p := filepath.FromSlash(line)
	if !filepath.IsAbs(p) {
		p = filepath.Join(filepath.Dir(path), p)
	}
	return filepath.Clean(p), nil
}

// bareGitDir reports whether dir is a bare repository's git folder, as a
// store root resolved from a bare repository's worktree is.
func bareGitDir(dir string) (string, bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(abs, "HEAD")); err != nil {
		return "", false
	}
	if !isBareConfig(filepath.Join(abs, "config")) {
		return "", false
	}
	return canonical(abs), true
}

// isBareConfig reports whether a git config file sets core.bare to true.
func isBareConfig(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	section := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			name, _, _ := strings.Cut(strings.Trim(line, "[]"), " ")
			section = strings.ToLower(strings.TrimSpace(name))
			continue
		}
		if section != "core" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "bare") {
			continue
		}
		value, _, _ = strings.Cut(value, "#")
		value, _, _ = strings.Cut(value, ";")
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true", "yes", "on", "1":
			return true
		default:
			return false
		}
	}
	return false
}

func canonical(p string) string {
	if c, err := filepath.EvalSymlinks(p); err == nil {
		return c
	}
	return p
}
