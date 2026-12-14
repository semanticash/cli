package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/providers"
	"github.com/semanticash/cli/internal/util"
)

// initGitRepo creates a bare git repo with an initial commit in a temp directory.
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// Resolve symlinks so the path matches what OpenRepo returns after
	// filepath.EvalSymlinks (e.g., /var/folders -> /private/var/folders on macOS).
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}

	// Isolate broker DB so tests don't hit ~/.semantica/.
	t.Setenv("SEMANTICA_HOME", filepath.Join(dir, ".semantica-global"))

	// Isolate HOME so provider DetectAll calls don't scan real
	// ~/.claude/, ~/.cursor/, ~/.copilot/ directories (which is slow).
	t.Setenv("HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, ".claude-config"))
	t.Setenv("CODEX_HOME", filepath.Join(dir, ".codex-home"))
	t.Setenv("COPILOT_HOME", filepath.Join(dir, ".copilot-home"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, ".gitconfig-global"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@test.com"},
		{"config", "user.name", "Test"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	// Create an initial commit so HEAD exists
	f := filepath.Join(dir, "README")
	if err := os.WriteFile(f, []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "README"},
		{"commit", "-m", "initial"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	return dir
}

func TestEnable_CreatesSemanticaDir(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.Enable(ctx, EnableOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// .semantica directory exists
	semDir := filepath.Join(dir, ".semantica")
	if _, err := os.Stat(semDir); err != nil {
		t.Fatalf(".semantica dir not created: %v", err)
	}

	// objects subdirectory exists
	if _, err := os.Stat(filepath.Join(semDir, "objects")); err != nil {
		t.Fatalf(".semantica/objects dir not created: %v", err)
	}

	// database exists
	if _, err := os.Stat(res.DBPath); err != nil {
		t.Fatalf("database not created: %v", err)
	}

	// result fields are populated
	if res.RepoRoot != dir {
		t.Errorf("RepoRoot = %q, want %q", res.RepoRoot, dir)
	}
	if res.RepositoryID == "" {
		t.Error("RepositoryID is empty")
	}
	if res.CheckpointID == "" {
		t.Error("CheckpointID is empty (baseline checkpoint should be created)")
	}
	if res.GitHooks == "" {
		t.Error("GitHooks is empty")
	}
}

// Enable writes no git hook files: hooks come from `semantica install`.
func TestEnable_WritesNoGitHooks(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	// Resolve hooks directory (respects core.hooksPath)
	cmd := exec.Command("git", "rev-parse", "--git-path", "hooks")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	hooksDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(hooksDir) {
		hooksDir = filepath.Join(dir, hooksDir)
	}

	for _, hookName := range []string{"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit"} {
		if _, err := os.Stat(filepath.Join(hooksDir, hookName)); !os.IsNotExist(err) {
			t.Errorf("hook %s installed, want none (stat err=%v)", hookName, err)
		}
	}
}

// Enable hides its store and the agent config files it creates from git
// without creating or editing a tracked file.
func TestEnable_LeavesWorkingTreeClean(t *testing.T) {
	dir := initGitRepo(t)
	// Keep user-level state outside the repository under test.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SEMANTICA_HOME", filepath.Join(home, ".semantica"))
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Enable(ctx, EnableOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Providers) == 0 {
		t.Fatal("no agent config written; the test would not cover info/exclude")
	}

	if data, err := os.ReadFile(filepath.Join(dir, ".semantica", ".gitignore")); err != nil || string(data) != "*\n" {
		t.Errorf(".semantica/.gitignore = %q, %v; want \"*\\n\"", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitignore")); !os.IsNotExist(err) {
		t.Errorf("enable created .gitignore (stat err=%v)", err)
	}
	if out := gitOutput(t, dir, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Errorf("working tree not clean after enable:\n%s", out)
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func TestEnable_RejectsDoubleEnable(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}

	// First enable succeeds
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	// Second enable without --force should fail
	_, err = svc.Enable(ctx, EnableOptions{})
	if err == nil {
		t.Fatal("expected error on double enable without --force")
	}
	if !strings.Contains(err.Error(), "already enabled") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestEnable_ForceReenables(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}

	// First enable
	res1, err := svc.Enable(ctx, EnableOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Force re-enable should succeed
	res2, err := svc.Enable(ctx, EnableOptions{Force: true})
	if err != nil {
		t.Fatalf("force re-enable failed: %v", err)
	}

	// Should get a new checkpoint ID
	if res2.CheckpointID == "" {
		t.Error("force re-enable did not create a new baseline checkpoint")
	}
	if res2.CheckpointID == res1.CheckpointID {
		t.Error("force re-enable reused the same checkpoint ID")
	}
}

func TestEnable_ForcePreservesSettings(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()
	semDir := filepath.Join(dir, ".semantica")

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	// Customize every preserved field away from its default.
	settings, err := util.ReadSettings(semDir)
	if err != nil {
		t.Fatal(err)
	}
	v2 := true
	trailers := false
	settings.AttributionV2 = &v2
	settings.Trailers = &trailers
	settings.Connected = true
	settings.ConnectedRepoID = "hosted-repo-123"
	if settings.Automations == nil {
		settings.Automations = &util.Automations{}
	}
	settings.Automations.Playbook.Enabled = false
	if err := util.WriteSettings(semDir, settings); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Enable(ctx, EnableOptions{Force: true}); err != nil {
		t.Fatalf("force re-enable: %v", err)
	}

	got, err := util.ReadSettings(semDir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled {
		t.Error("repo not enabled after force re-enable")
	}
	if got.AttributionV2 == nil || !*got.AttributionV2 {
		t.Error("attribution_v2 opt-in lost across --force")
	}
	if got.Trailers == nil || *got.Trailers {
		t.Error("trailers preference lost across --force")
	}
	if !got.Connected || got.ConnectedRepoID != "hosted-repo-123" {
		t.Errorf("workspace connection lost across --force: connected=%v repo=%q", got.Connected, got.ConnectedRepoID)
	}
	if got.Automations == nil || got.Automations.Playbook.Enabled {
		t.Error("disabled playbook automation re-enabled across --force")
	}
}

func TestEnable_ForceReadFailureAborts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink-loop stat injection requires unix")
	}
	dir := initGitRepo(t)
	ctx := context.Background()
	semDir := filepath.Join(dir, ".semantica")

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	// A self-referential symlink makes ReadFile fail with ELOOP.
	sp := util.SettingsPath(semDir)
	if err := os.Remove(sp); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("settings.json", sp); err != nil {
		t.Fatal(err)
	}

	_, err = svc.Enable(ctx, EnableOptions{Force: true})
	if err == nil || !strings.Contains(err.Error(), "read settings.json") {
		t.Fatalf("err = %v, want read settings.json failure", err)
	}
	target, err := os.Readlink(sp)
	if err != nil || target != "settings.json" {
		t.Fatalf("settings.json was rewritten: target=%q err=%v", target, err)
	}
}

func TestEnable_ForceMalformedSettingsFallsBackToDefaults(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()
	semDir := filepath.Join(dir, ".semantica")

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(util.SettingsPath(semDir), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Enable(ctx, EnableOptions{Force: true}); err != nil {
		t.Fatalf("force re-enable with corrupt settings: %v", err)
	}
	got, err := util.ReadSettings(semDir)
	if err != nil {
		t.Fatalf("settings unreadable after repair: %v", err)
	}
	if !got.Enabled {
		t.Error("repo not enabled after repair")
	}
	if got.AttributionV2 != nil || got.Connected {
		t.Errorf("defaults expected after corrupt-settings repair, got %+v", got)
	}
}

func TestEnable_ForceCorruptSettingsBackedUpByteExact(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()
	semDir := filepath.Join(dir, ".semantica")

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	corrupt := []byte("{\"enabled\": tru\x00e, trailing garbage")
	sp := util.SettingsPath(semDir)
	if err := os.WriteFile(sp, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	// Group-write detects accidental filtering by a typical 0022 umask.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(sp, 0o660); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := svc.Enable(ctx, EnableOptions{Force: true}); err != nil {
		t.Fatalf("force re-enable: %v", err)
	}

	backups, err := filepath.Glob(sp + ".corrupt.*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v (err %v), want exactly one", backups, err)
	}
	saved, err := os.ReadFile(backups[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(saved) != string(corrupt) {
		t.Errorf("backup bytes differ from original corrupt content")
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(backups[0])
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o660 {
			t.Errorf("backup mode = %o, want 660 preserved from original", fi.Mode().Perm())
		}
	}
	if _, err := util.ReadSettings(semDir); err != nil {
		t.Errorf("canonical settings unreadable after repair: %v", err)
	}
}

func TestEnable_ForceBackupFailureAborts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory-permission injection requires unix")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	dir := initGitRepo(t)
	ctx := context.Background()
	semDir := filepath.Join(dir, ".semantica")

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	corrupt := []byte("{not json")
	sp := util.SettingsPath(semDir)
	if err := os.WriteFile(sp, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	// A read-only directory permits reading but blocks backup creation.
	if err := os.Chmod(semDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(semDir, 0o755) })

	_, err = svc.Enable(ctx, EnableOptions{Force: true})
	if err == nil || !strings.Contains(err.Error(), "back up corrupt settings.json") {
		t.Fatalf("err = %v, want backup failure", err)
	}
	data, readErr := os.ReadFile(sp)
	if readErr != nil || string(data) != string(corrupt) {
		t.Errorf("corrupt settings modified despite backup failure: %q err=%v", data, readErr)
	}
}

func TestBackupCorruptFile_CollisionRetriesWithFreshName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Force one collision before returning a fresh timestamp.
	orig := backupTimestamp
	t.Cleanup(func() { backupTimestamp = orig })
	seq := []int64{111, 222}
	calls := 0
	backupTimestamp = func() int64 {
		v := seq[calls]
		calls++
		return v
	}
	occupied := fmt.Sprintf("%s.corrupt.%d", path, 111)
	if err := os.WriteFile(occupied, []byte("occupied"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := backupCorruptFile(path, []byte("bad"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%s.corrupt.%d", path, 222); got != want {
		t.Errorf("backup path = %q, want %q", got, want)
	}
	data, err := os.ReadFile(got)
	if err != nil || string(data) != "bad" {
		t.Errorf("backup = %q err=%v, want byte-exact copy", data, err)
	}
	if data, _ := os.ReadFile(occupied); string(data) != "occupied" {
		t.Errorf("colliding file overwritten: %q", data)
	}
}

func TestBackupCorruptFile_FailedWriteRemovesPartialBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}

	orig := backupWrite
	t.Cleanup(func() { backupWrite = orig })
	wantErr := errors.New("injected write failure")
	backupWrite = func(*os.File, []byte) (int, error) { return 0, wantErr }

	_, err := backupCorruptFile(path, []byte("bad"))
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want injected write failure", err)
	}
	leftovers, err := filepath.Glob(path + ".corrupt.*")
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("partial backup left behind: %v", leftovers)
	}
}

func TestEnable_ForcePreservesUnknownSettingsKeys(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()
	semDir := filepath.Join(dir, ".semantica")

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	// Add a field unknown to this version.
	sp := util.SettingsPath(semDir)
	data, err := os.ReadFile(sp)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["future_feature"] = map[string]any{"opt_in": true}
	raw["version"] = 2
	out, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sp, out, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Enable(ctx, EnableOptions{Force: true}); err != nil {
		t.Fatalf("force re-enable: %v", err)
	}

	data, err = os.ReadFile(sp)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	ff, ok := got["future_feature"].(map[string]any)
	if !ok || ff["opt_in"] != true {
		t.Errorf("future_feature lost across --force: %v", got["future_feature"])
	}
	if got["version"] != float64(2) {
		t.Errorf("version = %v, want 2 preserved", got["version"])
	}
}

func TestEnable_FailsOutsideGitRepo(t *testing.T) {
	dir := t.TempDir() // not a git repo
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}

	_, err = svc.Enable(ctx, EnableOptions{})
	if err == nil {
		t.Fatal("expected error when enabling outside a git repo")
	}
	if !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestEnable_PreservesExistingGitignore(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	// Write an existing .gitignore
	existing := "node_modules/\n*.log\n"
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != existing {
		t.Errorf(".gitignore changed:\n%s", data)
	}
}

func TestEnable_ExcludeIdempotent(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}

	// Enable, then force re-enable
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{Force: true}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(data), ".cursor/hooks.json"); count != 1 {
		t.Errorf(".cursor/hooks.json appears %d times in info/exclude, want 1:\n%s", count, data)
	}
}

// TestDisableReEnable_PreservesSettings verifies the full disable -> re-enable
// lifecycle preserves remote config, user-disabled automation flags, and merges
// newly detected providers without overwriting existing ones.
func TestDisableReEnable_PreservesSettings(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	// 1. Enable Semantica.
	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	semDir := filepath.Join(dir, ".semantica")

	// 2. Simulate user customization: set remote endpoint, disable playbook
	//    automation, and add a provider with a custom path.
	settings, err := util.ReadSettings(semDir)
	if err != nil {
		t.Fatal(err)
	}
	settings.Connected = true
	settings.Automations = &util.Automations{
		Playbook: util.PlaybookAutomation{Enabled: false},
	}
	settings.Providers = append(settings.Providers, "custom-agent")
	if err := util.WriteSettings(semDir, settings); err != nil {
		t.Fatal(err)
	}

	// 3. Disable.
	disableSvc := NewDisableService(providers.NewHookRegistry())
	if _, err := disableSvc.Disable(ctx, dir); err != nil {
		t.Fatal(err)
	}

	// Verify disabled: enabled marker removed, settings.enabled is false.
	after, err := util.ReadSettings(semDir)
	if err != nil {
		t.Fatal(err)
	}
	if after.Enabled {
		t.Fatal("settings.enabled should be false after disable")
	}
	if _, err := os.Stat(filepath.Join(semDir, "enabled")); err == nil {
		t.Fatal("enabled marker file should not exist after disable")
	}

	// 4. Re-enable (no --force).
	if _, err := svc.Enable(ctx, EnableOptions{}); err != nil {
		t.Fatal(err)
	}

	// 5. Read back settings and assert preservation.
	restored, err := util.ReadSettings(semDir)
	if err != nil {
		t.Fatal(err)
	}

	if !restored.Enabled {
		t.Error("settings.enabled should be true after re-enable")
	}

	// Connected flag preserved.
	if !restored.Connected {
		t.Error("connected not preserved after re-enable")
	}

	// User-disabled playbook flag preserved (not reset to true).
	if restored.Automations == nil {
		t.Fatal("automations should not be nil")
	}
	if restored.Automations.Playbook.Enabled {
		t.Error("automations.playbook.enabled should remain false (user disabled it)")
	}
	// Providers reflect installed hooks (custom-agent is not a real hook provider,
	// so it won't appear - providers are set by installProviderHooks).
	if len(restored.Providers) == 0 {
		t.Error("providers should not be empty after re-enable")
	}

	// Enabled marker file restored.
	if _, err := os.Stat(filepath.Join(semDir, "enabled")); err != nil {
		t.Errorf("enabled marker file should exist after re-enable: %v", err)
	}
}

// TestEnable_UnknownProviderName_ErrorsLoudly verifies that a
// typo in --providers fails with a message that names the
// unknown value and lists valid providers.
func TestEnable_UnknownProviderName_ErrorsLoudly(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}

	// Typo: "calude-code" instead of "claude-code".
	_, err = svc.Enable(ctx, EnableOptions{Providers: []string{"calude-code"}})
	if err == nil {
		t.Fatal("expected error for unknown provider name; got nil")
	}
	if !strings.Contains(err.Error(), "calude-code") {
		t.Errorf("error should name the unknown provider; got %v", err)
	}
	if !strings.Contains(err.Error(), "cursor") {
		t.Errorf("error should list cursor among valid providers; got %v", err)
	}

	// Mixed valid + invalid: same error class so the user does
	// not get a partial install masquerading as success.
	_, err = svc.Enable(ctx, EnableOptions{Providers: []string{"cursor", "calude-code"}})
	if err == nil {
		t.Fatal("expected error for mixed valid/invalid provider list; got nil")
	}
	if !strings.Contains(err.Error(), "calude-code") {
		t.Errorf("mixed-list error should name the unknown provider; got %v", err)
	}
}

// TestEnable_UnknownProviderName_NoPartialInstall verifies that
// provider validation runs before creating local state or
// installing Git hooks.
func TestEnable_UnknownProviderName_NoPartialInstall(t *testing.T) {
	dir := initGitRepo(t)
	ctx := context.Background()

	svc, err := NewEnableService(EnableServiceOptions{RepoPath: dir, Registry: providers.NewHookRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Enable(ctx, EnableOptions{Providers: []string{"calude-code"}})
	if err == nil {
		t.Fatal("expected error for unknown provider name; got nil")
	}

	// .semantica/lineage.db must not exist because validation
	// should run before initLocalState creates it.
	if _, statErr := os.Stat(filepath.Join(dir, ".semantica", "lineage.db")); statErr == nil {
		t.Errorf(".semantica/lineage.db should not exist after a rejected fresh enable")
	}

	// Git hooks must not have been written.
	for _, hookName := range []string{"pre-commit", "post-commit", "commit-msg"} {
		hookPath := filepath.Join(dir, ".git", "hooks", hookName)
		if data, statErr := os.ReadFile(hookPath); statErr == nil {
			if strings.Contains(string(data), "Semantica git hook") {
				t.Errorf("hook %s should not be installed after a rejected fresh enable", hookName)
			}
		}
	}
}

func TestNewEnableService_RejectsNilRegistry(t *testing.T) {
	_, err := NewEnableService(EnableServiceOptions{RepoPath: t.TempDir(), Registry: nil})
	if err == nil {
		t.Fatal("nil registry must be rejected")
	}
}
