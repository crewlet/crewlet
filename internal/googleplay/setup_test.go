package googleplay_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googleplay"
	"github.com/crewlet/crewlet/internal/setup"
)

// THE FORM ASKS FOR AN APP'S PLAY CONSOLE ADDRESS, optional, written as the
// console apps map, and present once the company holds one. Mutation: drop the
// field, require it, or write it anywhere but console_apps.
func TestTheFormTakesAnAppsPlayConsoleAddress(t *testing.T) {
	t.Parallel()
	find := func(c *config.Company) setup.Requirement {
		for _, r := range googleplay.Requirements(c) {
			if r.Field == "console_app" {
				return r
			}
		}
		t.Fatal("the Google Play form asks for no console app")
		return setup.Requirement{}
	}
	r := find(nil)
	if r.Required || r.Shape != setup.ShapePlayConsoleApp || r.ConfigPath != "integrations.google_play.console_apps" ||
		r.Present {
		t.Errorf("console_app = %+v, want optional, its shape, written to console_apps, not present", r)
	}
	held := &config.Company{Integrations: config.Integrations{GooglePlay: &config.GooglePlay{
		DeveloperAccounts: []string{"1111"}, ConsoleApps: map[string]string{"com.acme.mobile": "1111/2222"}}}}
	if !find(held).Present {
		t.Error("a company holding a console app shows none")
	}
}
