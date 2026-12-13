package provenance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/semanticash/cli/internal/redact"
	"github.com/semanticash/cli/internal/store/blobs"
	sqlstore "github.com/semanticash/cli/internal/store/sqlite"
	sqldb "github.com/semanticash/cli/internal/store/sqlite/db"
	"github.com/semanticash/cli/internal/util"
)

// captureLogs routes slog output to a buffer for the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// Every free-text field of every uploaded kind is redacted, whatever its key
// or depth.
func TestRedactForUpload_SecretNeverInOutput(t *testing.T) {
	secret := fakeSlackWebhook()

	cases := []struct {
		name string
		kind string
		blob func(t *testing.T) []byte
	}{
		{"bundle step summary", "bundle", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"version": 2,
				"steps": []any{
					map[string]any{"event_id": "e1", "ts": 1, "summary": "Posted the report to " + secret},
				},
			})
		}},
		{"bundle step summary from Bash description", "bundle", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"steps": []any{
					map[string]any{"event_id": "e1", "tool_name": "Bash", "summary": "curl -X POST " + secret},
				},
			})
		}},
		{"bundle response summary", "bundle", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"response": map[string]any{"status": "complete", "hash": "rh1", "summary": "Done, webhook is " + secret},
			})
		}},
		{"Edit structuredPatch lines", "step_provenance", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"tool_name": "Edit",
				"tool_response": map[string]any{
					"filePath": "src/config.go",
					"structuredPatch": []any{
						map[string]any{"oldStart": 1, "lines": []any{"-url = \"\"", "+url = \"" + secret + "\""}},
					},
				},
			})
		}},
		{"Agent prompt", "step_provenance", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"tool_name":  "Agent",
				"tool_input": map[string]any{"description": "notify", "prompt": "Send the summary to " + secret},
			})
		}},
		{"Agent result content text", "step_provenance", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"tool_name": "Agent",
				"tool_response": map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "Found the webhook: " + secret}},
				},
			})
		}},
		{"Write content", "step_provenance", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"tool_name":  "Write",
				"tool_input": map[string]any{"file_path": "notify.sh", "content": "curl " + secret},
			})
		}},
		{"deeply nested unknown key", "step_provenance", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{
				"tool_response": map[string]any{
					"a": []any{map[string]any{"b": map[string]any{"c": []any{[]any{"x", map[string]any{"future_field": secret}}}}}},
				},
			})
		}},
		{"top-level unknown key", "step_provenance", func(t *testing.T) []byte {
			return mustJSON(t, map[string]any{"note": "see " + secret})
		}},
		{"prompt", "prompt", func(t *testing.T) []byte {
			return []byte("Post the result to " + secret)
		}},
		{"tool_delta hunk and command", "tool_delta", func(t *testing.T) []byte {
			return canonicalDelta(t, "curl "+secret, []string{"url = \"" + secret + "\""})
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := RedactForUpload(tc.blob(t), tc.kind, testRepoRoot)
			if err != nil {
				t.Fatalf("RedactForUpload: %v", err)
			}
			if bytes.Contains(out, []byte(secret)) {
				t.Errorf("secret leaked: %s", out)
			}
		})
	}
}

// fakePrivateKeyBody returns a key body that, between BEGIN and END lines,
// matches the private key rule. Built from parts so this file does not trip
// secret scanners.
func fakePrivateKeyBody() string {
	return "MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn" + "/ygWyF8PbnGcY5unA67hFdJBEEH6kMRMD"
}

// A secret split across the elements of a string array, such as a private key
// in Edit patch lines, is found as a whole. It is either removed or the blob
// fails closed, and the key body never reaches the output, errors or logs.
func TestRedactStepProvenance_SecretSplitAcrossArrayElements(t *testing.T) {
	body := fakePrivateKeyBody()
	logs := captureLogs(t)
	prov := mustJSON(t, map[string]any{
		"tool_name": "Edit",
		"tool_response": map[string]any{
			"filePath": "deploy/key.pem",
			"structuredPatch": []any{
				map[string]any{"oldStart": 1, "lines": []any{
					"+-----BEGIN RSA " + "PRIVATE KEY-----",
					"+" + body,
					"+-----END RSA " + "PRIVATE KEY-----",
				}},
			},
		},
	})

	out, err := RedactForUpload(prov, "step_provenance", testRepoRoot)
	if strings.Contains(string(out), body) {
		t.Errorf("key body leaked: %s", out)
	}
	if err != nil {
		t.Logf("failed closed: %v", err)
		if out != nil {
			t.Errorf("failed redaction returned bytes: %s", out)
		}
		if strings.Contains(err.Error(), body) {
			t.Errorf("error contains the key body: %v", err)
		}
		if !strings.Contains(err.Error(), "tool_response.structuredPatch[0].lines") {
			t.Errorf("error should name the field: %v", err)
		}
	}
	if strings.Contains(logs.String(), body) {
		t.Errorf("logs contain the key body:\n%s", logs.String())
	}
}

