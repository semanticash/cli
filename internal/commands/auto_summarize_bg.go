package commands

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/semanticash/cli/internal/broker"
	"github.com/semanticash/cli/internal/git"
	"github.com/semanticash/cli/internal/llm"
	"github.com/semanticash/cli/internal/providers"
	"github.com/semanticash/cli/internal/service"
	sqlstore "github.com/semanticash/cli/internal/store/sqlite"
	"github.com/semanticash/cli/internal/util"
	"github.com/spf13/cobra"
)

// newWriterRegistry builds the LLM writer chain. Tests replace it.
var newWriterRegistry = providers.NewWriterRegistry

// llmUnavailableMarker is a file in the global Semantica folder that records
// a missing LLM CLI, so the background playbook reports it once per machine.
const llmUnavailableMarker = "llm-unavailable"

// noteLLMAvailability reports whether an LLM CLI is installed. When none is,
// it writes one line to w the first time on this machine; the marker is
// cleared once a CLI is found again.
func noteLLMAvailability(writers *llm.WriterRegistry, w io.Writer) bool {
	base, baseErr := broker.GlobalBase()
	marker := filepath.Join(base, llmUnavailableMarker)

	installErr := writers.CheckInstalled()
	if installErr == nil {
		if baseErr == nil {
			_ = os.Remove(marker)
		}
		return true
	}
	if baseErr != nil || os.MkdirAll(base, 0o755) != nil {
		return false
	}
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	_ = f.Close()
	_, _ = fmt.Fprintf(w, "auto-playbook: skipped, %v\n", installErr)
	return false
}

// NewAutoPlaybookCmd creates the hidden _auto-playbook command.
func NewAutoPlaybookCmd() *cobra.Command {
	var (
		commitHash   string
		checkpointID string
		repoRoot     string
	)

	cmd := &cobra.Command{
		Use:    "_auto-playbook",
		Hidden: true,
		// Keep background failures to one error line.
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			// Without an LLM CLI there is nothing to do; this runs after
			// every commit, so it must not fail or repeat the message.
			writers := newWriterRegistry()
			if !noteLLMAvailability(writers, cmd.ErrOrStderr()) {
				return nil
			}

			if hasSummary(repoRoot, checkpointID) {
				fmt.Fprintf(os.Stderr, "auto-playbook: summary already exists for %s, skipping\n", checkpointID)
				return nil
			}

			svc := service.NewExplainService()
			res, err := svc.Explain(ctx, service.ExplainInput{
				RepoPath: repoRoot,
				Ref:      commitHash,
			})
			if err != nil {
				return fmt.Errorf("auto-playbook: explain: %w", err)
			}

			repo, err := git.OpenRepo(repoRoot)
			if err != nil {
				return fmt.Errorf("auto-playbook: open repo: %w", err)
			}
			diffBytes, err := repo.DiffForCommit(ctx, res.CommitHash)
			if err != nil {
				return fmt.Errorf("auto-playbook: diff: %w", err)
			}

			ectx := buildExplainContext(res)
			entries := buildTranscriptEntries(res)
			prompt := llm.BuildUserPrompt(
				res.CommitHash, res.CommitSubject,
				ectx, entries, string(diffBytes),
			)

			gen, err := writers.Generate(ctx, prompt)
			if err != nil {
				return fmt.Errorf("auto-playbook: llm: %w", err)
			}

			if err := svc.SaveSummary(ctx, service.SaveSummaryInput{
				RepoPath:     repoRoot,
				CheckpointID: res.CheckpointID,
				Summary: &service.NarrativeResultJSON{
					Title:     gen.Narrative.Title,
					Intent:    gen.Narrative.Intent,
					Outcome:   gen.Narrative.Outcome,
					Learnings: gen.Narrative.Learnings,
					Friction:  gen.Narrative.Friction,
					OpenItems: gen.Narrative.OpenItems,
					Keywords:  gen.Narrative.Keywords,
				},
				Model: gen.Model,
			}); err != nil {
				return fmt.Errorf("auto-playbook: save: %w", err)
			}

			semDir := filepath.Join(repoRoot, ".semantica")
			util.AppendActivityLog(semDir, "Generated playbook for commit %s (checkpoint %s) by %s (%s)",
				util.ShortID(commitHash), checkpointID, gen.Provider, gen.Model)

			fmt.Fprintf(os.Stderr, "auto-playbook: summary saved for checkpoint %s\n", checkpointID)

			// Re-push after saving so downstream views see the summary.
			if util.IsConnected(semDir) {
				service.RePushAttribution(ctx, repoRoot, commitHash, checkpointID)
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&commitHash, "commit", "", "commit hash")
	cmd.Flags().StringVar(&checkpointID, "checkpoint", "", "checkpoint ID")
	cmd.Flags().StringVar(&repoRoot, "repo", "", "repository root path")
	if err := cmd.MarkFlagRequired("commit"); err != nil {
		panic(err)
	}
	if err := cmd.MarkFlagRequired("checkpoint"); err != nil {
		panic(err)
	}
	if err := cmd.MarkFlagRequired("repo"); err != nil {
		panic(err)
	}

	return cmd
}

// hasSummary returns true if a summary already exists for the given checkpoint.
func hasSummary(repoRoot, checkpointID string) bool {
	semDir := filepath.Join(repoRoot, ".semantica")
	dbPath := filepath.Join(semDir, "lineage.db")

	ctx := context.Background()
	h, err := sqlstore.Open(ctx, dbPath, sqlstore.DefaultOpenOptions())
	if err != nil {
		return false
	}
	defer func() { _ = sqlstore.Close(h) }()

	row, err := h.Queries.GetCheckpointSummary(ctx, checkpointID)
	if err != nil {
		return false
	}
	return row.SummaryJson != (sql.NullString{}) && row.SummaryJson.Valid
}
