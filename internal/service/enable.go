package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/git"
	"github.com/semanticash/cli/internal/hooks"
	"github.com/semanticash/cli/internal/store/blobs"
	sqlstore "github.com/semanticash/cli/internal/store/sqlite"
	sqldb "github.com/semanticash/cli/internal/store/sqlite/db"
	"github.com/semanticash/cli/internal/util"
)

type EnableServiceOptions struct {
	RepoPath string
	// Registry contains the providers available for hook installation.
	Registry *hooks.Registry
}

type EnableService struct {
	repoPath string
	registry *hooks.Registry
}

func NewEnableService(opts EnableServiceOptions) (*EnableService, error) {
	if opts.Registry == nil {
		return nil, fmt.Errorf("enable: hook registry is required")
	}
	return &EnableService{repoPath: opts.RepoPath, registry: opts.Registry}, nil
}

type EnableOptions struct {
	Force     bool
	Providers []string // selected provider names; nil = install all registered
}

type EnableResult struct {
	RepoRoot           string   `json:"repo_root"`
	SemanticaDir       string   `json:"semantica_dir"`
	DBPath             string   `json:"db_path"`
	RepositoryID       string   `json:"repository_id,omitempty"`
	CheckpointID       string   `json:"checkpoint_id,omitempty"`
	WorkspaceTierTitle string   `json:"workspace_tier_title,omitempty"`
	UpdateAvailable    bool     `json:"update_available,omitempty"`
	LatestVersion      string   `json:"latest_version,omitempty"`
	UpdateDownloadURL  string   `json:"update_download_url,omitempty"`
	GitHooks           string   `json:"git_hooks"`
	Providers          []string `json:"providers,omitempty"`
}

func (s *EnableService) Enable(ctx context.Context, opts EnableOptions) (*EnableResult, error) {
	repo, err := git.OpenRepo(s.repoPath)
	if err != nil {
		return nil, err
	}

	// Validate --providers before any state mutation so a typo
	// surfaces an error without leaving a partial .semantica/ on
	// disk, partially-installed Git hooks, or a half-built
	// lineage.db.
	if err := validateProviderNames(s.registry, opts.Providers); err != nil {
		return nil, err
	}

	// Inside a linked worktree this enables the main repository.
	repoRoot := repo.StoreRoot()
	configRoot := AgentConfigRoot(repo)

	semDir := repo.StoreDir()
	objectsDir := filepath.Join(semDir, "objects")
	dbPath := filepath.Join(semDir, "lineage.db")

	if _, err := os.Stat(dbPath); err == nil {
		if !opts.Force && util.IsEnabled(semDir) {
			return nil, fmt.Errorf("semantica already enabled in this repo (db exists at %s). Use --force to reinitialize", dbPath)
		}
		if !opts.Force {
			preExisting := SnapshotProviderConfigs(configRoot)
			installed, hookErr := installProviderHooks(ctx, s.registry, configRoot, opts.Providers)
			if hookErr != nil {
				return nil, fmt.Errorf("install provider hooks: %w", hookErr)
			}

			if err := EnsureProviderExcludes(configRoot, installed, preExisting); err != nil {
				fmt.Fprintf(os.Stderr, "semantica: warning: failed to update info/exclude for providers: %v\n", err)
			}

			result, localErr := reEnableLocal(ctx, repo, repoRoot, semDir, dbPath, installed)
			if localErr != nil {
				return nil, localErr
			}

			if err := registerInBroker(ctx, repoRoot); err != nil {
				return nil, fmt.Errorf("broker registration: %w", err)
			}

			if err := activateLocal(semDir); err != nil {
				return nil, errors.Join(
					fmt.Errorf("activate: %w", err),
					deactivateInBroker(ctx, repoRoot),
				)
			}

			return result, nil
		}
	}

	// Keep the repo invisible to routing until local state and hook config exist.
	result, localErr := s.initLocalState(ctx, repo, repoRoot, semDir, objectsDir, dbPath)
	if localErr != nil {
		return nil, localErr
	}

	preExisting := SnapshotProviderConfigs(configRoot)
	installed, hookErr := installProviderHooks(ctx, s.registry, configRoot, opts.Providers)
	if hookErr != nil {
		return nil, fmt.Errorf("install provider hooks: %w", hookErr)
	}
	settings, err := util.ReadSettings(semDir)
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	settings.Providers = installed
	if err := util.WriteSettings(semDir, settings); err != nil {
		return nil, fmt.Errorf("write settings: %w", err)
	}
	result.Providers = installed

	if err := EnsureProviderExcludes(configRoot, installed, preExisting); err != nil {
		fmt.Fprintf(os.Stderr, "semantica: warning: failed to update info/exclude for providers: %v\n", err)
	}

	if err := registerInBroker(ctx, repoRoot); err != nil {
		return nil, fmt.Errorf("broker registration: %w", err)
	}

	// Flip Enabled=true only after broker registration succeeds.
	if err := activateLocal(semDir); err != nil {
		return nil, errors.Join(
			fmt.Errorf("activate: %w", err),
			deactivateInBroker(ctx, repoRoot),
		)
	}

	return result, nil
}

