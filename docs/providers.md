# AI Provider Integrations

Semantica supports four AI coding providers. `semantica install` adds hooks to the user-level config of Claude Code, Codex and GitHub Copilot CLI; `semantica enable` adds Cursor hooks to each repository.

| Agent | Hook file | Relocated by |
|-------|-----------|--------------|
| Claude Code | `~/.claude/settings.json` | `CLAUDE_CONFIG_DIR` |
| Codex | `~/.codex/hooks.json` | `CODEX_HOME` |
| GitHub Copilot CLI | `~/.copilot/hooks/semantica.json` | `COPILOT_HOME` |
| Cursor | `<repo>/.cursor/hooks.json` | - |

User-level hooks run in every session on the machine. Before any parsing or storage, capture checks that the session concerns an enabled repository; other sessions exit without recording anything. Every hook command calls `semantica` from `PATH` through a guard that exits 0 when it is missing, prints nothing on stdout, and has a 60-second timeout where the agent supports one. `SEMANTICA_DISABLED=1` silences all of them. No user-level hook runs before a tool, so a failing hook can never block a tool call. Captured events are routed to the repo's lineage database via the broker.

`semantica install` keeps other hooks in each file and copies a file to `<file>.semantica-backup` before changing it; `semantica uninstall` removes only Semantica's entries. `semantica status` and `semantica doctor` show each agent's hooks as installed, missing, out of date, or turned off by the agent's settings.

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

**Hook config**: `$CODEX_HOME/hooks.json` (default `~/.codex/hooks.json`), written by `semantica install`.

Hooks are on by default in current Codex releases, so Semantica does not touch `config.toml`. If `[features] hooks = false` (or the older `codex_hooks = false`) is set there, `semantica status` and `semantica doctor` report the hooks as turned off.

**Approval**: Codex asks you to approve each new or changed hook. After `semantica install`, run `/hooks` in the Codex CLI or open Settings > Hooks in the desktop app and approve Semantica's hooks. The commands stay the same across Semantica upgrades, so this is needed once. Semantica does not preapprove them.

**Repository hooks**: Codex runs user and project hooks side by side. `semantica install` removes the `.codex/hooks.json` entries earlier Semantica versions wrote into enabled repositories.

The standalone `codex` CLI and the Codex desktop app share the same hooks file.

### Detection

Detected by resolving the `codex` executable on `PATH`, by checking for `~/.codex`, or by checking for `/Applications/Codex.app` on macOS.

### Hooks

Semantica registers four Codex hooks:

- **`SessionStart`** - Records lifecycle metadata.
- **`UserPromptSubmit`** - Stores the prompt blob and capture boundary.
- **`PostToolUse[apply_patch|Bash|Write|Edit]`** - Captures tool steps directly from hook payloads.
- **`Stop`** - Marks the turn complete and packages captured events.

### Attribution

Codex `apply_patch` operations are parsed per file. Add and update sections with new content synthesize the same assistant payload shape used by Claude `Write`, so changed lines can receive line-level attribution. Delete sections, empty-file adds, deletion-only updates, and rename source paths are recorded as provider-touch evidence without inflating headline AI percentages. Bash commands are recorded as steps; files a command changes are not snapshotted, so they carry no line-level AI attribution.

### Skills and Handoff

`semantica skills install` writes Semantica skills for Codex to `~/.codex/skills`. Codex also reads `~/.agents/skills`, but Semantica intentionally uses the provider-scoped Codex path so install and uninstall affect only Codex-owned targets.

`semantica handoff continue --agent codex` launches `codex` with the saved handoff bundle as a starter prompt when the binary is available. It starts a fresh Codex session rather than using `codex resume`, because the handoff launcher does not carry a Codex session UUID.

### Limitations

- Codex rollout/session files are not replayed. Hook payloads are the capture source.
- Hooks stay inactive until approved in `/hooks`.

---

## Claude Code

**Hook config**: `$CLAUDE_CONFIG_DIR/settings.json` (default `~/.claude/settings.json`), written by `semantica install`.

Claude Code stores JSONL transcripts under `~/.claude/projects/` (or `$CLAUDE_CONFIG_DIR/projects/`), including user, assistant, attachment, and lifecycle records.

If `disableAllHooks` or `allowManagedHooksOnly` is set in the user settings or the machine's managed settings, Claude Code skips these hooks; `semantica status` and `semantica doctor` report them as turned off. `semantica install` removes the hooks earlier Semantica versions wrote into enabled repositories' `.claude/settings.local.json` or `.claude/settings.json`.

Cursor also runs the hooks in `~/.claude/settings.json`. Semantica records a session under Claude Code only when its transcript is under Claude Code's `projects` folder, so a Cursor session that runs these hooks records nothing under Claude Code.

### Hooks

Semantica registers the following hooks:

- **`UserPromptSubmit`** - Saves the current transcript offset and records the prompt.
- **`PostToolUse[Write]`**, **`PostToolUse[Edit]`**, **`PostToolUse[Bash]`** - Capture direct file and shell provenance from hook payloads.
- **`PostToolUse[Agent]`** - Captures the delegated subagent prompt and boundary.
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

