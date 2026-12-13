package util

import "path/filepath"

const CommitAttributionSummaryFile = ".commit-attribution-summary"

func CommitAttributionSummaryPath(semDir string) string {
	return filepath.Join(semDir, CommitAttributionSummaryFile)
}