// String arrays without secrets come through unchanged.
func TestRedactStepProvenance_OrdinaryStringArrayUnchanged(t *testing.T) {
	lines := []any{"-old line", "+new line", " context", "", "+func main() {}"}
	prov := mustJSON(t, map[string]any{
		"tool_response": map[string]any{"structuredPatch": []any{map[string]any{"lines": lines}}},
	})
	out, err := RedactForUpload(prov, "step_provenance", testRepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ToolResponse struct {
			StructuredPatch []struct {
				Lines []any `json:"lines"`
			} `json:"structuredPatch"`
		} `json:"tool_response"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.ToolResponse.StructuredPatch) != 1 || !reflect.DeepEqual(got.ToolResponse.StructuredPatch[0].Lines, lines) {
		t.Errorf("lines changed: %s", out)
	}
}

// Identifiers must not look like secrets to the scanner; links between
// objects depend on them.
func TestRedactForUpload_IdentifiersSurvive(t *testing.T) {
	ids := []string{
		"toolu_01XFDUDYJgAACzvnptvVoYEL",
		"call_Wf3kZ8qB2nX9vR1tY6uP4sLm",
		"4119c9b7cf72f6451adda5391f6cd126ee826db4",
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		"0b7c3e4a-9f2d-4c61-8a5e-2d1f6b9c7e30",
	}

	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			prov := mustJSON(t, map[string]any{
				"tool_use_id": id,
				"tool_response": map[string]any{
					"unknown": map[string]any{"ref": id, "list": []any{id}},
					"stdout":  "commit " + id,
				},
			})
			out, err := RedactForUpload(prov, "step_provenance", testRepoRoot)
			if err != nil {
				t.Fatalf("step_provenance: %v", err)
			}
			if got := strings.Count(string(out), id); got != 4 {
				t.Errorf("step_provenance: id appears %d times, want 4: %s", got, out)
			}

			bundle := mustJSON(t, map[string]any{
				"steps": []any{map[string]any{"event_id": "e1", "summary": "Checked " + id}},
			})
			out, err = RedactForUpload(bundle, "bundle", testRepoRoot)
			if err != nil {
				t.Fatalf("bundle: %v", err)
			}
			if !strings.Contains(string(out), id) {
				t.Errorf("bundle: id rewritten: %s", out)
			}
		})
	}
}

func TestRedactStepProvenance_NormalizesPathsAtAnyDepth(t *testing.T) {
	outside := filepath.Clean("/elsewhere/secret-project/notes.md")
	prov := mustJSON(t, map[string]any{
		"cwd":        testRepoRoot,
		"tool_input": map[string]any{"file_path": testRepoMainFile},
		"tool_response": map[string]any{
			"x": map[string]any{"y": map[string]any{"path": testRepoConfigPath}},
			"files": []any{
				map[string]any{"filePath": outside},
			},
		},
	})

	out, err := RedactForUpload(prov, "step_provenance", testRepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		CWD       string `json:"cwd"`
		ToolInput struct {
			FilePath string `json:"file_path"`
		} `json:"tool_input"`
		ToolResponse struct {
			X struct {
				Y struct {
					Path string `json:"path"`
				} `json:"y"`
			} `json:"x"`
			Files []struct {
				FilePath *string `json:"filePath"`
			} `json:"files"`
		} `json:"tool_response"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.CWD != "." {
		t.Errorf("cwd = %q, want .", got.CWD)
	}
	if got.ToolInput.FilePath != "src/main.go" {
		t.Errorf("file_path = %q, want src/main.go", got.ToolInput.FilePath)
	}
	if got.ToolResponse.X.Y.Path != "config.go" {
		t.Errorf("nested path = %q, want config.go", got.ToolResponse.X.Y.Path)
	}
	if len(got.ToolResponse.Files) != 1 || got.ToolResponse.Files[0].FilePath == nil || *got.ToolResponse.Files[0].FilePath != "" {
		t.Errorf("out-of-repo path should become empty, got %s", out)
	}
}

// Values keep their exact text; only key order and whitespace change.
func TestRedactStepProvenance_PreservesValueText(t *testing.T) {
	blob := []byte(`{"tool_response": {"big": 9007199254740993, "ratio": 1.50, "ok": true, "none": null}}`)
	out, err := RedactForUpload(blob, "step_provenance", testRepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"9007199254740993", "1.50", "true", "null"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("value %s changed: %s", want, out)
		}
	}
}

