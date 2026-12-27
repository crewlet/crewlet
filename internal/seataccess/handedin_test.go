package seataccess_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// THE AGENTS TAB NAMES THE VARIABLE AN AGENT'S CREDENTIAL IS HANDED IN UNDER,
// and never a value written in its place. Mutation: return what is written
// there, and the literal reaches the tab.
func TestACredentialHandedInIsNamedAndNeverShown(t *testing.T) {
	t.Parallel()
	server := func(name, key, value string) *config.Role {
		return &config.Role{MCPEnv: org.MCPEnv{name: {key: value}}}
	}
	slack := &config.Role{}
	slack.Integrations.Slack = &config.RoleSlack{BotToken: "${SLACK_BOT}"}
	github := &config.Role{}
	github.Integrations.GitHub = &config.RoleGitHub{PrivateKey: "${APP_KEY}"}
	for name, tc := range map[string]struct {
		role *config.Role
		kind integration.Kind
		want string
	}{
		"slack's block":         {slack, integration.KindSlack, "SLACK_BOT"},
		"github's block":        {github, integration.KindGitHub, "APP_KEY"},
		"gitlab's tool server":  {server("gitlab", "GITLAB_TOKEN", "${GL}"), integration.KindGitLab, "GL"},
		"a bearer header":       {server("gitlab", "Authorization", "Bearer ${GL}"), integration.KindGitLab, "GL"},
		"jira's own server":     {server("jira", "JIRA_API_TOKEN", "${JT}"), integration.KindAtlassian, "JT"},
		"another app's block":   {slack, integration.KindGitHub, ""},
		"a literal":             {server("gitlab", "GITLAB_TOKEN", "written-in-place"), integration.KindGitLab, ""},
		"an agent naming none":  {&config.Role{}, integration.KindGitLab, ""},
		"a key nothing here is": {server("gitlab", "GITLAB_URL", "${URL}"), integration.KindGitLab, ""},
	} {
		if got := seataccess.HandedInName(tc.role, tc.kind); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