Claude Code tool calls include file paths and content. Semantica uses direct `Write` and `Edit` payloads plus transcript replay for line attribution. Bash commands are recorded as steps; files a command changes are not snapshotted, so they carry no line-level AI attribution.

---

## Cursor

**Hook config**: `<repo>/.cursor/hooks.json`, written by `semantica enable`.

Cursor hooks stay per repository for now. Cursor runs the hooks in `~/.claude/settings.json` as well as its own; those deliveries record nothing under Claude Code (see above). Other agents that run a repository's Cursor hooks record nothing under Cursor when their transcript is outside `~/.cursor`.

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

**Hook config**: `$COPILOT_HOME/hooks/semantica.json` (default `~/.copilot/hooks/semantica.json`), a file of Semantica's own written by `semantica install`.

Copilot CLI stores session transcripts as JSONL event files at `~/.copilot/session-state/<sessionId>/events.jsonl` (under `$COPILOT_HOME` when set), alongside a `workspace.yaml` with project metadata.

Copilot runs user and repository hooks side by side. `semantica install` removes the `.github/hooks/semantica.json` files earlier Semantica versions wrote into enabled repositories.

### Detection

Detected by checking for the existence of `~/.copilot` (or `$COPILOT_HOME`).

### Hooks

Semantica installs the following hooks:

- **`userPromptSubmitted`** - Saves the current transcript offset and records the prompt.
- **`postToolUse`** - Captures direct file and shell provenance for `create`, `edit`, and `bash`, and the delegated prompt for `task`.
- **`agentStop`** - Replays the transcript from the saved offset and packages the completed turn.
- **`sessionStart`** / **`sessionEnd`** - Lifecycle tracking and final flush.
- **`subagentStop`** - Captures the canonical subagent completion boundary.

Copilot CLI uses direct hook provenance for:

- **`create`** -> `Write`
- **`edit`** -> `Edit`
- **`bash`** -> `Bash`
- **`task`** -> `Agent`

The `task` tool's `postToolUse` carries the delegated-work prompt. Copilot reports completion through `subagentStop`; transcript replay remains in place as a fallback and as an additional source of session context.

### Limitations

- Copilot runs sub-tasks in-process. Subagent inner tool calls (file reads, edits, shell commands made inside a `task`-delegated agent) are not persisted by Copilot anywhere readable, so attribution captures only the dispatch prompt and the completion boundary. Direct user-driven edits get full line-level attribution.
- `subagentStop` is the canonical subagent completion boundary. The `task` post-tool-use hook records the prompt and does not emit a separate completion event.
- `toolArgs` can arrive either as a JSON string or as a structured object, so the provider normalizes both shapes before capture.

---

## Provider detection

`semantica install` and `semantica enable` call each provider's `IsAvailable()` method. Detection varies by provider: some check for an executable on `PATH` and common install locations (Codex), and some check for a provider-specific data directory (Claude Code checks `~/.claude` or `$CLAUDE_CONFIG_DIR`, Cursor checks `~/.cursor`, Copilot checks `~/.copilot` or `$COPILOT_HOME`, Codex checks `~/.codex` or `$CODEX_HOME`). `semantica install` sets up hooks only for agents it finds.

Re-run `semantica install` after installing a new AI tool. For Cursor, re-run `semantica enable --force` or use `semantica agents` to toggle its repository hooks.

## Adding provider support

## Reloading agents after enable

When `semantica install` or `semantica enable` installs hooks, agents that are
already running may not pick up the new configuration immediately. Most agents
read their hook config at session or workspace start, not continuously.

If an agent is already running when you set up Semantica, restart or reload/resume it:

| Provider | How to reload |
|----------|---------------|
| Claude Code | Type `/reload-plugins` in the active session, or start a new session |
| Codex | Approve the hooks in `/hooks`, then start a new session |
| Cursor IDE | Reload the window (Ctrl+Shift+P > Reload Window) or restart Cursor |
| GitHub Copilot | Restart the IDE or CLI session |

Until the agent reloads, Semantica cannot capture events from that session and
commits will show 0% AI attribution.

---

Provider integrations live in `internal/hooks/<provider>/`. Each provider implements the `HookProvider` interface (detection, event parsing, transcript reading) and either `UserHookInstaller` (hooks in the agent's user-level config, set up by `semantica install`) or `RepoHookInstaller` (hooks in each repository, set up by `semantica enable`). Provider wiring is explicit and centralized in `internal/providers/composition.go`; provider packages do not self-register through package initialization.

To add a new provider:

1. Create a package under `internal/hooks/<provider>/`.
2. Implement `HookProvider` (see `internal/hooks/provider.go` for the interface).
3. Export a `New() *Provider` constructor that returns a configured provider value. This is the entry point the composition root calls; no `init()` registration is involved.
4. Add the provider to `internal/providers/composition.go`'s `NewHookRegistry()` so every command, service, and health check picks it up. Insertion order is irrelevant for runtime behavior because `Registry.List()` returns providers in the canonical order defined in `internal/hooks/registry.go`.
5. Add tests and documentation for the new provider.
