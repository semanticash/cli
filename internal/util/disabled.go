package util

import (
	"os"
	"strings"
)

// DisabledEnv turns every Semantica hook into a no-op when set to 1, true or
// yes. Generation runs set it so agents started by Semantica are not recorded.
const DisabledEnv = "SEMANTICA_DISABLED"

// HooksDisabled reports whether DisabledEnv is set to a true value.
func HooksDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(DisabledEnv))) {
	case "1", "true", "yes":
		return true
	}
	return false
}