// reEnableLocal performs local state updates for a re-enable: reads existing
// settings, merges providers and writes settings. Enabled stays false until
// activateLocal runs.
func reEnableLocal(ctx context.Context, repo *git.Repo, repoRoot, semDir, dbPath string, installedProviders []string) (*EnableResult, error) {
	settings, err := util.ReadSettings(semDir)
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}

	settings.Providers = installedProviders

	if err := util.WriteSettings(semDir, settings); err != nil {
		return nil, fmt.Errorf("write settings.json: %w", err)
	}

	if err := ensureStoreIgnored(semDir); err != nil {
		fmt.Fprintf(os.Stderr, "semantica: warning: failed to write .semantica/.gitignore: %v\n", err)
	}

	return &EnableResult{
		RepoRoot:     repoRoot,
		SemanticaDir: semDir,
		DBPath:       dbPath,
		GitHooks:     GitHookStatus(ctx, repo.Root()),
		Providers:    installedProviders,
	}, nil
}

// backupTimestamp is a test seam for backup-name collisions.
var backupTimestamp = func() int64 { return time.Now().UnixNano() }

// backupWrite is a test seam for post-create failures.
var backupWrite = (*os.File).Write

// backupCorruptFile creates a synced, byte-exact backup without replacing an
// existing backup. It preserves the source mode and removes partial writes.
func backupCorruptFile(path string, data []byte) (string, error) {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	for attempt := 0; attempt < 5; attempt++ {
		backupPath := fmt.Sprintf("%s.corrupt.%d", path, backupTimestamp())
		f, err := os.OpenFile(backupPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return "", err
		}
		fail := func(err error) (string, error) {
			_ = f.Close()
			_ = os.Remove(backupPath)
			return "", err
		}
		// OpenFile applies the process umask; restore the source mode.
		if err := f.Chmod(mode); err != nil {
			return fail(err)
		}
		if _, err := backupWrite(f, data); err != nil {
			return fail(err)
		}
		if err := f.Sync(); err != nil {
			return fail(err)
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(backupPath)
			return "", err
		}
		return backupPath, nil
	}
	return "", fmt.Errorf("backup name collision persisted for %s", path)
}

