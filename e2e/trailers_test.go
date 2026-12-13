//go:build e2e

package e2e_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var sessionIDPattern = regexp.MustCompile(`^sx_[0-9A-HJKMNP-TV-Z]{26}$`)

// sessionTrailers returns the Semantica-Session values of the HEAD commit.
func sessionTrailers(t *testing.T, env []string, dir string) []string {
	t.Helper()
	out := runGit(t, env, dir, "log", "-1", "--format=%(trailers:key=Semantica-Session,valueonly)")
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if v := strings.TrimSpace(line); v != "" {
			ids = append(ids, v)
		}
	}
	return ids
}

// oneSessionID asserts HEAD has exactly one session trailer and returns it.
func oneSessionID(t *testing.T, env []string, dir string) string {
	t.Helper()
	ids := sessionTrailers(t, env, dir)
	if len(ids) != 1 || !sessionIDPattern.MatchString(ids[0]) {
		body := runGit(t, env, dir, "log", "-1", "--format=%B")
		t.Fatalf("session trailers = %q, want one sx_ ULID in:\n%s", ids, body)
	}
	return ids[0]
}

// checkpointForCommit returns the checkpoint ID linked to commit, or "".
func checkpointForCommit(t *testing.T, env []string, dir, commit string) string {
	t.Helper()
	for _, item := range listCheckpoints(t, env, dir).Items {
		if item.CommitHash == commit {
			return item.ID
		}
	}
	return ""
}

func head(t *testing.T, env []string, dir string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, env, dir, "rev-parse", "HEAD"))
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCommitGetsOneSessionTrailerAndCheckpoint(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)

	sha := commitFile(t, env, dir, "hello.go", "package main\n", "add hello.go")

	id := oneSessionID(t, env, dir)
	body := runGit(t, env, dir, "log", "-1", "--format=%B")
	for _, old := range []string{"Semantica-Checkpoint:", "Semantica-Attribution:", "Semantica-Diagnostics:"} {
		if strings.Contains(body, old) {
			t.Errorf("commit has %s trailer:\n%s", old, body)
		}
	}
	if got := checkpointForCommit(t, env, dir, sha); got != id {
		t.Errorf("checkpoint linked to commit = %q, want trailer id %s", got, id)
	}
}

func TestNoVerifyCommitGetsTrailerAndCheckpoint(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)

	writeFile(t, dir, "a.txt", "a\n")
	runGit(t, env, dir, "add", "a.txt")
	runGit(t, env, dir, "commit", "--no-verify", "-m", "skip hooks")

	id := oneSessionID(t, env, dir)
	if got := checkpointForCommit(t, env, dir, head(t, env, dir)); got != id {
		t.Errorf("checkpoint = %q, want %s", got, id)
	}
}

func TestCommitAllLinksCheckpoint(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)

	writeFile(t, dir, "README.md", "# changed\n")
	runGit(t, env, dir, "commit", "-a", "-m", "edit readme")

	id := oneSessionID(t, env, dir)
	if got := checkpointForCommit(t, env, dir, head(t, env, dir)); got != id {
		t.Errorf("commit -a checkpoint = %q, want %s", got, id)
	}
}

func TestAmendKeepsSessionID(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)

	commitFile(t, env, dir, "a.txt", "a\n", "add a")
	id := oneSessionID(t, env, dir)

	writeFile(t, dir, "a.txt", "a2\n")
	runGit(t, env, dir, "add", "a.txt")
	runGit(t, env, dir, "commit", "--amend", "--no-edit")

	if got := oneSessionID(t, env, dir); got != id {
		t.Errorf("amend changed session id %s -> %s", id, got)
	}
	if got := checkpointForCommit(t, env, dir, head(t, env, dir)); got != id {
		t.Errorf("amended commit checkpoint = %q, want %s", got, id)
	}
}

func TestReusedMessageGetsNewSessionID(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)

	first := commitFile(t, env, dir, "a.txt", "a\n", "add a")
	id := oneSessionID(t, env, dir)

	writeFile(t, dir, "b.txt", "b\n")
	runGit(t, env, dir, "add", "b.txt")
	runGit(t, env, dir, "commit", "-C", first)

	if got := oneSessionID(t, env, dir); got == id {
		t.Errorf("commit -C reused session id %s", id)
	}
}

