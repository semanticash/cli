package service

import (
	"context"
	"crypto/rand"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/semanticash/cli/internal/git"
	"github.com/semanticash/cli/internal/util"
)

// SessionTrailerKey is the commit trailer that links a commit to its checkpoint.
const SessionTrailerKey = "Semantica-Session"

// sessionIDPrefix marks Semantica checkpoint IDs so they are easy to find in history.
const sessionIDPrefix = "sx_"

// PrepareCommitMsgService adds the session trailer and writes the handoff that
// post-commit uses to link the commit to its checkpoint. It runs even with
// git commit --no-verify. It never fails the commit.
type PrepareCommitMsgService struct {
	now func() time.Time
}

func NewPrepareCommitMsgService() *PrepareCommitMsgService {
	return &PrepareCommitMsgService{now: time.Now}
}

// Run handles git's prepare-commit-msg arguments: the message file, the
// message source and, for source "commit", the commit the message came from.
func (s *PrepareCommitMsgService) Run(ctx context.Context, repoPath, msgFile, source, fromCommit string) error {
	repo, err := git.OpenRepo(repoPath)
	if err != nil {
		return nil
	}
	semDir := filepath.Join(repo.Root(), ".semantica")
	if !util.IsEnabled(semDir) || source == "merge" {
		return nil
	}

	msg, err := os.ReadFile(msgFile)
	if err != nil {
		util.AppendActivityLog(semDir, "prepare-commit-msg warning: read message failed: %v", err)
		return nil
	}
	gitDir, head, err := repo.GitDirAndHead(ctx)
	if err != nil {
		util.AppendActivityLog(semDir, "prepare-commit-msg warning: resolve HEAD failed: %v", err)
		return nil
	}

	// git passes the literal "HEAD" for --amend; -c/-C <commit> pass the
	// commit as typed, and that copied message gets a new ID. git gives
	// `commit -C HEAD` the same arguments as --amend, so it keeps the ID.
	id := sessionTrailerID(string(msg))
	copied := id != "" && source == "commit" && fromCommit != "HEAD"
	keep := id != "" && !copied
	if !keep {
		id = newSessionID(s.now())
	}

	if util.TrailersEnabled(semDir) {
		if !keep {
			if err := addSessionTrailer(ctx, repo, msgFile, msg, source, id); err != nil {
				util.AppendActivityLog(semDir, "prepare-commit-msg warning: add trailer failed: %v", err)
				return nil
			}
		}
	} else if copied {
		if err := os.WriteFile(msgFile, []byte(removeSessionTrailers(string(msg))), 0o644); err != nil {
			util.AppendActivityLog(semDir, "prepare-commit-msg warning: remove copied trailer failed: %v", err)
			return nil
		}
	}

	tree, err := repo.StagedTree(ctx)
	if err != nil {
		util.AppendActivityLog(semDir, "prepare-commit-msg warning: resolve staged tree failed: %v", err)
		return nil
	}
	h := commitHandoff{CheckpointID: id, CreatedAt: s.now().UnixMilli(), Tree: tree, Head: head}
	if err := writeCommitHandoff(filepath.Join(gitDir, commitHandoffFile), h); err != nil {
		util.AppendActivityLog(semDir, "prepare-commit-msg warning: write handoff failed: %v", err)
	}
	return nil
}

// addSessionTrailer sets the session trailer in the message file. When the
// editor will open (no source, or a template) and the message has no text yet,
// the trailer goes below two blank lines so the subject the user types on the
// first line stays separate. Messages from -m or -F keep every line, even one
// that starts with the comment character.
func addSessionTrailer(ctx context.Context, repo *git.Repo, msgFile string, msg []byte, source, id string) error {
	if source == "" || source == "template" {
		hasContent, err := repo.MessageHasContent(ctx, msg)
		if err != nil {
			return err
		}
		if !hasContent {
			rest := strings.TrimLeft(removeSessionTrailers(string(msg)), "\r\n")
			return os.WriteFile(msgFile, []byte("\n\n"+SessionTrailerKey+": "+id+"\n"+rest), 0o644)
		}
	}
	return repo.AddTrailer(ctx, msgFile, SessionTrailerKey, id)
}

// sessionTrailerID returns the ID of the last session trailer in msg, or "".
func sessionTrailerID(msg string) string {
	id := ""
	for _, line := range strings.Split(msg, "\n") {
		if v, ok := sessionTrailerValue(line); ok {
			id = v
		}
	}
	return id
}

// removeSessionTrailers drops every session trailer line from msg.
func removeSessionTrailers(msg string) string {
	lines := strings.Split(msg, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if _, ok := sessionTrailerValue(line); !ok {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func sessionTrailerValue(line string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), SessionTrailerKey+":")
	if !ok {
		return "", false
	}
	v := strings.TrimSpace(rest)
	return v, v != ""
}

// crockford is the ULID alphabet.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newSessionID returns "sx_" followed by a ULID: 48 bits of milliseconds and
// 80 random bits, so IDs sort by creation time.
func newSessionID(now time.Time) string {
	var b [16]byte
	ms := uint64(now.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	_, _ = rand.Read(b[6:])
	n := new(big.Int).SetBytes(b[:])
	var out [26]byte
	mask := big.NewInt(31)
	for i := 25; i >= 0; i-- {
		out[i] = crockford[new(big.Int).And(n, mask).Int64()]
		n.Rsh(n, 5)
	}
	return sessionIDPrefix + string(out[:])
}
