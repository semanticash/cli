package service

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/hooks"
	"github.com/semanticash/cli/internal/providers"
)

// leftoverRepoHooks are hook files earlier versions wrote into a repository.
var leftoverRepoHooks = map[string]string{
	".claude/settings.local.json":  `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"semantica capture claude-code stop"}]}]}}`,
	".codex/hooks.json":            `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"semantica capture codex stop"}]}]}}`,
	".github/hooks/semantica.json": `{"version":1,"hooks":{"agentStop":[{"type":"command","bash":"semantica capture copilot agent-stop"}]}}`,
}

func enabledRepoWithLeftovers(t *testing.T) string {
	t.Helper()
	dir := initGitRepo(t)
	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(context.Background(), EnableOptions{}); err != nil {
		t.Fatal(err)
	}
	for rel, body := range leftoverRepoHooks {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestInstallAgentHooks_UserLevelAndRepoCleanup(t *testing.T) {
	dir := enabledRepoWithLeftovers(t)
	ctx := context.Background()
	for _, env := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "COPILOT_HOME"} {
		if err := os.MkdirAll(os.Getenv(env), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	registry := providers.NewHookRegistry()

	res := InstallAgentHooks(ctx, registry)
	if res.Failed() || len(res.Agents) != 3 {
		t.Fatalf("result = %+v, want three agents set up", res)
	}
	for _, a := range res.Agents {
		if !a.Change.Changed || a.Status.State != hooks.UserHooksInstalled {
			t.Errorf("%s: %+v", a.Name, a)
		}
	}
	for _, p := range []string{
		filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json"),
		filepath.Join(os.Getenv("CODEX_HOME"), "hooks.json"),
		filepath.Join(os.Getenv("COPILOT_HOME"), "hooks", "semantica.json"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("user-level hooks missing: %v", err)
		}
	}
	if !slices.Contains(res.RepoHooksRemoved, dir) {
		t.Errorf("repo hooks removed in %v, want %s", res.RepoHooksRemoved, dir)
	}
	for rel := range leftoverRepoHooks {
		if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
			t.Errorf("%s left in the repository", rel)
		}
	}

	// A second run changes nothing.
	res = InstallAgentHooks(ctx, registry)
	for _, a := range res.Agents {
		if a.Change.Changed {
			t.Errorf("second install changed %s", a.Name)
		}
	}
	if len(res.RepoHooksRemoved) != 0 {
		t.Errorf("second install removed repo hooks in %v", res.RepoHooksRemoved)
	}

	res = UninstallAgentHooks(ctx, registry)
	if res.Failed() {
		t.Fatalf("uninstall = %+v", res)
	}
	for _, a := range AgentHookStatuses(ctx, registry) {
		if a.Status.State != hooks.UserHooksMissing {
			t.Errorf("%s after uninstall: %+v", a.Name, a.Status)
		}
	}
}

// An agent that is not installed gets no config, but Semantica's old
// repository hooks for it still go.
func TestInstallAgentHooks_SkipsMissingAgent(t *testing.T) {
	dir := enabledRepoWithLeftovers(t)
	res := InstallAgentHooks(context.Background(), providers.NewHookRegistry())
	if !slices.Contains(res.NotFound, "GitHub Copilot") {
		t.Fatalf("not found = %v, want GitHub Copilot", res.NotFound)
	}
	for _, a := range res.Agents {
		if a.Name == "copilot" {
			t.Errorf("copilot was set up: %+v", a)
		}
	}
	if _, err := os.Stat(os.Getenv("COPILOT_HOME")); !os.IsNotExist(err) {
		t.Error("install created COPILOT_HOME")
	}
	if _, err := os.Stat(filepath.Join(dir, ".github", "hooks", "semantica.json")); !os.IsNotExist(err) {
		t.Error("old Copilot repository hooks kept")
	}
}

// An unreadable user config fails that agent only and leaves its
// repository hooks in place.
func TestInstallAgentHooks_MalformedConfig(t *testing.T) {
	dir := enabledRepoWithLeftovers(t)
	cfg := os.Getenv("CLAUDE_CONFIG_DIR")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "settings.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := InstallAgentHooks(context.Background(), providers.NewHookRegistry())
	if !res.Failed() {
		t.Fatal("want a failure for the malformed settings")
	}
	for _, a := range res.Agents {
		if a.Name == "claude-code" && !strings.Contains(a.Error, "settings.json") {
			t.Errorf("error %q does not name the file", a.Error)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(cfg, "settings.json")); string(got) != "{not json" {
		t.Error("malformed settings were changed")
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.local.json")); err != nil {
		t.Error("Claude repository hooks removed although the user-level install failed")
	}
}
