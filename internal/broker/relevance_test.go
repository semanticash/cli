package broker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSessionTouchesListedRepo(t *testing.T) {
	t.Setenv("SEMANTICA_HOME", t.TempDir())
	repos := []RegisteredRepo{makeRepo("/work/listed"), {Path: `C:\Work\Win`, CanonicalPath: `C:\Work\Win`, Active: true}}
	esc := func(s string) string { b, _ := json.Marshal(s); return string(b) }

	for _, tc := range []struct {
		name    string
		payload string
		cwd     string
		want    bool
	}{
		{"cwd in listed", `{}`, "/work/listed/sub", true},
		{"unrelated", `{"cwd":"/elsewhere","file_path":"/elsewhere/a.go"}`, "/elsewhere", false},
		{"payload path", `{"tool_input":{"file_path":"/work/listed/a.go"}}`, "/elsewhere", true},
		{"case differs", `{"file_path":"/WORK/Listed/a.go"}`, "/elsewhere", true},
		{"windows escaped", `{"file_path":` + esc(`c:\work\win\a.go`) + `}`, "/elsewhere", true},
		{"windows forward slashes", `{"file_path":"C:/Work/Win/a.go"}`, "/elsewhere", true},
		{"inactive repo", `{"file_path":"/work/off/a.go"}`, "/elsewhere", false},
		{"repo path alone", `{"cwd":"/work/listed"}`, "/elsewhere", true},
		{"repo path at end", `cd /work/listed`, "/elsewhere", true},
		{"shell cd", `{"command":"cd /work/listed && make"}`, "/elsewhere", true},
		{"single quoted", `{"command":"ls '/work/listed'"}`, "/elsewhere", true},
		{"dotted sibling", `{"file_path":"/work/listed.v2/a.go"}`, "/elsewhere", false},
		{"sibling name", `{"cwd":"/work/listed-docs","file_path":"/work/listed-docs/a.go"}`, "/work/listed-docs", false},
		{"sibling then repo", `{"a":"/work/listed-docs/x","b":"/work/listed/y"}`, "/elsewhere", true},
		{"windows sibling", `{"file_path":` + esc(`C:\Work\Win-docs\a.go`) + `}`, "/elsewhere", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SessionTouchesListedRepo("p", []byte(tc.payload), tc.cwd, repos); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Once one payload of a session names a listed repo, the session's later
// payloads are kept even when they name none; other sessions are not.
func TestSessionTouchesListedRepo_RemembersSession(t *testing.T) {
	t.Setenv("SEMANTICA_HOME", t.TempDir())
	repos := []RegisteredRepo{makeRepo("/work/listed")}
	stop := []byte(`{"session_id":"s1","cwd":"/elsewhere"}`)

	if SessionTouchesListedRepo("claude-code", stop, "/elsewhere", repos) {
		t.Fatal("unrelated session kept before it touched a listed repo")
	}
	if !SessionTouchesListedRepo("claude-code", []byte(`{"session_id":"s1","tool_input":{"file_path":"/work/listed/a.go"}}`), "/elsewhere", repos) {
		t.Fatal("edit to a listed repo dropped")
	}
	if !SessionTouchesListedRepo("claude-code", stop, "/elsewhere", repos) {
		t.Error("later payload of the same session dropped")
	}
	if SessionTouchesListedRepo("claude-code", []byte(`{"session_id":"s2","cwd":"/elsewhere"}`), "/elsewhere", repos) {
		t.Error("another session kept")
	}
	if SessionTouchesListedRepo("codex", stop, "/elsewhere", repos) {
		t.Error("same session ID from another provider kept")
	}
}

// A session in a sibling folder whose name extends a listed repo's is not
// kept and leaves no session marker.
func TestSessionTouchesListedRepo_SiblingWritesNoMarker(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SEMANTICA_HOME", home)
	repos := []RegisteredRepo{makeRepo("/x/api")}
	payload := []byte(`{"session_id":"s1","cwd":"/x/api-docs","tool_input":{"file_path":"/x/api-docs/a.md"}}`)

	if SessionTouchesListedRepo("claude-code", payload, "/x/api-docs", repos) {
		t.Error("sibling folder matched the listed repo")
	}
	if entries, err := os.ReadDir(filepath.Join(home, "capture", "listed-sessions")); err == nil && len(entries) > 0 {
		t.Errorf("marker written for a sibling session: %v", entries)
	}
}
