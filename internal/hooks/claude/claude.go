package claude

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/semanticash/cli/internal/agents/api"
	agentclaude "github.com/semanticash/cli/internal/agents/claude"
	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/hooks"
	"github.com/semanticash/cli/internal/hooks/hookconfig"
	"github.com/semanticash/cli/internal/util"
)

const providerName = "claude-code"

// Provider implements hooks.HookProvider for Claude Code.
type Provider struct{}

// New returns the Claude Code hook provider for explicit registry
// composition via providers.NewHookRegistry().
func New() *Provider { return &Provider{} }

func (p *Provider) Name() string        { return providerName }
func (p *Provider) DisplayName() string { return "Claude Code" }

func (p *Provider) IsAvailable() bool {
	if util.ResolveExecutable([]string{"claude"}) != "" {
		return true
	}
	// Claude Code installed via VS Code extension or desktop app creates
	// its config dir without adding the CLI binary to PATH.
	dir, err := configDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(dir)
	return err == nil
}

const semanticaMarker = "semantica capture claude-code"

// hookLayout is Claude Code's settings.json hooks layout.
var hookLayout = hookconfig.Layout{Nested: true, CommandKey: "command", TimeoutKey: "timeout"}

// userHooks are the hooks installed in the user's settings. None runs before
// a tool: Cursor imports these hooks, and a pre-tool hook that fails there
// can block every tool call.
func userHooks() []hookconfig.Hook {
	def := func(event, matcher, name string) hookconfig.Hook {
		return hookconfig.Hook{
			Event:   event,
			Matcher: matcher,
			Command: hooks.GuardedCommand(hooks.ManagedCommand, "capture claude-code "+name),
			Timeout: hooks.UserHookTimeout,
		}
	}
	return []hookconfig.Hook{
		def("UserPromptSubmit", "", "user-prompt-submit"),
		def("Stop", "", "stop"),
		def("PostToolUse", "Agent", "post-agent"),
		def("PostToolUse", "Write", "post-write"),
		def("PostToolUse", "Edit", "post-edit"),
		def("PostToolUse", "Bash", "post-bash"),
		def("SessionStart", "", "session-start"),
		def("SessionEnd", "", "session-end"),
	}
}

// configDir returns $CLAUDE_CONFIG_DIR or ~/.claude.
func configDir() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".claude"), nil
}

func userSettingsPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "settings.json"), nil
}

// managedSettingsPath is the machine-wide policy file; a test seam.
var managedSettingsPath = func() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/ClaudeCode/managed-settings.json"
	case "windows":
		return `C:\Program Files\ClaudeCode\managed-settings.json`
	default:
		return "/etc/claude-code/managed-settings.json"
	}
}

// InstallUserHooks merges Semantica's hooks into the user's settings.json.
func (p *Provider) InstallUserHooks(ctx context.Context) (hooks.UserHookChange, error) {
	path, err := userSettingsPath()
	if err != nil {
		return hooks.UserHookChange{}, err
	}
	return hookconfig.Install(ctx, path, hookLayout, semanticaMarker, userHooks())
}

// UninstallUserHooks removes Semantica's hooks from the user's settings.json.
func (p *Provider) UninstallUserHooks(ctx context.Context) (hooks.UserHookChange, error) {
	path, err := userSettingsPath()
	if err != nil {
		return hooks.UserHookChange{}, err
	}
	return hookconfig.Uninstall(ctx, path, hookLayout, semanticaMarker)
}

// UserHookStatus reports the user-level hooks and whether settings turn
// hooks off.
func (p *Provider) UserHookStatus(ctx context.Context) hooks.UserHookStatus {
	path, err := userSettingsPath()
	if err != nil {
		return hooks.UserHookStatus{State: hooks.UserHooksError, Detail: err.Error()}
	}
	state, err := hookconfig.Status(path, hookLayout, semanticaMarker, userHooks())
	st := hooks.UserHookStatusFor(path, state, err)
	if st.State != hooks.UserHooksInstalled {
		return st
	}
	for _, f := range []string{path, managedSettingsPath()} {
		if key := hooksTurnedOff(f); key != "" {
			st.State = hooks.UserHooksDisabled
			st.Detail = key + " is set in " + f
			return st
		}
	}
	return st
}