func TestRedactForUpload_FailsClosedWithoutLeaking(t *testing.T) {
	secret := fakeSlackWebhook()
	logs := captureLogs(t)
	cleanup := redact.ForceInitError(errors.New("forced detector failure"))
	defer cleanup()

	cases := []struct {
		name string
		kind string
		blob []byte
	}{
		{"nested step_provenance string", "step_provenance", mustJSON(t, map[string]any{
			"a": map[string]any{"b": []any{map[string]any{"c": "post to " + secret}}},
		})},
		{"bundle step summary", "bundle", mustJSON(t, map[string]any{
			"steps": []any{map[string]any{"event_id": "e1", "summary": "post to " + secret}},
		})},
		{"bundle response summary", "bundle", mustJSON(t, map[string]any{
			"response": map[string]any{"status": "complete", "summary": "post to " + secret},
		})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := RedactForUpload(tc.blob, tc.kind, testRepoRoot)
			if err == nil || out != nil {
				t.Fatalf("want error and no bytes, got err=%v out=%s", err, out)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error contains the secret: %v", err)
			}
		})
	}
	if strings.Contains(logs.String(), secret) {
		t.Errorf("log output contains the secret:\n%s", logs.String())
	}
}

func TestRedactBundle_FailsClosedOnMalformedShape(t *testing.T) {
	cases := map[string]string{
		"steps not an array":       `{"steps": {"summary": "x"}}`,
		"step not an object":       `{"steps": ["x"]}`,
		"response not an object":   `{"response": "x"}`,
		"steps array of arrays":    `{"steps": [[1]]}`,
		"response is an array":     `{"response": [1]}`,
		"steps is a number":        `{"steps": 3}`,
		"response is a bool value": `{"response": true}`,
	}
	for name, blob := range cases {
		t.Run(name, func(t *testing.T) {
			if out, err := RedactForUpload([]byte(blob), "bundle", testRepoRoot); err == nil {
				t.Fatalf("want error, got %s", out)
			}
		})
	}

	// Null steps and response are valid empty values.
	if _, err := RedactForUpload([]byte(`{"steps": null, "response": null}`), "bundle", testRepoRoot); err != nil {
		t.Errorf("null steps/response should pass: %v", err)
	}
}

// JSON syntax errors quote the offending character; errors and logs must not.
func TestRedactForUpload_DecodeErrorsDoNotQuoteInput(t *testing.T) {
	logs := captureLogs(t)
	cases := []struct{ kind, blob string }{
		{"step_provenance", `{"a": zq_unquoted}`},
		{"bundle", `{"steps": zq_unquoted}`},
		{"bundle", `{"steps": [{"summary": "ok"}], zq}`},
		{"tool_delta", `{"kind": "zq_kind"}`},
	}
	for _, tc := range cases {
		_, err := RedactForUpload([]byte(tc.blob), tc.kind, testRepoRoot)
		if err == nil {
			t.Fatalf("%s %s: want error", tc.kind, tc.blob)
		}
		if strings.Contains(err.Error(), "zq") || strings.Contains(err.Error(), "invalid character") {
			t.Errorf("%s: error quotes input: %v", tc.kind, err)
		}
	}
	if strings.Contains(logs.String(), "zq") || strings.Contains(logs.String(), "'z'") {
		t.Errorf("logs quote input:\n%s", logs.String())
	}
}

