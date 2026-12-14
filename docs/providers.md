# AI Provider Integrations

Semantica supports seven AI coding providers, all using repo-local hooks in the provider's configuration file. Capture is additionally gated by the session's enabled repo before any broker or blob side effects run. Captured events are routed to the repo's lineage database via the broker.

Semantica reads session transcripts passively - it never modifies agent session logs or transcript files.

## Capture model

All providers share the same downstream packaging model:

1. **Prompt boundary** - A prompt hook saves provider-specific capture state so the matching completion hook can identify the same session, transcript, or workspace boundary.
2. **Direct hook events** (when available) - Some providers expose structured tool hooks for file edits, shell commands, or subagent boundaries. Semantica stores those events immediately as direct provenance.
3. **Transcript or trace replay** - Completion hooks read new provider data from the provider's transcript, trace store, or database and capture anything that was not available directly from the hook payload.
4. **Turn packaging** - Semantica packages a per-turn provenance bundle from the captured prompt and direct step events.

The exact storage and offset model is provider-specific. Some providers read from transcript offsets and some use provider-managed markers. The background worker runs a reconciliation pass (`reconcileActiveSessions`) to flush any sessions that still have pending capture state, but the worker is not the main capture mechanism.

---

## OpenAI Codex

**Hook config**: `<repo>/.codex/hooks.json` (repo-local project layer); `~/.codex/config.toml` for the global `[features] hooks = true` gate.

Semantica installs hooks in the repository and enables `[features] hooks = true` in the global Codex config. It does not modify user-global hooks.

**Trust**: review project hooks with `/hooks` in the Codex CLI or Settings > Hooks in the desktop app. Semantica does not preapprove them.

**Migration**: older releases installed user-global hooks. These remain active to avoid breaking other repositories. Capture deduplicates repeated deliveries, but the extra process adds latency and lock contention. Remove the legacy Semantica entry from `~/.codex/hooks.json` after migrating your repositories.

Semantica installs the same hook entries for both the standalone `codex` CLI and the Codex desktop app, which share the same runtime and config format.

### Detection

Detected by resolving the `codex` executable on `PATH`, by checking for `~/.codex`, or by checking for `/Applications/Codex.app` on macOS.

### Hooks

Semantica registers five Codex hooks:

- **`SessionStart`** - Records lifecycle metadata.
- **`UserPromptSubmit`** - Stores the prompt blob and capture boundary.
- **`PreToolUse[Bash]`** - Registers a bounded workspace snapshot for shell-tool evidence.
- **`PostToolUse[apply_patch|Bash|Write|Edit]`** - Captures tool steps directly from hook payloads.
- **`Stop`** - Marks the turn complete and packages captured events.

Before parsing a payload or opening storage, Semantica verifies that its `cwd` belongs to an enabled repository. Other sessions exit without recording data.

### Attribution

Codex `apply_patch` operations are parsed per file. Add and update sections with new content synthesize the same assistant payload shape used by Claude `Write`, so changed lines can receive line-level attribution. Delete sections, empty-file adds, deletion-only updates, and rename source paths are recorded as provider-touch evidence without inflating headline AI percentages. Pre- and post-Bash hooks capture bounded workspace deltas; the default v2 scorer can attribute surviving changes made by scripts, formatters, and generators.

When capture state is active, Semantica snapshots eligible Bash calls even if `attribution_v2` is disabled. The flag controls scoring, not capture. A delta shows that changes appeared while the tool ran; it does not prove exclusive authorship.

### Skills and Handoff

`semantica skills install` writes Semantica skills for Codex to `~/.codex/skills`. Codex also reads `~/.agents/skills`, but Semantica intentionally uses the provider-scoped Codex path so install and uninstall affect only Codex-owned targets.

`semantica handoff continue --agent codex` launches `codex` with the saved handoff bundle as a starter prompt when the binary is available. It starts a fresh Codex session rather than using `codex resume`, because the handoff launcher does not carry a Codex session UUID.

### Limitations

- Codex rollout/session files are not replayed. Hook payloads are the capture source.
- Tool-delta scoring is on by default. Set `attribution_v2: false` to opt out of scoring verified Codex Bash workspace deltas.
- Legacy user-global hooks still require an enabled repository and otherwise record nothing.

---

## Claude Code

**Hook config**: `.claude/settings.local.json`

Claude Code stores JSONL transcripts under `~/.claude/projects/`, including user, assistant, attachment, and lifecycle records.

### Hooks

Semantica registers the following hooks in `.claude/settings.local.json`:

