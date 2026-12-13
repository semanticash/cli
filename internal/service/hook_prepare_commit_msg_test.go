package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/semanticash/cli/internal/util"
)

var sessionIDPattern = regexp.MustCompile(`^sx_[0-9A-HJKMNP-TV-Z]{26}$`)

// setupPrepareRepo returns an enabled repo with a staged change and a message
// file holding msg.
func setupPrepareRepo(t *testing.T, msg string) (dir, msgFile string) {
	t.Helper()
	dir = initGitRepo(t)
	enableSemantica(t, context.Background(), dir)
	stageFile(t, dir, "a.txt", "hello\n")
	msgFile = filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(msgFile, []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, msgFile
}

func runPrepare(t *testing.T, dir, msgFile, source, from string) string {
	t.Helper()
	if err := NewPrepareCommitMsgService().Run(context.Background(), dir, msgFile, source, from); err != nil {
		t.Fatalf("prepare-commit-msg: %v", err)
	}
	out, err := os.ReadFile(msgFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// sessionTrailers returns the values of every session trailer in msg.
func sessionTrailers(msg string) []string {
	var ids []string
	for _, line := range strings.Split(msg, "\n") {
		if v, ok := sessionTrailerValue(line); ok {
			ids = append(ids, v)
		}
	}
	return ids
}

func handoffID(t *testing.T, dir string) (commitHandoff, bool) {
	t.Helper()
	h, ok, err := readCommitHandoff(testHandoffPath(t, dir))
	if err != nil {
		t.Fatalf("read handoff: %v", err)
	}
	return h, ok
}

func setTrailers(t *testing.T, dir string, on bool) {
	t.Helper()
	semDir := filepath.Join(dir, ".semantica")
	s, err := util.ReadSettings(semDir)
	if err != nil {
		t.Fatal(err)
	}
	s.Trailers = &on
	if err := util.WriteSettings(semDir, s); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareCommitMsg_AddsOneTrailerAndHandoff(t *testing.T) {
	dir, msgFile := setupPrepareRepo(t, "Add a\n")
	out := runPrepare(t, dir, msgFile, "message", "")

	ids := sessionTrailers(out)
	if len(ids) != 1 || !sessionIDPattern.MatchString(ids[0]) {
		t.Fatalf("trailers = %q in %q, want one sx_ ULID", ids, out)
	}
	if !strings.HasPrefix(out, "Add a\n\n") {
		t.Errorf("subject not separated from trailer: %q", out)
	}
	h, ok := handoffID(t, dir)
	if !ok || h.CheckpointID != ids[0] {
		t.Fatalf("handoff = %+v ok=%v, want checkpoint %s", h, ok, ids[0])
	}
	if h.Tree != gitRun(t, dir, "write-tree") || h.Head != gitRun(t, dir, "rev-parse", "HEAD") {
		t.Errorf("handoff tree/head = %s/%s, want staged tree and HEAD", h.Tree, h.Head)
	}
}

// Only an amend keeps an ID; a -F message that already has a trailer, such as
// one saved from another commit, gets a new ID in place of the old one.
func TestPrepareCommitMsg_ExistingTrailerReplaced(t *testing.T) {
	const old = "sx_01JF0000000000000000000000"
	dir, msgFile := setupPrepareRepo(t, "Add a\n\n"+SessionTrailerKey+": "+old+"\n")
	out := runPrepare(t, dir, msgFile, "message", "")
	ids := sessionTrailers(out)
	if len(ids) != 1 || ids[0] == old || out != "Add a\n\n"+SessionTrailerKey+": "+ids[0]+"\n" {
		t.Fatalf("message = %q, want one new trailer", out)
	}
	if h, ok := handoffID(t, dir); !ok || h.CheckpointID != ids[0] {
		t.Errorf("handoff = %+v, want %s", h, ids[0])
	}
}

// A squash message lists the squashed commits indented, trailers included.
// Those lines are body text: the commit gets a new ID and they stay as written.
func TestPrepareCommitMsg_SquashGetsNewID(t *testing.T) {
	const a, b = "sx_01JF00000000000000000000AA", "sx_01JF00000000000000000000BB"
	body := "Squashed commit of the following:\n\ncommit 1111\nAuthor: a <a@b>\n\n    add c\n\n    " +
		SessionTrailerKey + ": " + b + "\n\ncommit 2222\nAuthor: a <a@b>\n\n    add b\n\n    " +
		SessionTrailerKey + ": " + a + "\n"
	dir, msgFile := setupPrepareRepo(t, body)
	out := runPrepare(t, dir, msgFile, "squash", "")
	ids := sessionTrailers(out)
	if len(ids) != 1 || ids[0] == a || ids[0] == b {
		t.Fatalf("trailers = %v, want one new ID in %q", ids, out)
	}
	if !strings.HasPrefix(out, body) {
		t.Errorf("squashed commit lines changed: %q", out)
	}
	if h, ok := handoffID(t, dir); !ok || h.CheckpointID != ids[0] {
		t.Errorf("handoff = %+v, want %s", h, ids[0])
	}
}

func TestSessionTrailerID_OnlyTrailerBlock(t *testing.T) {
	const id = "sx_01JF0000000000000000000003"
	tests := []struct{ name, msg, want string }{
		{"trailer block", "Subject\n\nBody\n\n" + SessionTrailerKey + ": " + id + "\n", id},
		{"indented", "Subject\n\n    " + SessionTrailerKey + ": " + id + "\n", ""},
		{"in body paragraph", "Subject\n\n" + SessionTrailerKey + ": " + id + "\n\nMore text\n", ""},
		{"subject only", SessionTrailerKey + ": " + id + "\n", ""},
		{"before comments", "Subject\n\n" + SessionTrailerKey + ": " + id + "\n\n# Please enter\n", id},
		{"CRLF", "Subject\r\n\r\n" + SessionTrailerKey + ": " + id + "\r\n", id},
	}
	for _, tt := range tests {
		if got := sessionTrailerID(tt.msg); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
	indented := "Subject\n\n    " + SessionTrailerKey + ": " + id + "\n"
	if got := removeSessionTrailers(indented); got != indented {
		t.Errorf("removeSessionTrailers changed indented body: %q", got)
	}
}

func TestPrepareCommitMsg_AmendKeepsID(t *testing.T) {
	const id = "sx_01JF0000000000000000000001"
	msg := "Add a\n\n" + SessionTrailerKey + ": " + id + "\n"
	dir, msgFile := setupPrepareRepo(t, msg)
	if out := runPrepare(t, dir, msgFile, "commit", "HEAD"); out != msg {
		t.Errorf("amend changed message: %q", out)
	}
	if h, ok := handoffID(t, dir); !ok || h.CheckpointID != id {
		t.Errorf("handoff = %+v, want amended id %s", h, id)
	}
}

// git commit -C <commit> copies a commit's message; the copy gets a new ID so
// two commits never share a checkpoint, even when <commit> is the current HEAD.
func TestPrepareCommitMsg_CopiedMessageGetsNewID(t *testing.T) {
	const old = "sx_01JF0000000000000000000002"
	msg := "Add a\n\n" + SessionTrailerKey + ": " + old + "\n"
	dir, msgFile := setupPrepareRepo(t, msg)

	out := runPrepare(t, dir, msgFile, "commit", gitRun(t, dir, "rev-parse", "HEAD"))
	ids := sessionTrailers(out)
	if len(ids) != 1 || ids[0] == old || !sessionIDPattern.MatchString(ids[0]) {
		t.Fatalf("trailers = %q, want one new ID replacing %s", ids, old)
	}
	if h, ok := handoffID(t, dir); !ok || h.CheckpointID != ids[0] {
		t.Errorf("handoff = %+v, want %s", h, ids[0])
	}
}

func TestPrepareCommitMsg_MergeIsSkipped(t *testing.T) {
	const msg = "Merge branch 'x'\n"
	dir, msgFile := setupPrepareRepo(t, msg)
	if out := runPrepare(t, dir, msgFile, "merge", ""); out != msg {
		t.Errorf("merge message changed: %q", out)
	}
	if _, ok := handoffID(t, dir); ok {
		t.Error("merge wrote a handoff")
	}
}

func TestPrepareCommitMsg_TrailersDisabled(t *testing.T) {
	const msg = "Add a\n"
	dir, msgFile := setupPrepareRepo(t, msg)
	setTrailers(t, dir, false)
	if out := runPrepare(t, dir, msgFile, "message", ""); out != msg {
		t.Errorf("message changed with trailers disabled: %q", out)
	}
	if h, ok := handoffID(t, dir); !ok || !sessionIDPattern.MatchString(h.CheckpointID) {
		t.Errorf("handoff = %+v ok=%v, want a checkpoint without a trailer", h, ok)
	}
}

func TestPrepareCommitMsg_TrailersDisabledDropsCopiedTrailer(t *testing.T) {
	msg := "Add a\n\n" + SessionTrailerKey + ": sx_01JF0000000000000000000003\n"
	dir, msgFile := setupPrepareRepo(t, msg)
	setTrailers(t, dir, false)

	if out := runPrepare(t, dir, msgFile, "commit", gitRun(t, dir, "rev-parse", "HEAD")); len(sessionTrailers(out)) != 0 {
		t.Errorf("copied trailer kept with trailers disabled: %q", out)
	}
}

// Before the editor runs the message holds only comments; the trailer goes
// below two blank lines so the subject typed on line one stays separate.
func TestPrepareCommitMsg_EditorMessage(t *testing.T) {
	const comments = "\n# Please enter the commit message for your changes.\n"
	dir, msgFile := setupPrepareRepo(t, comments)
	out := runPrepare(t, dir, msgFile, "", "")

	ids := sessionTrailers(out)
	want := "\n\n" + SessionTrailerKey + ": "
	if len(ids) != 1 || !strings.HasPrefix(out, want) || !strings.HasSuffix(out, comments[1:]) {
		t.Fatalf("editor message = %q", out)
	}
	edited := "Add a" + out
	if got := gitStripspace(t, dir, edited); got != "Add a\n\n"+SessionTrailerKey+": "+ids[0]+"\n" {
		t.Errorf("after editing and cleanup = %q", got)
	}
}

// A -m message whose first line starts with the comment character is kept as
// written; only the editor flow treats comment lines as empty.
func TestPrepareCommitMsg_MessageStartingWithHash(t *testing.T) {
	dir, msgFile := setupPrepareRepo(t, "#123 Fix the parser\n")
	out := runPrepare(t, dir, msgFile, "message", "")
	ids := sessionTrailers(out)
	if len(ids) != 1 || out != "#123 Fix the parser\n\n"+SessionTrailerKey+": "+ids[0]+"\n" {
		t.Fatalf("message = %q", out)
	}
}

// The handoff records an empty parent for the first commit on a branch.
func TestPrepareCommitMsg_UnbornBranch(t *testing.T) {
	dir, msgFile := setupPrepareRepo(t, "First\n")
	runGit(t, dir, "checkout", "--orphan", "fresh")
	runPrepare(t, dir, msgFile, "message", "")
	if h, ok := handoffID(t, dir); !ok || h.Head != "" {
		t.Errorf("handoff = %+v ok=%v, want empty parent", h, ok)
	}
}

func TestPrepareCommitMsg_CRLFMessageGetsOneTrailer(t *testing.T) {
	dir, msgFile := setupPrepareRepo(t, "Add a\r\n\r\nBody line.\r\n")
	out := runPrepare(t, dir, msgFile, "message", "")
	if ids := sessionTrailers(out); len(ids) != 1 {
		t.Fatalf("trailers = %q in %q, want one", ids, out)
	}
	// A second run replaces the trailer rather than adding another.
	again := runPrepare(t, dir, msgFile, "message", "")
	if ids := sessionTrailers(again); len(ids) != 1 || !strings.HasPrefix(again, "Add a\r\n\r\nBody line.\r\n") {
		t.Errorf("second run = %q, want the body and one trailer", again)
	}
}

func TestPrepareCommitMsg_DisabledRepoIsUntouched(t *testing.T) {
	dir := initGitRepo(t)
	msgFile := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(msgFile, []byte("Add a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := runPrepare(t, dir, msgFile, "message", ""); out != "Add a\n" {
		t.Errorf("disabled repo message changed: %q", out)
	}
	if _, ok := handoffID(t, dir); ok {
		t.Error("disabled repo got a handoff")
	}
}

func TestNewSessionID(t *testing.T) {
	t0 := time.UnixMilli(1_700_000_000_000)
	a, b := newSessionID(t0), newSessionID(t0.Add(time.Millisecond))
	for _, id := range []string{a, b} {
		if !sessionIDPattern.MatchString(id) {
			t.Errorf("id %q does not match sx_ + ULID", id)
		}
	}
	if a >= b {
		t.Errorf("ids do not sort by time: %s >= %s", a, b)
	}
	if newSessionID(t0) == a {
		t.Error("same-millisecond ids collide")
	}
}

// gitStripspace applies git's default commit message cleanup.
func gitStripspace(t *testing.T, dir, msg string) string {
	t.Helper()
	cmd := exec.Command("git", "stripspace", "--strip-comments")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(msg)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git stripspace: %v", err)
	}
	return string(out)
}
