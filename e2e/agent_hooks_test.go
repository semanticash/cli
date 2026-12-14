//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// agentDirs creates isolated config folders for every agent with user-level
// hooks and returns env pointing at them.
func agentDirs(t *testing.T, env []string) (claude, codex, copilot string, out []string) {
	t.Helper()
	base := scratchDir(t)
	claude = filepath.Join(base, "claude")
	codex = filepath.Join(base, "codex")
	copilot = filepath.Join(base, "copilot")
	for _, d := range []string{claude, codex, copilot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return claude, codex, copilot, withEnv(env,
		"CLAUDE_CONFIG_DIR="+claude, "CODEX_HOME="+codex, "COPILOT_HOME="+copilot)
}

type agentInstallJSON struct {
	Agents struct {
		Agents []struct {
			Name   string `json:"name"`
			Error  string `json:"error"`
			Change struct {
				Path    string `json:"path"`
				Changed bool   `json:"changed"`
				Backup  string `json:"backup"`
			} `json:"change"`
		} `json:"agents"`
		RepoHooksRemoved []string `json:"repo_hooks_removed"`
	} `json:"agents"`
}

func installJSON(t *testing.T, env []string, dir string) agentInstallJSON {
	t.Helper()
	var out agentInstallJSON
	if err := json.Unmarshal([]byte(runSemRaw(t, env, dir, nil, "install", "--json")), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// install writes each agent's user-level hooks next to the user's own,
// removes the hooks earlier versions left in listed repositories, changes
// nothing on a second run, and uninstall restores the user's files.
func TestInstallAgentHooksUserLevel(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	claude, codex, copilot, env := agentDirs(t, env)

	userSettings := "{\n  \"model\": \"opus\",\n  \"hooks\": {\n    \"Stop\": [\n      {\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"say done\"\n          }\n        ]\n      }\n    ]\n  }\n}\n"
	settings := filepath.Join(claude, "settings.json")
	if err := os.WriteFile(settings, []byte(userSettings), 0o644); err != nil {
		t.Fatal(err)
	}
	leftovers := map[string]string{
		".claude/settings.local.json":  `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"semantica capture claude-code pre-bash"}]}]}}`,
		".codex/hooks.json":            `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"semantica capture codex pre-tool-use"}]}]}}`,
		".github/hooks/semantica.json": `{"version":1,"hooks":{"preToolUse":[{"type":"command","bash":"semantica capture copilot pre-tool-use"}]}}`,
	}
	for rel, body := range leftovers {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	res := installJSON(t, env, dir)
	if len(res.Agents.Agents) != 3 {
		t.Fatalf("agents = %+v, want three", res.Agents.Agents)
	}
	for _, a := range res.Agents.Agents {
		if a.Error != "" || !a.Change.Changed {
			t.Errorf("%s: %+v", a.Name, a)
		}
	}
	files := map[string]string{
		"claude-code": settings,
		"codex":       filepath.Join(codex, "hooks.json"),
		"copilot":     filepath.Join(copilot, "hooks", "semantica.json"),
	}
	for name, path := range files {
		got := readFile(t, path)
		if !strings.Contains(got, "semantica capture "+name) {
			t.Errorf("%s hooks missing from %s", name, path)
		}
		for _, pre := range []string{"PreToolUse", "preToolUse", "pre-bash", "pre-agent", "pre-tool-use"} {
			if strings.Contains(got, pre) {
				t.Errorf("%s registers %s", path, pre)
			}
		}
		if strings.Contains(got, filepath.Dir(semBinary)) {
			t.Errorf("%s names the binary by path", path)
		}
	}
	got := readFile(t, settings)
	if !strings.Contains(got, `"say done"`) || !strings.Contains(got, `"model": "opus"`) {
		t.Errorf("user settings lost:\n%s", got)
	}
	if readFile(t, settings+".semantica-backup") != userSettings {
		t.Error("backup does not hold the original settings")
	}
	for rel := range leftovers {
		if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
			t.Errorf("%s left in the repository", rel)
		}
	}
	if len(res.Agents.RepoHooksRemoved) != 1 {
		t.Errorf("repo hooks removed in %v, want the listed repository", res.Agents.RepoHooksRemoved)
	}

	// A second run changes nothing.
	first := map[string]string{}
	for name, path := range files {
		first[name] = readFile(t, path)
	}
	for _, a := range installJSON(t, env, dir).Agents.Agents {
		if a.Change.Changed {
			t.Errorf("second install changed %s", a.Name)
		}
	}
	for name, path := range files {
		if readFile(t, path) != first[name] {
			t.Errorf("second install rewrote %s", path)
		}
	}

	runSemRaw(t, env, dir, nil, "uninstall")
	if got := readFile(t, settings); got != userSettings {
		t.Errorf("settings after uninstall:\n%s", got)
	}
	for _, name := range []string{"codex", "copilot"} {
		if _, err := os.Stat(files[name]); !os.IsNotExist(err) {
			t.Errorf("%s still exists after uninstall", files[name])
		}
	}
}

// A session started in a linked worktree is recorded in the main
// repository's store; the worktree gets no store of its own.
func TestWorktreeSessionCapturedInSharedStore(t *testing.T) {
	listed, env := initGitRepo(t)
	enableRepo(t, env, listed)
	wt := addWorktree(t, env, listed, "feature")
	claudeDir := filepath.Join(scratchDir(t), "claude")
	env = withEnv(env, "CLAUDE_CONFIG_DIR="+claudeDir)

	claudeTurn(t, env, wt, claudeDir, "sess-worktree", filepath.Join(wt, "wt.go"))

	if n := sessionCount(t, env, listed); n == 0 {
		t.Error("worktree session not recorded in the main repository's store")
	}
	assertNoStore(t, wt)
}

// captureQuiet runs one capture hook and requires exit 0 and no stdout.
func captureQuiet(t *testing.T, env []string, cwd, provider, hook, payload string) {
	t.Helper()
	cmd := exec.Command(semBinary, "capture", provider, hook)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdin = strings.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Errorf("capture %s %s: %v\n%s", provider, hook, err, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("capture %s %s wrote to stdout: %q", provider, hook, stdout.String())
	}
}

// Other agents run imported hooks: Cursor runs the Claude Code user hooks,
// and the Grok Build TUI may run Claude Code or Cursor hooks. Their sessions
// in a listed repository record nothing under those providers, and every
// hook exits 0 without output.
func TestForeignAgentSessionsRecordNothing(t *testing.T) {
	listed, _, _, semHome, env := listedAndUnlisted(t)
	home := listed // initGitRepo sets HOME to the repository folder
	objects := filepath.Join(semHome, "objects")
	before := fileCount(t, objects)

	transcript := func(rel string) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]},"timestamp":"2026-03-12T00:00:01Z"}` + "\n"
		if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	claudeHooks := func(session, tr string) {
		base := fmt.Sprintf(`"session_id":%q,"transcript_path":%q,"cwd":%q`, session, tr, listed)
		target := filepath.Join(listed, "foreign.go")
		captureQuiet(t, env, listed, "claude-code", "session-start", "{"+base+`,"source":"startup"}`)
		captureQuiet(t, env, listed, "claude-code", "user-prompt-submit", "{"+base+`,"prompt":"write it"}`)
		captureQuiet(t, env, listed, "claude-code", "post-write", "{"+base+fmt.Sprintf(
			`,"tool_name":"Write","tool_use_id":"t1","tool_input":{"file_path":%q,"content":"package main"},"tool_response":{"success":true}}`, target))
		captureQuiet(t, env, listed, "claude-code", "post-bash", "{"+base+
			`,"tool_name":"Bash","tool_use_id":"t2","tool_input":{"command":"go build"},"tool_response":{"stdout":""}}`)
		captureQuiet(t, env, listed, "claude-code", "post-agent", "{"+base+
			`,"tool_name":"Agent","tool_use_id":"t3","tool_input":{"prompt":"review"},"tool_response":{}}`)
		captureQuiet(t, env, listed, "claude-code", "stop", "{"+base+"}")
		captureQuiet(t, env, listed, "claude-code", "session-end", "{"+base+"}")
	}

	// Cursor running the imported Claude Code user hooks.
	enc := strings.ReplaceAll(strings.TrimPrefix(listed, "/"), "/", "-")
	claudeHooks("cursor-conv-1", transcript(filepath.Join(".cursor", "projects", enc, "agent-transcripts", "cursor-conv-1", "cursor-conv-1.jsonl")))

	// The Grok Build TUI running imported Claude Code hooks.
	grokTr := transcript(filepath.Join(".grok", "sessions", "grok-1", "transcript.jsonl"))
	claudeHooks("grok-1", grokTr)

	// The Grok Build TUI running a listed repository's Cursor hooks.
	cur := fmt.Sprintf(`"conversation_id":"grok-1","generation_id":"g1","transcript_path":%q,"cwd":%q,"workspace_roots":[%q]`, grokTr, listed, listed)
	captureQuiet(t, env, listed, "cursor", "before-submit-prompt", "{"+cur+`,"prompt":"write it"}`)
	captureQuiet(t, env, listed, "cursor", "pre-tool-use", "{"+cur+`,"tool_name":"Shell","tool_use_id":"s1","tool_input":{"command":"go build"}}`)
	captureQuiet(t, env, listed, "cursor", "post-tool-use", "{"+cur+`,"tool_name":"Shell","tool_use_id":"s1","tool_input":{"command":"go build"},"tool_output":"ok"}`)
	captureQuiet(t, env, listed, "cursor", "after-file-edit", "{"+cur+fmt.Sprintf(`,"file_path":%q,"edits":[{"old_string":"","new_string":"x"}]}`, filepath.Join(listed, "foreign.go")))
	captureQuiet(t, env, listed, "cursor", "stop", "{"+cur+`,"status":"completed"}`)

	if n := sessionCount(t, env, listed); n != 0 {
		t.Errorf("listed repo recorded %d sessions from other agents", n)
	}
	if n := fileCount(t, objects) - before; n != 0 {
		t.Errorf("other agents' sessions wrote %d blobs to the shared store", n)
	}
	if n := fileCount(t, filepath.Join(semHome, "unresolved-mutations")); n != 0 {
		t.Errorf("other agents' sessions retained %d edits", n)
	}
}