- **`UserPromptSubmit`** - Saves the current transcript offset and records the prompt.
- **`PostToolUse[Write]`**, **`PostToolUse[Edit]`**, **`PostToolUse[Bash]`** - Capture direct file and shell provenance from hook payloads.
- **`PreToolUse[Bash]`** - Registers a bounded workspace snapshot for pending shell-tool evidence.
- **`PreToolUse[Agent]`** - Captures the delegated subagent prompt.
- **`PostToolUse[Agent]`** - Captures the delegated subagent boundary.
- **`Stop`** - Replays the transcript from the saved offset and packages the completed turn.
- **`SessionStart`** / **`SessionEnd`** - Lifecycle tracking and final flush.

Claude Code combines direct hook events with transcript replay for session flow, token usage, and events not emitted by hooks.

### Observed inputs

Semantica retains provider-recorded requests, attachments, and tool results in local content-addressed storage during capture. Per-turn bundles use that retained evidence; packaging does not reread source documents or refetch URLs.

- Attachments join a request only through provider-recorded structural links.
- Later Read and WebFetch results remain observed context, even when the prompt mentions the file or URL. WebFetch capture preserves the returned text, not a reconstructed copy of the webpage.
- Original PDF bytes are retained when present in the provider record. A PDF attachment parented to another attachment can remain unresolved; a separate Read result is still retained as context.
- Missing, unsupported, or truncated representations retain explicit gaps.
- Evidence preserves recorded file paths or URLs, transformation and coverage metadata, and reported source byte counts. Missing metadata remains unknown; source locators are not fetched again.
- Each content representation is limited to 8 MiB. Larger bodies retain size-limit gaps. Transcript records allow up to 128 MiB for JSON escaping and multiple representations; exceeding that record bound fails the read without advancing capture.

This input evidence is local-only. It does not change line attribution or feed hosted Review Basis. Other providers do not yet produce this bundle section.

### Attribution

Claude Code tool calls include file paths and content. Semantica uses direct `Write` and `Edit` payloads plus transcript replay for line attribution. Pre- and post-Bash hooks also capture bounded workspace deltas. The default v2 scorer can attribute surviving Bash-written lines and retain file-level evidence when line matching is unavailable.

When capture state is active, Semantica snapshots eligible Bash calls even if `attribution_v2` is disabled. The flag controls scoring, not capture. A delta shows that changes appeared while the tool ran; it does not prove exclusive authorship.

---

## Cursor

**Hook config**: `.cursor/hooks.json`

The Cursor provider covers both Cursor IDE and Cursor CLI. Both share the same `.cursor/` configuration directory and hooks file, but the hook surface is not identical across the two environments.

Cursor stores interaction data in multiple formats depending on the version:

1. **Legacy `.vscdb`** - SQLite databases in Cursor's workspace storage directory containing conversation threads and AI completions.
2. **Modern `ai-code-tracking.db`** - A dedicated SQLite database for tracking AI-generated code regions.
3. **Agent JSONL** - Transcript files from Cursor's agent/composer mode, stored as JSONL with tool calls and responses.

Semantica uses hook payloads, transcript replay, and Cursor's local tracking stores during ingestion.

### Detection

The Cursor provider is detected by checking for Cursor's home-directory state
under `~/.cursor/`, which is shared across the supported desktop platforms.

### Hooks

For Cursor IDE, Semantica registers hooks in `.cursor/hooks.json` for:

- **`beforeSubmitPrompt`** - Saves the current transcript boundary and records the prompt.
- **`preToolUse`** - Captures subagent prompt boundaries.
- **`postToolUse`** - Captures shell provenance.
- **`afterFileEdit`** - Captures direct file edit and file write provenance.
- **`afterAgentResponse`** - Captures the final assistant response.
- **`stop`** - Replays the transcript, records available model and parent-turn
  token usage, and packages the completed turn.
- **`subagentStop`** - Captures the parent `Agent` step and triggers child transcript discovery.
- **`sessionStart`** / **`sessionEnd`** / **`preCompact`** - Lifecycle tracking, final flush, and offset reset handling.

Cursor IDE uses direct-provenance packaging for prompt, file edit, shell, and
subagent boundary events. Shell tool windows use the command's working
directory, including when the command runs in another enabled repository.

Cursor CLI shares the IDE configuration file but exposes a smaller hook surface. Semantica uses transcript capture for CLI sessions and does not assume IDE file-step parity.

