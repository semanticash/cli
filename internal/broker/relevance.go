package broker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// SessionTouchesListedRepo reports whether a hook payload may concern a listed
// repository: the hook's working directory is inside one (or a worktree of
// one), the payload mentions one's path, or an earlier payload of the same
// session did. It errs toward true: a false match only keeps data, while a
// miss drops it.
//
// The last case keeps sessions launched outside every listed repository that
// edit one: their prompt and stop payloads carry no edited path, but the stop
// hook reads the transcript that records the edit.
func SessionTouchesListedRepo(provider string, payload []byte, cwd string, repos []RegisteredRepo) bool {
	if cwd != "" && DeepestActiveRepo(cwd, repos) != nil {
		return true
	}
	marker := listedSessionMarker(provider, payload)
	if mentionsListedRepo(payload, repos) {
		if marker != "" {
			if err := os.MkdirAll(filepath.Dir(marker), 0o700); err == nil {
				_ = os.WriteFile(marker, nil, 0o600)
			}
		}
		return true
	}
	if marker != "" {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// listedSessionMarker returns the marker file recording that a session has
// touched a listed repository, or "" when the payload names no session. The
// file holds nothing; its name is a hash of the provider and session ID.
func listedSessionMarker(provider string, payload []byte) string {
	var ids struct {
		SessionID      string `json:"session_id"`
		SessionIDCamel string `json:"sessionId"`
		ConversationID string `json:"conversation_id"`
	}
	if json.Unmarshal(payload, &ids) != nil {
		return ""
	}
	id := ids.SessionID
	if id == "" {
		id = ids.SessionIDCamel
	}
	if id == "" {
		id = ids.ConversationID
	}
	base, err := GlobalBase()
	if id == "" || err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(provider + "\x00" + id))
	return filepath.Join(base, "capture", "listed-sessions", hex.EncodeToString(sum[:]))
}

// mentionsListedRepo reports whether payload contains a listed repo's path.
func mentionsListedRepo(payload []byte, repos []RegisteredRepo) bool {
	haystack := bytes.ToLower(payload)
	for _, r := range repos {
		if !r.Active {
			continue
		}
		for _, p := range []string{r.Path, r.CanonicalPath} {
			for _, form := range pathForms(p) {
				if bytes.Contains(haystack, []byte(form)) {
					return true
				}
			}
		}
	}
	return false
}

// pathForms returns the lower-case spellings a repository path can take in a
// JSON payload: as stored, with forward slashes, and JSON-escaped (Windows
// backslashes become \\).
func pathForms(p string) []string {
	if p == "" {
		return nil
	}
	p = strings.ToLower(filepath.Clean(p))
	forms := []string{p, filepath.ToSlash(p), strings.ReplaceAll(p, `\`, `/`)}
	if escaped, err := json.Marshal(p); err == nil {
		forms = append(forms, strings.Trim(string(escaped), `"`))
	}
	return forms
}