// initLocalState sets up the .semantica directory, database, baseline
// checkpoint, gitignore, and hooks while the repo is still absent from routing.
func (s *EnableService) initLocalState(
	ctx context.Context,
	repo *git.Repo,
	repoRoot, semDir, objectsDir, dbPath string,
) (*EnableResult, error) {
	if err := os.MkdirAll(objectsDir, 0o755); err != nil {
		return nil, fmt.Errorf("create .semantica dirs: %w", err)
	}

	// Preserve valid settings. Back up malformed JSON; abort on read errors.
	settings := util.Settings{
		Automations: &util.Automations{
			Playbook: util.PlaybookAutomation{Enabled: true},
		},
	}
	settingsPath := util.SettingsPath(semDir)
	raw, readErr := os.ReadFile(settingsPath)
	switch {
	case readErr == nil:
		var prev util.Settings
		if err := json.Unmarshal(raw, &prev); err != nil {
			backupPath, bErr := backupCorruptFile(settingsPath, raw)
			if bErr != nil {
				return nil, fmt.Errorf("back up corrupt settings.json: %w", bErr)
			}
			fmt.Fprintf(os.Stderr, "semantica: warning: settings.json is malformed (%v); original saved to %s; reinitializing with defaults\n", err, backupPath)
		} else {
			settings = prev
			fmt.Fprintln(os.Stderr, "semantica: preserved existing settings across reinitialization")
		}
	case errors.Is(readErr, os.ErrNotExist):
		// Use defaults for a new repository.
	default:
		return nil, fmt.Errorf("read settings.json: %w", readErr)
	}
	// Hooks are installed before activation, so keep the repo disabled here.
	settings.Enabled = false
	if settings.Version == 0 {
		settings.Version = 1
	}
	if err := util.WriteSettings(semDir, settings); err != nil {
		return nil, fmt.Errorf("write settings.json: %w", err)
	}

	handle, err := sqlstore.Open(ctx, dbPath, sqlstore.DefaultOpenOptions())
	if err != nil {
		return nil, err
	}
	defer func() { _ = sqlstore.Close(handle) }()

	repoID, err := sqlstore.EnsureRepository(ctx, handle.Queries, repoRoot)
	if err != nil {
		return nil, err
	}

	now := time.Now().UnixMilli()
	repoRow, err := handle.Queries.GetRepositoryByRootPath(ctx, repoRoot)
	if err != nil {
		return nil, fmt.Errorf("get repo row: %w", err)
	}
	if repoRow.EnabledAt == 0 {
		if err := handle.Queries.UpdateRepositoryEnabledAt(ctx, sqldb.UpdateRepositoryEnabledAtParams{
			EnabledAt:    now,
			RepositoryID: repoID,
		}); err != nil {
			return nil, fmt.Errorf("set enabled_at: %w", err)
		}
	}

	var checkpointID string
	paths, listErr := repo.ListFilesFromGit(ctx)
	if listErr != nil {
		fmt.Fprintf(os.Stderr, "semantica: warning: list files for baseline: %v\n", listErr)
	} else {
		blobStore, blobErr := blobs.NewStore(objectsDir)
		if blobErr != nil {
			fmt.Fprintf(os.Stderr, "semantica: warning: init blob store for baseline: %v\n", blobErr)
		} else {
			mr, manErr := blobs.BuildManifest(ctx, blobStore, repoRoot, paths, repo.ReadFile, nil)
			if manErr != nil {
				fmt.Fprintf(os.Stderr, "semantica: warning: build baseline manifest: %v\n", manErr)
			} else {
				checkpointID = uuid.NewString()
				if err := handle.Queries.InsertCheckpoint(ctx, sqldb.InsertCheckpointParams{
					CheckpointID: checkpointID,
					RepositoryID: repoID,
					CreatedAt:    now,
					Kind:         string(CheckpointBaseline),
					Trigger:      sqlstore.NullStr("enable"),
					Message:      sqlstore.NullStr("Baseline snapshot at enable time"),
					ManifestHash: sqlstore.NullStr(mr.ManifestHash),
					SizeBytes:    sql.NullInt64{Int64: mr.TotalBytes, Valid: true},
					Status:       "complete",
					CompletedAt:  sql.NullInt64{Int64: now, Valid: true},
				}); err != nil {
					fmt.Fprintf(os.Stderr, "semantica: warning: insert baseline checkpoint: %v\n", err)
					checkpointID = ""
				}
			}
		}
	}

	if err := ensureStoreIgnored(semDir); err != nil {
		fmt.Fprintf(os.Stderr, "semantica: warning: failed to write .semantica/.gitignore: %v\n", err)
	}

	return &EnableResult{
		RepoRoot:     repoRoot,
		SemanticaDir: semDir,
		DBPath:       dbPath,
		RepositoryID: repoID,
		CheckpointID: checkpointID,
		GitHooks:     GitHookStatus(ctx, repo.Root()),
	}, nil
}

