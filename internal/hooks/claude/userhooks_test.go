package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/hooks"
)

// isolate points the user and managed settings at temp files.
func isolate(t *testing.T) (configDir string) {
	t.Helper()
	configDir = filepath.Join(t.TempDir(), "claude-config")
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("HOME", t.TempDir())
	managed := filepath.Join(t.TempDir(), "managed-settings.json")
	prev := managedSettingsPath
	managedSettingsPath = func() string { return managed }
	t.Cleanup(func() { managedSettingsPath = prev })
	return configDir
}

type settingsFile struct {
	Hooks map[string][]struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		} `json:"hooks"`
	} `json:"hooks"`
}

func readSettings(t *testing.T, path string) settingsFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s settingsFile
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInstallUserHooks_HonorsConfigDir(t *testing.T) {
	dir := isolate(t)
	ch, err := New().InstallUserHooks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "settings.json"); ch.Path != want || !ch.Changed {
		t.Fatalf("change = %+v, want a new %s", ch, want)
	}
	if st := New().UserHookStatus(context.Background()); st.State != hooks.UserHooksInstalled {
		t.Errorf("status = %+v, want installed", st)
	}
}

// The command strings are pinned: changing one makes agents that trust
// hooks by content ask the user again.
func TestInstallUserHooks_StableCommandsAndNoPreToolHooks(t *testing.T) {
	dir := isolate(t)
	if _, err := New().InstallUserHooks(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := readSettings(t, filepath.Join(dir, "settings.json"))
	got := map[string]bool{}
	for event, groups := range s.Hooks {
		if event == "PreToolUse" {
			t.Errorf("PreToolUse registered: %+v", groups)
		}
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Timeout != hooks.UserHookTimeout {
					t.Errorf("%s %s timeout = %d", event, g.Matcher, h.Timeout)
				}
				got[event+"|"+g.Matcher+"|"+h.Command] = true
			}
		}
	}
	guard := func(name string) string {
		return "if command -v semantica >/dev/null 2>&1; then semantica capture claude-code " + name + " || true; fi"
	}
	want := []string{
		"UserPromptSubmit||" + guard("user-prompt-submit"),
		"Stop||" + guard("stop"),
		"PostToolUse|Agent|" + guard("post-agent"),
		"PostToolUse|Write|" + guard("post-write"),
		"PostToolUse|Edit|" + guard("post-edit"),
		"PostToolUse|Bash|" + guard("post-bash"),
		"SessionStart||" + guard("session-start"),
		"SessionEnd||" + guard("session-end"),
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

func TestUserHookStatus_DisabledBySettings(t *testing.T) {
	for _, key := range []string{"disableAllHooks", "allowManagedHooksOnly"} {
		t.Run(key, func(t *testing.T) {
			dir := isolate(t)
			ctx := context.Background()
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "settings.json")
			if err := os.WriteFile(path, []byte(`{"`+key+`": true}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := New().InstallUserHooks(ctx); err != nil {
				t.Fatal(err)
			}
			st := New().UserHookStatus(ctx)
			if st.State != hooks.UserHooksDisabled || !strings.Contains(st.Detail, key) {
				t.Errorf("status = %+v, want disabled naming %s", st, key)
			}
		})
	}
}

func TestUserHookStatus_DisabledByManagedSettings(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	if err := os.WriteFile(managedSettingsPath(), []byte(`{"allowManagedHooksOnly": true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New().InstallUserHooks(ctx); err != nil {
		t.Fatal(err)
	}
	st := New().UserHookStatus(ctx)
	if st.State != hooks.UserHooksDisabled || !strings.Contains(st.Detail, managedSettingsPath()) {
		t.Errorf("status = %+v, want disabled by the managed settings", st)
	}
}

func TestUninstallUserHooks_KeepsOtherSettings(t *testing.T) {
	dir := isolate(t)
	ctx := context.Background()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "{\n  \"model\": \"opus\"\n}\n"
	path := filepath.Join(dir, "settings.json")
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
		t.Errorf("settings after uninstall:\n%s", got)
	}
	if st := New().UserHookStatus(ctx); st.State != hooks.UserHooksMissing {
		t.Errorf("status = %+v, want missing", st)
	}
}

// Hooks earlier versions wrote into a repository are removed; the user's
// own repository hooks stay.
func TestRemoveRepoHooks(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	local := filepath.Join(repo, ".claude", "settings.local.json")
	shared := filepath.Join(repo, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"semantica capture claude-code pre-bash"}]}]}}`
	if err := os.WriteFile(local, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	mixed := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"semantica capture claude-code stop"},{"type":"command","command":"make fmt"}]}]}}`
	if err := os.WriteFile(shared, []byte(mixed), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := New().RemoveRepoHooks(context.Background(), repo)
	if err != nil || !removed {
		t.Fatalf("removed = %v, err = %v", removed, err)
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Error("settings.local.json holding only Semantica hooks was kept")
	}
	got, _ := os.ReadFile(shared)
	if strings.Contains(string(got), "semantica capture") || !strings.Contains(string(got), "make fmt") {
		t.Errorf("settings.json = %s", got)
	}
	matches, _ := filepath.Glob(filepath.Join(repo, ".claude", "*"+".semantica-backup"))
	if len(matches) != 0 {
		t.Errorf("backups left in the repository: %v", matches)
	}

	if removed, err := New().RemoveRepoHooks(context.Background(), repo); err != nil || removed {
		t.Errorf("second run: removed = %v, err = %v; want nothing", removed, err)
	}
}

// A repository at the home folder shares ~/.claude/settings.json with the
// user; cleaning the repository keeps the user-level hooks.
func TestRemoveRepoHooks_HomeRepoKeepsUserHooks(t *testing.T) {
	isolate(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ctx := context.Background()
	if _, err := New().InstallUserHooks(ctx); err != nil {
		t.Fatal(err)
	}
	if removed, err := New().RemoveRepoHooks(ctx, home); err != nil || removed {
		t.Errorf("removed = %v, err = %v; want the user settings left alone", removed, err)
	}
	if st := New().UserHookStatus(ctx); st.State != hooks.UserHooksInstalled {
		t.Errorf("status = %+v, want installed", st)
	}
}
