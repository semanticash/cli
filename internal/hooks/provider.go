package hooks

import (
	"context"
	"io"

	"github.com/semanticash/cli/internal/agents/api"
	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/hooks/hookconfig"
)

// HookProvider is implemented by each agent provider for hook-based capture.
type HookProvider interface {
	// Name returns the provider identifier (e.g., "claude-code").
	Name() string

	// DisplayName returns a human-friendly label (e.g., "Claude Code").
	DisplayName() string

	// IsAvailable reports whether the provider can be discovered on this
	// machine, either via an executable or provider-specific local state.
	IsAvailable() bool

	// ParseHookEvent parses stdin JSON into a normalized Event.
	ParseHookEvent(ctx context.Context, hookName string, stdin io.Reader) (*Event, error)

	// TranscriptOffset returns the current position in the transcript
	// (line count for JSONL, message count for JSON).
	// Called during PromptSubmitted to capture the offset before the agent acts.
	TranscriptOffset(ctx context.Context, transcriptRef string) (int, error)

	// ReadFromOffset reads the transcript starting at the given offset and
	// returns parsed RawEvents. This is the enrichment step - extracting
	// file paths, token usage, tool calls from the provider's format.
	ReadFromOffset(ctx context.Context, transcriptRef string, offset int, bs api.BlobPutter) ([]broker.RawEvent, int, error)
}

// UserHookState is how an agent's user-level config stands for Semantica.
type UserHookState string

const (
	UserHooksInstalled UserHookState = "installed"
	UserHooksMissing   UserHookState = "missing"
	UserHooksOutdated  UserHookState = "outdated"
	// UserHooksDisabled means the agent's own settings turn hooks off.
	UserHooksDisabled UserHookState = "disabled"
	UserHooksError    UserHookState = "error"
)

// UserHookStatus describes an agent's user-level hooks.
type UserHookStatus struct {
	State UserHookState `json:"state"`
	// Path is the config file Semantica writes.
	Path string `json:"path"`
	// Detail explains a disabled or error state, or what the user must do.
	Detail string `json:"detail,omitempty"`
}

// UserHookChange reports what an install or uninstall did to one file.
type UserHookChange = hookconfig.Change

// UserHookInstaller is implemented by agents whose hooks live in the user's
// own config, so they fire in every session on the machine.
type UserHookInstaller interface {
	// InstallUserHooks merges Semantica's hooks into the user config.
	InstallUserHooks(ctx context.Context) (UserHookChange, error)
	// UninstallUserHooks removes exactly the hooks InstallUserHooks adds.
	UninstallUserHooks(ctx context.Context) (UserHookChange, error)
	// UserHookStatus reports whether the hooks are installed and enabled.
	UserHookStatus(ctx context.Context) UserHookStatus
	// RemoveRepoHooks removes hooks Semantica added to a repository's own
	// agent config, reporting whether anything was removed.
	RemoveRepoHooks(ctx context.Context, repoRoot string) (bool, error)
}

// RepoHookInstaller is implemented by agents whose hooks live in each
// repository's own agent config.
type RepoHookInstaller interface {
	// InstallHooks writes hook configuration into repoRoot. Returns the
	// number of hooks installed.
	InstallHooks(ctx context.Context, repoRoot string, binaryPath string) (int, error)
	// UninstallHooks removes Semantica hooks from repoRoot.
	UninstallHooks(ctx context.Context, repoRoot string) error
	// AreHooksInstalled reports whether Semantica hooks are configured in repoRoot.
	AreHooksInstalled(ctx context.Context, repoRoot string) bool
	// HookBinary returns the executable token configured in repoRoot's hooks.
	HookBinary(ctx context.Context, repoRoot string) (string, error)
}

// DiscoveryContext carries lifecycle-known facts about the parent turn for
// providers that store child transcripts in a directory shared with unrelated
// sessions and need extra signals to disambiguate. Fields may be empty;
// implementations must tolerate that rather than fail outright.
type DiscoveryContext struct {
	// Cwd is the parent session's working directory.
	Cwd string

	// PromptTime is the parent's PromptSubmitted timestamp in unix-ms.
	PromptTime int64

	// StopTime is the upper bound of the parent's active window in unix-ms.
	StopTime int64

	// ParentSessionID is the parent's hook session id.
	ParentSessionID string

	// ParentAgentName is the parent's agent name when the provider exposes it.
	ParentAgentName string
}

// SubagentDiscoverer is an optional interface for providers that support
// subagent (child) transcripts stored separately from the parent transcript.
// When implemented, the SubagentCompleted handler scans for child transcripts
// and reads each one with its own capture state.
type SubagentDiscoverer interface {
	// DiscoverSubagentTranscripts returns paths to all subagent transcript
	// files associated with the given parent transcript. Implementations
	// consume only the DiscoveryContext fields they need.
	DiscoverSubagentTranscripts(ctx context.Context, parentTranscriptRef string, dctx DiscoveryContext) ([]string, error)

	// SubagentStateKey returns a stable key for the subagent's capture state
	// file, derived from the subagent transcript path. Must be unique per
	// subagent and safe for use as a filename component.
	SubagentStateKey(subagentTranscriptRef string) string
}

// TranscriptPreparer is an optional interface for providers whose transcripts
// may not be fully flushed to disk when the hook fires. If implemented,
// PrepareTranscript is called before every ReadFromOffset.
type TranscriptPreparer interface {
	// PrepareTranscript ensures the transcript file is complete and readable.
	// Called before ReadFromOffset. Must block until the file is ready or
	// a timeout is reached. Return nil on timeout so
	// capture proceeds with whatever data is available.
	PrepareTranscript(ctx context.Context, transcriptRef string) error
}

// OffsetAuthoritativeReader marks providers whose offset reads are exact.
// Other providers use timestamp-based turn ownership.
type OffsetAuthoritativeReader interface {
	OffsetReadsAuthoritative() bool
}

// DirectHookEmitter is an optional interface for providers that can emit
// RawEvents directly from hook payloads without waiting for transcript replay.
// Used by providers that expose structured hook payloads for prompt and
// tool events such as Write, Edit, Bash, and Agent.
type DirectHookEmitter interface {
	// BuildHookEvents constructs RawEvents from a hook Event's payload fields.
	// Called by the dispatcher for ToolStepCompleted, SubagentPromptSubmitted,
	// SubagentCompleted, and optionally PromptSubmitted. The provider stores
	// blobs via bs and returns fully populated RawEvents ready for routing and
	// writing.
	BuildHookEvents(ctx context.Context, event *Event, bs api.BlobPutter) ([]broker.RawEvent, error)
}
