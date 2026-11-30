package reads_test

import (
	"context"
	"go/build"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/watch/reads"
)

// company is a company whose integrations name values but connect nothing,
// so no prober is built and no vendor is asked.
func company() *config.Company {
	return &config.Company{
		PublicHosts: []string{"docs.acme-site.example"},
		Integrations: config.Integrations{
			GitHub: &config.GitHub{Provisioning: &config.GitHubProvisioning{Org: "acme",
				Repos: []string{"acme/web", "${EXTRA_REPO}", "acme/${UNSET_NAME}"}}},
			GooglePlay: &config.GooglePlay{Apps: []string{"com.acme.mobile"}},
			Cloudflare: &config.Cloudflare{Provisioning: &config.CloudflareProvisioning{
				Zones: []string{"acme.example"}}},
			GoogleCloud: &config.GoogleCloud{Provisioning: &config.GoogleCloudProvisioning{
				IdentityProject: "acme-identity"}},
		},
		Roles: []config.Role{
			{Name: "PM", Handle: "pm", Integrations: config.RoleIntegrations{
				GooglePlay: &config.RoleGooglePlay{Apps: []string{"com.acme.other"}}}},
			{Name: "SRE", Handle: "sre", Integrations: config.RoleIntegrations{
				GooglePlay:  &config.RoleGooglePlay{Apps: []string{"com.acme.wear"}},
				GoogleCloud: &config.RoleGoogleCloud{Projects: []string{"acme-web", "acme-web"}}}},
		},
	}
}

// atlas is what the engine's atlas read of the company's targets.
func atlas(context.Context) (reads.AtlasValues, error) {
	return reads.AtlasValues{Repos: []string{"acme/docs"}, ExpoProjects: []string{"mobile"},
		Zones: []string{"acme-cdn.example"}, Monitors: []string{"4242"},
		Addresses: []string{"status.acme-hosted.example"}}, nil
}

// EVERY BOUND VALUE IS THE COMPANY'S: config's and the atlas's, a reference
// resolved and one that does not resolve dropped, the seat's own apps and
// never another seat's, and no seat an agent check could ask.
func TestEveryBoundValueIsTheCompanys(t *testing.T) {
	t.Parallel()
	env := config.NewResolver(config.MapSource{"EXTRA_REPO": "acme/api"})
	r, err := reads.For(t.Context(), company(), env, "sre", reads.Deps{Atlas: atlas})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]string{
		"github":       {"repo": {"acme/api", "acme/docs", "acme/web"}},
		"google_play":  {"app": {"com.acme.mobile", "com.acme.wear"}},
		"google_cloud": {"project": {"acme-identity", "acme-web"}},
		"expo":         {"project": {"mobile"}},
		"cloudflare":   {"zone": {"acme-cdn.example", "acme.example"}},
		"datadog":      {"monitor": {"4242"}},
	}
	if !reflect.DeepEqual(r.Bounds.Values, want) {
		t.Errorf("the bound values are %v, want %v", r.Bounds.Values, want)
	}
	if len(r.Probes) != 0 || len(r.Probers) != 0 || len(r.Bounds.Seats) != 0 {
		t.Errorf("a company that connects nothing offered probes %v, probers %v and seats %v",
			r.Probes, slices.Collect(maps.Keys(r.Probers)), r.Bounds.Seats)
	}
}

// A LOOKALIKE HOST IS NOT A COMPANY HOST: a zone holds its own names and no
// name that merely ends in its text or carries it as a prefix, and an
// address the atlas holds is that one host alone.
func TestALookalikeHostIsNotACompanyHost(t *testing.T) {
	t.Parallel()
	r, err := reads.ForRuns(t.Context(), company(), nil, "sre", reads.Deps{Atlas: atlas})
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"acme.example": true, "www.acme.example": true, "edge.acme-cdn.example": true,
		"status.acme-hosted.example": true, "docs.acme-site.example": true,
		"acme.example.evil.example": false, "evilacme.example": false, "x.status.acme-hosted.example": false,
		"status.acme-hosted.example.evil.example": false, "acme-site.example": false,
	} {
		if got := r.Bounds.Hosts.Holds(host); got != want {
			t.Errorf("Holds(%q) = %v, want %v", host, got, want)
		}
	}
}

// THE READS IMPORT NO STORE AND NO ENGINE PACKAGE: what only the engine
// holds is handed in, so the engine's state cannot be reached from here.
func TestTheReadsImportNoStoreOrEngine(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		for _, banned := range []string{"/internal/store", "/internal/engine", "/internal/coord",
			"/internal/statelog", "/internal/worklet"} {
			if strings.HasSuffix(imp, banned) || strings.Contains(imp, banned+"/") {
				t.Errorf("internal/watch/reads imports %s", imp)
			}
		}
	}
}