// ensureStoreIgnored hides the store from git without touching tracked files.
func ensureStoreIgnored(semDir string) error {
	path := filepath.Join(semDir, ".gitignore")
	if data, err := os.ReadFile(path); err == nil && string(data) == "*\n" {
		return nil
	}
	return os.WriteFile(path, []byte("*\n"), 0o644)
}

// GitHookStatus describes how git hooks reach the repository at repoPath.
func GitHookStatus(ctx context.Context, repoPath string) string {
	msg, _ := CheckGitHooks(ctx, repoPath)
	return msg
}

// CheckGitHooks describes how git hooks reach the repository at repoPath and
// reports whether commits there will run them.
func CheckGitHooks(ctx context.Context, repoPath string) (string, bool) {
	supported, version, err := git.SupportsConfigHooks(ctx)
	if err != nil {
		return "unknown (" + err.Error() + ")", false
	}
	if supported {
		if git.GlobalHooksInstalled(ctx) {
			return "global git config", true
		}
		return "not set up: run `semantica install`", false
	}
	switch git.HookMode(repoPath) {
	case git.HookModeFallback:
		return "installed in this repository (" + version + " is older than 2.54)", true
	case git.HookModeOff:
		return "removed by `semantica uninstall`: run `semantica install`", false
	default:
		return "added to this repository on first capture (" + version + " is older than 2.54)", true
	}
}

// AgentConfigRoot returns where per-repo agent config files go: the store
// root, or the current worktree when the store root is a bare repository.
func AgentConfigRoot(repo *git.Repo) string {
	if _, err := os.Stat(filepath.Join(repo.StoreRoot(), ".git")); err == nil {
		return repo.StoreRoot()
	}
	return repo.Root()
}

// ProviderGitignorePaths maps providers with per-repository hooks to the
// config files that are excluded from git when created by Semantica.
var ProviderGitignorePaths = map[string]string{
	"cursor": ".cursor/hooks.json",
}

// SnapshotProviderConfigs returns provider config files that already exist.
func SnapshotProviderConfigs(repoRoot string) map[string]bool {
	existing := make(map[string]bool)
	for _, rel := range ProviderGitignorePaths {
		if _, err := os.Stat(filepath.Join(repoRoot, rel)); err == nil {
			existing[rel] = true
		}
	}
	return existing
}

