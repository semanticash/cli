package provenance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/semanticash/cli/internal/platform"
	"github.com/semanticash/cli/internal/redact"
	"github.com/semanticash/cli/internal/toolsnap"
)

// UploadTransformVersion tracks the current redaction/normalization rules.
// Increment when the transform output changes for the same input.
const UploadTransformVersion = 2

// pathKeys name fields that hold file paths. Their values are made
// repo-relative before redaction, at any nesting level.
var pathKeys = map[string]bool{"cwd": true, "file_path": true, "filePath": true, "path": true}

// RedactForUpload transforms a raw CAS blob into an upload-safe artifact.
// Applies path normalization and secret redaction based on the object kind.
// The output is deterministic for a given transform version.
//
// Invalid JSON, unknown kinds, and redactor failures return an error
// without upload bytes.
func RedactForUpload(blob []byte, kind string, repoRoot string) ([]byte, error) {
	switch kind {
	case "prompt":
		return redactPrompt(blob)
	case "bundle":
		return redactBundle(blob, repoRoot)
	case "step_provenance":
		return redactStepProvenance(blob, repoRoot)
	case "tool_delta":
		return redactToolDelta(blob, repoRoot)
	default:
		slog.Warn("provenance: redaction failed", "kind", kind, "reason", "unknown_kind")
		return nil, fmt.Errorf("unknown blob kind for upload: %q", kind)
	}
}

// DeriveUploadHash redacts a blob and computes the content hash of the result.
// Returns both the upload hash (for object naming and dedup) and the redacted bytes.
func DeriveUploadHash(blob []byte, kind string, repoRoot string) (uploadHash string, redactedBlob []byte, err error) {
	redacted, err := RedactForUpload(blob, kind, repoRoot)
	if err != nil {
		return "", nil, err
	}
	h := sha256.Sum256(redacted)
	return hex.EncodeToString(h[:]), redacted, nil
}

// redactPrompt redacts secrets from prompt text.
func redactPrompt(blob []byte) ([]byte, error) {
	redacted, err := redact.Bytes(blob)
	if err != nil {
		slog.Warn("provenance: redaction failed", "kind", "prompt", "reason", "apply", "err", err)
		return nil, fmt.Errorf("redact prompt: %w", err)
	}
	return redacted, nil
}

// redactBundle normalizes paths and redacts the bundle's free-text summaries.
// Other bundle fields are IDs, hashes, timestamps and fixed values.
func redactBundle(blob []byte, repoRoot string) ([]byte, error) {
	var bundle map[string]json.RawMessage
	if err := json.Unmarshal(blob, &bundle); err != nil {
		return nil, redactFailure("bundle", "", "unmarshal", safeJSONError(err))
	}

	// Normalize cwd to repo-relative.
	if cwdRaw, ok := bundle["cwd"]; ok {
		var cwd string
		if json.Unmarshal(cwdRaw, &cwd) == nil && cwd != "" {
			cwd = normalizePath(cwd, repoRoot)
			normalized, _ := json.Marshal(cwd)
			bundle["cwd"] = normalized
		}
	}

	// Drop transcript_ref (local-only path).
	delete(bundle, "transcript_ref")

	// A steps or response value of the wrong shape fails the bundle, so a
	// summary cannot be skipped unredacted.
	if stepsRaw, ok := bundle["steps"]; ok && !isJSONNull(stepsRaw) {
		var steps []map[string]json.RawMessage
		if err := json.Unmarshal(stepsRaw, &steps); err != nil {
			return nil, redactFailure("bundle", "steps", "unmarshal", safeJSONError(err))
		}
		for i := range steps {
			if fpRaw, ok := steps[i]["file_paths"]; ok {
				var paths []string
				if json.Unmarshal(fpRaw, &paths) == nil {
					for j := range paths {
						paths[j] = normalizePath(paths[j], repoRoot)
					}
					normalized, _ := json.Marshal(paths)
					steps[i]["file_paths"] = normalized
				}
			}
			if sumRaw, ok := steps[i]["summary"]; ok {
				field := fmt.Sprintf("steps[%d].summary", i)
				redacted, err := redactValue(sumRaw, "", field)
				if err != nil {
					return nil, walkFailure("bundle", err)
				}
				steps[i]["summary"] = redacted
			}
		}
		normalizedSteps, err := json.Marshal(steps)
		if err != nil {
			return nil, redactFailure("bundle", "steps", "marshal", err)
		}
		bundle["steps"] = normalizedSteps
	}

	if respRaw, ok := bundle["response"]; ok && !isJSONNull(respRaw) {
		var resp map[string]json.RawMessage
		if err := json.Unmarshal(respRaw, &resp); err != nil {
			return nil, redactFailure("bundle", "response", "unmarshal", safeJSONError(err))
		}
		if sumRaw, ok := resp["summary"]; ok {
			redacted, err := redactValue(sumRaw, "", "response.summary")
			if err != nil {
				return nil, walkFailure("bundle", err)
			}
			resp["summary"] = redacted
		}
		normalizedResp, err := json.Marshal(resp)
		if err != nil {
			return nil, redactFailure("bundle", "response", "marshal", err)
		}
		bundle["response"] = normalizedResp
	}

	return json.Marshal(bundle)
}

