//go:build e2e

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// scratchDir returns a canonical temp folder that tolerates the background
// worker still writing when the test ends (see initGitRepo).
func scratchDir(t *testing.T) string {
	t.Helper()
	raw, err := os.MkdirTemp("", "e2e-wt-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(raw) })
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		return resolved
	}
	return raw
}

// addWorktree creates a linked worktree on a new branch and returns its path.
func addWorktree(t *testing.T, env []string, repo, branch string) string {
	t.Helper()
	wt := filepath.Join(scratchDir(t), branch)
	runGit(t, env, repo, "worktree", "add", "-q", "-b", branch, wt)
	return wt
}

func assertNoStore(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".semantica")); err == nil {
		t.Errorf("%s has its own .semantica store", dir)
	}
}

// A commit in a linked worktree gets a trailer and a checkpoint in the main
// repository's store, and the worktree gets no store of its own.
func TestLinkedWorktreeCommitUsesMainStore(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	wt := addWorktree(t, env, dir, "feature")

	sha := commitFile(t, env, wt, "feature.txt", "f\n", "add feature")

	id := oneSessionID(t, env, wt)
	if got := checkpointForCommit(t, env, dir, sha); got != id {
		t.Errorf("main store checkpoint for worktree commit = %q, want %s", got, id)
	}
	if got := checkpointForCommit(t, env, wt, sha); got != id {
		t.Errorf("list from the worktree = %q, want %s", got, id)
	}
	assertNoStore(t, wt)
}

// Two worktrees committing at the same moment get distinct IDs, each linked
// to its own commit.
func TestConcurrentWorktreeCommitsGetDistinctIDs(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	wts := []string{addWorktree(t, env, dir, "a"), addWorktree(t, env, dir, "b")}
	for i, wt := range wts {
		writeFile(t, wt, "file.txt", strings.Repeat("x", i+1)+"\n")
		runGit(t, env, wt, "add", "file.txt")
	}

	var wg sync.WaitGroup
	errs := make([]error, len(wts))
	outs := make([][]byte, len(wts))
	for i, wt := range wts {
		wg.Add(1)
		go func(i int, wt string) {
			defer wg.Done()
			cmd := exec.Command("git", "commit", "-q", "-m", "concurrent")
			cmd.Dir = wt
			cmd.Env = env
			outs[i], errs[i] = cmd.CombinedOutput()
		}(i, wt)
	}
	wg.Wait()

	seen := map[string]bool{}
	for i, wt := range wts {
		if errs[i] != nil {
			t.Fatalf("commit in %s: %v\n%s", wt, errs[i], outs[i])
		}
		id := oneSessionID(t, env, wt)
		if seen[id] {
			t.Errorf("worktrees share session id %s", id)
		}
		seen[id] = true
		if got := checkpointForCommit(t, env, dir, head(t, env, wt)); got != id {
			t.Errorf("checkpoint for %s = %q, want %s", wt, got, id)
		}
	}
}

// enable inside a linked worktree enables the main repository.
func TestEnableInWorktreeEnablesMainRepo(t *testing.T) {
	dir, env := initGitRepo(t)
	wt := addWorktree(t, env, dir, "feature")

	runSem(t, env, wt, "enable")

	assertNoStore(t, wt)
	if _, err := os.Stat(filepath.Join(dir, ".semantica", "enabled")); err != nil {
		t.Fatalf("main repository not enabled: %v", err)
	}
	sha := commitFile(t, env, dir, "main.txt", "m\n", "main change")
	if got := checkpointForCommit(t, env, dir, sha); got != oneSessionID(t, env, dir) {
		t.Errorf("main commit checkpoint = %q", got)
	}
}

// A bare repository with two worktrees keeps one store in its git folder.
func TestBareRepoWorktreesShareStore(t *testing.T) {
	seed, env := initGitRepo(t)
	root := scratchDir(t)
	bare := filepath.Join(root, "repo.git")
	runGit(t, env, root, "clone", "-q", "--bare", seed, bare)
	// A clone does not copy the seed's local identity; its worktrees share this config.
	runGit(t, env, bare, "config", "user.name", "E2E Test")
	runGit(t, env, bare, "config", "user.email", "e2e@test.local")
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	runGit(t, env, bare, "worktree", "add", "-q", "-b", "wa", a)
	runGit(t, env, bare, "worktree", "add", "-q", "-b", "wb", b)

	runSem(t, env, a, "enable")
	if _, err := os.Stat(filepath.Join(bare, ".semantica", "enabled")); err != nil {
		t.Fatalf("bare repository store not enabled: %v", err)
	}

	for _, wt := range []string{a, b} {
		sha := commitFile(t, env, wt, "f.txt", filepath.Base(wt)+"\n", "commit in "+filepath.Base(wt))
		id := oneSessionID(t, env, wt)
		if got := checkpointForCommit(t, env, b, sha); got != id {
			t.Errorf("checkpoint for %s commit = %q, want %s", filepath.Base(wt), got, id)
		}
		assertNoStore(t, wt)
	}
}