func TestMergeCommitGetsNoTrailer(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	base := strings.TrimSpace(runGit(t, env, dir, "branch", "--show-current"))

	runGit(t, env, dir, "checkout", "-b", "side")
	commitFile(t, env, dir, "side.txt", "s\n", "side change")
	runGit(t, env, dir, "checkout", base)
	commitFile(t, env, dir, "main.txt", "m\n", "main change")
	runGit(t, env, dir, "merge", "--no-ff", "--no-edit", "side")

	if ids := sessionTrailers(t, env, dir); len(ids) != 0 {
		t.Errorf("merge commit has session trailers %q", ids)
	}
}

// A squash message lists the squashed commits indented, their trailers
// included. The squash commit gets its own ID and those lines stay as body text.
func TestSquashMergeGetsNewSessionID(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	base := strings.TrimSpace(runGit(t, env, dir, "branch", "--show-current"))

	runGit(t, env, dir, "checkout", "-b", "feat")
	commitFile(t, env, dir, "b.txt", "b\n", "add b")
	idB := oneSessionID(t, env, dir)
	commitFile(t, env, dir, "c.txt", "c\n", "add c")
	idC := oneSessionID(t, env, dir)
	runGit(t, env, dir, "checkout", base)
	runGit(t, env, dir, "merge", "--squash", "feat")
	runGit(t, env, dir, "commit", "--no-edit")

	id := oneSessionID(t, env, dir)
	if id == idB || id == idC {
		t.Fatalf("squash commit reused session id %s", id)
	}
	body := runGit(t, env, dir, "log", "-1", "--format=%B")
	for _, old := range []string{idB, idC} {
		if !strings.Contains(body, "    Semantica-Session: "+old+"\n") {
			t.Errorf("squashed commit line for %s missing or changed:\n%s", old, body)
		}
	}
	if got := checkpointForCommit(t, env, dir, head(t, env, dir)); got != id {
		t.Errorf("squash commit checkpoint = %q, want %s", got, id)
	}
}

// git runs prepare-commit-msg for cherry-pick with source "message", so the
// copy gets its own ID and checkpoint and the original keeps its own.
func TestCherryPickGetsNewSessionID(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	base := strings.TrimSpace(runGit(t, env, dir, "branch", "--show-current"))

	runGit(t, env, dir, "checkout", "-b", "feat")
	orig := commitFile(t, env, dir, "b.txt", "b\n", "add b")
	id := oneSessionID(t, env, dir)
	runGit(t, env, dir, "checkout", base)
	runGit(t, env, dir, "cherry-pick", orig)

	picked := oneSessionID(t, env, dir)
	if picked == id {
		t.Fatalf("cherry-pick reused session id %s", id)
	}
	if got := checkpointForCommit(t, env, dir, head(t, env, dir)); got != picked {
		t.Errorf("cherry-picked commit checkpoint = %q, want %s", got, picked)
	}
	if got := checkpointForCommit(t, env, dir, orig); got != id {
		t.Errorf("original commit checkpoint = %q, want %s", got, id)
	}
}

// A rebase keeps each commit's ID and writes no handoff, so post-commit links
// nothing to the rewritten commit; the checkpoint stays on the original.
func TestRebaseKeepsSessionIDUnlinked(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	base := strings.TrimSpace(runGit(t, env, dir, "branch", "--show-current"))

	runGit(t, env, dir, "checkout", "-b", "feat")
	orig := commitFile(t, env, dir, "b.txt", "b\n", "add b")
	id := oneSessionID(t, env, dir)
	runGit(t, env, dir, "checkout", base)
	commitFile(t, env, dir, "m.txt", "m\n", "main change")
	runGit(t, env, dir, "checkout", "feat")
	runGit(t, env, dir, "rebase", base)

	rebased := head(t, env, dir)
	if rebased == orig {
		t.Fatal("rebase did not rewrite the commit")
	}
	if got := oneSessionID(t, env, dir); got != id {
		t.Errorf("rebased commit id = %s, want %s", got, id)
	}
	if got := checkpointForCommit(t, env, dir, rebased); got != "" {
		t.Errorf("rebased commit linked to checkpoint %s, want none", got)
	}
	if got := checkpointForCommit(t, env, dir, orig); got != id {
		t.Errorf("original commit checkpoint = %q, want %s", got, id)
	}
}

