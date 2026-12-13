package llm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runFakeClaude is the re-exec entry point for a fake Claude Code CLI. It
// records argv as JSON, so empty arguments survive, and prints a canned
// --output-format json response.
func runFakeClaude() {
	if logPath := os.Getenv("FAKE_CLAUDE_ARGV_LOG"); logPath != "" {
		data, _ := json.Marshal(os.Args[1:])
		_ = os.WriteFile(logPath, data, 0o644)
	}
	_, _ = os.Stdout.WriteString(`{"result":"FAKE_CLAUDE_OK"}`)
	os.Exit(0)
}

// argValue reports whether flag appears in argv, and the argument after it.
func argValue(argv []string, flag string) (string, bool) {
	for i, a := range argv {
		if a == flag {
			if i+1 < len(argv) {
				return argv[i+1], true
			}
			return "", true
		}
	}
	return "", false
}

func TestClaude_Generate_DisablesToolsMCPAndSettings(t *testing.T) {
	argvLog := filepath.Join(t.TempDir(), "argv.json")
	t.Setenv("GO_TEST_HELPER_CLAUDE", "1")
	t.Setenv("FAKE_CLAUDE_ARGV_LOG", argvLog)

	out, err := Claude().Generate(context.Background(), os.Args[0], "test prompt")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if out != "FAKE_CLAUDE_OK" {
		t.Errorf("Generate = %q, want FAKE_CLAUDE_OK", out)
	}

	data, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	var argv []string
	if err := json.Unmarshal(data, &argv); err != nil {
		t.Fatal(err)
	}

	if v, ok := argValue(argv, "--tools"); !ok || v != "" {
		t.Errorf("--tools must be followed by an empty argument; argv = %q", argv)
	}
	if v, ok := argValue(argv, "--setting-sources"); !ok || v != "" {
		t.Errorf("--setting-sources must be followed by an empty argument; argv = %q", argv)
	}
	if _, ok := argValue(argv, "--strict-mcp-config"); !ok {
		t.Errorf("--strict-mcp-config missing; argv = %q", argv)
	}
	if _, ok := argValue(argv, "--mcp-config"); ok {
		t.Errorf("--mcp-config must not be passed; argv = %q", argv)
	}
	for _, a := range argv {
		if strings.Contains(a, "test prompt") {
			t.Errorf("prompt must go through stdin, not argv; argv = %q", argv)
		}
	}
}

func TestWriterRegistry_CheckInstalled(t *testing.T) {
	none := NewWriterRegistry(&unavailableWriter{name: "claude_code", t: t})
	err := none.CheckInstalled()
	if err == nil {
		t.Fatal("want an error with no installed writer")
	}
	if !strings.Contains(err.Error(), "Claude Code") {
		t.Errorf("error should name the CLI to install: %v", err)
	}

	one := NewWriterRegistry(&unavailableWriter{name: "codex", t: t}, &alwaysErrorWriter{name: "claude_code"})
	if err := one.CheckInstalled(); err != nil {
		t.Errorf("want nil with one installed writer, got %v", err)
	}
}
