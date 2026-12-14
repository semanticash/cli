package hookconfig

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const marker = "semantica capture test-agent"

var nested = Layout{Nested: true, CommandKey: "command", TimeoutKey: "timeout"}

var flat = Layout{CommandKey: "bash", TimeoutKey: "timeoutSec", Version: 1}

func want() []Hook {
	return []Hook{
		{Event: "Stop", Command: "semantica capture test-agent stop", Timeout: 60},
		{Event: "PostToolUse", Matcher: "Edit", Command: "semantica capture test-agent post-edit", Timeout: 60},
	}
}

// foreign is a user's settings file with unrelated keys, an unknown handler
// field and its own hooks, in a key order that is not alphabetical.
const foreign = `{
  "theme": "dark",
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "notify-send done",
            "async": true,
            "statusMessage": "notifying"
          }
        ]
      }
    ],
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "lint-guard"
          }
        ]
      }
    ]
  },
  "env": {
    "B": "2",
    "A": "1"
  }
}
`

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstall_KeepsForeignHooksAndBacksUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, foreign)

	ch, err := Install(context.Background(), path, nested, marker, want())
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Changed || ch.Backup != path+BackupSuffix {
		t.Fatalf("change = %+v, want changed with a backup", ch)
	}
	if got := read(t, ch.Backup); got != foreign {
		t.Errorf("backup differs from the original:\n%s", got)
	}
	if fi, err := os.Stat(ch.Backup); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %v (%v), want 0600 like the original", fi.Mode().Perm(), err)
	}

	got := read(t, path)
	for _, s := range []string{`"notify-send done"`, `"async": true`, `"statusMessage": "notifying"`, `"lint-guard"`, `"theme": "dark"`} {
		if !strings.Contains(got, s) {
			t.Errorf("merged file lost %s:\n%s", s, got)
		}
	}
	// Key order is kept: theme, hooks, env; env's B before A.
	ordered := strings.Index(got, `"theme"`) < strings.Index(got, `"hooks"`) &&
		strings.Index(got, `"hooks"`) < strings.Index(got, `"env"`) &&
		strings.Index(got, `"B"`) < strings.Index(got, `"A"`)
	if !ordered {
		t.Errorf("key order changed:\n%s", got)
	}
	if st, err := Status(path, nested, marker, want()); err != nil || st != Installed {
		t.Errorf("status = %v, %v; want Installed", st, err)
	}
}

func TestInstall_Idempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, foreign)
	ctx := context.Background()
	if _, err := Install(ctx, path, nested, marker, want()); err != nil {
		t.Fatal(err)
	}
	first := read(t, path)
	backup := read(t, path+BackupSuffix)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	ch, err := Install(ctx, path, nested, marker, want())
	if err != nil {
		t.Fatal(err)
	}
	if ch.Changed || ch.Backup != "" {
		t.Errorf("second install = %+v, want no change", ch)
	}
	if read(t, path) != first {
		t.Error("second install rewrote the file")
	}
	if read(t, path+BackupSuffix) != backup {
		t.Error("second install replaced the backup")
	}
	if fi, _ := os.Stat(path); !fi.ModTime().Equal(old) {
		t.Error("second install touched the file")
	}
	if n := strings.Count(first, marker); n != len(want()) {
		t.Errorf("%d Semantica hooks, want %d", n, len(want()))
	}
}

// A changed hook set replaces the old entries instead of adding to them.
func TestInstall_ReplacesOutdatedEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	ctx := context.Background()
	old := append(want(), Hook{Event: "PreToolUse", Matcher: "Bash", Command: "semantica capture test-agent pre-bash"})
	if _, err := Install(ctx, path, nested, marker, old); err != nil {
		t.Fatal(err)
	}
	if st, _ := Status(path, nested, marker, want()); st != Outdated {
		t.Fatalf("status = %v, want Outdated", st)
	}
	if _, err := Install(ctx, path, nested, marker, want()); err != nil {
		t.Fatal(err)
	}
	got := read(t, path)
	if strings.Contains(got, "pre-bash") || strings.Contains(got, "PreToolUse") {
		t.Errorf("outdated entry kept:\n%s", got)
	}
}

