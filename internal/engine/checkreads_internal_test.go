package engine

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A PLAN'S CHECKS READ WHAT A WATCH'S DO: the same values and hosts, so a check
// a plan bound runs as a watch. Mutation: build a plan's reads anywhere else, and
// this fails.
func TestAPlansChecksReadWhatAWatchsDo(t *testing.T) {
	t.Parallel()
	c := config.Company{
		PublicHosts: []string{"docs.acme-site.example"},
		Integrations: config.Integrations{
			GoogleCloud: &config.GoogleCloud{Provisioning: &config.GoogleCloudProvisioning{
				IdentityProject: "acme-crewlet-id"}},
		},
		Roles: []config.Role{{Name: "SRE", Handle: "sre", Integrations: config.RoleIntegrations{
			GoogleCloud: &config.RoleGoogleCloud{Projects: []string{"acme-prod"}}}}},
	}
	e := &Engine{}
	e.epoch.current.Store(&Company{Config: &c})
	plan, _, err := AssistantCheckReads(e)(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	watch, err := e.watchRunReads()(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]string{
		"google_cloud": {"project": {"acme-crewlet-id", "acme-prod"}},
	}
	if !reflect.DeepEqual(plan.Values, want) || !reflect.DeepEqual(watch.Bounds.Values, want) {
		t.Errorf("a plan binds %v and a watch %v, want the company's values %v", plan.Values, watch.Bounds.Values, want)
	}
	if !reflect.DeepEqual(plan.Hosts, watch.Bounds.Hosts) || !plan.Hosts.Holds("docs.acme-site.example") {
		t.Errorf("a plan's hosts %+v, a watch's %+v: want the same company hosts", plan.Hosts, watch.Bounds.Hosts)
	}
}
