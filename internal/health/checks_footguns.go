package health

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/semanticash/cli/internal/util"
)

// hookErrorWindow is the lookback used when summarising the
// hook-errors.log sidecar.
const hookErrorWindow = 24 * time.Hour

// hookErrorTailLines bounds how far back doctor reads the sidecar.
// 200 lines is plenty for any 24h window with a few real failures
// and keeps the worst-case parse work bounded.
const hookErrorTailLines = 200

// checkHookErrors reads the global hook-errors.log sidecar and
// reports recent failures grouped by `provider/hook`. The sidecar
// is populated by `logCaptureError` in
// internal/commands/capture.go; hooks remain non-blocking.
func checkHookErrors(_ context.Context) []Check {
	entries, err := util.ReadHookErrorTail(hookErrorTailLines)
	if err != nil {
		// ReadHookErrorTail returns (nil, nil) when the file is
		// absent. A non-nil error means the file exists but doctor
		// cannot inspect it, so report the diagnostic gap.
		path := "<unknown>"
		if p, perr := util.HookErrorLogPath(); perr == nil {
			path = p
		}
		return []Check{{
			Category:    "diagnostics",
			ID:          "hook_errors",
			Status:      StatusWarn,
			Message:     "hook-errors.log unreadable: " + err.Error(),
			Remediation: "check filesystem permissions on " + path,
		}}
	}
	if len(entries) == 0 {
		return []Check{{
			Category: "diagnostics",
			ID:       "hook_errors",
			Status:   StatusOK,
			Message:  "no hook errors recorded",
		}}
	}

	since := time.Now().UTC().Add(-hookErrorWindow)
	var recent []util.HookErrorEntry
	for _, e := range entries {
		ts, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			continue
		}
		if ts.Before(since) {
			continue
		}
		recent = append(recent, e)
	}
	if len(recent) == 0 {
		return []Check{{
			Category: "diagnostics",
			ID:       "hook_errors",
			Status:   StatusOK,
			Message:  "no hook errors in the last 24h",
		}}
	}

	groups := groupHookErrors(recent)
	var checks []Check

	checks = append(checks, Check{
		Category:    "diagnostics",
		ID:          "hook_errors",
		Status:      StatusWarn,
		Message:     fmt.Sprintf("%d hook error(s) in the last 24h across %d provider/hook pair(s)", len(recent), len(groups)),
		Remediation: hookErrorLogRemediation(),
	})

	const showTop = 3
	for i, g := range groups {
		if i >= showTop {
			break
		}
		checks = append(checks, Check{
			Category: "diagnostics",
			ID:       fmt.Sprintf("hook_errors:%d", i+1),
			Status:   StatusWarn,
			Message:  fmt.Sprintf("%s: %d", g.label, g.count),
		})
	}
	return checks
}

type hookErrorGroup struct {
	label string
	count int
}

func groupHookErrors(entries []util.HookErrorEntry) []hookErrorGroup {
	counts := map[string]int{}
	for _, e := range entries {
		label := hookErrorLabel(e)
		counts[label]++
	}
	groups := make([]hookErrorGroup, 0, len(counts))
	for k, v := range counts {
		groups = append(groups, hookErrorGroup{label: k, count: v})
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].count != groups[j].count {
			return groups[i].count > groups[j].count
		}
		return groups[i].label < groups[j].label
	})
	return groups
}

// hookErrorLabel renders a stable "provider/hook" label, falling
// back to the first short message segment when provider/hook are
// missing.
func hookErrorLabel(e util.HookErrorEntry) string {
	switch {
	case e.Provider != "" && e.Hook != "":
		return e.Provider + "/" + e.Hook
	case e.Provider != "":
		return e.Provider
	}
	msg := e.Message
	if i := strings.Index(msg, ":"); i > 0 {
		return strings.TrimSpace(msg[:i])
	}
	if len(msg) > 60 {
		msg = msg[:60] + "..."
	}
	return msg
}

func hookErrorLogRemediation() string {
	if path, err := util.HookErrorLogPath(); err == nil {
		return "inspect " + path + " for full error context"
	}
	return "inspect hook-errors.log under your Semantica config dir"
}
