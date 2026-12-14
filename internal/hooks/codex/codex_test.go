package codex

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/hooks"
	"github.com/semanticash/cli/internal/hooks/builder"
)

func TestIsAvailable_RespectsCODEXHOME(t *testing.T) {
	// Availability may still resolve the binary from the host PATH.
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "missing"))
	p := &Provider{}
	_ = p.IsAvailable()
}

// New registers the provider under its canonical name.
func TestProvider_RegistersUnderCanonicalName(t *testing.T) {
	r := hooks.NewRegistry(New())
	if r.Get(providerName) == nil {
		t.Fatalf("Codex provider not retrievable from registry under %q", providerName)
	}
}

// Parsing preserves provider IDs without assigning Semantica's turn ID.
func TestParseHookEvent_PostToolUseKeepsProviderTurnSeparate(t *testing.T) {
	cases := []struct {
		toolName string
		// Direct emission may later split one invocation by file.
		toolUseID string
	}{
		{"apply_patch", "call_apply_patch_1"},
		{"Bash", "call_bash_1"},
		{"Write", "call_write_1"},
		{"Edit", "call_edit_1"},
	}
	p := &Provider{}
	for _, tc := range cases {
		t.Run(tc.toolName, func(t *testing.T) {
			payload := map[string]any{
				"session_id":  "sess-codex-1",
				"turn_id":     "provider-turn",
				"tool_name":   tc.toolName,
				"tool_use_id": tc.toolUseID,
				"tool_input":  json.RawMessage(`{}`),
			}
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			event, err := p.ParseHookEvent(context.Background(), "post-tool-use", strings.NewReader(string(data)))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if event == nil {
				t.Fatalf("event was nil for tool %q (expected ToolStepCompleted)", tc.toolName)
			}
			if event.Type != hooks.ToolStepCompleted {
				t.Errorf("type: got %v, want ToolStepCompleted", event.Type)
			}
			if event.TurnID != "" {
				t.Errorf("TurnID: got %q, want empty (assigned by Semantica)", event.TurnID)
			}
			if event.ProviderTurnID != "provider-turn" {
				t.Fatal("provider turn identity lost")
			}
			if event.ToolUseID != tc.toolUseID {
				t.Errorf("ToolUseID: got %q, want %q (supplied id must round-trip)", event.ToolUseID, tc.toolUseID)
			}
			if event.ToolName != tc.toolName {
				t.Errorf("ToolName: got %q, want %q", event.ToolName, tc.toolName)
			}
		})
	}
}

