package commands

import (
	"github.com/spf13/cobra"

	"github.com/semanticash/cli/internal/providers"
	"github.com/semanticash/cli/internal/service"
	"github.com/semanticash/cli/internal/util"
)

func NewHookCmd(rootOpts *RootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "hook",
		Short:  "Internal hook entrypoints",
		Hidden: true,
	}

	cmd.AddCommand(NewHookPreCommitCmd(rootOpts))
	cmd.AddCommand(NewHookPrepareCommitMsgCmd(rootOpts))
	cmd.AddCommand(NewHookPostCommitCmd(rootOpts))
	cmd.AddCommand(NewHookCommitMsgCmd(rootOpts))
	for _, sub := range cmd.Commands() {
		skipWhenDisabled(sub)
	}

	return cmd
}

// skipWhenDisabled makes a hook entry point exit 0 without doing anything
// when SEMANTICA_DISABLED is set.
func skipWhenDisabled(cmd *cobra.Command) {
	run := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if util.HooksDisabled() {
			return nil
		}
		return run(c, args)
	}
}

func NewHookPrepareCommitMsgCmd(rootOpts *RootOptions) *cobra.Command {
	return &cobra.Command{
		Use:    "prepare-commit-msg <commit_msg_file> [source] [commit]",
		Short:  "Handle git prepare-commit-msg hook",
		Args:   cobra.RangeArgs(1, 3),
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			source, commit := "", ""
			if len(args) > 1 {
				source = args[1]
			}
			if len(args) > 2 {
				commit = args[2]
			}
			svc := service.NewPrepareCommitMsgService()
			return svc.Run(cmd.Context(), rootOpts.RepoPath, args[0], source, commit)
		},
	}
}

func NewHookPreCommitCmd(rootOpts *RootOptions) *cobra.Command {
	return &cobra.Command{
		Use:    "pre-commit",
		Short:  "Handle git pre-commit hook",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc := service.NewPreCommitService()
			return svc.HandlePreCommit(cmd.Context(), rootOpts.RepoPath)
		},
	}
}

func NewHookPostCommitCmd(rootOpts *RootOptions) *cobra.Command {
	return &cobra.Command{
		Use:    "post-commit",
		Short:  "Handle git post-commit hook",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc := service.NewPostCommitService()
			_, err := svc.HandlePostCommit(cmd.Context(), rootOpts.RepoPath)
			return err
		},
	}
}

func NewHookCommitMsgCmd(rootOpts *RootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "commit-msg <commit_msg_file>",
		Short:  "Internal: Git commit-msg hook handler",
		Args:   cobra.MinimumNArgs(1),
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc := service.NewCommitMsgHookService(rootOpts.RepoPath, providers.NewHookRegistry())
			return svc.Run(cmd.Context(), args[0])
		},
	}
	return cmd
}
