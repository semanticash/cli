//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// claudeTurn plays one Claude Code turn that writes target, with every hook
// process running in cwd: prompt, the Write tool hook, then stop.
func claudeTurn(t *testing.T, env []string, cwd, claudeDir, sessionID, target string) {
	t.Helper()
	transcriptDir := filepath.Join(claudeDir, "projects", sessionID)
	if err := os.MkdirAll(transcriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(transcriptDir, "transcript.jsonl")
	if _, err := os.Stat(transcript); os.IsNotExist(err) {
		initial := `{"type":"system","message":{"content":[]},"timestamp":"2026-03-12T00:00:00Z"}` + "\n"
		if err := os.WriteFile(transcript, []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runSemRaw(t, env, cwd, []byte(fmt.Sprintf(
		`{"session_id":%q,"transcript_path":%q,"cwd":%q,"prompt":"write it","model":"claude-sonnet-4-6"}`,
		sessionID, transcript, cwd)), "capture", "claude-code", "user-prompt-submit")

	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(f, "%s\n%s\n",
		fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":%q,"content":"package main"}}]},"timestamp":"2026-03-12T00:00:01Z"}`, target),
		`{"type":"result","result":{"type":"success"},"timestamp":"2026-03-12T00:00:02Z"}`)
	f.Close()
	if err := os.WriteFile(target, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}

	runSemRaw(t, env, cwd, []byte(fmt.Sprintf(
		`{"session_id":%q,"transcript_path":%q,"cwd":%q,"tool_name":"Write","tool_use_id":"t1","tool_input":{"file_path":%q,"content":"package main"},"tool_response":{"filePath":%q,"success":true}}`,
		sessionID, transcript, cwd, target, target)), "capture", "claude-code", "post-write")

	runSemRaw(t, env, cwd, []byte(fmt.Sprintf(
		`{"session_id":%q,"transcript_path":%q,"cwd":%q}`, sessionID, transcript, cwd)),
		"capture", "claude-code", "stop")
}

// sessionCount returns how many sessions the repository's store holds.
func sessionCount(t *testing.T, env []string, dir string) int {
	t.Helper()
	var sess sessionsOutput
	if err := json.Unmarshal([]byte(runSem(t, env, dir, "sessions", "--all", "--json")), &sess); err != nil {
		t.Fatal(err)
	}
	return len(sess.Sessions)
}

// fileCount counts regular files under dir; a missing dir has none.
func fileCount(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return filepath.SkipDir
			}
			return err
		}
		if d.Type().IsRegular() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func withEnv(env []string, kv ...string) []string {
	return append(append([]string(nil), env...), kv...)
}

// listedAndUnlisted enables one repository and creates an unlisted one and a
// Claude config folder outside it, so no payload path mentions the listed
// repository by accident.
func listedAndUnlisted(t *testing.T) (listed, unlisted, claudeDir, semHome string, env []string) {
	t.Helper()
	listed, env = initGitRepo(t)
	enableRepo(t, env, listed)
	outside := scratchDir(t)
	unlisted = filepath.Join(outside, "unlisted")
	runGit(t, env, outside, "init", "-q", unlisted)
	claudeDir = filepath.Join(outside, "claude")
	semHome = filepath.Join(listed, ".semantica-global")
	return listed, unlisted, claudeDir, semHome, withEnv(env, "CLAUDE_CONFIG_DIR="+claudeDir)
}

// SEMANTICA_DISABLED=1 turns every hook into a no-op: a commit gets no trailer
// or checkpoint, and an agent session records nothing.
func TestDisabledEnvSkipsAllHooks(t *testing.T) {
	dir, _, claudeDir, _, env := listedAndUnlisted(t)
	off := withEnv(env, "SEMANTICA_DISABLED=1")

	sha := commitFile(t, off, dir, "a.txt", "a\n", "while disabled")
	if ids := sessionTrailers(t, env, dir); len(ids) != 0 {
		t.Errorf("commit got session trailers %q", ids)
	}
	if got := checkpointForCommit(t, env, dir, sha); got != "" {
		t.Errorf("commit linked to checkpoint %s", got)
	}

	claudeTurn(t, off, dir, claudeDir, "sess-disabled", filepath.Join(dir, "b.go"))
	if n := sessionCount(t, env, dir); n != 0 {
		t.Errorf("sessions recorded while disabled: %d", n)
	}
	// The same turn without the variable is recorded.
	claudeTurn(t, env, dir, claudeDir, "sess-enabled", filepath.Join(dir, "c.go"))
	if n := sessionCount(t, env, dir); n == 0 {
		t.Error("session not recorded without SEMANTICA_DISABLED")
	}
}

// A session in an unlisted repository that never mentions a listed one
// stores nothing: no shared blobs and no retained edits.
func TestUnlistedSessionStoresNothing(t *testing.T) {
	listed, unlisted, claudeDir, semHome, env := listedAndUnlisted(t)
	objects := filepath.Join(semHome, "objects")
	before := fileCount(t, objects)

	claudeTurn(t, env, unlisted, claudeDir, "sess-unlisted", filepath.Join(unlisted, "x.go"))

	if n := fileCount(t, objects) - before; n != 0 {
		t.Errorf("unlisted session wrote %d blobs to the shared store", n)
	}
	if n := fileCount(t, filepath.Join(semHome, "unresolved-mutations")); n != 0 {
		t.Errorf("unlisted session retained %d edits", n)
	}
	if n := sessionCount(t, env, listed); n != 0 {
		t.Errorf("listed repo recorded %d sessions", n)
	}
}

// A session in a sibling folder whose name extends the listed repo's (api
// next to api-docs) stores nothing and writes no session marker.
func TestSiblingFolderSessionStoresNothing(t *testing.T) {
	listed, env := initGitRepo(t)
	enableRepo(t, env, listed)
	sibling := listed + "-docs"
	t.Cleanup(func() { os.RemoveAll(sibling) })
	runGit(t, env, filepath.Dir(listed), "init", "-q", sibling)
	claudeDir := filepath.Join(scratchDir(t), "claude")
	env = withEnv(env, "CLAUDE_CONFIG_DIR="+claudeDir)
	semHome := filepath.Join(listed, ".semantica-global")
	objects := filepath.Join(semHome, "objects")
	before := fileCount(t, objects)

	claudeTurn(t, env, sibling, claudeDir, "sess-sibling", filepath.Join(sibling, "x.go"))

	if n := fileCount(t, objects) - before; n != 0 {
		t.Errorf("sibling session wrote %d blobs to the shared store", n)
	}
	if n := fileCount(t, filepath.Join(semHome, "capture", "listed-sessions")); n != 0 {
		t.Errorf("sibling session wrote %d session markers", n)
	}
	if n := sessionCount(t, env, listed); n != 0 {
		t.Errorf("listed repo recorded %d sessions", n)
	}
}

// A session launched in a listed repository that edits an unlisted one keeps
// no copy of that edit.
func TestListedSessionDropsUnlistedEdit(t *testing.T) {
	listed, unlisted, claudeDir, semHome, env := listedAndUnlisted(t)

	claudeTurn(t, env, listed, claudeDir, "sess-out", filepath.Join(unlisted, "x.go"))

	if n := fileCount(t, filepath.Join(semHome, "unresolved-mutations")); n != 0 {
		t.Errorf("edit to an unlisted repo retained %d times", n)
	}
}

// A session launched in an unlisted folder that edits a listed repository is
// still recorded there. The edit's tool hook names the listed path; from then
// on every hook of the session is kept, so the next turn is recorded in full.
func TestCrossRepoSessionStillCaptures(t *testing.T) {
	listed, unlisted, claudeDir, _, env := listedAndUnlisted(t)

	claudeTurn(t, env, unlisted, claudeDir, "sess-cross", filepath.Join(listed, "cross.go"))
	claudeTurn(t, env, unlisted, claudeDir, "sess-cross", filepath.Join(listed, "cross2.go"))

	if n := sessionCount(t, env, listed); n == 0 {
		t.Error("cross-repo session not recorded in the listed repository")
	}
}
