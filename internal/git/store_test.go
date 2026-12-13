package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func storeGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newStoreRepo makes a repository with one commit and returns its root.
func newStoreRepo(t *testing.T) string {
	t.Helper()
	dir := canonicalPath(t, t.TempDir())
	main := filepath.Join(dir, "main")
	storeGit(t, dir, "init", "-q", main)
	storeGit(t, main, "commit", "-q", "--allow-empty", "-m", "init")
	return main
}

// gitCommonDir returns git's own answer for the repository's common folder.
func gitCommonDir(t *testing.T, dir string) string {
	t.Helper()
	p := storeGit(t, dir, "rev-parse", "--git-common-dir")
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return canonicalPath(t, p)
}

func assertStoreRoot(t *testing.T, start, want string) {
	t.Helper()
	got, err := StoreRoot(start)
	if err != nil {
		t.Fatalf("StoreRoot(%s): %v", start, err)
	}
	if got != want {
		t.Errorf("StoreRoot(%s) = %q, want %q", start, got, want)
	}
	r, err := OpenRepo(start)
	if err != nil {
		t.Fatal(err)
	}
	if r.StoreRoot() != want || r.StoreDir() != filepath.Join(want, StoreDirName) {
		t.Errorf("Repo.StoreRoot = %q, StoreDir = %q, want %q", r.StoreRoot(), r.StoreDir(), want)
	}
}

func TestStoreRoot_MainWorkingTree(t *testing.T) {
	main := newStoreRepo(t)
	sub := filepath.Join(main, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	assertStoreRoot(t, main, main)
	assertStoreRoot(t, sub, main)
}

func TestStoreRoot_LinkedWorktree(t *testing.T) {
	main := newStoreRepo(t)
	wt := filepath.Join(filepath.Dir(main), "wt")
	storeGit(t, main, "worktree", "add", "-q", wt)
	if got := filepath.Dir(gitCommonDir(t, wt)); got != main {
		t.Fatalf("git common dir parent = %q, want %q", got, main)
	}

	assertStoreRoot(t, wt, main)
	r, _ := OpenRepo(wt)
	if r.Root() != canonicalPath(t, wt) {
		t.Errorf("Root = %q, want the worktree %q", r.Root(), wt)
	}
}

// A worktree nested inside the main working tree still resolves to main.
func TestStoreRoot_NestedWorktree(t *testing.T) {
	main := newStoreRepo(t)
	wt := filepath.Join(main, ".claude", "worktrees", "x")
	storeGit(t, main, "worktree", "add", "-q", wt)
	assertStoreRoot(t, wt, main)
}

func TestStoreRoot_BareRepoWorktrees(t *testing.T) {
	dir := canonicalPath(t, t.TempDir())
	seed := newStoreRepo(t)
	bare := filepath.Join(dir, "repo.git")
	storeGit(t, dir, "clone", "-q", "--bare", seed, bare)
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	storeGit(t, bare, "worktree", "add", "-q", a)
	storeGit(t, bare, "worktree", "add", "-q", "-b", "other", b)
	if got := gitCommonDir(t, a); got != bare {
		t.Fatalf("git common dir = %q, want %q", got, bare)
	}

	assertStoreRoot(t, a, bare)
	assertStoreRoot(t, b, bare)
	// The worker reopens the store root itself.
	assertStoreRoot(t, bare, bare)
}

// A checkout whose git folder lives elsewhere (--separate-git-dir, as in
// submodules) is a main working tree: its store stays where it was.
func TestStoreRoot_SeparateGitDir(t *testing.T) {
	dir := canonicalPath(t, t.TempDir())
	wt := filepath.Join(dir, "wt")
	storeGit(t, dir, "init", "-q", "--separate-git-dir", filepath.Join(dir, "gitdir"), wt)
	assertStoreRoot(t, wt, wt)
}

// Git for Windows writes forward-slash paths, and newer Git can write
// relative ones; both resolve to the same folders.
func TestStoreRoot_PathFileForms(t *testing.T) {
	main := newStoreRepo(t)
	wt := filepath.Join(filepath.Dir(main), "wt")
	storeGit(t, main, "worktree", "add", "-q", wt)
	gitDir := filepath.Join(main, ".git", "worktrees", "wt")

	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write(filepath.Join(wt, ".git"), "gitdir: "+filepath.ToSlash(gitDir)+"\r\n")
	write(filepath.Join(gitDir, "commondir"), filepath.ToSlash(filepath.Join(main, ".git"))+"\r\n")
	assertStoreRoot(t, wt, main)

	rel, err := filepath.Rel(wt, gitDir)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(wt, ".git"), "gitdir: "+filepath.ToSlash(rel)+"\n")
	write(filepath.Join(gitDir, "commondir"), "../..\n")
	assertStoreRoot(t, wt, main)
}

// The hook script gate passes in every worktree of an enabled repository and
// in no worktree of a repository that is not enabled.
func TestHookEnabledGate(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	passes := func(dir string) bool {
		t.Helper()
		cmd := exec.Command(sh, "-c", hookEnabledGate+"\necho pass")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("gate in %s: %v\n%s", dir, err, out)
		}
		return strings.TrimSpace(string(out)) == "pass"
	}
	enable := func(root string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, StoreDirName), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, StoreDirName, "enabled"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	main := newStoreRepo(t)
	wt := filepath.Join(filepath.Dir(main), "wt")
	storeGit(t, main, "worktree", "add", "-q", wt)
	sub := filepath.Join(wt, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{main, wt, sub} {
		if passes(dir) {
			t.Errorf("gate passed in %s before enable", dir)
		}
	}
	enable(main)
	for _, dir := range []string{main, wt, sub} {
		if !passes(dir) {
			t.Errorf("gate blocked %s after enable", dir)
		}
	}

	dir := canonicalPath(t, t.TempDir())
	bare := filepath.Join(dir, "repo.git")
	storeGit(t, dir, "clone", "-q", "--bare", main, bare)
	bw := filepath.Join(dir, "bw")
	storeGit(t, bare, "worktree", "add", "-q", bw)
	if passes(bw) {
		t.Error("gate passed in a bare repository's worktree before enable")
	}
	enable(bare)
	if !passes(bw) {
		t.Error("gate blocked a bare repository's worktree after enable")
	}
}

func TestIsBareConfig(t *testing.T) {
	tests := []struct {
		config string
		want   bool
	}{
		{"[core]\n\tbare = true\n", true},
		{"[core]\n\tBare=yes ; comment\n", true},
		{"[core]\n\tbare = false\n", false},
		{"[remote \"origin\"]\n\tbare = true\n", false},
		{"", false},
	}
	for _, tt := range tests {
		path := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(path, []byte(tt.config), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := isBareConfig(path); got != tt.want {
			t.Errorf("isBareConfig(%q) = %v, want %v", tt.config, got, tt.want)
		}
	}
}
