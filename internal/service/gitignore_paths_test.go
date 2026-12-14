package service

import (
	"testing"

	"github.com/semanticash/cli/internal/providers"
)

func TestProviderGitignorePathsMatchProductionProviderNames(t *testing.T) {
	expected := map[string]string{
		"cursor": ".cursor/hooks.json",
	}

	registry := providers.NewHookRegistry()

	for name, path := range expected {
		if registry.Get(name) == nil {
			t.Errorf("gitignore mapping references unknown provider %q", name)
		}
		if got := ProviderGitignorePaths[name]; got != path {
			t.Errorf("mapping[%q] = %q, want %q", name, got, path)
		}
	}

	for name := range ProviderGitignorePaths {
		if registry.Get(name) == nil {
			t.Errorf("mapping uses non-canonical provider name %q", name)
		}
	}
}
