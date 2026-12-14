package hooks

import (
	"github.com/semanticash/cli/internal/hooks/hookconfig"
)

// UserHookTimeout bounds each user-level hook, in seconds, for agents that
// accept a timeout.
const UserHookTimeout = 60

// UserHookStatusFor maps a hook file comparison to a status.
func UserHookStatusFor(path string, state hookconfig.State, err error) UserHookStatus {
	st := UserHookStatus{Path: path}
	switch {
	case err != nil:
		st.State, st.Detail = UserHooksError, err.Error()
	case state == hookconfig.Installed:
		st.State = UserHooksInstalled
	case state == hookconfig.Outdated:
		st.State = UserHooksOutdated
	default:
		st.State = UserHooksMissing
	}
	return st
}