// insertSyncManifest adds a packaged manifest pointing at bundleHash.
func insertSyncManifest(t *testing.T, ctx context.Context, h *sqlstore.Handle, bundleHash string) sqldb.ProvenanceManifest {
	t.Helper()
	var repoID, sessionID string
	if err := h.DB.QueryRowContext(ctx, "select repository_id from repositories").Scan(&repoID); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.QueryRowContext(ctx, "select session_id from agent_sessions").Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	m := sqldb.UpsertProvenanceManifestParams{
		ManifestID:           uuid.NewString(),
		RepositoryID:         repoID,
		SessionID:            sessionID,
		TurnID:               uuid.NewString(),
		Provider:             "codex",
		Kind:                 "turn_bundle",
		ProvenanceBundleHash: sqlstore.NullStr(bundleHash),
		StartedAt:            1,
		Status:               "packaged",
		CreatedAt:            1,
		UpdatedAt:            1,
	}
	if err := h.Queries.UpsertProvenanceManifest(ctx, m); err != nil {
		t.Fatal(err)
	}
	return sqldb.ProvenanceManifest{
		ManifestID:           m.ManifestID,
		TurnID:               m.TurnID,
		Provider:             m.Provider,
		ProvenanceBundleHash: m.ProvenanceBundleHash,
		StartedAt:            m.StartedAt,
	}
}

// A turn that fails redaction is marked failed with a reason doctor groups
// by kind, and nothing from it is queued for upload.
func TestBuildSyncResult_RedactionFailureIsRecorded(t *testing.T) {
	secret := fakeSlackWebhook()

	cases := []struct {
		name       string
		forceInit  bool
		wantPrefix string
		build      func(t *testing.T, ctx context.Context, bs *blobs.Store) []byte
	}{
		{
			name:       "malformed bundle steps",
			wantPrefix: "redaction failed: bundle",
			build: func(t *testing.T, ctx context.Context, bs *blobs.Store) []byte {
				return []byte(`{"version":2,"turn_id":"t","steps":{"summary":"post to ` + secret + `"}}`)
			},
		},
		{
			name:       "redactor failure in step provenance",
			forceInit:  true,
			wantPrefix: "redaction failed: step_provenance",
			build: func(t *testing.T, ctx context.Context, bs *blobs.Store) []byte {
				provHash, _, err := bs.Put(ctx, mustJSON(t, map[string]any{
					"tool_response": map[string]any{"deep": []any{map[string]any{"text": "post to " + secret}}},
				}))
				if err != nil {
					t.Fatal(err)
				}
				return mustJSON(t, map[string]any{
					"version": 2, "turn_id": "t",
					"steps": []any{map[string]any{"event_id": "e1", "ts": 2, "provenance_hash": provHash}},
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			logs := captureLogs(t)
			repoRoot, semDir, repoStore := newSyncRepo(t, ctx)

			bundleHash, _, err := repoStore.Put(ctx, tc.build(t, ctx, repoStore))
			if err != nil {
				t.Fatal(err)
			}
			h, err := sqlstore.Open(ctx, filepath.Join(semDir, "lineage.db"), sqlstore.DefaultOpenOptions())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sqlstore.Close(h) }()
			m := insertSyncManifest(t, ctx, h, bundleHash)

			if tc.forceInit {
				cleanup := redact.ForceInitError(errors.New("forced detector failure"))
				defer cleanup()
			}

			result := buildSyncResult(ctx, h, repoStore, &util.Settings{Enabled: true, ConnectedRepoID: "cr"}, m, repoRoot)
			if !result.Skipped {
				t.Fatal("turn should be skipped")
			}
			if len(result.Envelope) != 0 {
				t.Errorf("no envelope should be built, got %s", result.Envelope)
			}

			var status, lastError string
			if err := h.DB.QueryRowContext(ctx,
				"select status, last_error from provenance_manifests where manifest_id = ?", m.ManifestID).
				Scan(&status, &lastError); err != nil {
				t.Fatal(err)
			}
			if status != "failed" {
				t.Errorf("status = %q, want failed", status)
			}
			if !strings.HasPrefix(lastError, tc.wantPrefix) {
				t.Errorf("last_error = %q, want prefix %q", lastError, tc.wantPrefix)
			}
			if strings.Contains(lastError, secret) {
				t.Errorf("last_error contains the secret: %q", lastError)
			}
			if strings.Contains(lastError, ": redact ") {
				t.Errorf("last_error repeats the kind: %q", lastError)
			}
			if strings.Contains(logs.String(), secret) {
				t.Errorf("log output contains the secret:\n%s", logs.String())
			}
		})
	}
}
