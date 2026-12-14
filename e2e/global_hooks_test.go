//go:build e2e

package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The global hooks link commits only in enabled repositories, never block a
// commit when semantica is missing, and uninstall removes them.
func TestGlobalHooksInstallAndUninstall(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	runSemRaw(t, env, dir, nil, "install") // idempotent

	// An unlisted repository on the same machine is left alone.
	other := filepath.Join(scratchDir(t), "other")
	runGit(t, env, filepath.Dir(other), "init", "-q", other)
	runGit(t, env, other, "config", "user.name", "E2E Test")
	runGit(t, env, other, "config", "user.email", "e2e@test.local")
	commitFile(t, env, other, "a.txt", "a\n", "unlisted")
	if ids := sessionTrailers(t, env, other); len(ids) != 0 {
		t.Errorf("unlisted repo commit got trailers %q", ids)
	}
	if _, err := os.Stat(filepath.Join(other, ".semantica")); !os.IsNotExist(err) {
		t.Errorf("unlisted repo got a store (stat err=%v)", err)
	}

	// Without semantica on PATH the commit still succeeds.
	noBin := withoutSemanticaOnPath(env)
	commitFile(t, noBin, dir, "b.txt", "b\n", "no binary")

	sha := commitFile(t, env, dir, "c.txt", "c\n", "with hooks")
	if got := checkpointForCommit(t, env, dir, sha); got == "" {
		t.Error("commit not linked while hooks installed")
	}

	runSemRaw(t, env, dir, nil, "uninstall")
	list := exec.Command("git", "config", "--global", "--get-regexp", `^hook\.`)
	list.Env = env
	if out, err := list.Output(); err == nil || strings.TrimSpace(string(out)) != "" {
		t.Errorf("global hook entries left (err=%v):\n%s", err, out)
	}
	commitFile(t, env, dir, "d.txt", "d\n", "after uninstall")
	if ids := sessionTrailers(t, env, dir); len(ids) != 0 {
		t.Errorf("commit after uninstall got trailers %q", ids)
	}
}

// withoutSemanticaOnPath returns env with a PATH that has git but no semantica.
func withoutSemanticaOnPath(env []string) []string {
	binDir := filepath.Dir(semBinary)
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok {
			var keep []string
			for _, p := range filepath.SplitList(path) {
				if p != binDir {
					keep = append(keep, p)
				}
			}
			kv = "PATH=" + strings.Join(keep, string(os.PathListSeparator))
		}
		out = append(out, kv)
	}
	return out
}

// With Git older than 2.54, the first capture in an enabled repository adds
// the hooks to it. Runs only where the git on PATH is that old.
func TestFallbackHooksOnOldGit(t *testing.T) {
	out, err := exec.Command("git", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(out), "git version %d.%d", &major, &minor); err != nil {
		t.Fatal(err)
	}
	if major > 2 || (major == 2 && minor >= 54) {
		t.Skipf("%s runs global hooks; the fallback needs an older git", strings.TrimSpace(string(out)))
	}

	dir, env := initGitRepo(t)
	claudeDir := filepath.Join(scratchDir(t), "claude")
	env = withEnv(env, "CLAUDE_CONFIG_DIR="+claudeDir)
	runSemRaw(t, env, dir, nil, "install")
	runSem(t, env, dir, "enable")
	hook := filepath.Join(dir, ".git", "hooks", "prepare-commit-msg")
	if _, err := os.Stat(hook); !os.IsNotExist(err) {
		t.Fatalf("hook present before capture (stat err=%v)", err)
	}

	claudeTurn(t, env, dir, claudeDir, "sess-fallback", filepath.Join(dir, "x.go"))
	if _, err := os.Stat(hook); err != nil {
		t.Fatalf("capture did not add the hook: %v", err)
	}
	commitFile(t, env, dir, "y.txt", "y\n", "with fallback")
	oneSessionID(t, env, dir)

	runSemRaw(t, env, dir, nil, "uninstall")
	if _, err := os.Stat(hook); !os.IsNotExist(err) {
		t.Errorf("uninstall left the hook (stat err=%v)", err)
	}
	claudeTurn(t, env, dir, claudeDir, "sess-fallback-2", filepath.Join(dir, "z.go"))
	if _, err := os.Stat(hook); !os.IsNotExist(err) {
		t.Error("capture added the hook again after uninstall")
	}
}
