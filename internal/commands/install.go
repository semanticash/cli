package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/semanticash/cli/internal/providers"
	"github.com/semanticash/cli/internal/service"
	"github.com/spf13/cobra"
)

// installOutput is the JSON shape of `semantica install`.
type installOutput struct {
	Git    *service.InstallResult      `json:"git,omitempty"`
	Agents *service.AgentInstallResult `json:"agents"`
}

// uninstallOutput is the JSON shape of `semantica uninstall`.
type uninstallOutput struct {
	Git    *service.UninstallResult    `json:"git,omitempty"`
	Agents *service.AgentInstallResult `json:"agents"`
}

// errAgentHooks reports that one or more agents could not be set up; the
// details are printed per agent.
var errAgentHooks = errors.New("some agent hooks could not be updated")

func NewInstallCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Sets up Semantica's git and agent hooks once for this machine",
		Long: "Adds Semantica's prepare-commit-msg and post-commit hooks to the global git config " +
			"(Git 2.54 or later; with older Git, capture adds them to each enabled repository), " +
			"and adds capture hooks to the user-level config of each supported agent found: " +
			"Claude Code, Codex and GitHub Copilot CLI. A changed config file is backed up first. " +
			"The hooks do nothing outside repositories where `semantica enable` ran.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			gitRes, gitErr := service.InstallGitHooks(ctx)
			agents := service.InstallAgentHooks(ctx, providers.NewHookRegistry())
			out := cmd.OutOrStdout()
			if asJSON {
				if err := writeJSON(out, installOutput{Git: gitRes, Agents: agents}); err != nil {
					return err
				}
				return joinInstallErrors(gitErr, agents)
			}
			switch {
			case gitErr != nil:
				_, _ = fmt.Fprintf(out, "Git hooks: %v\n", gitErr)
			case !gitRes.GlobalHooks:
				_, _ = fmt.Fprintf(out, "%s is older than 2.54, so git hooks cannot be set up globally.\n"+
					"Semantica adds them to each enabled repository on its first capture.\n", gitRes.GitVersion)
			default:
				_, _ = fmt.Fprintln(out, "Git hooks added to the global git config.")
				printRepoList(out, "Removed repository git hooks the global ones replace:", gitRes.FallbacksRemoved)
			}
			printAgentResults(out, agents, "installed")
			printRepoList(out, "Removed repository agent hooks the user-level ones replace:", agents.RepoHooksRemoved)
			return joinInstallErrors(gitErr, agents)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}

func NewUninstallCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Removes the git and agent hooks `semantica install` and capture added",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			gitRes, gitErr := service.UninstallGitHooks(ctx)
			agents := service.UninstallAgentHooks(ctx, providers.NewHookRegistry())
			out := cmd.OutOrStdout()
			if asJSON {
				if err := writeJSON(out, uninstallOutput{Git: gitRes, Agents: agents}); err != nil {
					return err
				}
				return joinInstallErrors(gitErr, agents)
			}
			switch {
			case gitErr != nil:
				_, _ = fmt.Fprintf(out, "Git hooks: %v\n", gitErr)
			case gitRes.GlobalHooksRemoved:
				_, _ = fmt.Fprintln(out, "Git hooks removed from the global git config.")
			default:
				_, _ = fmt.Fprintln(out, "No Semantica git hooks in the global git config.")
			}
			if gitRes != nil {
				printRepoList(out, "Removed repository git hooks:", gitRes.FallbacksRemoved)
			}
			printAgentResults(out, agents, "removed")
			return joinInstallErrors(gitErr, agents)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}

func joinInstallErrors(gitErr error, agents *service.AgentInstallResult) error {
	var agentErr error
	if agents.Failed() {
		agentErr = errAgentHooks
	}
	return errors.Join(gitErr, agentErr)
}

// printAgentResults lists each agent's config file and what happened to it.
func printAgentResults(out io.Writer, res *service.AgentInstallResult, verb string) {
	if len(res.Agents) > 0 {
		_, _ = fmt.Fprintln(out, "Agent hooks:")
	}
	for _, a := range res.Agents {
		line := fmt.Sprintf("  %-16s %s", a.DisplayName, displayPath(a.Change.Path))
		switch {
		case a.Error != "":
			line += ": " + a.Error
		case a.Change.Deleted:
			line += " (" + verb + ", file deleted)"
		case a.Change.Changed:
			line += " (" + verb + ")"
		default:
			line += " (unchanged)"
		}
		if a.Error == "" && a.Status.Detail != "" {
			line += "; " + a.Status.Detail
		}
		_, _ = fmt.Fprintln(out, line)
		if a.Change.Backup != "" {
			_, _ = fmt.Fprintf(out, "  %-16s backup: %s\n", "", displayPath(a.Change.Backup))
		}
	}
	if len(res.NotFound) > 0 {
		_, _ = fmt.Fprintf(out, "Not found on this machine: %s\n", strings.Join(res.NotFound, ", "))
	}
}

// displayPath shortens a path under the home directory to ~.
func displayPath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || p == "" {
		return p
	}
	if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.Join("~", rel)
	}
	return p
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printRepoList(out io.Writer, title string, repos []string) {
	if len(repos) == 0 {
		return
	}
	_, _ = fmt.Fprintln(out, title)
	for _, r := range repos {
		_, _ = fmt.Fprintln(out, "  "+r)
	}
}