// hooksTurnedOff returns the settings key in the file at path that stops
// Claude Code from running user hooks, or "".
func hooksTurnedOff(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var s struct {
		DisableAllHooks       bool `json:"disableAllHooks"`
		AllowManagedHooksOnly bool `json:"allowManagedHooksOnly"`
	}
	if json.Unmarshal(data, &s) != nil {
		return ""
	}
	switch {
	case s.DisableAllHooks:
		return "disableAllHooks"
	case s.AllowManagedHooksOnly:
		return "allowManagedHooksOnly"
	}
	return ""
}

// RemoveRepoHooks removes the hooks earlier versions wrote into the
// repository's .claude/settings.local.json or .claude/settings.json.
func (p *Provider) RemoveRepoHooks(ctx context.Context, repoRoot string) (bool, error) {
	user, _ := userSettingsPath()
	removed := false
	var errs []error
	for _, name := range []string{"settings.local.json", "settings.json"} {
		path := filepath.Join(repoRoot, ".claude", name)
		if user != "" && hookconfig.SamePath(path, user) {
			continue // a repository at the home folder
		}
		ch, err := hookconfig.Prune(ctx, path, hookLayout, semanticaMarker)
		if err != nil {
			errs = append(errs, err)
		}
		removed = removed || ch.Changed
	}
	return removed, errors.Join(errs...)
}

// DiscoverSubagentTranscripts scans the subagents/ directory under the parent
// transcript's session directory and returns paths to all child JSONL files.
// Claude Code stores subagent transcripts at:
//
//	<project>/<parent-uuid>/subagents/<agent-id>.jsonl
//
// Compact files (agent-acompact-*.jsonl) are excluded - they are compaction
// artifacts that coexist with the original transcript. Since event IDs include
// the transcript path in their content hash, reading both would produce
// duplicate events with different IDs, inflating attribution.
func (p *Provider) DiscoverSubagentTranscripts(ctx context.Context, parentTranscriptRef string, _ hooks.DiscoveryContext) ([]string, error) {
	// Parent transcript: <project>/<parent-uuid>.jsonl
	// Subagents dir:     <project>/<parent-uuid>/subagents/
	parentDir := strings.TrimSuffix(parentTranscriptRef, ".jsonl")
	subagentsDir := filepath.Join(parentDir, "subagents")

	entries, err := os.ReadDir(subagentsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read subagents dir: %w", err)
	}

	var paths []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		// Skip compaction artifacts to prevent duplicate event ingestion.
		if strings.Contains(e.Name(), "acompact") {
			continue
		}
		paths = append(paths, filepath.Join(subagentsDir, e.Name()))
	}
	return paths, nil
}

// SubagentStateKey returns a stable key for a subagent's capture state,
// derived from the transcript filename (e.g., "agent-a4d3f93317e599c55").
func (p *Provider) SubagentStateKey(subagentTranscriptRef string) string {
	base := filepath.Base(subagentTranscriptRef)
	return strings.TrimSuffix(base, ".jsonl")
}

// stdinPayload is the JSON structure sent by Claude Code hooks on stdin.
type stdinPayload struct {
	SessionID       string          `json:"session_id"`
	TranscriptPath  string          `json:"transcript_path"`
	CWD             string          `json:"cwd,omitempty"`
	Prompt          string          `json:"prompt,omitempty"`
	Model           string          `json:"model,omitempty"`
	ToolUseID       string          `json:"tool_use_id,omitempty"`
	ToolName        string          `json:"tool_name,omitempty"`
	ToolInput       json.RawMessage `json:"tool_input,omitempty"`
	ToolResponse    json.RawMessage `json:"tool_response,omitempty"`
	BackgroundTasks json.RawMessage `json:"background_tasks"`
	// Claude docs also use tool_result - accept it as an alias.
	ToolResult json.RawMessage `json:"tool_result,omitempty"`
}

// stateAlteringTools lists tools captured directly from hooks.
var stateAlteringTools = map[string]bool{
	"Write": true,
	"Edit":  true,
	"Bash":  true,
}

