package copilot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/semanticash/cli/internal/agents/api"
	agentcopilot "github.com/semanticash/cli/internal/agents/copilot"
	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/hooks"
	"github.com/semanticash/cli/internal/hooks/hookconfig"
)

const providerName = "copilot"

// Provider implements hooks.HookProvider for GitHub Copilot CLI.
type Provider struct{}

// New returns the GitHub Copilot hook provider for explicit
// registration via providers.NewHookRegistry().
func New() *Provider { return &Provider{} }

func (p *Provider) Name() string        { return providerName }
func (p *Provider) DisplayName() string { return "GitHub Copilot" }

func (p *Provider) IsAvailable() bool {
	dir, err := copilotHome()
	if err != nil {
		return false
	}
	_, err = os.Stat(dir)
	return err == nil
}

// copilotHome returns $COPILOT_HOME or ~/.copilot.
func copilotHome() (string, error) {
	if dir := os.Getenv("COPILOT_HOME"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".copilot"), nil
}

const semanticaMarker = "semantica capture copilot"

// hookLayout is Copilot CLI's hooks file layout.
var hookLayout = hookconfig.Layout{CommandKey: "bash", TimeoutKey: "timeoutSec", Version: 1}

// userHooks are the hooks in Semantica's own file under $COPILOT_HOME/hooks.
// None runs before a tool: Copilot blocks a tool call when preToolUse fails.
func userHooks() []hookconfig.Hook {
	def := func(event, name string) hookconfig.Hook {
		return hookconfig.Hook{
			Event:   event,
			Command: hooks.GuardedCommand(hooks.ManagedCommand, "capture copilot "+name),
			Timeout: hooks.UserHookTimeout,
		}
	}
	return []hookconfig.Hook{
		def("userPromptSubmitted", "user-prompt-submitted"),
		def("postToolUse", "post-tool-use"),
		def("agentStop", "agent-stop"),
		def("sessionStart", "session-start"),
		def("sessionEnd", "session-end"),
		def("subagentStop", "subagent-stop"),
	}
}

func userHooksPath() (string, error) {
	dir, err := copilotHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hooks", "semantica.json"), nil
}

// InstallUserHooks writes Semantica's hooks file under $COPILOT_HOME/hooks.
func (p *Provider) InstallUserHooks(ctx context.Context) (hooks.UserHookChange, error) {
	path, err := userHooksPath()
	if err != nil {
		return hooks.UserHookChange{}, err
	}
	return hookconfig.Install(ctx, path, hookLayout, semanticaMarker, userHooks())
}

// UninstallUserHooks removes Semantica's hooks file.
func (p *Provider) UninstallUserHooks(ctx context.Context) (hooks.UserHookChange, error) {
	path, err := userHooksPath()
	if err != nil {
		return hooks.UserHookChange{}, err
	}
	return hookconfig.Uninstall(ctx, path, hookLayout, semanticaMarker)
}

// UserHookStatus reports whether Semantica's hooks file is current.
func (p *Provider) UserHookStatus(ctx context.Context) hooks.UserHookStatus {
	path, err := userHooksPath()
	if err != nil {
		return hooks.UserHookStatus{State: hooks.UserHooksError, Detail: err.Error()}
	}
	state, err := hookconfig.Status(path, hookLayout, semanticaMarker, userHooks())
	return hooks.UserHookStatusFor(path, state, err)
}

// RemoveRepoHooks removes the hooks file earlier versions wrote into the
// repository's .github/hooks.
func (p *Provider) RemoveRepoHooks(ctx context.Context, repoRoot string) (bool, error) {
	path := filepath.Join(repoRoot, ".github", "hooks", "semantica.json")
	if user, err := userHooksPath(); err == nil && hookconfig.SamePath(path, user) {
		return false, nil
	}
	ch, err := hookconfig.Prune(ctx, path, hookLayout, semanticaMarker)
	return ch.Changed, err
}