// redactStepProvenance normalizes paths and redacts every string value in a
// step provenance blob. Tool payloads vary by provider and version, so any
// field at any depth can carry a secret; no key is trusted.
func redactStepProvenance(blob []byte, repoRoot string) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(blob, &obj); err != nil {
		return nil, redactFailure("step_provenance", "", "unmarshal", safeJSONError(err))
	}

	// Local transcript locations are never uploaded.
	delete(obj, "transcript_path")
	delete(obj, "transcript_ref")

	out, err := redactObject(obj, repoRoot, "")
	if err != nil {
		return nil, walkFailure("step_provenance", err)
	}
	return out, nil
}

// walkError records where a JSON walk failed. It names the field, never
// its value, because the message is logged and stored locally.
type walkError struct {
	field  string
	reason string
	err    error
}

func (e *walkError) Error() string { return e.field + ": " + e.reason + ": " + e.err.Error() }
func (e *walkError) Unwrap() error { return e.err }

// redactValue redacts every string in a JSON value, recursively. Numbers,
// booleans and null pass through with their original text.
func redactValue(raw json.RawMessage, repoRoot, field string) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, &walkError{field: field, reason: "unmarshal", err: errors.New("empty value")}
	}

	switch trimmed[0] {
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, &walkError{field: field, reason: "unmarshal", err: safeJSONError(err)}
		}
		return redactObject(obj, repoRoot, field)
	case '[':
		var elements []json.RawMessage
		if err := json.Unmarshal(raw, &elements); err != nil {
			return nil, &walkError{field: field, reason: "unmarshal", err: safeJSONError(err)}
		}
		if lines, ok := stringElements(elements); ok {
			return redactStringArray(raw, elements, lines, field)
		}
		for i, el := range elements {
			redacted, err := redactValue(el, repoRoot, fmt.Sprintf("%s[%d]", field, i))
			if err != nil {
				return nil, err
			}
			elements[i] = redacted
		}
		out, err := json.Marshal(elements)
		if err != nil {
			return nil, &walkError{field: field, reason: "marshal", err: err}
		}
		return out, nil
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, &walkError{field: field, reason: "unmarshal", err: safeJSONError(err)}
		}
		redacted, err := redact.String(s)
		if err != nil {
			return nil, &walkError{field: field, reason: "apply", err: err}
		}
		if redacted == s {
			return raw, nil
		}
		out, err := json.Marshal(redacted)
		if err != nil {
			return nil, &walkError{field: field, reason: "marshal", err: err}
		}
		return out, nil
	default:
		if !json.Valid(trimmed) {
			return nil, &walkError{field: field, reason: "unmarshal", err: errors.New("invalid JSON")}
		}
		return raw, nil
	}
}

// stringElements decodes an array whose elements are all strings.
func stringElements(elements []json.RawMessage) ([]string, bool) {
	if len(elements) == 0 {
		return nil, false
	}
	lines := make([]string, len(elements))
	for i, el := range elements {
		trimmed := bytes.TrimSpace(el)
		if len(trimmed) == 0 || trimmed[0] != '"' || json.Unmarshal(trimmed, &lines[i]) != nil {
			return nil, false
		}
	}
	return lines, true
}

