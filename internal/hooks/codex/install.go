package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/semanticash/cli/internal/hooks"
	"github.com/semanticash/cli/internal/hooks/hookconfig"
)

// semanticaMarker identifies entries managed by Semantica.
const semanticaMarker = "semantica capture codex"

// hookLayout is Codex's hooks.json layout.
var hookLayout = hookconfig.Layout{Nested: true, CommandKey: "command", TimeoutKey: "timeout"}

// userHooks are the hooks installed in $CODEX_HOME/hooks.json. None runs
// before a tool.
func userHooks() []hookconfig.Hook {
	def := func(event, matcher, name string) hookconfig.Hook {
		return hookconfig.Hook{
			Event:   event,
			Matcher: matcher,
			Command: hooks.GuardedCommand(hooks.ManagedCommand, "capture codex "+name),
			Timeout: hooks.UserHookTimeout,
		}
	}
	return []hookconfig.Hook{
		def("SessionStart", "", "session-start"),
		def("UserPromptSubmit", "", "user-prompt-submit"),
		def("PostToolUse", "apply_patch|Bash|Write|Edit", "post-tool-use"),
		def("Stop", "", "stop"),
	}
}

// codexHomeDir returns $CODEX_HOME or ~/.codex.
func codexHomeDir() (string, error) {
	if env := os.Getenv("CODEX_HOME"); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".codex"), nil
}

func userHooksPath() (string, error) {
	home, err := codexHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "hooks.json"), nil
}

// InstallUserHooks merges Semantica's hooks into $CODEX_HOME/hooks.json.
// Codex asks the user to trust each new or changed hook in /hooks.
func (p *Provider) InstallUserHooks(ctx context.Context) (hooks.UserHookChange, error) {
	path, err := userHooksPath()
	if err != nil {
		return hooks.UserHookChange{}, err
	}
	return hookconfig.Install(ctx, path, hookLayout, semanticaMarker, userHooks())
}

// UninstallUserHooks removes Semantica's hooks from $CODEX_HOME/hooks.json.
func (p *Provider) UninstallUserHooks(ctx context.Context) (hooks.UserHookChange, error) {
	path, err := userHooksPath()
	if err != nil {
		return hooks.UserHookChange{}, err
	}
	return hookconfig.Uninstall(ctx, path, hookLayout, semanticaMarker)
}

// approveDetail is the step Codex needs after install.
const approveDetail = "approve the hooks with /hooks in Codex"

// UserHookStatus reports the user-level hooks and whether config.toml turns
// hooks off.
func (p *Provider) UserHookStatus(ctx context.Context) hooks.UserHookStatus {
	path, err := userHooksPath()
	if err != nil {
		return hooks.UserHookStatus{State: hooks.UserHooksError, Detail: err.Error()}
	}
	state, err := hookconfig.Status(path, hookLayout, semanticaMarker, userHooks())
	st := hooks.UserHookStatusFor(path, state, err)
	if st.State != hooks.UserHooksInstalled {
		return st
	}
	configPath := filepath.Join(filepath.Dir(path), "config.toml")
	if hooksTurnedOff(configPath) {
		st.State = hooks.UserHooksDisabled
		st.Detail = "[features] hooks = false in " + configPath
		return st
	}
	st.Detail = approveDetail
	return st
}

// hooksTurnedOff reports whether config.toml sets [features] hooks, or its
// older name codex_hooks, to false.
func hooksTurnedOff(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	doc, err := readConfigTOML(data)
	if err != nil {
		return false
	}
	features, _ := doc["features"].(map[string]any)
	for _, key := range []string{"hooks", "codex_hooks"} {
		if v, ok := features[key].(bool); ok && !v {
			return true
		}
	}
	return false
}

// RemoveRepoHooks removes the hooks earlier versions wrote into the
// repository's .codex/hooks.json.
func (p *Provider) RemoveRepoHooks(ctx context.Context, repoRoot string) (bool, error) {
	if repoRoot == "" {
		return false, errors.New("codex hooks require a repository path")
	}
	path := filepath.Join(repoRoot, ".codex", "hooks.json")
	if user, err := userHooksPath(); err == nil && hookconfig.SamePath(path, user) {
		return false, nil // a repository at the home folder
	}
	ch, err := hookconfig.Prune(ctx, path, hookLayout, semanticaMarker)
	return ch.Changed, err
}