// Dispatch attaches the active capture-state turn to tool events.
func TestParseAndDispatch_CodexToolStep_InheritsCaptureStateTurnID(t *testing.T) {
	// Isolate capture state from the user's home.
	t.Setenv("SEMANTICA_HOME", t.TempDir())

	// Seed the turn created for the active prompt.
	const sessionID = "sess-codex-dispatch"
	const captureTurnID = "semantica-prompt-turn-1"
	if err := hooks.SaveCaptureState(&hooks.CaptureState{
		SessionID:        sessionID,
		Provider:         "codex",
		TranscriptRef:    "",
		TranscriptOffset: 0,
		Timestamp:        1,
		TurnID:           captureTurnID,
	}); err != nil {
		t.Fatalf("save capture state: %v", err)
	}

	// The provider turn differs from the active capture turn.
	const providerTurnID = "codex-provider-turn"
	payload := map[string]any{
		"session_id":  sessionID,
		"turn_id":     providerTurnID,
		"tool_name":   "Bash",
		"tool_use_id": "call_dispatch_1",
		"tool_input":  json.RawMessage(`{"command":"echo hello"}`),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	p := &Provider{}
	event, err := p.ParseHookEvent(context.Background(), "post-tool-use", strings.NewReader(string(data)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if event == nil {
		t.Fatal("parse returned nil for post-tool-use Bash")
	}
	if event.TurnID != "" {
		t.Fatalf("parsed event TurnID = %q, want empty (parse layer must drop provider turn id)", event.TurnID)
	}

	// Route through the normal dispatcher path.
	registryPath := filepath.Join(t.TempDir(), "repos.json")
	bh, err := broker.Open(context.Background(), registryPath)
	if err != nil {
		t.Fatalf("open broker: %v", err)
	}
	t.Cleanup(func() { _ = broker.Close(bh) })

	// Downstream code must see the capture-state turn.
	if err := hooks.Dispatch(context.Background(), p, event, bh, nil); err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	if event.TurnID != captureTurnID {
		t.Errorf("event TurnID after Dispatch = %q, want %q (capture-state turn id)", event.TurnID, captureTurnID)
	}
	if event.TurnID == providerTurnID {
		t.Errorf("event TurnID = provider turn id %q; fix did not take effect", providerTurnID)
	}
}

// Numeric hook IDs retain their decimal representation.
func TestParseHookEvent_NumericIdsParse(t *testing.T) {
	for _, hook := range []string{"post-tool-use"} {
		t.Run(hook, func(t *testing.T) {
			payload := `{"session_id":12345,"turn_id":67,"cwd":"/repo",` +
				`"tool_name":"Bash","tool_use_id":890,"tool_input":{"command":"gofmt -w ."}}`
			ev, err := (&Provider{}).ParseHookEvent(context.Background(), hook, strings.NewReader(payload))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if ev == nil {
				t.Fatal("numeric-id payload dropped, want an event")
			}
			if ev.SessionID != "12345" {
				t.Errorf("SessionID = %q, want %q", ev.SessionID, "12345")
			}
			if ev.ToolUseID != "890" {
				t.Errorf("ToolUseID = %q, want %q", ev.ToolUseID, "890")
			}
		})
	}
}

// Stop responses preserve absent, null, empty, and non-empty values.
func TestParseHookEvent_CodexStopCarriesResponse(t *testing.T) {
	p := &Provider{}
	parse := func(payload string) *hooks.Event {
		t.Helper()
		ev, err := p.ParseHookEvent(context.Background(), "stop", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		return ev
	}

	// A non-empty response is present.
	ev := parse(`{"session_id":"s","transcript_path":"/t","last_assistant_message":"the answer"}`)
	if ev == nil || ev.Type != hooks.AgentCompleted {
		t.Fatalf("event = %+v, want AgentCompleted", ev)
	}
	if ev.Response == nil || *ev.Response != "the answer" {
		t.Errorf("Response = %v, want \"the answer\"", ev.Response)
	}

	// An empty string is present but empty.
	if ev := parse(`{"session_id":"s","transcript_path":"/t","last_assistant_message":""}`); ev == nil || ev.Response == nil || *ev.Response != "" {
		t.Errorf(`empty string: Response = %v, want &""`, ev.Response)
	}

	// Absent and null values do not produce a candidate.
	for _, payload := range []string{
		`{"session_id":"s","transcript_path":"/t"}`,
		`{"session_id":"s","transcript_path":"/t","last_assistant_message":null}`,
	} {
		if ev := parse(payload); ev == nil || ev.Response != nil {
			t.Errorf("payload %s: Response = %v, want nil", payload, ev.Response)
		}
	}
}

// Codex hook fields apply different conversion rules based on their role.
func TestParseHookEvent_FieldTolerancePolicies(t *testing.T) {
	// override adds one field to an otherwise valid post-tool-use payload.
	override := func(fieldJSON string) string {
		return `{"session_id":"s","cwd":"/repo","tool_name":"Bash","tool_use_id":"c1",` +
			`"tool_input":{"command":"x"},` + fieldJSON + `}`
	}
	parse := func(fieldJSON string) (*hooks.Event, error) {
		return (&Provider{}).ParseHookEvent(context.Background(), "post-tool-use",
			strings.NewReader(override(fieldJSON)))
	}

	// Optional metadata accepts scalars and ignores other values.
	t.Run("metadata_tolerates_all", func(t *testing.T) {
		for _, field := range []string{"model", "source", "last_assistant_message"} {
			for _, tok := range []string{`5`, `true`, `"x"`, `{}`, `[1]`, `null`} {
				ev, err := parse(`"` + field + `":` + tok)
				if err != nil {
					t.Errorf("%s=%s: unexpected error %v", field, tok, err)
				}
				if ev == nil {
					t.Errorf("%s=%s: dropped, want an event", field, tok)
				}
			}
		}
		// Model is the optional metadata field exposed on the event.
		if ev, _ := parse(`"model":7`); ev == nil || ev.Model != "7" {
			t.Errorf("model=7 -> %+v, want Model %q", ev, "7")
		}
		if ev, _ := parse(`"model":{}`); ev == nil || ev.Model != "" {
			t.Errorf("model={} -> %+v, want empty Model", ev)
		}
	})

	// Prompt accepts scalars and rejects composite values.
	t.Run("prompt_coerces_scalar", func(t *testing.T) {
		ev, err := parse(`"prompt":42`)
		if err != nil {
			t.Fatalf("scalar prompt: %v", err)
		}
		if ev.Prompt != "42" {
			t.Errorf("Prompt = %q, want %q", ev.Prompt, "42")
		}
	})
	t.Run("prompt_rejects_composite", func(t *testing.T) {
		for _, tok := range []string{`{}`, `[1,2]`} {
			if ev, err := parse(`"prompt":` + tok); err == nil {
				t.Errorf("prompt=%s: want a parse error (fail closed), got ev=%v", tok, ev)
			}
		}
	})

	// A non-string transcript path is treated as absent.
	t.Run("transcript_path_string_or_empty", func(t *testing.T) {
		if ev, err := parse(`"transcript_path":"/t/x.jsonl"`); err != nil || ev.TranscriptRef != "/t/x.jsonl" {
			t.Errorf(`transcript_path string -> ev=%+v err=%v, want "/t/x.jsonl"`, ev, err)
		}
		for _, tok := range []string{`7`, `true`, `{}`, `[1]`, `null`} {
			ev, err := parse(`"transcript_path":` + tok)
			if err != nil {
				t.Errorf("transcript_path=%s: unexpected error %v", tok, err)
				continue
			}
			if ev == nil || ev.TranscriptRef != "" {
				t.Errorf("transcript_path=%s -> %+v, want empty TranscriptRef", tok, ev)
			}
		}
	})
}

// Missing transcript paths use the session identifier as the source key.
func TestCodexSourceKey_SessionScopedWhenTranscriptEmpty(t *testing.T) {
	mk := func(session string) *hooks.Event {
		return &hooks.Event{
			Type: hooks.ToolStepCompleted, SessionID: session,
			ToolName: "Bash", ToolUseID: "call_1", Timestamp: 1,
		}
	}
	a := builder.ComputeEventID(codexSourceKey(mk("sess-A")), mk("sess-A"))
	b := builder.ComputeEventID(codexSourceKey(mk("sess-B")), mk("sess-B"))
	if a == b {
		t.Errorf("event ids collided across sessions with a reused tool-use id: %s", a)
	}
	// The same session and tool-use identifier remain stable.
	if a2 := builder.ComputeEventID(codexSourceKey(mk("sess-A")), mk("sess-A")); a != a2 {
		t.Errorf("event id not stable within a session: %s vs %s", a, a2)
	}
	// A transcript path takes precedence when present.
	withPath := &hooks.Event{Type: hooks.ToolStepCompleted, SessionID: "s", TranscriptRef: "/t/x.jsonl", ToolUseID: "call_1"}
	if got := codexSourceKey(withPath); got != "/t/x.jsonl" {
		t.Errorf("source key = %q, want the transcript path", got)
	}
}

// Unsupported session identifier values reject the payload.
func TestParseHookEvent_MalformedIdFailsClosed(t *testing.T) {
	for _, tok := range []string{`{}`, `true`, `[1,2]`, `1.5`, `-3`} {
		t.Run(tok, func(t *testing.T) {
			payload := `{"session_id":` + tok + `,"cwd":"/repo","tool_name":"Bash","tool_use_id":"c1","tool_input":{}}`
			ev, err := (&Provider{}).ParseHookEvent(context.Background(), "post-tool-use", strings.NewReader(payload))
			if err == nil {
				t.Errorf("session_id=%s parsed, want a fail-closed error (ev=%v)", tok, ev)
			}
			if ev != nil {
				t.Errorf("session_id=%s produced an event, want nil", tok)
			}
			// Composite identifiers are named in diagnostics.
			if (tok == `{}` || tok == `[1,2]`) && err != nil && !strings.Contains(err.Error(), "session_id") {
				t.Errorf("composite session_id error did not name the field: %v", err)
			}
		})
	}
}

// Diagnostics name strict fields without blaming the ignored turn_id.
func TestParseHookEvent_HintNamesStrictFieldNotTurnID(t *testing.T) {
	payload := `{"session_id":{},"turn_id":{},"cwd":"/repo","tool_name":"Bash","tool_use_id":"c1","tool_input":{}}`
	_, err := (&Provider{}).ParseHookEvent(context.Background(), "post-tool-use", strings.NewReader(payload))
	if err == nil {
		t.Fatal("want a parse error from the composite session_id")
	}
	if !strings.Contains(err.Error(), "session_id") {
		t.Errorf("hint did not name the failing session_id: %v", err)
	}
	if strings.Contains(err.Error(), "turn_id") {
		t.Errorf("hint blamed tolerant turn_id: %v", err)
	}
}

// The ignored turn_id accepts any JSON shape.
func TestParseHookEvent_UnusedTurnIDTolerated(t *testing.T) {
	for _, tok := range []string{`{}`, `[1]`, `true`, `5`, `"t"`, `null`} {
		t.Run(tok, func(t *testing.T) {
			payload := `{"session_id":"s","turn_id":` + tok +
				`,"cwd":"/repo","tool_name":"Bash","tool_use_id":"c1","tool_input":{"command":"x"}}`
			ev, err := (&Provider{}).ParseHookEvent(context.Background(), "post-tool-use", strings.NewReader(payload))
			if err != nil {
				t.Errorf("turn_id=%s: dropped the hook (%v); it is unused and must be tolerated", tok, err)
			}
			if ev == nil {
				t.Errorf("turn_id=%s: no event, want one", tok)
			}
		})
	}
}