If Cursor IDE is already running when you enable Semantica, it may not pick up
changes to `.cursor/hooks.json` immediately. Reload the Cursor window or restart
Cursor after `semantica enable` so the new hooks are loaded. See the
[agent reload note](#reloading-agents-after-enable) below.

### Limitations

- Cursor's internal database format is not a public API and may change between versions.
- The legacy `.vscdb` format contains many workspace state entries beyond AI interactions - Semantica filters for relevant keys.
- Cursor IDE subagent child sessions are discovered and linked, but child-side file mutations may still be text-only when Cursor does not expose structured file hooks for the child conversation.
- Cursor's hook token totals cover the parent turn. Cursor does not provide
  subagent or reasoning-token usage through these hooks.
- Cursor CLI support is still more limited than Cursor IDE for direct hook provenance.

---

## GitHub Copilot

**Hook config**: `.github/hooks/semantica.json`

Copilot CLI stores session transcripts as JSONL event files at `~/.copilot/session-state/<sessionId>/events.jsonl`, alongside a `workspace.yaml` with project metadata.

### Detection

Detected by checking for the existence of `~/.copilot`.

### Hooks

Semantica installs the following hooks in `.github/hooks/semantica.json`:

- **`userPromptSubmitted`** - Saves the current transcript offset and records the prompt.
- **`preToolUse`** - Captures subagent prompt boundaries before `task` delegation.
- **`postToolUse`** - Captures direct file and shell provenance for `create`, `edit`, and `bash`.
- **`agentStop`** - Replays the transcript from the saved offset and packages the completed turn.
- **`sessionStart`** / **`sessionEnd`** - Lifecycle tracking and final flush.
- **`subagentStop`** - Captures the canonical subagent completion boundary.

Copilot CLI uses direct hook provenance for:

- **`create`** -> `Write`
- **`edit`** -> `Edit`
- **`bash`** -> `Bash`
- **`task`** -> `Agent`

The `task` tool provides the delegated-work prompt at dispatch time. Copilot reports completion through `subagentStop`; transcript replay remains in place as a fallback and as an additional source of session context.

### Limitations

- Copilot runs sub-tasks in-process. Subagent inner tool calls (file reads, edits, shell commands made inside a `task`-delegated agent) are not persisted by Copilot anywhere readable, so attribution captures only the dispatch prompt and the completion boundary. Direct user-driven edits get full line-level attribution.
- `subagentStop` is the canonical subagent completion boundary. The `task` post-tool-use hook is a dispatch acknowledgement and does not emit a separate completion event.
- `toolArgs` can arrive either as a JSON string or as a structured object, so the provider normalizes both shapes before capture.

---

## Provider detection

When you run `semantica enable`, the CLI calls each provider's `IsAvailable()` method. Detection varies by provider: some check for an executable on `PATH` and common install locations (Claude Code, Codex), and some check for a provider-specific data directory (Cursor checks `~/.cursor`, Copilot checks `~/.copilot`, Codex checks `~/.codex`). For Claude Code, the CLI also discovers the native binary bundled inside the VS Code extension (`~/.vscode/extensions/anthropic.claude-code-*/resources/native-binary/claude`) when the standalone CLI is not on PATH. Detected providers are recorded as a string array in `.semantica/settings.json`:

```json
{
  "providers": ["claude-code", "codex", "cursor", "copilot"]
}
```

Re-run `semantica enable --force` to re-detect providers after installing a new AI tool. Use `semantica agents` to interactively toggle which providers have hooks installed.

## Adding provider support

## Reloading agents after enable

When `semantica enable` installs hooks, agents that are already running may not
pick up the new configuration immediately. Most agents read their hook config at
session or workspace start, not continuously.

If an agent is already running when you enable Semantica, restart or reload/resume it:

| Provider | How to reload |
|----------|---------------|
| Claude Code | Type `/reload-plugins` in the active session, or start a new session |
| Codex | Start a new session |
| Cursor IDE | Reload the window (Ctrl+Shift+P > Reload Window) or restart Cursor |
| GitHub Copilot | Restart the IDE or CLI session |

Until the agent reloads, Semantica cannot capture events from that session and
commits will show 0% AI attribution.

---

Provider integrations live in `internal/hooks/<provider>/`. Each provider implements the `HookProvider` interface: detection, hook install/uninstall, event parsing, transcript reading. Provider wiring is explicit and centralized in `internal/providers/composition.go`; provider packages do not self-register through package initialization.

To add a new provider:

1. Create a package under `internal/hooks/<provider>/`.
2. Implement `HookProvider` (see `internal/hooks/provider.go` for the interface).
3. Export a `New() *Provider` constructor that returns a configured provider value. This is the entry point the composition root calls; no `init()` registration is involved.
4. Add the provider to `internal/providers/composition.go`'s `NewHookRegistry()` so every command, service, and health check picks it up. Insertion order is irrelevant for runtime behavior because `Registry.List()` returns providers in the canonical order defined in `internal/hooks/registry.go`.
5. Add tests and documentation for the new provider.
