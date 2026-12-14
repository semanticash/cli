package copilot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/semanticash/cli/internal/hooks"
)

func isolateCopilot(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "copilot-home")
	t.Setenv("COPILOT_HOME", dir)
	t.Setenv("HOME", t.TempDir())
	return dir
}

func TestInstallUserHooks_StableCommandsAndNoPreToolHooks(t *testing.T) {
	dir := isolateCopilot(t)
	ch, err := New().InstallUserHooks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "hooks", "semantica.json"); ch.Path != want {
		t.Fatalf("path = %s, want %s", ch.Path, want)
	}
	data, err := os.ReadFile(ch.Path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version int `json:"version"`
		Hooks   map[string][]struct {
			Type       string `json:"type"`
			Bash       string `json:"bash"`
			TimeoutSec int    `json:"timeoutSec"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 1 {
		t.Errorf("version = %d, want 1", doc.Version)
	}
	got := map[string]bool{}
	for event, handlers := range doc.Hooks {
		if event == "preToolUse" {
			t.Error("preToolUse registered: Copilot blocks the tool when it fails")
		}
		for _, h := range handlers {
			if h.Type != "command" || h.TimeoutSec != hooks.UserHookTimeout {
				t.Errorf("%s handler = %+v", event, h)
			}
			got[event+"|"+h.Bash] = true
		}
	}
	guard := func(name string) string {
		return "if command -v semantica >/dev/null 2>&1; then semantica capture copilot " + name + " || true; fi"
	}
	want := []string{
		"userPromptSubmitted|" + guard("user-prompt-submitted"),
		"postToolUse|" + guard("post-tool-use"),
		"agentStop|" + guard("agent-stop"),
		"sessionStart|" + guard("session-start"),
		"sessionEnd|" + guard("session-end"),
		"subagentStop|" + guard("subagent-stop"),
	}
	if len(got) != len(want) {
		t.Errorf("%d hooks, want %d: %v", len(got), len(want), got)
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing hook %q", w)
		}
	}
}

func TestUninstallUserHooks_DeletesOwnFile(t *testing.T) {
	isolateCopilot(t)
	ctx := context.Background()
	ch, err := New().InstallUserHooks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := New().UserHookStatus(ctx); st.State != hooks.UserHooksInstalled {
		t.Errorf("status = %+v, want installed", st)
	}
	if _, err := New().UninstallUserHooks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ch.Path); !os.IsNotExist(err) {
		t.Errorf("hooks file still exists: %v", err)
	}
	if st := New().UserHookStatus(ctx); st.State != hooks.UserHooksMissing {
		t.Errorf("status = %+v, want missing", st)
	}
}

func TestTranscriptPath_HonorsCopilotHome(t *testing.T) {
	dir := isolateCopilot(t)
	want := filepath.Join(dir, "session-state", "s1", "events.jsonl")
	if got := deriveTranscriptPath("s1"); got != want {
		t.Errorf("transcript = %s, want %s", got, want)
	}
}

func TestRemoveRepoHooks(t *testing.T) {
	isolateCopilot(t)
	repo := t.TempDir()
	path := filepath.Join(repo, ".github", "hooks", "semantica.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"version":1,"hooks":{"preToolUse":[{"type":"command","bash":"semantica capture copilot pre-tool-use"}]}}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := New().RemoveRepoHooks(context.Background(), repo)
	if err != nil || !removed {
		t.Fatalf("removed = %v, err = %v", removed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("repository hooks file was kept")
	}
}
