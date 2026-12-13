package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semanticash/cli/internal/llm"
	"github.com/semanticash/cli/internal/service"
	"github.com/spf13/cobra"
)

// stubWriter is an LLM writer whose CLI is installed or not.
type stubWriter struct{ installed bool }

func (stubWriter) Name() string  { return "claude_code" }
func (stubWriter) Model() string { return "stub" }
func (w stubWriter) Find() string {
	if w.installed {
		return "/usr/bin/true"
	}
	return ""
}
func (stubWriter) Generate(context.Context, string, string) (string, error) {
	return "", nil
}

// withLLMInstalled replaces the writer chain with one stub writer.
func withLLMInstalled(t *testing.T, installed bool) {
	t.Helper()
	prev := newWriterRegistry
	newWriterRegistry = func() *llm.WriterRegistry {
		return llm.NewWriterRegistry(stubWriter{installed: installed})
	}
	t.Cleanup(func() { newWriterRegistry = prev })
}

func runAutoPlaybook(t *testing.T, repo string) (string, error) {
	t.Helper()
	cmd := NewAutoPlaybookCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--checkpoint", "c1", "--commit", "deadbeef", "--repo", repo})
	err := cmd.Execute()
	return buf.String(), err
}

// Without an LLM CLI, the background playbook succeeds quietly and reports
// the missing CLI once per machine, not once per commit or repository.
func TestAutoPlaybook_NoLLMReportsOncePerMachine(t *testing.T) {
	home := filepath.Join(t.TempDir(), "sem-home")
	t.Setenv("SEMANTICA_HOME", home)
	withLLMInstalled(t, false)

	var all strings.Builder
	for _, repo := range []string{t.TempDir(), t.TempDir(), t.TempDir()} {
		out, err := runAutoPlaybook(t, repo)
		if err != nil {
			t.Fatalf("want no error without an LLM CLI, got %v", err)
		}
		all.WriteString(out)
	}

	lines := strings.Split(strings.TrimSpace(all.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "no AI CLI found") {
		t.Errorf("want exactly one line naming the missing CLI, got %q", all.String())
	}
	marker := filepath.Join(home, llmUnavailableMarker)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker not written: %v", err)
	}

	// A CLI found again clears the marker, so a later removal is reported.
	withLLMInstalled(t, true)
	if !noteLLMAvailability(newWriterRegistry(), &bytes.Buffer{}) {
		t.Fatal("want available")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("marker should be removed, stat err = %v", err)
	}
}

// explain --generate reports a missing CLI to the user before starting the
// background process, which would otherwise fail silently.
func TestStartPlaybookGeneration_NoLLMReturnsError(t *testing.T) {
	withLLMInstalled(t, false)
	cmd := &cobra.Command{}
	err := startPlaybookGeneration(cmd, t.TempDir(), &service.ExplainResult{CommitHash: "deadbeef"})
	if err == nil || !strings.Contains(err.Error(), "no AI CLI found. Install Claude Code") {
		t.Fatalf("want the not-installed error, got %v", err)
	}
}