// redactStringArray scans a string array as lines, so a secret split across
// elements, such as a key in patch lines, is found. A secret that cannot be
// removed line by line fails the walk.
func redactStringArray(raw json.RawMessage, elements []json.RawMessage, lines []string, field string) (json.RawMessage, error) {
	redacted, err := redactHunkLines(lines)
	if err != nil {
		return nil, &walkError{field: field, reason: "apply", err: err}
	}
	changed := false
	for i := range lines {
		if redacted[i] == lines[i] {
			continue
		}
		encoded, err := json.Marshal(redacted[i])
		if err != nil {
			return nil, &walkError{field: fmt.Sprintf("%s[%d]", field, i), reason: "marshal", err: err}
		}
		elements[i] = encoded
		changed = true
	}
	if !changed {
		return raw, nil
	}
	out, err := json.Marshal(elements)
	if err != nil {
		return nil, &walkError{field: field, reason: "marshal", err: err}
	}
	return out, nil
}

// redactObject normalizes path fields, then redacts every value. Paths are
// normalized first so they come out repo-relative before the scanner sees them.
func redactObject(obj map[string]json.RawMessage, repoRoot, field string) (json.RawMessage, error) {
	for key, v := range obj {
		child := key
		if field != "" {
			child = field + "." + key
		}
		if pathKeys[key] {
			var s string
			if json.Unmarshal(v, &s) == nil && s != "" {
				v, _ = json.Marshal(normalizePath(s, repoRoot))
			}
		}
		redacted, err := redactValue(v, repoRoot, child)
		if err != nil {
			return nil, err
		}
		obj[key] = redacted
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, &walkError{field: field, reason: "marshal", err: err}
	}
	return out, nil
}

// walkFailure logs and wraps a failed walk for kind.
func walkFailure(kind string, err error) error {
	var we *walkError
	if errors.As(err, &we) {
		return redactFailure(kind, we.field, we.reason, we.err)
	}
	return redactFailure(kind, "", "apply", err)
}

// redactFailure logs and returns a redaction error. Callers pass errors that
// do not contain payload content; see safeJSONError.
func redactFailure(kind, field, reason string, err error) error {
	slog.Warn("provenance: redaction failed", "kind", kind, "reason", reason, "field", field, "err", err)
	// The sync layer prefixes the kind when it records the failure.
	if field == "" {
		return fmt.Errorf("%s: %w", reason, err)
	}
	return fmt.Errorf("%s: %s: %w", field, reason, err)
}

// safeJSONError describes a decode failure without echoing input. JSON
// syntax and type errors can quote part of the offending value.
func safeJSONError(err error) error {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return fmt.Errorf("invalid JSON at offset %d", syntaxErr.Offset)
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return errors.New("unexpected JSON type")
	}
	return errors.New("invalid JSON")
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// redactToolDelta scrubs command summaries and hunk lines in a canonical delta.
// Input and output must pass canonical validation; any failure returns no bytes.
func redactToolDelta(blob []byte, _ string) ([]byte, error) {
	delta, err := toolsnap.ParseDelta(blob)
	if err != nil {
		// Parse errors can quote input, so only the failure is reported.
		return nil, redactFailure("tool_delta", "", "parse", errors.New("invalid tool delta"))
	}

	for i := range delta.ToolUses {
		if delta.ToolUses[i].CommandSummary == "" {
			continue
		}
		redacted, err := redact.String(delta.ToolUses[i].CommandSummary)
		if err != nil {
			slog.Warn("provenance: redaction failed", "kind", "tool_delta", "reason", "apply", "field", "command_summary", "err", err)
			return nil, fmt.Errorf("redact tool_delta: command_summary: %w", err)
		}
		delta.ToolUses[i].CommandSummary = redacted
	}

	for i := range delta.Files {
		for j := range delta.Files[i].Hunks {
			h := &delta.Files[i].Hunks[j]
			if h.OldLines, err = redactHunkLines(h.OldLines); err != nil {
				return nil, redactFailure("tool_delta", fmt.Sprintf("files[%d].hunks[%d].old_lines", i, j), "apply", err)
			}
			if h.NewLines, err = redactHunkLines(h.NewLines); err != nil {
				return nil, redactFailure("tool_delta", fmt.Sprintf("files[%d].hunks[%d].new_lines", i, j), "apply", err)
			}
		}
	}

	out, err := delta.CanonicalBytes()
	if err != nil {
		return nil, redactFailure("tool_delta", "", "canonicalize", errors.New("invalid tool delta"))
	}
	return out, nil
}