// claudeConfigDir returns Claude Code's configured data directory.
func claudeConfigDir() string {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// ownsTranscript reports whether transcriptPath is under Claude Code's
// configured projects directory.
func ownsTranscript(transcriptPath string) bool {
	if strings.TrimSpace(transcriptPath) == "" {
		return false
	}
	cfg := claudeConfigDir()
	if cfg == "" {
		return false
	}
	base := filepath.Join(cfg, "projects")
	rel, err := filepath.Rel(base, filepath.Clean(transcriptPath))
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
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

	// Ignore payloads outside Claude Code's configured transcript directory.
	if !ownsTranscript(payload.TranscriptPath) {
		return nil, nil
	}

	// Prefer tool_response, fall back to tool_result.
	toolResponse := payload.ToolResponse
	if len(toolResponse) == 0 {
		toolResponse = payload.ToolResult
	}

	event := &hooks.Event{
		SessionID:       payload.SessionID,
		TranscriptRef:   payload.TranscriptPath,
		Prompt:          payload.Prompt,
		Model:           payload.Model,
		Timestamp:       time.Now().UnixMilli(),
		CWD:             payload.CWD,
		ToolName:        payload.ToolName,
		ToolInput:       payload.ToolInput,
		ToolResponse:    toolResponse,
		ToolUseID:       payload.ToolUseID,
		BackgroundTasks: payload.BackgroundTasks,
	}

	switch hookName {
	case "user-prompt-submit":
		event.Type = hooks.PromptSubmitted
	case "stop":
		event.Type = hooks.AgentCompleted
	case "post-agent":
		event.Type = hooks.SubagentCompleted
		event.ToolUseID = payload.ToolUseID
	case "post-write", "post-edit", "post-bash":
		if stateAlteringTools[payload.ToolName] {
			event.Type = hooks.ToolStepCompleted
		} else {
			return nil, nil
		}
	case "session-start":
		event.Type = hooks.SessionOpened
	case "session-end":
		event.Type = hooks.SessionClosed
	default:
		return nil, nil // Unknown hook - skip.
	}

	return event, nil
}

// Allow JSON escaping and both delivered/source bodies for 8 MiB inputs.
const maxTranscriptRecordBytes = 128 << 20

func transcriptScanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64<<10), maxTranscriptRecordBytes)
	return s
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
	scanner := transcriptScanner(f)
	for scanner.Scan() {
		count++
	}
	return count, scanner.Err()
}

// ReadFromOffset reads transcript events starting from a line-based offset.
//
// Stale offset policy: Claude Code has no compaction hook, so context
// compaction can rewrite/truncate the transcript, invalidating saved offsets.
// When the saved offset exceeds the current line count, we treat it as a
// compaction rewrite - reset to EOF (accept a gap) rather than read from an
// invalid position. This matches the ContextCompacted "accept a gap" policy.
// OffsetReadsAuthoritative reports whether offset-based reads are exact.
func (p *Provider) OffsetReadsAuthoritative() bool { return true }

// CaptureObservedInputs normalizes records in [startOffset, endOffset) at capture time.
func (p *Provider) CaptureObservedInputs(ctx context.Context, transcriptRef string, startOffset, endOffset int) (hooks.ObservedInputBatch, error) {
	// Read failures must preserve the offset for retry.
	f, err := os.Open(transcriptRef)
	if err != nil {
		return hooks.ObservedInputBatch{}, err
	}
	defer func() { _ = f.Close() }()

	// Transcript compaction can reset the end offset below the start.
	if endOffset <= startOffset {
		return hooks.ObservedInputBatch{}, nil
	}

	scanner := transcriptScanner(f)
	records := make([]json.RawMessage, 0, endOffset-startOffset)
	i := 0
	// Stop exactly at endOffset so a later oversized record cannot fail this batch.
	for ; i < endOffset && scanner.Scan(); i++ {
		if i < startOffset {
			continue
		}
		// Keep every line in range, including blanks, so positions are preserved.
		line := scanner.Bytes()
		records = append(records, append(json.RawMessage(nil), line...))
	}
	if err := scanner.Err(); err != nil {
		return hooks.ObservedInputBatch{}, err
	}
	if i < endOffset {
		return hooks.ObservedInputBatch{}, fmt.Errorf("observed-input read incomplete: got %d lines, want through %d", i, endOffset)
	}
	n, err := agentclaude.NormalizeObservedInputs(agentclaude.NormalizeInput{
		Provider: providerName, Locator: transcriptRef, StartOffset: int64(startOffset), Records: records,
	})
	if err != nil {
		return hooks.ObservedInputBatch{}, err
	}
	return hooks.ObservedInputBatch{Turns: n.Turns, Contents: n.Contents, CallOwners: n.CallOwners, Ancestry: n.Ancestry}, nil
}

