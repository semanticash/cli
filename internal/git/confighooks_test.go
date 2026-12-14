package git

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		in           string
		major, minor int
		ok           bool
	}{
		{"git version 2.56.1\n", 2, 56, true},
		{"git version 2.45.1.windows.1", 2, 45, true},
		{"git version 2.39.3 (Apple Git-145)", 2, 39, true},
		{"git version 3.0.0", 3, 0, true},
		{"not git", 0, 0, false},
	} {
		major, minor, ok := ParseVersion(tc.in)
		if major != tc.major || minor != tc.minor || ok != tc.ok {
			t.Errorf("ParseVersion(%q) = %d, %d, %v", tc.in, major, minor, ok)
		}
	}
}

// isolateGlobalConfig points git's global config at a temp file.
func isolateGlobalConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", path)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return path
}

// fakeSemantica puts a semantica on PATH that logs its arguments to the
// returned file and exits with code.
func fakeSemantica(t *testing.T, code string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in for semantica")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\nexit " + code + "\n"
	if err := os.WriteFile(filepath.Join(bin, "semantica"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// The hook command passes git's arguments through and never fails, whether
// semantica fails or is missing. Git runs it as sh -c '<command> "$@"'.
func TestConfigHookCommandNeverBlocks(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	pcm := ConfigHookCommand(GitHooks[0])
	run := func(path string) error {
		return runHookCommand(sh, pcm, path, ".git/COMMIT_EDITMSG", "commit", "HEAD")
	}

	log := fakeSemantica(t, "1")
	if err := run(os.Getenv("PATH")); err != nil {
		t.Errorf("failing semantica blocked the hook: %v", err)
	}
	if got := strings.TrimSpace(readLog(t, log)); got != "hook prepare-commit-msg .git/COMMIT_EDITMSG commit HEAD" {
		t.Errorf("semantica got %q", got)
	}
	for _, h := range GitHooks {
		if err := runHookCommand(sh, ConfigHookCommand(h), t.TempDir()); err != nil {
			t.Errorf("%s with semantica missing: %v", h.Name, err)
		}
	}
}

// runHookCommand runs a hook command the way git does, with PATH set to path,
// and fails on a non-zero exit or any output.
func runHookCommand(sh, command, path string, args ...string) error {
	if len(args) > 0 {
		command += ` "$@"`
	}
	cmd := exec.Command(sh, append([]string{"-c", command, command}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+path)
	// A missing binary must not print "not found" into the commit output.
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		return fmt.Errorf("err=%v output=%q", err, out)
	}
	return nil
}

func TestInstallAndUninstallGlobalHooks(t *testing.T) {
	path := isolateGlobalConfig(t)
	ctx := context.Background()

	if GlobalHooksInstalled(ctx) {
		t.Fatal("hooks reported before install")
	}
	for range 2 {
		if err := InstallGlobalHooks(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !GlobalHooksInstalled(ctx) {
		t.Fatal("hooks not reported after install")
	}
	data, _ := os.ReadFile(path)
	if strings.Count(string(data), `[hook "semantica-prepare-commit-msg"]`) != 1 || strings.Contains(string(data), "hooksPath") {
		t.Errorf("unexpected global config:\n%s", data)
	}

	if removed, err := UninstallGlobalHooks(ctx); err != nil || !removed {
		t.Fatalf("uninstall: removed=%v err=%v", removed, err)
	}
	if removed, err := UninstallGlobalHooks(ctx); err != nil || removed {
		t.Fatalf("second uninstall: removed=%v err=%v", removed, err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "semantica") {
		t.Errorf("entries left after uninstall:\n%s", data)
	}
}

// requireConfigHooks skips when git cannot run hooks from config, unless
// SEMANTICA_REQUIRE_CONFIG_HOOKS=1 makes that a failure.
func requireConfigHooks(t *testing.T) {
	t.Helper()
	ok, version, err := SupportsConfigHooks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		return
	}
	if os.Getenv("SEMANTICA_REQUIRE_CONFIG_HOOKS") == "1" {
		t.Fatalf("%s cannot run git hooks from config (2.54 or later needed)", version)
	}
	t.Skipf("%s cannot run git hooks from config (2.54 or later needed)", version)
}

// A real commit runs both global hooks with git's arguments, and an amend
// passes "commit HEAD".
func TestGlobalHooksRunOnCommit(t *testing.T) {
	isolateGlobalConfig(t)
	requireConfigHooks(t)
	log := fakeSemantica(t, "0")
	if err := InstallGlobalHooks(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := newStoreRepo(t)
	for _, args := range [][]string{
		{"commit", "-q", "--allow-empty", "-m", "one"},
		{"commit", "-q", "--amend", "--no-edit", "--allow-empty"},
	} {
		// Unlike storeGit, keep the isolated global config with the hooks.
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	want := "hook prepare-commit-msg .git/COMMIT_EDITMSG message\nhook post-commit\n" +
		"hook prepare-commit-msg .git/COMMIT_EDITMSG commit HEAD\nhook post-commit\n"
	if got := readLog(t, log); got != want {
		t.Errorf("hook calls:\n%s\nwant:\n%s", got, want)
	}
}

func TestFallbackHooksInstallOnceAndRestoreUserHook(t *testing.T) {
	orig := supportsConfigHooks
	t.Cleanup(func() { supportsConfigHooks = orig })
	supportsConfigHooks = func(context.Context) (bool, string, error) { return false, "git version 2.39.3", nil }

	repo, hooksDir := newHookTestRepo(t)
	dir := repo.Root()
	if err := os.MkdirAll(filepath.Join(dir, StoreDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	userHook := "#!/bin/sh\necho user\n"
	if err := os.WriteFile(filepath.Join(hooksDir, "post-commit"), []byte(userHook), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if err := EnsureFallbackHooks(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if HookMode(dir) != HookModeFallback {
		t.Fatalf("mode = %q", HookMode(dir))
	}
	for _, h := range GitHooks {
		if data, _ := os.ReadFile(filepath.Join(hooksDir, h.Name)); !strings.Contains(string(data), semanticaHookMarker) {
			t.Errorf("%s not installed", h.Name)
		}
	}

	// Removed hooks stay removed: capture does not add them again.
	if removed, err := RemoveFallbackHooks(ctx, dir, HookModeOff); err != nil || !removed {
		t.Fatalf("remove: removed=%v err=%v", removed, err)
	}
	if HookMode(dir) != HookModeOff {
		t.Errorf("mode after removal = %q, want off", HookMode(dir))
	}
	if _, err := os.Stat(filepath.Join(hooksDir, "prepare-commit-msg")); !os.IsNotExist(err) {
		t.Errorf("prepare-commit-msg left behind (stat err=%v)", err)
	}
	if data, _ := os.ReadFile(filepath.Join(hooksDir, "post-commit")); string(data) != userHook {
		t.Errorf("user post-commit hook not restored:\n%s", data)
	}
	if err := EnsureFallbackHooks(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(hooksDir, "prepare-commit-msg")); !os.IsNotExist(err) {
		t.Error("hooks added again after uninstall")
	}
}

// With a git that runs global hooks, capture installs nothing in the repo.
func TestFallbackHooksSkippedOnNewGit(t *testing.T) {
	orig := supportsConfigHooks
	t.Cleanup(func() { supportsConfigHooks = orig })
	supportsConfigHooks = func(context.Context) (bool, string, error) { return true, "git version 2.56.1", nil }

	repo, hooksDir := newHookTestRepo(t)
	if err := os.MkdirAll(filepath.Join(repo.Root(), StoreDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsureFallbackHooks(context.Background(), repo.Root()); err != nil {
		t.Fatal(err)
	}
	if HookMode(repo.Root()) != HookModeConfig {
		t.Errorf("mode = %q", HookMode(repo.Root()))
	}
	for _, h := range GitHooks {
		if _, err := os.Stat(filepath.Join(hooksDir, h.Name)); !os.IsNotExist(err) {
			t.Errorf("%s installed in the repository (stat err=%v)", h.Name, err)
		}
	}
}
