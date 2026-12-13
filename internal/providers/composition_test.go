package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestNewHookRegistry_PinsCanonicalProviderSet pins the production
// hook provider set. Commands, services, and health checks all use
// this registry, so dropping or adding a provider here changes
// capture coverage across the binary.
func TestNewHookRegistry_PinsCanonicalProviderSet(t *testing.T) {
	r := NewHookRegistry()

	got := make([]string, 0, 7)
	for _, p := range r.List() {
		got = append(got, p.Name())
	}

	want := []string{
		"claude-code",
		"codex",
		"cursor",
		"copilot",
		"gemini-cli",
		"kiro-cli",
		"kiro-ide",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NewHookRegistry().List() names = %v, want %v", got, want)
	}

	// Get must resolve every canonical name, even if List ordering
	// still happens to match.
	for _, name := range want {
		if r.Get(name) == nil {
			t.Errorf("NewHookRegistry().Get(%q) = nil; production wiring lost the provider", name)
		}
	}
}

// TestNewWriterRegistry_PinsFallbackOrder pins the writer fallback
// order. Only agents whose CLI can run with every tool disabled belong here.
func TestNewWriterRegistry_PinsFallbackOrder(t *testing.T) {
	r := NewWriterRegistry()

	got := make([]string, 0, 1)
	for _, w := range r.List() {
		got = append(got, w.Name())
	}

	want := []string{"claude_code"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NewWriterRegistry().List() names = %v, want %v", got, want)
	}
}

// Agents without a way to disable every tool stay out of the chain until
// their CLI offers one.
func TestNewWriterRegistry_ExcludesAgentsWithTools(t *testing.T) {
	excluded := map[string]bool{"codex": true, "cursor": true, "gemini_cli": true, "copilot": true, "kiro_cli": true}
	for _, w := range NewWriterRegistry().List() {
		if excluded[w.Name()] {
			t.Errorf("%s cannot disable every tool and must not be in the chain", w.Name())
		}
	}
}

// requiredNoToolFlags lists, for each writer in the chain, the argv checks
// that prove all its tools are off. Adding a writer to the chain requires an
// entry here.
var requiredNoToolFlags = map[string]func(argv []string) error{
	"claude_code": func(argv []string) error {
		for _, want := range [][2]string{{"--tools", ""}, {"--setting-sources", ""}} {
			if v, ok := flagValue(argv, want[0]); !ok || v != want[1] {
				return fmt.Errorf("%s must be followed by %q", want[0], want[1])
			}
		}
		if _, ok := flagValue(argv, "--strict-mcp-config"); !ok {
			return fmt.Errorf("--strict-mcp-config missing")
		}
		return nil
	},
}

func TestNewWriterRegistry_EveryWriterDisablesAllTools(t *testing.T) {
	for _, w := range NewWriterRegistry().List() {
		t.Run(w.Name(), func(t *testing.T) {
			check, ok := requiredNoToolFlags[w.Name()]
			if !ok {
				t.Fatalf("%s has no no-tools check; add one before adding it to the chain", w.Name())
			}

			argvLog := filepath.Join(t.TempDir(), "argv.json")
			t.Setenv("GO_TEST_HELPER_FAKE_AGENT", "1")
			t.Setenv("FAKE_AGENT_ARGV_LOG", argvLog)
			// The fake ignores the call's outcome; only argv matters here.
			_, _ = w.Generate(context.Background(), os.Args[0], "prompt")

			data, err := os.ReadFile(argvLog)
			if err != nil {
				t.Fatalf("fake agent was not run: %v", err)
			}
			var argv []string
			if err := json.Unmarshal(data, &argv); err != nil {
				t.Fatal(err)
			}
			if err := check(argv); err != nil {
				t.Errorf("%v; argv = %q", err, argv)
			}
		})
	}
}

func flagValue(argv []string, flag string) (string, bool) {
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

// TestMain lets the test binary act as a fake agent CLI that records argv.
func TestMain(m *testing.M) {
	if os.Getenv("GO_TEST_HELPER_FAKE_AGENT") == "1" {
		if logPath := os.Getenv("FAKE_AGENT_ARGV_LOG"); logPath != "" {
			data, _ := json.Marshal(os.Args[1:])
			_ = os.WriteFile(logPath, data, 0o644)
		}
		_, _ = os.Stdout.WriteString(`{"result":"ok"}`)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
