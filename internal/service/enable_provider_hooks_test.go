package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/providers"
)

func TestEnable_InstallsProviderHooksWithManagedCommand(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{Providers: []string{"cursor"}}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".cursor", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}

	content := string(data)
	if !strings.Contains(content, "semantica capture cursor") {
		t.Fatalf("expected Cursor hooks to contain capture command, got: %s", content)
	}
	if !strings.Contains(content, "command -v semantica") {
		t.Fatalf("expected Cursor hooks to have shell guard, got: %s", content)
	}
	if strings.Contains(content, "/usr/local/bin/semantica") || strings.Contains(content, "/opt/homebrew/bin/semantica") {
		t.Fatalf("expected no absolute semantica path in provider hooks, got: %s", content)
	}
}

// Agents with user-level hooks get no config in the repository and no
// info/exclude entries.
func TestEnable_WritesNoUserLevelAgentConfig(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()
	for _, d := range []string{".claude", ".codex", ".github"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{
		".claude/settings.local.json",
		".claude/settings.json",
		".codex/hooks.json",
		".github/hooks/semantica.json",
	} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err == nil {
			t.Errorf("enable wrote %s", rel)
		}
	}
	exclude, _ := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	for _, rel := range []string{".claude", ".codex", ".github"} {
		if strings.Contains(string(exclude), rel) {
			t.Errorf("info/exclude mentions %s:\n%s", rel, exclude)
		}
	}
}

// Naming a user-level agent points at `semantica install`.
func TestEnable_UserLevelProviderNamePointsToInstall(t *testing.T) {
	dir := initGitRepo(t)
	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Enable(context.Background(), EnableOptions{Providers: []string{"claude-code"}})
	if err == nil || !strings.Contains(err.Error(), "semantica install") {
		t.Fatalf("err = %v, want a pointer to `semantica install`", err)
	}
}