// ProviderSessionForTranscript derives the same session identity as ReadFromOffset.
func (p *Provider) ProviderSessionForTranscript(transcriptRef string) string {
	if id := agentclaude.ExtractSessionIDFromPath(transcriptRef); id != "" {
		return id
	}
	return agentclaude.ExtractBasename(transcriptRef)
}

func (p *Provider) ReadFromOffset(ctx context.Context, transcriptRef string, offset int, bs api.BlobPutter) ([]broker.RawEvent, int, error) {
	f, err := os.Open(transcriptRef)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, offset, nil
		}
		return nil, offset, err
	}
	defer func() { _ = f.Close() }()

	// Count total lines to detect stale offsets after transcript compaction.
	totalLines := 0
	prescan := transcriptScanner(f)
	for prescan.Scan() {
		totalLines++
	}
	if err := prescan.Err(); err != nil {
		return nil, offset, fmt.Errorf("prescan transcript: %w", err)
	}

	if offset > totalLines {
		// Transcript was rewritten (compaction) - offset is invalid.
		// Reset to EOF baseline; next turn will capture from here.
		slog.Warn("claude transcript offset invalid after rewrite; resetting baseline",
			"transcript", transcriptRef,
			"saved_offset", offset,
			"total_lines", totalLines,
		)
		return nil, totalLines, nil
	}

	// Rewind to start for the actual read pass.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, offset, fmt.Errorf("seek to start: %w", err)
	}

	providerSessionID := agentclaude.ExtractSessionIDFromPath(transcriptRef)
	if providerSessionID == "" {
		providerSessionID = agentclaude.ExtractBasename(transcriptRef)
	}
	parentSessionID := agentclaude.ExtractParentSessionID(transcriptRef)
	projectPath := agentclaude.DecodeProjectPathFromSourceKey(transcriptRef)

	model := hooks.ModelFromContext(ctx)

	meta := map[string]any{"source_key": transcriptRef}
	// ExtractFields is called below per line, but we also track the first
	// model name seen in the transcript so sessions that were created before
	// the hook sent a model value still get one.
	if projectPath != "" {
		meta["project_path"] = projectPath
	}
	metaJSON, _ := json.Marshal(meta)

	scanner := transcriptScanner(f)

	lineNum := 0
	var events []broker.RawEvent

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

		fields := agentclaude.ExtractFields(line)
		if fields.Skip {
			lineNum++
			continue
		}

		// Pick up model from the first assistant message that has one.
		if model == "" && fields.Model != "" {
			model = fields.Model
		}

		// Content-addressed event ID.
		hh := sha256.New()
		hh.Write([]byte(transcriptRef))
		_, _ = fmt.Fprintf(hh, ":%d:", lineNum)
		hh.Write(raw)
		eventID := hex.EncodeToString(hh.Sum(nil))

		// Store payload blobs selectively. Read events remain visible in the
		// timeline, but their raw file-content payloads are intentionally not
		// persisted to keep observational events lightweight.
		var payloadHash string
		if bs != nil && shouldStoreTranscriptPayload(fields) {
			payloadHash, _, _ = bs.Put(ctx, bytes.TrimRight(raw, "\r\n"))
		}

		toolUsesStr := ""
		if s := agentclaude.SerializeToolUses(fields.ToolUses, fields.ContentTypes); s.Valid {
			toolUsesStr = s.String
		}

		filePaths := broker.ExtractFilePaths(toolUsesStr)

		// Extract first tool_use_id and tool_name for dedup support.
		var firstToolUseID, firstToolName string
		for _, tu := range fields.ToolUses {
			if tu.ToolUseID != "" {
				firstToolUseID = tu.ToolUseID
				firstToolName = tu.Name
				break
			}
		}

		events = append(events, broker.RawEvent{
			EventID:           eventID,
			SourceKey:         transcriptRef,
			Provider:          agentclaude.ProviderName,
			SourcePosition:    int64(lineNum),
			Timestamp:         fields.Ts,
			Kind:              fields.Kind,
			Role:              fields.Role,
			ToolUsesJSON:      toolUsesStr,
			Summary:           fields.Summary,
			PayloadHash:       payloadHash,
			TokensIn:          fields.TokensIn,
			TokensOut:         fields.TokensOut,
			TokensCacheRead:   fields.TokensCacheRead,
			TokensCacheCreate: fields.TokensCacheCreate,
			TokenUsageValid:   fields.TokenUsageValid,
			ProviderEventID:   fields.ProviderEventID,
			FilePaths:         filePaths,
			ProviderSessionID: providerSessionID,
			ParentSessionID:   parentSessionID,
			SessionStartedAt:  fields.Ts,
			SessionMetaJSON:   string(metaJSON),
			SourceProjectPath: projectPath,
			Model:             model,
			ToolUseID:         firstToolUseID,
			ToolName:          firstToolName,
			EventSource:       "transcript",
		})

		lineNum++
	}

	return events, lineNum, scanner.Err()
}