// redactHunkLines preserves line counts and rejects secrets that span lines.
func redactHunkLines(lines []string) ([]string, error) {
	if len(lines) == 0 {
		return lines, nil
	}
	joined := strings.Join(lines, "\n")
	scrubbed, err := redact.String(joined)
	if err != nil {
		return nil, err
	}
	if scrubbed == joined {
		return lines, nil
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		r, err := redact.String(line)
		if err != nil {
			return nil, err
		}
		out[i] = r
	}
	// A remaining match spans lines and cannot be removed without changing them.
	rejoined := strings.Join(out, "\n")
	residual, err := redact.String(rejoined)
	if err != nil {
		return nil, err
	}
	if residual != rejoined {
		return nil, errSecretSpansLines
	}
	return out, nil
}

// errSecretSpansLines reports a secret that cannot be removed line by line.
var errSecretSpansLines = errors.New("secret spans line boundary")

// RewriteBundleHashes replaces local CAS references with redacted upload hashes.
// Unmapped delta hashes are removed because their objects were not uploaded.
// Generic JSON handling preserves fields unknown to this binary.
func RewriteBundleHashes(bundleBytes []byte, hashMap map[string]string) []byte {
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(bundleBytes, &generic); err != nil {
		return bundleBytes
	}

	changed := false

	// Rewrite prompt.blob_hash.
	if promptRaw, ok := generic["prompt"]; ok {
		var prompt map[string]json.RawMessage
		if json.Unmarshal(promptRaw, &prompt) == nil {
			if hashRaw, ok := prompt["blob_hash"]; ok {
				var localHash string
				if json.Unmarshal(hashRaw, &localHash) == nil && localHash != "" {
					if uploadHash, ok := hashMap[localHash]; ok {
						encoded, _ := json.Marshal(uploadHash)
						prompt["blob_hash"] = encoded
						rewritten, _ := json.Marshal(prompt)
						generic["prompt"] = rewritten
						changed = true
					}
				}
			}
		}
	}

	// Rewrite provenance hashes and remove unmapped delta hashes.
	if stepsRaw, ok := generic["steps"]; ok {
		var steps []map[string]json.RawMessage
		if json.Unmarshal(stepsRaw, &steps) == nil {
			stepsChanged := false
			for i := range steps {
				if hashRaw, ok := steps[i]["provenance_hash"]; ok {
					var localHash string
					if json.Unmarshal(hashRaw, &localHash) == nil && localHash != "" {
						if uploadHash, ok := hashMap[localHash]; ok {
							encoded, _ := json.Marshal(uploadHash)
							steps[i]["provenance_hash"] = encoded
							stepsChanged = true
						}
					}
				}
				if deltaRaw, ok := steps[i]["delta_hash"]; ok {
					var localHash string
					if json.Unmarshal(deltaRaw, &localHash) == nil && localHash != "" {
						if uploadHash, ok := hashMap[localHash]; ok {
							encoded, _ := json.Marshal(uploadHash)
							steps[i]["delta_hash"] = encoded
						} else {
							delete(steps[i], "delta_hash")
						}
						stepsChanged = true
					}
				}
			}
			if stepsChanged {
				rewritten, _ := json.Marshal(steps)
				generic["steps"] = rewritten
				changed = true
			}
		}
	}

	if !changed {
		return bundleBytes
	}

	result, err := json.Marshal(generic)
	if err != nil {
		return bundleBytes
	}
	return result
}

// normalizePath converts a path to repo-relative.
// Returns empty string for any path (absolute or relative) that
// escapes the repo root, so machine-specific or out-of-repo paths
// never leak into uploaded artifacts.
func normalizePath(p string, repoRoot string) string {
	if repoRoot == "" || p == "" {
		return p
	}
	if platform.LooksAbsolutePath(p) {
		// Clean both to native separators so filepath.Rel works across
		// POSIX and Windows path styles.
		rel, err := filepath.Rel(filepath.Clean(repoRoot), filepath.Clean(p))
		if err != nil {
			return ""
		}
		p = rel
	}
	cleaned := filepath.ToSlash(filepath.Clean(p))
	if strings.HasPrefix(cleaned, "..") {
		return ""
	}
	return cleaned
}
