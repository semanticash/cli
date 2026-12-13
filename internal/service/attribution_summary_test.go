package service

import (
	"os"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/util"
)

// The commit attribution summary is no longer written or shown after a commit;
// this keeps the retained code working.
func TestAttributionSummary_RoundTrip(t *testing.T) {
	semDir := t.TempDir()
	cr := &commitAttrResult{result: &AIPercentResult{
		AILines: 7, TotalLines: 10, ExactLines: 5, ModifiedLines: 2,
		Providers: []ProviderAttribution{{Provider: "claude_code"}},
	}}

	writeAttributionSummary(semDir, cr)
	data, err := os.ReadFile(util.CommitAttributionSummaryPath(semDir))
	if err != nil {
		t.Fatal(err)
	}
	s, ok := parseAttributionSummary(data)
	if !ok {
		t.Fatalf("summary %q did not parse", data)
	}
	if got := s.render(); !strings.Contains(got, "7/10 AI-touched lines (5 exact, 2 modified, claude_code)") {
		t.Errorf("render = %q", got)
	}

	printAttributionSummary(semDir)
	if _, err := os.Stat(util.CommitAttributionSummaryPath(semDir)); !os.IsNotExist(err) {
		t.Errorf("summary not removed after printing: %v", err)
	}

	// No attributed lines removes any stale summary.
	writeAttributionSummary(semDir, cr)
	writeAttributionSummary(semDir, nil)
	if _, err := os.Stat(util.CommitAttributionSummaryPath(semDir)); !os.IsNotExist(err) {
		t.Errorf("stale summary kept: %v", err)
	}
}
