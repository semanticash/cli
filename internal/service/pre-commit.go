package service

import (
	"context"
)

type PreCommitService struct{}

func NewPreCommitService() *PreCommitService { return &PreCommitService{} }

// HandlePreCommit does nothing. The commit handoff is written by
// prepare-commit-msg, which also runs with --no-verify. The subcommand stays
// so pre-commit hooks installed by earlier versions keep working.
func (s *PreCommitService) HandlePreCommit(_ context.Context, _ string) error {
	return nil
}
