package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/semanticash/cli/internal/platform"
)

// Git runs hooks defined in config (hook.<name>.command) from 2.54 on.
const configHooksMinMajor, configHooksMinMinor = 2, 54

// GitHooks are the git hooks Semantica runs, globally or in one repository.
var GitHooks = []HookInstallOptions{
	{Name: "prepare-commit-msg", Subcommand: "prepare-commit-msg", PassArgs: true},
	{Name: "post-commit", Subcommand: "post-commit"},
}

// A file in a repository's store records how its git hooks are set up.
const hookModeFile = "git-hooks"

// Hook modes: hooks installed in the repository, hooks left to the global
// config, or hooks removed by uninstall and not to be added again.
const (
	HookModeFallback = "fallback"
	HookModeConfig   = "config"
	HookModeOff      = "off"
)

var gitVersionPattern = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

// ParseVersion reads major and minor from `git --version` output such as
// "git version 2.45.1.windows.1" or "git version 2.39.3 (Apple Git-145)".
func ParseVersion(out string) (major, minor int, ok bool) {
	m := gitVersionPattern.FindStringSubmatch(strings.TrimSpace(out))
	if m == nil {
		return 0, 0, false
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, true
}

// Version returns the output of `git --version`, trimmed.
func Version(ctx context.Context) (string, error) {
	out, err := globalGit(ctx, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("git --version: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// SupportsConfigHooks reports whether the installed git runs hooks defined in
// its config, along with the version it found.
func SupportsConfigHooks(ctx context.Context) (bool, string, error) {
	v, err := Version(ctx)
	if err != nil {
		return false, "", err
	}
	major, minor, ok := ParseVersion(v)
	if !ok {
		return false, v, fmt.Errorf("unrecognized git version %q", v)
	}
	return major > configHooksMinMajor || (major == configHooksMinMajor && minor >= configHooksMinMinor), v, nil
}

// supportsConfigHooks is a test seam for the git version check.
var supportsConfigHooks = SupportsConfigHooks

// ConfigHookCommand is the shell command the global hook.<name>.command runs.
// Git appends "$@" when the hook has arguments. A missing semantica binary
// or a failing hook never blocks the commit.
func ConfigHookCommand(opts HookInstallOptions) string {
	args := ""
	if opts.PassArgs {
		args = ` "$@"`
	}
	return fmt.Sprintf(`semantica_hook() { command -v semantica >/dev/null 2>&1 || return 0; semantica hook %s%s%s || true; }; semantica_hook`,
		opts.Subcommand, args, hookOutputRedirect(opts.Name, opts.Subcommand))
}

func configHookSection(opts HookInstallOptions) string { return "hook.semantica-" + opts.Name }

// InstallGlobalHooks writes Semantica's hooks into the global git config.
func InstallGlobalHooks(ctx context.Context) error {
	for _, h := range GitHooks {
		section := configHookSection(h)
		// Command first, so git never sees an event without its command.
		if err := setGlobal(ctx, section+".command", ConfigHookCommand(h)); err != nil {
			return err
		}
		if err := setGlobal(ctx, section+".event", h.Name); err != nil {
			return err
		}
	}
	return nil
}

// UninstallGlobalHooks removes Semantica's hooks from the global git config
// and reports whether any were present.
func UninstallGlobalHooks(ctx context.Context) (bool, error) {
	removed := false
	for _, h := range GitHooks {
		section := configHookSection(h)
		if getGlobal(ctx, section+".command") == "" && getGlobal(ctx, section+".event") == "" {
			continue
		}
		if out, err := globalGit(ctx, "config", "--global", "--remove-section", section).CombinedOutput(); err != nil {
			return removed, fmt.Errorf("remove %s from global git config: %w: %s", section, err, bytes.TrimSpace(out))
		}
		removed = true
	}
	return removed, nil
}

// GlobalHooksInstalled reports whether the global git config holds every
// Semantica hook in its current form.
func GlobalHooksInstalled(ctx context.Context) bool {
	for _, h := range GitHooks {
		section := configHookSection(h)
		if getGlobal(ctx, section+".command") != ConfigHookCommand(h) || getGlobal(ctx, section+".event") != h.Name {
			return false
		}
	}
	return true
}

func setGlobal(ctx context.Context, key, value string) error {
	if out, err := globalGit(ctx, "config", "--global", key, value).CombinedOutput(); err != nil {
		return fmt.Errorf("set %s in global git config: %w: %s", key, err, bytes.TrimSpace(out))
	}
	return nil
}

func getGlobal(ctx context.Context, key string) string {
	out, err := globalGit(ctx, "config", "--global", "--get", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(out), "\n")
}

// globalGit runs git outside any repository, so only global config applies.
func globalGit(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = os.TempDir()
	platform.HideWindow(cmd)
	return cmd
}

// HookMode returns the repository's hook mode, or "" when not yet checked.
func HookMode(repoPath string) string {
	semDir, err := StoreDir(repoPath)
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(semDir, hookModeFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// SetHookMode records the repository's hook mode; "" clears it.
func SetHookMode(repoPath, mode string) error {
	semDir, err := StoreDir(repoPath)
	if err != nil {
		return err
	}
	path := filepath.Join(semDir, hookModeFile)
	if mode == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(path, []byte(mode+"\n"), 0o644)
}

// EnsureFallbackHooks installs Semantica's git hooks in the repository when
// the installed git cannot run them from the global config. It checks once
// per repository and records the outcome in the store.
func EnsureFallbackHooks(ctx context.Context, repoPath string) error {
	if HookMode(repoPath) != "" {
		return nil
	}
	supported, _, err := supportsConfigHooks(ctx)
	if err != nil {
		return err
	}
	if supported {
		return SetHookMode(repoPath, HookModeConfig)
	}
	repo, err := OpenRepo(repoPath)
	if err != nil {
		return err
	}
	for _, h := range GitHooks {
		if err := repo.InstallSemanticaHook(ctx, h); err != nil {
			return fmt.Errorf("install %s hook: %w", h.Name, err)
		}
	}
	return SetHookMode(repoPath, HookModeFallback)
}

// RemoveFallbackHooks removes the git hooks EnsureFallbackHooks installed in
// the repository, restoring any user hook a wrapper preserved, then records
// next as the hook mode. It reports whether any hooks were removed.
func RemoveFallbackHooks(ctx context.Context, repoPath, next string) (bool, error) {
	removed := false
	if HookMode(repoPath) == HookModeFallback {
		repo, err := OpenRepo(repoPath)
		if err != nil {
			return false, err
		}
		for _, h := range GitHooks {
			if err := repo.removeSemanticaHook(ctx, h.Name); err != nil {
				return false, err
			}
		}
		removed = true
	}
	return removed, SetHookMode(repoPath, next)
}

// removeSemanticaHook deletes a Semantica hook script, or puts back the user
// hook a Semantica wrapper preserved. Other hooks are left alone.
func (r *Repo) removeSemanticaHook(ctx context.Context, name string) error {
	hooksDir, err := r.HooksDir(ctx)
	if err != nil {
		return err
	}
	path := filepath.Join(hooksDir, name)
	existing, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s hook: %w", name, err)
	}
	if !bytes.Contains(existing, []byte(semanticaHookMarker)) {
		return nil
	}
	if user := parsePreservedUserHook(existing); user != "" {
		if !isValidPreservedHookName(user, name) {
			return fmt.Errorf("hook %s is a damaged or hand-edited Semantica wrapper; inspect %s manually", name, path)
		}
		preserved := filepath.Join(hooksDir, user)
		if _, err := os.Stat(preserved); err == nil {
			return platform.ReplaceFile(preserved, path)
		}
	}
	return os.Remove(path)
}
