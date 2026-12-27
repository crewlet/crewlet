package seataccess

import (
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/integration"
)

// handedInKeys are the `mcp_env` keys a tool server of each kind reads the
// agent's own token from, and the servers they are read under, in the order a
// seat's is looked for.
var handedInKeys = map[integration.Kind]struct{ servers, keys []string }{
	integration.KindGitLab: {[]string{"gitlab"},
		[]string{"GITLAB_TOKEN", "GITLAB_PERSONAL_ACCESS_TOKEN", "Private-Token", "Authorization"}},
	integration.KindAtlassian: {[]string{"atlassian", "jira", "confluence"},
		[]string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN", "ATLASSIAN_API_TOKEN", "JIRA_PERSONAL_TOKEN",
			"CONFLUENCE_PERSONAL_TOKEN", "JIRA_TOKEN", "CONFLUENCE_TOKEN", "Authorization"}},
}

// HandedInName is the variable a seat names for its credential at kind where that
// credential comes from outside Crewlet, which the Agents tab shows: its own
// block's for Slack and GitHub, its tool server's otherwise. Empty where the
// seat names none, or holds a literal, which names no variable to show.
func HandedInName(role *config.Role, kind integration.Kind) string {
	var written []string
	switch kind {
	case integration.KindSlack:
		if b := role.Integrations.Slack; b != nil {
			written = []string{b.BotToken}
		}
	case integration.KindGitHub:
		if b := role.Integrations.GitHub; b != nil {
			written = []string{b.PrivateKey}
		}
	}
	read := handedInKeys[kind]
	for _, server := range read.servers {
		for _, key := range read.keys {
			written = append(written, strings.TrimPrefix(strings.TrimSpace(role.MCPEnv[server][key]), "Bearer "))
		}
	}
	for _, value := range written {
		if name, whole := envref.Whole(strings.TrimSpace(value)); whole {
			return name
		}
	}
	return ""
}