func shouldStoreTranscriptPayload(fields agentclaude.ExtractedFields) bool {
	if fields.IsFileReadResult {
		return false
	}
	return !agentclaude.HasOnlyReadToolUses(fields.ToolUses)
}

const stopHookSentinel = "semantica capture claude-code stop"

// PrepareTranscript implements hooks.TranscriptPreparer.
// Claude Code writes transcripts asynchronously. On Stop, wait for the
// stop-hook sentinel corresponding to this invocation; on other events, fall
// back to the generic hook_progress sentinel.
func (p *Provider) PrepareTranscript(ctx context.Context, transcriptRef string) error {
	const (
		pollInterval = 50 * time.Millisecond
		maxWait      = 3 * time.Second
		staleThresh  = 2 * time.Minute
		tailBytes    = 4096
		maxSkew      = 2 * time.Second
	)

	// Check if file is stale - if unmodified for > 2min, skip waiting.
	info, err := os.Stat(transcriptRef)
	if err != nil {
		return nil // File doesn't exist - nothing to prepare.
	}
	if time.Since(info.ModTime()) > staleThresh {
		return nil // Stale file - skip.
	}

	deadline := time.Now().Add(maxWait)
	eventType, hasEventType := hooks.HookEventTypeFromContext(ctx)
	hookTS := hooks.HookTimestampFromContext(ctx)
	var hookStart time.Time
	if hookTS > 0 {
		hookStart = time.UnixMilli(hookTS)
	}

	for time.Now().Before(deadline) {
		if hasEventType && eventType == hooks.AgentCompleted && !hookStart.IsZero() {
			if checkStopSentinel(transcriptRef, tailBytes, hookStart, maxSkew) {
				return nil
			}
		} else if hasHookProgress(transcriptRef) {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil // Fail open.
		case <-time.After(pollInterval):
		}
	}

	return nil // Timeout - fail open.
}

// hasHookProgress checks if the transcript tail contains a hook_progress sentinel.
func hasHookProgress(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	// Read last 4KB - the sentinel should be near the end.
	info, err := f.Stat()
	if err != nil {
		return false
	}
	size := info.Size()
	readFrom := size - 4096
	if readFrom < 0 {
		readFrom = 0
	}
	if _, err := f.Seek(readFrom, io.SeekStart); err != nil {
		return false
	}
	tail, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	return strings.Contains(string(tail), "hook_progress")
}

func checkStopSentinel(path string, tailBytes int64, hookStart time.Time, maxSkew time.Duration) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return false
	}
	offset := info.Size() - tailBytes
	if offset < 0 {
		offset = 0
	}
	buf := make([]byte, info.Size()-offset)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return false
	}

	lowerBound := hookStart.Add(-maxSkew)
	upperBound := hookStart.Add(maxSkew)

	for _, line := range strings.Split(string(buf), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, stopHookSentinel) {
			continue
		}

		var entry struct {
			Timestamp string `json:"timestamp"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Timestamp == "" {
			continue
		}

		ts, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
		if err != nil {
			ts, err = time.Parse(time.RFC3339, entry.Timestamp)
			if err != nil {
				continue
			}
		}
		if ts.After(lowerBound) && ts.Before(upperBound) {
			return true
		}
	}

	return false
}
