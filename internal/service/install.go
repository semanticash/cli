package service

import (
	"context"
	"fmt"
	"os"

	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/git"
	"github.com/semanticash/cli/internal/hooks"
)

// InstallResult reports what `semantica install` set up.
type InstallResult struct {
	GitVersion string `json:"git_version"`
	// GlobalHooks is true when the hooks are in the global git config.
	GlobalHooks bool `json:"global_hooks"`
	// FallbacksRemoved lists repositories whose own hooks were removed because
	// the global ones replace them.
	FallbacksRemoved []string `json:"fallbacks_removed,omitempty"`
}

// UninstallResult reports what `semantica uninstall` removed.
type UninstallResult struct {
	GlobalHooksRemoved bool     `json:"global_hooks_removed"`
	FallbacksRemoved   []string `json:"fallbacks_removed,omitempty"`
}

// InstallGitHooks sets up Semantica's git hooks for every repository on the
// machine: in the global git config on Git 2.54 or later. Older Git gets
// nothing global; capture adds the hooks to each enabled repository instead.
func InstallGitHooks(ctx context.Context) (*InstallResult, error) {
	supported, version, err := git.SupportsConfigHooks(ctx)
	if err != nil {
		return nil, err
	}
	res := &InstallResult{GitVersion: version}
	repos := registeredRepos(ctx)
	if !supported {
		// Let capture add the hooks again where uninstall removed them.
		for _, r := range repos {
			if git.HookMode(r.Path) == git.HookModeOff {
				if err := git.SetHookMode(r.Path, ""); err != nil {
					fmt.Fprintf(os.Stderr, "semantica: warning: %s: %v\n", r.Path, err)
				}
			}
		}
		return res, nil
	}
	if err := git.InstallGlobalHooks(ctx); err != nil {
		return nil, err
	}
	res.GlobalHooks = true
	// A repository's own hooks would run a second time next to the global ones.
	for _, r := range repos {
		removed, err := git.RemoveFallbackHooks(ctx, r.Path, git.HookModeConfig)
		if err != nil {
			fmt.Fprintf(os.Stderr, "semantica: warning: remove git hooks in %s: %v\n", r.Path, err)
			continue
		}
		if removed {
			res.FallbacksRemoved = append(res.FallbacksRemoved, r.Path)
		}
	}
	return res, nil
}

// UninstallGitHooks removes the global git hooks and every repository's own
// hooks that Semantica added.
func UninstallGitHooks(ctx context.Context) (*UninstallResult, error) {
	removedGlobal, err := git.UninstallGlobalHooks(ctx)
	if err != nil {
		return nil, err
	}
	res := &UninstallResult{GlobalHooksRemoved: removedGlobal}
	for _, r := range registeredRepos(ctx) {
		removed, err := git.RemoveFallbackHooks(ctx, r.Path, git.HookModeOff)
		if err != nil {
			fmt.Fprintf(os.Stderr, "semantica: warning: remove git hooks in %s: %v\n", r.Path, err)
			continue
		}
		if removed {
			res.FallbacksRemoved = append(res.FallbacksRemoved, r.Path)
		}
	}
	return res, nil
}

// AgentHookResult reports one agent's user-level hooks after install or
// uninstall.
type AgentHookResult struct {
	Name        string               `json:"name"`
	DisplayName string               `json:"display_name"`
	Found       bool                 `json:"found,omitempty"`
	Change      hooks.UserHookChange `json:"change"`
	Status      hooks.UserHookStatus `json:"status"`
	Error       string               `json:"error,omitempty"`
}

// AgentInstallResult reports what `semantica install` did to agent hooks.
type AgentInstallResult struct {
	Agents []AgentHookResult `json:"agents"`
	// NotFound lists agents that are not installed on this machine.
	NotFound []string `json:"not_found,omitempty"`
	// RepoHooksRemoved lists repositories whose own agent hooks were
	// removed because the user-level ones replace them.
	RepoHooksRemoved []string `json:"repo_hooks_removed,omitempty"`
}

