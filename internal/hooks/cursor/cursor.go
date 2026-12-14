package cursor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/semanticash/cli/internal/agents/api"
	agentcursor "github.com/semanticash/cli/internal/agents/cursor"
	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/hooks"
	"github.com/semanticash/cli/internal/platform"

	_ "modernc.org/sqlite"
)

const providerName = "cursor"

// Provider implements hooks.HookProvider for Cursor IDE/CLI.
type Provider struct{}

// New returns the Cursor hook provider for explicit registration
// via providers.NewHookRegistry().
func New() *Provider { return &Provider{} }

func (p *Provider) Name() string        { return providerName }
func (p *Provider) DisplayName() string { return "Cursor" }

func (p *Provider) IsAvailable() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor")); err == nil {
		return true
	}
	return false
}

const semanticaMarker = "semantica capture cursor"

type cursorHooksConfig struct {
	Version int                        `json:"version"`
	Hooks   map[string][]cursorHookDef `json:"hooks"`
}

type cursorHookDef struct {
	Command string `json:"command"`
}

func (p *Provider) InstallHooks(ctx context.Context, repoRoot string, binaryPath string) (int, error) {
	hooksPath := filepath.Join(repoRoot, ".cursor", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o755); err != nil {
		return 0, fmt.Errorf("mkdir .cursor: %w", err)
	}

	bin := binaryPath
	if bin == "" {
		bin = "semantica"
	}

	hookDefs := []struct {
		hookPoint string
		command   string
	}{
		{"sessionStart", hooks.GuardedCommand(bin, "capture cursor session-start")},
		{"sessionEnd", hooks.GuardedCommand(bin, "capture cursor session-end")},
		{"beforeSubmitPrompt", hooks.GuardedCommand(bin, "capture cursor before-submit-prompt")},
		{"preToolUse", hooks.GuardedCommand(bin, "capture cursor pre-tool-use")},
		{"postToolUse", hooks.GuardedCommand(bin, "capture cursor post-tool-use")},
		{"afterFileEdit", hooks.GuardedCommand(bin, "capture cursor after-file-edit")},
		{"afterAgentResponse", hooks.GuardedCommand(bin, "capture cursor after-agent-response")},
		{"stop", hooks.GuardedCommand(bin, "capture cursor stop")},
		{"subagentStop", hooks.GuardedCommand(bin, "capture cursor subagent-stop")},
		{"preCompact", hooks.GuardedCommand(bin, "capture cursor pre-compact")},
	}

	// Serialize the complete hooks merge.
	count := 0
	err := platform.UpdateFileLocked(ctx, hooksPath, 0o644, func(current []byte) ([]byte, error) {
		count = 0
		var cfg cursorHooksConfig
		if len(current) > 0 {
			if err := json.Unmarshal(current, &cfg); err != nil {
				return nil, fmt.Errorf("parse existing %s: %w", hooksPath, err)
			}
		}
		if cfg.Hooks == nil {
			cfg.Hooks = make(map[string][]cursorHookDef)
		}
		cfg.Version = 1

		for _, def := range hookDefs {
			existing := cfg.Hooks[def.hookPoint]
			found := false
			for _, h := range existing {
				if strings.Contains(h.Command, semanticaMarker) {
					found = true
					break
				}
			}
			if !found {
				cfg.Hooks[def.hookPoint] = append(existing, cursorHookDef{Command: def.command})
			}
			count++
		}

		out, err := hooks.MarshalSettingsJSON(cfg)
		if err != nil {
			return nil, fmt.Errorf("marshal hooks config: %w", err)
		}
		return out, nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// UninstallHooks removes Semantica hooks while preserving unrelated entries.
// A missing file is not an error.
func (p *Provider) UninstallHooks(ctx context.Context, repoRoot string) error {
	hooksPath := filepath.Join(repoRoot, ".cursor", "hooks.json")

	err := platform.UpdateFileLocked(ctx, hooksPath, 0o644, func(current []byte) ([]byte, error) {
		if current == nil {
			return nil, nil
		}
		var cfg cursorHooksConfig
		if err := json.Unmarshal(current, &cfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", hooksPath, err)
		}

		changed := false
		for hookPoint, defs := range cfg.Hooks {
			var kept []cursorHookDef
			for _, h := range defs {
				if strings.Contains(h.Command, semanticaMarker) {
					changed = true
					continue
				}
				kept = append(kept, h)
			}
			if len(kept) > 0 {
				cfg.Hooks[hookPoint] = kept
			} else {
				delete(cfg.Hooks, hookPoint)
			}
		}
		if !changed {
			return nil, nil
		}

		out, err := hooks.MarshalSettingsJSON(cfg)
		if err != nil {
			return nil, fmt.Errorf("marshal hooks config: %w", err)
		}
		return out, nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil // .cursor/ itself absent
	}
	return err
}

func (p *Provider) AreHooksInstalled(ctx context.Context, repoRoot string) bool {
	data, err := os.ReadFile(filepath.Join(repoRoot, ".cursor", "hooks.json"))
	if err != nil {
		return false
	}
	return strings.Contains(string(data), semanticaMarker)
}

func (p *Provider) HookBinary(ctx context.Context, repoRoot string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repoRoot, ".cursor", "hooks.json"))
	if err != nil {
		return "", err
	}
	var cfg cursorHooksConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", err
	}
	for _, defs := range cfg.Hooks {
		for _, h := range defs {
			if strings.Contains(h.Command, semanticaMarker) {
				if bin := hooks.ExtractBinary(h.Command); bin != "" {
					return bin, nil
				}
			}
		}
	}
	return "", fmt.Errorf("no semantica hook found")
}

type stdinPayload struct {
	ConversationID     string          `json:"conversation_id"`
	GenerationID       string          `json:"generation_id,omitempty"`
	TranscriptPath     string          `json:"transcript_path,omitempty"`
	Prompt             string          `json:"prompt,omitempty"`
	Model              string          `json:"model,omitempty"`
	ModelID            string          `json:"model_id,omitempty"`
	InputTokens        *int64          `json:"input_tokens,omitempty"`
	OutputTokens       *int64          `json:"output_tokens,omitempty"`
	CacheReadTokens    *int64          `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens   *int64          `json:"cache_write_tokens,omitempty"`
	WorkspaceRoots     []string        `json:"workspace_roots,omitempty"`
	ToolName           string          `json:"tool_name,omitempty"`
	ToolUseID          string          `json:"tool_use_id,omitempty"`
	ToolInput          json.RawMessage `json:"tool_input,omitempty"`
	ToolOutput         string          `json:"tool_output,omitempty"`
	CWD                string          `json:"cwd,omitempty"`
	FilePath           string          `json:"file_path,omitempty"`
	Edits              []cursorEdit    `json:"edits,omitempty"`
	SubagentID         string          `json:"subagent_id,omitempty"`
	SubagentType       string          `json:"subagent_type,omitempty"`
	AgentTranscriptRef string          `json:"agent_transcript_path,omitempty"`
	ParentConversation string          `json:"parent_conversation_id,omitempty"`
	Status             string          `json:"status,omitempty"`
	DurationMS         int64           `json:"duration_ms,omitempty"`
	MessageCount       int64           `json:"message_count,omitempty"`
	ToolCallCount      int64           `json:"tool_call_count,omitempty"`
}

// stringField returns a JSON string and reports whether it is present.
// Null and non-string values are treated as absent.
func stringField(data []byte, key string) (string, bool) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return "", false
	}
	v, ok := raw[key]
	if !ok {
		return "", false
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return "", false
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return "", false
	}
	return s, true
}

func (p *Provider) ParseHookEvent(ctx context.Context, hookName string, stdin io.Reader) (*hooks.Event, error) {
	data, err := io.ReadAll(stdin)
	if err != nil {
		return nil, fmt.Errorf("read stdin: %w", err)
	}

	var payload stdinPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("parse stdin JSON: %w", err)
	}
	// Other agents run imported Cursor hooks; their sessions are not Cursor's.
	if payload.TranscriptPath != "" && !ownsTranscript(payload.TranscriptPath) {
		return nil, nil
	}

	transcriptRef := resolveTranscriptRef(payload)
	cwd := payload.CWD
	if cwd == "" {
		cwd = firstWorkspaceRoot(payload.WorkspaceRoots)
	}

	event := &hooks.Event{
		SessionID:      payload.ConversationID,
		ProviderTurnID: payload.GenerationID,
		TranscriptRef:  transcriptRef,
		Prompt:         payload.Prompt,
		Model:          cursorModel(payload),
		Timestamp:      time.Now().UnixMilli(),
		CWD:            cwd,
	}

	switch hookName {
	case "before-submit-prompt":
		event.Type = hooks.PromptSubmitted
	case "pre-tool-use":
		switch normalizeCursorToolName(payload.ToolName) {
		case "Agent":
			event.Type = hooks.SubagentPromptSubmitted
			event.ToolName = "Agent"
			event.ToolUseID = normalizeCursorToolUseID(payload.ToolUseID)
			event.ToolInput = bytes.TrimSpace(data)
		case "Bash":
			// Open a tool window for the matching post-execution event.
			event.Type = hooks.ToolStepStarted
			event.ToolName = "Bash"
			event.ToolUseID = normalizeCursorToolUseID(payload.ToolUseID)
			event.ToolInput = bytes.TrimSpace(data)
			// Route the tool window from the shell command's directory.
			event.EffectiveCWD = commandCWD(payload.ToolInput, cwd)
		default:
			return nil, nil
		}
	case "post-tool-use":
		if normalizeCursorToolName(payload.ToolName) != "Bash" {
			return nil, nil
		}
		event.Type = hooks.ToolStepCompleted
		event.ToolName = "Bash"
		event.ToolUseID = normalizeCursorToolUseID(payload.ToolUseID)
		event.ToolInput = bytes.TrimSpace(data)
		event.EffectiveCWD = commandCWD(payload.ToolInput, cwd)
	case "after-file-edit":
		toolName := classifyCursorEdit(payload.Edits)
		if toolName == "" {
			return nil, nil
		}
		event.Type = hooks.ToolStepCompleted
		event.ToolName = toolName
		event.ToolUseID = syntheticCursorToolUseID(payload.GenerationID, data)
		event.ToolInput = bytes.TrimSpace(data)
	case "after-agent-response":
		// Cursor sends the final response before the stop hook. Preserve empty
		// strings so they remain distinct from missing responses.
		event.Type = hooks.AgentResponseCaptured
		if text, ok := stringField(data, "text"); ok {
			event.Response = &text
		}
	case "stop":
		event.Type = hooks.AgentCompleted
		event.TokenUsage = cursorTokenUsage(payload)
	case "subagent-stop":
		event.Type = hooks.SubagentCompleted
		event.SubagentID = normalizeCursorToolUseID(payload.SubagentID)
		event.ToolName = "Agent"
		event.ToolUseID = normalizeCursorToolUseID(payload.SubagentID)
		event.ToolInput = bytes.TrimSpace(data)
	case "session-start":
		event.Type = hooks.SessionOpened
	case "session-end":
		event.Type = hooks.SessionClosed
	case "pre-compact":
		event.Type = hooks.ContextCompacted
	default:
		return nil, nil
	}

	return event, nil
}

func cursorModel(payload stdinPayload) string {
	if modelID := strings.TrimSpace(payload.ModelID); modelID != "" {
		return modelID
	}
	return strings.TrimSpace(payload.Model)
}

func cursorTokenUsage(payload stdinPayload) *hooks.TokenUsage {
	values := []*int64{
		payload.InputTokens,
		payload.OutputTokens,
		payload.CacheReadTokens,
		payload.CacheWriteTokens,
	}
	for _, value := range values {
		if value == nil || *value < 0 {
			return nil
		}
	}

	// Cursor stop hooks include cached tokens in input_tokens. Semantica stores
	// them separately, so TokensIn contains only uncached input.
	uncached := *payload.InputTokens - *payload.CacheReadTokens - *payload.CacheWriteTokens
	if uncached < 0 {
		return nil
	}
	return &hooks.TokenUsage{
		TokensIn:          uncached,
		TokensOut:         *payload.OutputTokens,
		TokensCacheRead:   *payload.CacheReadTokens,
		TokensCacheCreate: *payload.CacheWriteTokens,
	}
}

type cursorEdit struct {
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
}

func firstWorkspaceRoot(roots []string) string {
	for _, root := range roots {
		if root != "" {
			return root
		}
	}
	return ""
}

// commandCWD returns Cursor's shell-command directory. Relative paths resolve
// against the session directory. Invalid or unresolvable values return empty.
func commandCWD(toolInput json.RawMessage, sessionCWD string) string {
	if len(toolInput) == 0 {
		return ""
	}
	var ti struct {
		Cwd string `json:"cwd"`
	}
	if err := json.Unmarshal(toolInput, &ti); err != nil {
		return ""
	}
	raw := ti.Cwd
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw)
	}
	if filepath.IsAbs(sessionCWD) {
		return filepath.Clean(filepath.Join(sessionCWD, raw))
	}
	return ""
}

// ownsTranscript reports whether transcriptPath is under ~/.cursor, where
// Cursor and cursor-agent keep their transcripts.
func ownsTranscript(transcriptPath string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(home, ".cursor"), filepath.Clean(transcriptPath))
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

func resolveTranscriptRef(payload stdinPayload) string {
	if payload.TranscriptPath != "" {
		return payload.TranscriptPath
	}
	if envPath := os.Getenv("CURSOR_TRANSCRIPT_PATH"); envPath != "" {
		return envPath
	}
	workspaceRoot := firstWorkspaceRoot(payload.WorkspaceRoots)
	if workspaceRoot == "" {
		workspaceRoot = os.Getenv("CURSOR_PROJECT_DIR")
	}
	if workspaceRoot == "" || payload.ConversationID == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	cleanRoot := filepath.Clean(workspaceRoot)
	encoded := strings.TrimPrefix(filepath.ToSlash(cleanRoot), "/")
	encoded = strings.ReplaceAll(encoded, "/", "-")
	if encoded == "" {
		return ""
	}
	return filepath.Join(
		home,
		".cursor",
		"projects",
		encoded,
		"agent-transcripts",
		payload.ConversationID,
		payload.ConversationID+".jsonl",
	)
}

func normalizeCursorToolName(name string) string {
	switch strings.TrimSpace(name) {
	case "Shell":
		return "Bash"
	case "Subagent":
		return "Agent"
	default:
		return strings.TrimSpace(name)
	}
}

func normalizeCursorToolUseID(toolUseID string) string {
	fields := strings.Fields(toolUseID)
	if len(fields) == 0 {
		return ""
	}
	return strings.Join(fields, " ")
}

func classifyCursorEdit(edits []cursorEdit) string {
	if len(edits) == 0 {
		return ""
	}
	if len(edits) == 1 && edits[0].OldString == "" {
		return "Write"
	}
	return "Edit"
}

func syntheticCursorToolUseID(seed string, raw []byte) string {
	hh := sha256.New()
	if seed != "" {
		hh.Write([]byte(seed))
		hh.Write([]byte{':'})
	}
	hh.Write(bytes.TrimSpace(raw))
	return "cursor-step-" + hex.EncodeToString(hh.Sum(nil))[:16]
}

func (p *Provider) TranscriptOffset(ctx context.Context, transcriptRef string) (int, error) {
	f, err := os.Open(transcriptRef)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	defer func() { _ = f.Close() }()

	count := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	for scanner.Scan() {
		count++
	}
	return count, scanner.Err()
}

// OffsetReadsAuthoritative reports whether offset-based reads are exact.
func (p *Provider) OffsetReadsAuthoritative() bool { return true }

func (p *Provider) ReadFromOffset(ctx context.Context, transcriptRef string, offset int, bs api.BlobPutter) ([]broker.RawEvent, int, error) {
	f, err := os.Open(transcriptRef)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, offset, nil
		}
		return nil, offset, err
	}
	defer func() { _ = f.Close() }()

	// Extract conversation ID from path for session linking.
	convID := extractConversationID(transcriptRef)
	parentConvID := extractParentConversationID(transcriptRef)

	// Decode project path for no-path fallback routing.
	projectPath := agentcursor.DecodeProjectPathFromSourceKey(transcriptRef)

	model := hooks.ModelFromContext(ctx)

	meta := map[string]any{"source_key": transcriptRef}
	if projectPath != "" {
		meta["project_path"] = projectPath
	}
	metaJSON, _ := json.Marshal(meta)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)

	lineNum := 0
	var events []broker.RawEvent
	eventTs := time.Now().UnixMilli()

	for scanner.Scan() {
		if lineNum < offset {
			lineNum++
			continue
		}

		raw := scanner.Bytes()
		line := strings.TrimSpace(string(raw))
		if line == "" {
			lineNum++
			continue
		}

		bd := agentcursor.ParseCursorJSONLLine(line)
		if bd.Role == "" {
			lineNum++
			continue
		}

		// Content-addressed event ID.
		hh := sha256.New()
		hh.Write([]byte(transcriptRef))
		_, _ = fmt.Fprintf(hh, ":%d:", lineNum)
		hh.Write(bytes.TrimRight(raw, "\r\n"))
		eventID := hex.EncodeToString(hh.Sum(nil))

		var payloadHash string
		if bs != nil {
			payloadHash, _, _ = bs.Put(ctx, bytes.TrimRight(raw, "\r\n"))
		}

		toolUsesStr := ""
		if s := agentcursor.SerializeToolUses(bd.ToolUses, bd.ContentTypes); s.Valid {
			toolUsesStr = s.String
		}

		filePaths := broker.ExtractFilePaths(toolUsesStr)

		events = append(events, broker.RawEvent{
			EventID:           eventID,
			SourceKey:         transcriptRef,
			Provider:          agentcursor.ProviderName,
			SourcePosition:    int64(lineNum),
			Timestamp:         eventTs,
			Kind:              bd.Kind,
			Role:              bd.Role,
			ToolUsesJSON:      toolUsesStr,
			Summary:           bd.Summary,
			PayloadHash:       payloadHash,
			FilePaths:         filePaths,
			ProviderSessionID: convID,
			ParentSessionID:   parentConvID,
			SessionStartedAt:  eventTs,
			SessionMetaJSON:   string(metaJSON),
			SourceProjectPath: projectPath,
			Model:             model,
		})

		eventTs++
		lineNum++
	}
	if usage, ok := hooks.TokenUsageFromContext(ctx); ok && !attachTurnUsage(events, usage) {
		slog.Debug("cursor: token usage has no assistant event")
	}

	// Enrich events that lack file paths with data from Cursor's
	// ai-code-tracking.db. The IDE Composer doesn't write tool_use blocks
	// to the JSONL transcript, but records every touched file in
	// ai_code_hashes keyed by conversation ID.
	if len(events) > 0 {
		// Read the capture state timestamp from context to scope enrichment
		// to the current turn (avoids smearing files from earlier turns).
		var sinceTs int64
		if ts, ok := ctx.Value(hooks.CaptureTimestampKey).(int64); ok {
			sinceTs = ts
		}
		enrichFromCodeHashes(events, convID, sinceTs)
	}

	return events, lineNum, scanner.Err()
}

func attachTurnUsage(events []broker.RawEvent, usage hooks.TokenUsage) bool {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Role != "assistant" {
			continue
		}
		events[i].TokensIn = usage.TokensIn
		events[i].TokensOut = usage.TokensOut
		events[i].TokensCacheRead = usage.TokensCacheRead
		events[i].TokensCacheCreate = usage.TokensCacheCreate
		events[i].TokenUsageValid = true
		return true
	}
	return false
}

// DiscoverSubagentTranscripts scans the parent transcript's subagents/
// directory and returns any child JSONL transcripts.
func (p *Provider) DiscoverSubagentTranscripts(ctx context.Context, parentTranscriptRef string, _ hooks.DiscoveryContext) ([]string, error) {
	subagentsDir := filepath.Join(filepath.Dir(parentTranscriptRef), "subagents")

	entries, err := os.ReadDir(subagentsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read subagents dir: %w", err)
	}

	var paths []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		paths = append(paths, filepath.Join(subagentsDir, entry.Name()))
	}
	return paths, nil
}

// SubagentStateKey returns a stable key for a Cursor subagent transcript.
func (p *Provider) SubagentStateKey(subagentTranscriptRef string) string {
	base := filepath.Base(subagentTranscriptRef)
	return strings.TrimSuffix(base, ".jsonl")
}

// enrichFromCodeHashes queries Cursor's ai-code-tracking.db for file paths
// associated with the given conversation ID, then distributes those paths
// across assistant events that have no FilePaths of their own.
//
// Cursor IDE transcripts can be text-only even when the IDE has file
// associations for the conversation. This query uses that sidecar data
// to recover the affected files.
//
// sinceTs (unix ms) scopes the query to hashes created after the last capture,
// preventing files from earlier turns being assigned to the current turn.
// Pass 0 to disable filtering (first capture of a conversation).
//
// File paths are stored as absolute in ToolUsesJSON. WriteEventsToRepo
// relativizes them per target repo so cross-repo routing works correctly.
func enrichFromCodeHashes(events []broker.RawEvent, conversationID string, sinceTs int64) {
	if conversationID == "" {
		return
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	dbPath := filepath.Join(home, ".cursor", "ai-tracking", "ai-code-tracking.db")

	// Best-effort: if DB doesn't exist or can't be read, skip silently.
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		return
	}
	defer func() { _ = db.Close() }()

	var query string
	var args []any
	if sinceTs > 0 {
		query = "SELECT DISTINCT fileName FROM ai_code_hashes WHERE conversationId = ? AND fileName != '' AND timestamp >= ?"
		args = []any{conversationID, sinceTs}
	} else {
		query = "SELECT DISTINCT fileName FROM ai_code_hashes WHERE conversationId = ? AND fileName != ''"
		args = []any{conversationID}
	}

	rows, err := db.Query(query, args...)
	if err != nil {
		slog.Debug("cursor: ai_code_hashes query failed", "err", err)
		return
	}
	defer func() { _ = rows.Close() }()

	var filePaths []string
	seen := make(map[string]bool)
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			continue
		}
		cleaned := filepath.Clean(fp)
		if filepath.IsAbs(cleaned) && !seen[cleaned] {
			seen[cleaned] = true
			filePaths = append(filePaths, cleaned)
		}
	}

	if len(filePaths) == 0 {
		return
	}

	// Build synthetic tool_uses JSON with absolute paths. The attribution
	// system checks for "cursor_file_edit" tool name. Paths are kept
	// absolute here; WriteEventsToRepo relativizes per target repo.
	type tool struct {
		Name     string `json:"name"`
		FilePath string `json:"file_path"`
		FileOp   string `json:"file_op"`
	}
	type payload struct {
		ContentTypes []string `json:"content_types"`
		Tools        []tool   `json:"tools"`
	}
	var tools []tool
	for _, fp := range filePaths {
		tools = append(tools, tool{Name: "cursor_file_edit", FilePath: fp, FileOp: "edit"})
	}
	syntheticJSON, _ := json.Marshal(payload{
		ContentTypes: []string{"text", "tool_use"},
		Tools:        tools,
	})
	synthetic := string(syntheticJSON)

	// Distribute to assistant events that have no paths from CLI tool_use
	// blocks. Both FilePaths (routing) and ToolUsesJSON (attribution) use
	// absolute paths at this stage.
	for i := range events {
		if events[i].Role == "assistant" && len(events[i].FilePaths) == 0 {
			events[i].FilePaths = filePaths
			events[i].ToolUsesJSON = synthetic
		}
	}
}

// extractConversationID extracts a conversation/session ID from a Cursor
// agent-transcripts path. The format is typically:
// ~/.cursor/agent-transcripts/<conversation-id>.jsonl
func extractConversationID(path string) string {
	base := strings.TrimSuffix(path, ".jsonl")
	return base[strings.LastIndex(base, "/")+1:]
}

func extractParentConversationID(path string) string {
	dir := filepath.Dir(path)
	if filepath.Base(dir) != "subagents" {
		return ""
	}
	return filepath.Base(filepath.Dir(dir))
}