// A commit made before enable has no trailer; replaying it in a rebase adds
// none and creates no checkpoint.
func TestRebaseLeavesUntrailedCommitAlone(t *testing.T) {
	dir, env := initGitRepo(t)
	base := strings.TrimSpace(runGit(t, env, dir, "branch", "--show-current"))
	runGit(t, env, dir, "checkout", "-b", "feat")
	commitFile(t, env, dir, "b.txt", "b\n", "add b")
	runGit(t, env, dir, "checkout", base)

	enableRepo(t, env, dir)
	commitFile(t, env, dir, "m.txt", "m\n", "main change")
	runGit(t, env, dir, "checkout", "feat")
	runGit(t, env, dir, "rebase", base)

	if ids := sessionTrailers(t, env, dir); len(ids) != 0 {
		t.Errorf("rebased commit got session trailers %q", ids)
	}
	if got := checkpointForCommit(t, env, dir, head(t, env, dir)); got != "" {
		t.Errorf("rebased commit linked to checkpoint %s, want none", got)
	}
}

// The editor sees the trailer below the subject line, not inside it.
func TestEditorCommitKeepsSubjectSeparate(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)

	editor := filepath.Join(t.TempDir(), "editor.sh")
	script := "#!/bin/sh\n{ printf 'Typed subject'; cat \"$1\"; } > \"$1.tmp\" && mv \"$1.tmp\" \"$1\"\n"
	if err := os.WriteFile(editor, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "a.txt", "a\n")
	runGit(t, env, dir, "add", "a.txt")
	runGit(t, append(env, "GIT_EDITOR="+editor), dir, "commit")

	if subject := strings.TrimSpace(runGit(t, env, dir, "log", "-1", "--format=%s")); subject != "Typed subject" {
		t.Errorf("subject = %q, want the typed subject alone", subject)
	}
	oneSessionID(t, env, dir)
}

// A repository's own prepare-commit-msg hook keeps running next to Semantica's.
func TestExistingPrepareCommitMsgHookKeepsRunning(t *testing.T) {
	dir, env := initGitRepo(t)
	hook := filepath.Join(dir, ".git", "hooks", "prepare-commit-msg")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	userHook := "#!/bin/sh\ngit interpret-trailers --in-place --trailer 'User-Hook: ran' \"$1\"\n"
	if err := os.WriteFile(hook, []byte(userHook), 0o755); err != nil {
		t.Fatal(err)
	}
	enableRepo(t, env, dir)

	commitFile(t, env, dir, "a.txt", "a\n", "add a")

	oneSessionID(t, env, dir)
	if got := runGit(t, env, dir, "log", "-1", "--format=%(trailers:key=User-Hook,valueonly)"); strings.TrimSpace(got) != "ran" {
		t.Errorf("user hook trailer = %q, want ran", got)
	}
}

func TestTrailersDisabledStillLinksCheckpoint(t *testing.T) {
	dir, env := initGitRepo(t)
	enableRepo(t, env, dir)
	runSem(t, env, dir, "set", "trailers", "disabled")

	sha := commitFile(t, env, dir, "a.txt", "a\n", "add a")

	if ids := sessionTrailers(t, env, dir); len(ids) != 0 {
		t.Errorf("trailers disabled but commit has %q", ids)
	}
	if got := checkpointForCommit(t, env, dir, sha); !sessionIDPattern.MatchString(got) {
		t.Errorf("checkpoint for commit = %q, want an sx_ id", got)
	}
}

func TestNoTrailersWithoutEnable(t *testing.T) {
	dir, env := initGitRepo(t)
	// Deliberately NOT enabling semantica.

	commitFile(t, env, dir, "hello.go",
		"package main\n\nfunc hello() {}\n", "add hello.go")

	body := runGit(t, env, dir, "log", "-1", "--format=%B")
	if strings.Contains(body, "Semantica-") {
		t.Errorf("found Semantica trailer without enable:\n%s", body)
	}
}