// Failed reports whether any agent could not be set up.
func (r *AgentInstallResult) Failed() bool {
	for _, a := range r.Agents {
		if a.Error != "" {
			return true
		}
	}
	return false
}

// userHookProviders returns the providers whose hooks live in the user's
// own agent config.
func userHookProviders(registry *hooks.Registry) []hooks.HookProvider {
	var out []hooks.HookProvider
	for _, p := range registry.List() {
		if _, ok := p.(hooks.UserHookInstaller); ok {
			out = append(out, p)
		}
	}
	return out
}

// InstallAgentHooks writes Semantica's hooks into the user-level config of
// every agent found on this machine, then removes the hooks Semantica added
// to listed repositories for those agents: agents run every hook source, so
// both would capture each event.
func InstallAgentHooks(ctx context.Context, registry *hooks.Registry) *AgentInstallResult {
	res := &AgentInstallResult{}
	// Repository hooks go unless the user-level install failed.
	var cleanup []hooks.UserHookInstaller
	for _, p := range userHookProviders(registry) {
		u := p.(hooks.UserHookInstaller)
		if !p.IsAvailable() {
			res.NotFound = append(res.NotFound, p.DisplayName())
			cleanup = append(cleanup, u)
			continue
		}
		r := AgentHookResult{Name: p.Name(), DisplayName: p.DisplayName(), Found: true}
		ch, err := u.InstallUserHooks(ctx)
		r.Change = ch
		if err != nil {
			r.Error = err.Error()
		} else {
			cleanup = append(cleanup, u)
		}
		r.Status = u.UserHookStatus(ctx)
		res.Agents = append(res.Agents, r)
	}
	for _, repo := range registeredRepos(ctx) {
		root := repo.Path
		if gr, err := git.OpenRepo(repo.Path); err == nil {
			root = AgentConfigRoot(gr)
		}
		removed := false
		for _, u := range cleanup {
			ok, err := u.RemoveRepoHooks(ctx, root)
			if err != nil {
				fmt.Fprintf(os.Stderr, "semantica: warning: remove agent hooks in %s: %v\n", root, err)
			}
			removed = removed || ok
		}
		if removed {
			res.RepoHooksRemoved = append(res.RepoHooksRemoved, root)
		}
	}
	return res
}

// UninstallAgentHooks removes Semantica's hooks from every agent's
// user-level config.
func UninstallAgentHooks(ctx context.Context, registry *hooks.Registry) *AgentInstallResult {
	res := &AgentInstallResult{}
	for _, p := range userHookProviders(registry) {
		u := p.(hooks.UserHookInstaller)
		r := AgentHookResult{Name: p.Name(), DisplayName: p.DisplayName()}
		ch, err := u.UninstallUserHooks(ctx)
		r.Change = ch
		if err != nil {
			r.Error = err.Error()
		}
		r.Status = u.UserHookStatus(ctx)
		res.Agents = append(res.Agents, r)
	}
	return res
}

// AgentHookStatuses reports each user-level agent's hooks.
func AgentHookStatuses(ctx context.Context, registry *hooks.Registry) []AgentHookResult {
	var out []AgentHookResult
	for _, p := range userHookProviders(registry) {
		out = append(out, AgentHookResult{
			Name:        p.Name(),
			DisplayName: p.DisplayName(),
			Found:       p.IsAvailable(),
			Status:      p.(hooks.UserHookInstaller).UserHookStatus(ctx),
		})
	}
	return out
}

// registeredRepos lists every repository in the broker registry, enabled or
// not, whose store still exists.
func registeredRepos(ctx context.Context) []broker.RegisteredRepo {
	path, err := broker.DefaultRegistryPath()
	if err != nil {
		return nil
	}
	h, err := broker.Open(ctx, path)
	if err != nil {
		return nil
	}
	defer func() { _ = broker.Close(h) }()
	repos, err := broker.ListAllRepos(ctx, h)
	if err != nil {
		return nil
	}
	var present []broker.RegisteredRepo
	for _, r := range repos {
		if _, err := git.StoreDir(r.Path); err == nil {
			present = append(present, r)
		}
	}
	return present
}
