package commands

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/semanticash/cli/internal/service"
	"github.com/spf13/cobra"
)

func NewInstallCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Sets up Semantica's git hooks once for this machine",
		Long: "Adds Semantica's prepare-commit-msg and post-commit hooks to the global git config " +
			"(Git 2.54 or later). They do nothing outside repositories where `semantica enable` ran. " +
			"With older Git, capture adds the hooks to each enabled repository instead.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := service.InstallGitHooks(cmd.Context())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, res)
			}
			if !res.GlobalHooks {
				_, _ = fmt.Fprintf(out, "%s is older than 2.54, so git hooks cannot be set up globally.\n"+
					"Semantica adds them to each enabled repository on its first capture.\n", res.GitVersion)
				return nil
			}
			_, _ = fmt.Fprintln(out, "Git hooks added to the global git config.")
			printRepoList(out, "Removed repository git hooks the global ones replace:", res.FallbacksRemoved)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
}

func NewUninstallCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Removes the git hooks `semantica install` and capture added",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := service.UninstallGitHooks(cmd.Context())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeJSON(out, res)
			}
			if res.GlobalHooksRemoved {
				_, _ = fmt.Fprintln(out, "Git hooks removed from the global git config.")
			} else {
				_, _ = fmt.Fprintln(out, "No Semantica git hooks in the global git config.")
			}
			printRepoList(out, "Removed repository git hooks:", res.FallbacksRemoved)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output as JSON")
	return cmd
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
