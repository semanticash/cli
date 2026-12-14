package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/hooks"
)

func isolateCodex(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "codex-home")
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("HOME", t.TempDir())
	return dir
}

// The command strings are pinned: Codex asks the user to approve a hook
// again whenever its command changes.
func TestInstallUserHooks_StableCommandsAndNoPreToolHooks(t *testing.T) {
	dir := isolateCodex(t)
	ch, err := New().InstallUserHooks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "hooks.json"); ch.Path != want {
		t.Fatalf("path = %s, want %s", ch.Path, want)
	}
	data, err := os.ReadFile(ch.Path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for event, groups := range doc.Hooks {
		if event == "PreToolUse" {
			t.Errorf("PreToolUse registered")
		}
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Type != "command" || h.Timeout != hooks.UserHookTimeout {
					t.Errorf("%s handler = %+v", event, h)
				}
				got[event+"|"+g.Matcher+"|"+h.Command] = true
			}
		}
	}
	guard := func(name string) string {
		return "if command -v semantica >/dev/null 2>&1; then semantica capture codex " + name + " || true; fi"
	}
	want := []string{
		"SessionStart||" + guard("session-start"),
		"UserPromptSubmit||" + guard("user-prompt-submit"),
		"PostToolUse|apply_patch|Bash|Write|Edit|" + guard("post-tool-use"),
		"Stop||" + guard("stop"),
	}
	if len(got) != len(want) {
		t.Errorf("%d hooks, want %d: %v", len(got), len(want), got)
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing hook %q", w)
		}
	}
	// The feature flag is not needed: hooks are on by default.
	if _, err := os.Stat(filepath.Join(dir, "config.toml")); !os.IsNotExist(err) {
		t.Errorf("install wrote config.toml: %v", err)
	}
}

func TestUserHookStatus_NeedsApprovalNote(t *testing.T) {
	isolateCodex(t)
	ctx := context.Background()
	if st := New().UserHookStatus(ctx); st.State != hooks.UserHooksMissing {
		t.Fatalf("status = %+v, want missing", st)
	}
	if _, err := New().InstallUserHooks(ctx); err != nil {
		t.Fatal(err)
	}
	st := New().UserHookStatus(ctx)
	if st.State != hooks.UserHooksInstalled || !strings.Contains(st.Detail, "/hooks") {
		t.Errorf("status = %+v, want installed with the /hooks approval note", st)
	}
}

func TestUserHookStatus_DisabledByFeatureFlag(t *testing.T) {
	for _, key := range []string{"hooks", "codex_hooks"} {
		t.Run(key, func(t *testing.T) {
			dir := isolateCodex(t)
			ctx := context.Background()
			if _, err := New().InstallUserHooks(ctx); err != nil {
				t.Fatal(err)
			}
			cfg := "model = \"x\"\n\n[features]\n" + key + " = false\n"
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			if st := New().UserHookStatus(ctx); st.State != hooks.UserHooksDisabled {
				t.Errorf("status = %+v, want disabled", st)
			}
		})
	}
}

func TestUninstallUserHooks_KeepsUserHooks(t *testing.T) {
	dir := isolateCodex(t)
	ctx := context.Background()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "{\n  \"hooks\": {\n    \"Stop\": [\n      {\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"say done\"\n          }\n        ]\n      }\n    ]\n  }\n}\n"
	path := filepath.Join(dir, "hooks.json")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New().InstallUserHooks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := New().UninstallUserHooks(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != orig {
		t.Errorf("hooks.json after uninstall:\n%s", got)
	}
}

func TestRemoveRepoHooks(t *testing.T) {
	isolateCodex(t)
	repo := t.TempDir()
	path := filepath.Join(repo, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"semantica capture codex pre-tool-use"}]}]}}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := New().RemoveRepoHooks(context.Background(), repo)
	if err != nil || !removed {
		t.Fatalf("removed = %v, err = %v", removed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("repository hooks.json holding only Semantica hooks was kept")
	}
}
