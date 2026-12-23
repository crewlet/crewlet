package errorcount

import "strings"

// outside is every name at error whose cause is outside the engine and that somebody is
// told of already: by the integration's own findings and its page, or by an alarm of the
// tool servers. TestEveryNameLeftOutIsLogged holds each to a line the engine writes, so
// one that is renamed comes back as a finding of its own.
var outside = map[string]bool{
	// A vendor's surface: what is missing or refused is the integration's finding.
	"confluence_reconcile_failed":     true,
	"confluence_unavailable":          true,
	"datadog_reconcile_failed":        true,
	"forge_no_cloud_site":             true,
	"github_reconcile_failed":         true,
	"github_unavailable":              true,
	"gitlab_reconcile_failed":         true,
	"gitlab_signing_secret_malformed": true,
	"gitlab_unavailable":              true,
	"jira_reconcile_failed":           true,
	"jira_unavailable":                true,
	"slack_reconcile_failed":          true,
	"slack_seat_unavailable":          true,
	"slack_unavailable":               true,
	"webhook_no_secret_configured":    true,
	"webhook_secret_too_weak":         true,
	// A tool server: its alarms (`mcp_server_failing` and the rest) say which and why.
	"http_error":                    true,
	"mcp_server_credential_missing": true,
	"mcp_server_failed":             true,
	"mcp_server_unconfigured":       true,
	"server_exited":                 true,
	"server_restart_failed":         true,
	"server_stderr_tail":            true,
	"server_stop_failed":            true,
}

// failedTurn is every name at error that ends a turn or its run. The Advisor finds the
// turns that failed by the kind each failed with, which says more than the line does.
var failedTurn = map[string]bool{
	"sandbox_collect_failed":               true,
	"sandbox_install_failed":               true,
	"sandbox_resume_abandoned":             true,
	"sandbox_resume_abandoned_before_turn": true,
	"sandbox_resume_given_up":              true,
	"sandbox_run_ended_at_deadline":        true,
	"sandbox_setup_failed":                 true,
	"turn_abandoned":                       true,
}

// defects is every name at error of a failure internal/issuereport recognises by itself,
// beside the panics ([told]).
var defects = map[string]bool{
	"code_hook_panic": true,
	"dead_lettered":   true,
}

// told reports whether a line's name is one somebody is told of another way.
func told(event string) bool {
	return outside[event] || failedTurn[event] || defects[event] || strings.HasSuffix(event, "_panicked")
}