type stdinPayload struct {
	SessionID      string          `json:"sessionId"`
	TranscriptPath string          `json:"transcriptPath"`
	Prompt         string          `json:"prompt,omitempty"`
	CWD            string          `json:"cwd,omitempty"`
	Timestamp      int64           `json:"timestamp,omitempty"`
	ToolName       string          `json:"toolName,omitempty"`
	ToolArgs       json.RawMessage `json:"toolArgs,omitempty"`
	ToolResult     json.RawMessage `json:"toolResult,omitempty"`
}

// deriveTranscriptPath computes the transcript path from a session ID.
// Copilot CLI stores transcripts at $COPILOT_HOME/session-state/<sessionId>/events.jsonl.
func deriveTranscriptPath(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	dir, err := copilotHome()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "session-state", sessionID, "events.jsonl")
}

func (p stdinPayload) transcriptRef() string {
	if strings.TrimSpace(p.TranscriptPath) != "" {
		return strings.TrimSpace(p.TranscriptPath)
	}
	return deriveTranscriptPath(p.SessionID)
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

	event := &hooks.Event{
		SessionID: payload.SessionID,
		Prompt:    payload.Prompt,
		Timestamp: payload.Timestamp,
		CWD:       payload.CWD,
	}
	if event.Timestamp == 0 {
		event.Timestamp = time.Now().UnixMilli()
	}

	switch hookName {
	case "user-prompt-submitted":
		event.Type = hooks.PromptSubmitted
		event.TranscriptRef = payload.transcriptRef()
	case "post-tool-use":
		toolName := normalizeCopilotToolName(payload.ToolName)
		if toolName == "" {
			return nil, nil
		}
		event.TranscriptRef = payload.transcriptRef()
		event.ToolName = toolName
		event.ToolUseID = syntheticCopilotToolUseID(payload.SessionID, payload.Timestamp, payload.ToolName, payload.ToolArgs)
		event.ToolInput = normalizeEmbeddedJSON(payload.ToolArgs)
		// task carries the delegated prompt; subagent-stop is the
		// completion boundary.
		if toolName == "Agent" {
			event.Type = hooks.SubagentPromptSubmitted
			return event, nil
		}
		event.ToolResponse = normalizeEmbeddedJSON(payload.ToolResult)
		event.Type = hooks.ToolStepCompleted
	case "agent-stop":
		event.Type = hooks.AgentCompleted
		event.TranscriptRef = payload.transcriptRef()
	case "session-start":
		event.Type = hooks.SessionOpened
	case "session-end":
		event.Type = hooks.SessionClosed
		event.TranscriptRef = payload.transcriptRef()
	case "subagent-stop":
		event.Type = hooks.SubagentCompleted
		event.TranscriptRef = payload.transcriptRef()
		event.ToolName = "Agent"
		event.ToolUseID = syntheticCopilotToolUseID(payload.SessionID, payload.Timestamp, "subagent-stop", payload.ToolArgs)
		event.ToolInput = normalizeEmbeddedJSON(payload.ToolArgs)
		event.ToolResponse = normalizeEmbeddedJSON(payload.ToolResult)
	default:
		return nil, nil
	}

	return event, nil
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
	scanner.Buffer(make([]byte, 1024*1024), 10*1024*1024) // 10MB max line
	for scanner.Scan() {
		count++
	}
	return count, scanner.Err()
}

func normalizeCopilotToolName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "create":
		return "Write"
	case "edit":
		return "Edit"
	case "bash":
		return "Bash"
	case "task":
		return "Agent"
	default:
		return ""
	}
}

func normalizeEmbeddedJSON(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}

	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return json.RawMessage(strings.TrimSpace(s))
		}
	}

	return raw
}

func syntheticCopilotToolUseID(sessionID string, ts int64, toolName string, toolArgs json.RawMessage) string {
	hh := sha256.New()
	hh.Write([]byte(sessionID))
	_, _ = fmt.Fprintf(hh, ":%d:%s:", ts, strings.TrimSpace(toolName))
	hh.Write(bytes.TrimSpace(normalizeEmbeddedJSON(toolArgs)))
	return "copilot-step-" + hex.EncodeToString(hh.Sum(nil))[:16]
}

// OffsetReadsAuthoritative reports whether offset-based reads are exact.
func (p *Provider) OffsetReadsAuthoritative() bool { return true }