func TestUninstall_RestoresOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, foreign)
	ctx := context.Background()
	if _, err := Install(ctx, path, nested, marker, want()); err != nil {
		t.Fatal(err)
	}
	ch, err := Uninstall(ctx, path, nested, marker)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Changed || ch.Deleted || ch.Backup == "" {
		t.Errorf("change = %+v, want changed, kept, backed up", ch)
	}
	if got := read(t, path); got != foreign {
		t.Errorf("uninstall did not restore the original:\n%s", got)
	}
	if st, _ := Status(path, nested, marker, want()); st != Missing {
		t.Errorf("status = %v, want Missing", st)
	}
}

// A file install created is deleted again on uninstall.
func TestUninstall_DeletesCreatedFile(t *testing.T) {
	for _, l := range []Layout{nested, flat} {
		path := filepath.Join(t.TempDir(), "hooks", "semantica.json")
		ctx := context.Background()
		ch, err := Install(ctx, path, l, marker, want())
		if err != nil {
			t.Fatal(err)
		}
		if ch.Backup != "" {
			t.Errorf("backup %q for a new file", ch.Backup)
		}
		ch, err = Uninstall(ctx, path, l, marker)
		if err != nil {
			t.Fatal(err)
		}
		if !ch.Deleted {
			t.Errorf("change = %+v, want the file deleted", ch)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("file still exists: %v", err)
		}
	}
}

func TestUninstall_MissingFile(t *testing.T) {
	ch, err := Uninstall(context.Background(), filepath.Join(t.TempDir(), "none.json"), nested, marker)
	if err != nil || ch.Changed {
		t.Errorf("change = %+v, err = %v; want nothing", ch, err)
	}
}

// A file that does not parse is reported and left alone.
func TestInstall_MalformedFileUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, `{"hooks": [`)
	if _, err := Install(context.Background(), path, nested, marker, want()); err == nil {
		t.Fatal("want an error for a malformed file")
	}
	if read(t, path) != `{"hooks": [` {
		t.Error("malformed file was changed")
	}
	if _, err := os.Stat(path + BackupSuffix); !os.IsNotExist(err) {
		t.Error("backup written for a failed install")
	}
	if _, err := Status(path, nested, marker, want()); err == nil {
		t.Error("status: want an error for a malformed file")
	}
}

func TestFlatLayout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "semantica.json")
	if _, err := Install(context.Background(), path, flat, marker, want()); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version int                                     `json:"version"`
		Hooks   map[string][]map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(read(t, path)), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 1 {
		t.Errorf("version = %d, want 1", doc.Version)
	}
	stop := doc.Hooks["Stop"]
	if len(stop) != 1 || string(stop[0]["bash"]) != `"semantica capture test-agent stop"` ||
		string(stop[0]["timeoutSec"]) != "60" || string(stop[0]["type"]) != `"command"` {
		t.Errorf("Stop = %+v, want one flat handler with bash and timeoutSec", stop)
	}
}

// Prune is for repository files: no backup next to them.
func TestPrune_NoBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude", "settings.local.json")
	ctx := context.Background()
	if _, err := Install(ctx, path, nested, marker, want()); err != nil {
		t.Fatal(err)
	}
	ch, err := Prune(ctx, path, nested, marker)
	if err != nil || !ch.Deleted || ch.Backup != "" {
		t.Errorf("change = %+v, err = %v; want deleted without a backup", ch, err)
	}
	if _, err := os.Stat(path + BackupSuffix); !os.IsNotExist(err) {
		t.Error("prune wrote a backup")
	}
}

// A group that holds both a Semantica handler and a foreign one keeps the
// foreign one.
func TestUninstall_SharedGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, `{"hooks":{"Stop":[{"hooks":[`+
		`{"type":"command","command":"semantica capture test-agent stop"},`+
		`{"type":"command","command":"make fmt"}]}]}}`)
	ch, err := Uninstall(context.Background(), path, nested, marker)
	if err != nil || !ch.Changed || ch.Deleted {
		t.Fatalf("change = %+v, err = %v", ch, err)
	}
	got := read(t, path)
	if strings.Contains(got, marker) || !strings.Contains(got, "make fmt") {
		t.Errorf("after uninstall:\n%s", got)
	}
	if st, _ := Status(path, nested, marker, want()); st != Missing {
		t.Errorf("status = %v, want Missing", st)
	}
}
