package broker

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// newRepoWithWorktree makes a repository with a linked worktree beside it and
// returns both canonical roots.
func newRepoWithWorktree(t *testing.T) (main, wt string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, wt = filepath.Join(dir, "main"), filepath.Join(dir, "wt")
	run := func(cwd string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(dir, "init", "-q", main)
	run(main, "commit", "-q", "--allow-empty", "-m", "init")
	run(main, "worktree", "add", "-q", wt)
	return main, wt
}

func TestRouteEvents_LinkedWorktreeRoutesToMain(t *testing.T) {
	main, wt := newRepoWithWorktree(t)
	other := filepath.Join(filepath.Dir(main), "other")
	repos := []RegisteredRepo{makeRepo(main), makeRepo(other)}
	path := filepath.Join(wt, "src", "new.go") // need not exist yet

	matches := RouteEvents([]RawEvent{makeEvent("e1", []string{path})}, repos)
	if len(matches) != 1 || matches[0].Repo.CanonicalPath != main {
		t.Fatalf("matches = %+v, want one match for %s", matches, main)
	}
	if got := matches[0].Events[0].FilePaths[0]; got != path {
		t.Errorf("event path = %q, want the worktree path %q", got, path)
	}
	if r := DeepestActiveRepo(wt, repos); r == nil || r.CanonicalPath != main {
		t.Errorf("DeepestActiveRepo(worktree) = %+v, want %s", r, main)
	}
	if !PathInRepoOrWorktree(path, main) {
		t.Error("worktree path not owned by the main repository")
	}
	if PathInRepoOrWorktree(path, other) || PathBelongsToRepo(path, main) {
		t.Error("worktree path owned by the wrong repository, or by plain prefix")
	}
}

// A worktree of a repository that is not in the list routes nowhere.
func TestRouteEvents_WorktreeOfUnlistedRepo(t *testing.T) {
	_, wt := newRepoWithWorktree(t)
	repos := []RegisteredRepo{makeRepo("/workspace/cli")}
	if matches := RouteEvents([]RawEvent{makeEvent("e1", []string{filepath.Join(wt, "a.go")})}, repos); len(matches) != 0 {
		t.Errorf("matches = %+v, want none", matches)
	}
}