func (p *Provider) ReadFromOffset(ctx context.Context, transcriptRef string, offset int, bs api.BlobPutter) ([]broker.RawEvent, int, error) {
	f, err := os.Open(transcriptRef)
	if err != nil {
		if os.IsNotExist(err) {
			slog.Debug("copilot: transcript not found (subagent sessionId may be parent)",
				"transcript", transcriptRef)
			return nil, offset, nil
		}
		return nil, offset, err
	}
	defer func() { _ = f.Close() }()

	providerSessionID := agentcopilot.ExtractSessionID(transcriptRef)

	// Read SourceProjectPath from workspace.yaml alongside events.jsonl.
	var sourceProjectPath string
	wsPath := filepath.Join(filepath.Dir(transcriptRef), "workspace.yaml")
	if wsData, err := os.ReadFile(wsPath); err == nil {
		sourceProjectPath = agentcopilot.ExtractCWDFromWorkspace(wsData)
	}

	model := hooks.ModelFromContext(ctx)

	meta := map[string]any{"source_key": transcriptRef}
	if sourceProjectPath != "" {
		meta["project_path"] = sourceProjectPath
	}
	metaJSON, _ := json.Marshal(meta)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 10*1024*1024)

	lineNum := 0
	var events []broker.RawEvent
	var shutdownTokens *agentcopilot.SessionTokens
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

		// Extract model from transcript if the hook didn't provide one.
		if model == "" {
			if m := agentcopilot.ExtractModelFromLine(line); m != "" {
				model = m
			}
		}

		// Capture session.shutdown token aggregates (appears at end of transcript).
		if st := agentcopilot.ExtractSessionShutdownTokens(line); st != nil {
			shutdownTokens = st
		}

		pl := agentcopilot.ParseLine(line)
		if pl.Role == "" {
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
		if s := agentcopilot.SerializeToolUses(pl.ToolUses, pl.ContentTypes); s.Valid {
			toolUsesStr = s.String
		}

		var firstToolUseID, firstToolName string
		if len(pl.ToolUses) == 1 {
			firstToolUseID = pl.ToolUses[0].ToolUseID
			firstToolName = pl.ToolUses[0].Name
		}

		// File paths come from two sources:
		// 1. tool.execution_complete -> pl.FilePaths (from toolTelemetry, already absolute)
		// 2. assistant.message tool requests -> extracted via broker.ExtractFilePaths
		filePaths := pl.FilePaths
		if len(filePaths) == 0 {
			filePaths = broker.ExtractFilePaths(toolUsesStr)
		}

		events = append(events, broker.RawEvent{
			EventID:           eventID,
			SourceKey:         transcriptRef,
			Provider:          agentcopilot.ProviderName,
			SourcePosition:    int64(lineNum),
			Timestamp:         eventTs,
			Kind:              pl.Kind,
			Role:              pl.Role,
			ToolUsesJSON:      toolUsesStr,
			Summary:           pl.Summary,
			PayloadHash:       payloadHash,
			TokensIn:          pl.TokensIn,
			TokensOut:         pl.TokensOut,
			FilePaths:         filePaths,
			ToolUseID:         firstToolUseID,
			ToolName:          firstToolName,
			ProviderSessionID: providerSessionID,
			SessionStartedAt:  eventTs,
			SessionMetaJSON:   string(metaJSON),
			SourceProjectPath: sourceProjectPath,
			Model:             model,
		})

		eventTs++
		lineNum++
	}

	// Backfill model onto all events if it was discovered mid-scan.
	if model != "" {
		for i := range events {
			if events[i].Model == "" {
				events[i].Model = model
			}
		}
	}

	// Distribute session.shutdown inputTokens proportionally across
	// assistant events that already have outputTokens, so per-event
	// token records reflect the session's true input cost.
	if shutdownTokens != nil && shutdownTokens.InputTokens > 0 {
		var totalOut int64
		for i := range events {
			totalOut += events[i].TokensOut
		}
		if totalOut > 0 {
			for i := range events {
				if events[i].TokensOut > 0 {
					events[i].TokensIn = shutdownTokens.InputTokens * events[i].TokensOut / totalOut
				}
			}
		}
	}

	return events, lineNum, scanner.Err()
}
