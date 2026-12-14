package commands

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestSkipWhenDisabled(t *testing.T) {
	for _, tt := range []struct {
		value string
		runs  bool
	}{{"", true}, {"0", true}, {"1", false}, {"true", false}, {"YES", false}} {
		t.Setenv("SEMANTICA_DISABLED", tt.value)
		ran := false
		cmd := &cobra.Command{RunE: func(*cobra.Command, []string) error { ran = true; return nil }}
		skipWhenDisabled(cmd)
		if err := cmd.RunE(cmd, nil); err != nil || ran != tt.runs {
			t.Errorf("SEMANTICA_DISABLED=%q: ran=%v err=%v, want ran=%v", tt.value, ran, err, tt.runs)
		}
	}
}
