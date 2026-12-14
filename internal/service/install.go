package service

import (
	"context"
	"fmt"
	"os"

	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/git"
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
