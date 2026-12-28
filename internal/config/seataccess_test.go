package config_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// AN INTEGRATION IS CONNECTED BY ITS OWN BLOCK, and Atlassian by either
// product, never by the organization's key alone: the access pass acts on no
// agent of one that is not. Mutation: answer connected for the organization's
// block, or for every kind, and a case here fails.
func TestOnlyAConnectedIntegrationHasSeatAccess(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   config.Integrations
		kind string
		want bool
	}{
		"connected":              {config.Integrations{GoogleCloud: &config.GoogleCloud{}}, "google_cloud", true},
		"not connected":          {config.Integrations{GoogleCloud: &config.GoogleCloud{}}, "atlassian", false},
		"atlassian through jira": {config.Integrations{Jira: &config.Jira{}}, "atlassian", true},
		"atlassian with only the organization": {
			config.Integrations{Atlassian: &config.Atlassian{}}, "atlassian", false},
	} {
		c := config.Company{Integrations: tc.in}
		if got := c.SeatAccessConnected(tc.kind); got != tc.want {
			t.Errorf("%s: connected = %v, want %v", name, got, tc.want)
		}
	}
}