// EnsureProviderExcludes lists provider config files Semantica created (not
// pre-existing) in the repository's shared info/exclude, which every
// worktree reads, so no tracked file changes.
func EnsureProviderExcludes(repoRoot string, installedProviders []string, preExisting map[string]bool) error {
	var entries []string
	for _, name := range installedProviders {
		if rel, ok := ProviderGitignorePaths[name]; ok && !preExisting[rel] {
			entries = append(entries, rel)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	common := git.CommonDir(repoRoot)
	if common == "" {
		return fmt.Errorf("no git folder found for %s", repoRoot)
	}
	return util.EnsureIgnoreEntries(filepath.Join(common, "info", "exclude"), entries)
}

// activateLocal flips settings.json to Enabled=true. Called only after broker
// registration succeeds so hooks become live only when the repo is already
// visible in ListActiveRepos.
func activateLocal(semDir string) error {
	settings, err := util.ReadSettings(semDir)
	if err != nil {
		return fmt.Errorf("read settings: %w", err)
	}
	settings.Enabled = true
	return util.WriteSettings(semDir, settings)
}

// registerInBroker registers the repo in the global broker registry.
func registerInBroker(ctx context.Context, repoRoot string) error {
	registryPath, err := broker.DefaultRegistryPath()
	if err != nil {
		return fmt.Errorf("broker registry path: %w", err)
	}

	bh, err := broker.Open(ctx, registryPath)
	if err != nil {
		return fmt.Errorf("open broker: %w", err)
	}
	defer func() { _ = broker.Close(bh) }()

	canonical := broker.CanonicalRepoPath(repoRoot)
	if err := broker.Register(ctx, bh, repoRoot, canonical); err != nil {
		return fmt.Errorf("broker register: %w", err)
	}

	return nil
}

// validateProviderNames rejects the whole list if any name does
// not match a registered provider. Installing the valid subset
// would still leave the user's typo silently uncaptured. Pure
// check; safe to call before any state mutation so a fresh
// enable that hits a typo does not leave partial install state.
func validateProviderNames(registry *hooks.Registry, selectedNames []string) error {
	if len(selectedNames) == 0 {
		return nil
	}
	repoLevel := repoHookProviders(registry)
	byName := make(map[string]struct{}, len(repoLevel))
	for _, p := range repoLevel {
		byName[p.Name()] = struct{}{}
	}
	var unknown, userLevel []string
	for _, n := range selectedNames {
		if _, ok := byName[n]; ok {
			continue
		}
		if p := registry.Get(n); p != nil {
			userLevel = append(userLevel, n)
			continue
		}
		unknown = append(unknown, n)
	}
	if len(unknown) == 0 {
		if len(userLevel) > 0 {
			return fmt.Errorf("%s hooks are set up once per machine by `semantica install`, not per repository",
				strings.Join(userLevel, ", "))
		}
		return nil
	}
	valid := make([]string, 0, len(repoLevel))
	for _, p := range repoLevel {
		valid = append(valid, p.Name())
	}
	sort.Strings(valid)
	return fmt.Errorf("unknown provider(s): %s; valid providers: %s",
		strings.Join(unknown, ", "), strings.Join(valid, ", "))
}

// repoHookProviders returns the providers whose hooks live in each repository.
func repoHookProviders(registry *hooks.Registry) []hooks.HookProvider {
	var out []hooks.HookProvider
	for _, p := range registry.List() {
		if _, ok := p.(hooks.RepoHookInstaller); ok {
			out = append(out, p)
		}
	}
	return out
}

// installProviderHooks installs capture hooks into the repo-local config of
// each selected provider with per-repository hooks and returns the providers
// that succeeded. Callers
// should run validateProviderNames first if --providers is user-supplied;
// this function calls it again defensively so direct uses cannot drift.
func installProviderHooks(ctx context.Context, registry *hooks.Registry, repoRoot string, selectedNames []string) ([]string, error) {
	if selectedNames != nil && len(selectedNames) == 0 {
		return nil, nil
	}
	if err := validateProviderNames(registry, selectedNames); err != nil {
		return nil, err
	}

	// Use the shared bare command so provider hooks survive install-path changes.
	binPath := hooks.ManagedCommand

	registered := repoHookProviders(registry)

	var toInstall []hooks.HookProvider
	if len(selectedNames) > 0 {
		byName := make(map[string]hooks.HookProvider, len(registered))
		for _, p := range registered {
			byName[p.Name()] = p
		}
		for _, n := range selectedNames {
			toInstall = append(toInstall, byName[n])
		}
	} else {
		toInstall = registered
	}

	var installed []string
	var lastErr error
	for _, p := range toInstall {
		if _, err := p.(hooks.RepoHookInstaller).InstallHooks(ctx, repoRoot, binPath); err != nil {
			fmt.Fprintf(os.Stderr, "semantica: warning: install %s hooks: %v\n", p.Name(), err)
			lastErr = err
			continue
		}
		installed = append(installed, p.Name())
	}

	if len(installed) == 0 && len(toInstall) > 0 {
		return nil, fmt.Errorf("no provider hooks could be installed (last error: %w)", lastErr)
	}
	return installed, nil
}
