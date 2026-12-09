package engine

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A PLAN'S CHECKS READ WHAT A WATCH'S DO, AS THE PERSON: the same values and
// hosts, and none of a seat's own apps. Mutation: build a plan's reads
// anywhere else, or hand it a seat's authority, and this fails.
func TestAPlansChecksReadWhatAWatchsDoAsThePerson(t *testing.T) {
	t.Parallel()
	c := config.Company{
		PublicHosts: []string{"docs.acme-site.example"},
		Integrations: config.Integrations{
			GitHub:     &config.GitHub{Provisioning: &config.GitHubProvisioning{Org: "acme", Repos: []string{"acme/web"}}},
			GooglePlay: &config.GooglePlay{Apps: []string{"com.acme.mobile"}},
			Cloudflare: &config.Cloudflare{Provisioning: &config.CloudflareProvisioning{
				Zones: []string{"acme.example"}}},
		},
		Roles: []config.Role{{Name: "SRE", Handle: "sre", Integrations: config.RoleIntegrations{
			GooglePlay: &config.RoleGooglePlay{Apps: []string{"com.acme.wear"}}}}},
	}
	e := &Engine{}
	e.epoch.current.Store(&Company{Config: &c})
	person, _, err := AssistantCheckReads(e)(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	seat, err := e.watchRunReads()(t.Context(), "sre")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]string{
		"github":      {"repo": {"acme/web"}},
		"google_play": {"app": {"com.acme.mobile"}},
		"cloudflare":  {"zone": {"acme.example"}},
	}
	if !reflect.DeepEqual(person.Values, want) {
		t.Errorf("a plan binds %v, want the company's values and no seat's own apps %v", person.Values, want)
	}
	if got := seat.Bounds.Values["google_play"]["app"]; !reflect.DeepEqual(got, []string{"com.acme.mobile",
		"com.acme.wear"}) {
		t.Errorf("a watch of sre binds the apps %v, want the company's and sre's own", got)
	}
	if !reflect.DeepEqual(person.Hosts, seat.Bounds.Hosts) || !person.Hosts.Holds("www.acme.example") ||
		!person.Hosts.Holds("docs.acme-site.example") {
		t.Errorf("a plan's hosts %+v, a watch's %+v: want the same company hosts", person.Hosts, seat.Bounds.Hosts)
	}
}
