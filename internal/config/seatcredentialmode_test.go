package config_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// WHO HOLDS A SEAT'S CREDENTIAL IS READ PER INTEGRATION, FROM THE AUTHORITY THE
// ENGINE ACTUALLY HOLDS.
//
// The engine provisions an integration only where the company gave it what the
// vendor's account API takes; everywhere else a seat's credential was handed in
// from outside Crewlet. Each kind is held to both answers, and the shapes an
// operator renders (the Slack block always, on a document only it writes) to
// external where it grants no creation. Mutation: call a block with no
// provisioning the engine's, or a Slack block without its app-configuration
// token, and a case here fails.
func TestSeatCredentialModeIsReadPerIntegration(t *testing.T) {
	t.Parallel()
	engine, external := config.SeatCredentialEngine, config.SeatCredentialExternal
	cloud, dc := config.AtlassianCloud, config.AtlassianDataCenter
	slackToken := &config.Slack{AppConfigToken: "${SLACK_APP_CONFIG_TOKEN}"}
	for name, tc := range map[string]struct {
		in   config.Integrations
		kind string
		want config.SeatCredentialMode
	}{
		// SWITCHED OFF, its pass does not run: the authority is held and
		// not used.
		"google cloud off": {in: config.Integrations{GoogleCloud: &config.GoogleCloud{
			Provisioning: &config.GoogleCloudProvisioning{}}}, kind: "google_cloud", want: external},
		"atlassian cloud": {in: config.Integrations{Atlassian: &config.Atlassian{
			Deployment: cloud}}, kind: "atlassian", want: engine},
		"atlassian data center": {in: config.Integrations{Atlassian: &config.Atlassian{
			Deployment: dc}}, kind: "atlassian", want: external},
		"jira without the organization": {in: config.Integrations{Jira: &config.Jira{}},
			kind: "atlassian", want: external},
		"slack with its app-configuration token": {in: config.Integrations{Slack: slackToken},
			kind: "slack", want: engine},
		"slack apps by hand": {in: config.Integrations{Slack: &config.Slack{}},
			kind: "slack", want: external},
		"slack not connected": {in: config.Integrations{}, kind: "slack", want: external},
		"a kind nobody provisions": {in: config.Integrations{Jira: &config.Jira{}},
			kind: "jira", want: external},
	} {
		c := &config.Company{Integrations: tc.in}
		if got := c.SeatCredentialMode(tc.kind); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	if got := (*config.Company)(nil).SeatCredentialMode("slack"); got != external {
		t.Errorf("no company: %s, want external", got)
	}
}
