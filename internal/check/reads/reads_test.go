package reads_test

import (
	"context"
	"go/build"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/check/reads"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// company is a company whose integrations name values but connect nothing,
// so no prober is built and no vendor is asked.
func company() *config.Company {
	return &config.Company{
		PublicHosts: []string{"docs.acme-site.example"},
		Integrations: config.Integrations{
			GoogleCloud: &config.GoogleCloud{Provisioning: &config.GoogleCloudProvisioning{
				IdentityProject: "acme-identity"}},
		},
		Roles: []config.Role{
			{Name: "PM", Handle: "pm", Integrations: config.RoleIntegrations{
				GoogleCloud: &config.RoleGoogleCloud{Projects: []string{"${EXTRA_PROJECT}", "acme-${UNSET_NAME}"}}}},
			{Name: "SRE", Handle: "sre", Integrations: config.RoleIntegrations{
				GoogleCloud: &config.RoleGoogleCloud{Projects: []string{"acme-web", "acme-web"}}}},
		},
	}
}

// atlas is what the engine's atlas read of the company's targets.
func atlas(context.Context) (reads.AtlasValues, error) {
	return reads.AtlasValues{Connections: map[string]connection.OnAtlas{"hub": {"repository": {"acme/docs"}}},
		Domains:   []string{"acme.example", "acme-cdn.example"},
		Addresses: []string{"status.acme-hosted.example"}}, nil
}

// connections is what the company's hub lets a check look at: what the atlas has of it.
func connections(on map[string]connection.OnAtlas) map[string]connection.Checks {
	return map[string]connection.Checks{"hub": {Values: map[string][]string{"repo": on["hub"]["repository"]}}}
}

// EVERY BOUND VALUE IS THE COMPANY'S: config's and the atlas's, a reference
// resolved and one that does not resolve dropped, and no seat an agent check
// could ask.
func TestEveryBoundValueIsTheCompanys(t *testing.T) {
	t.Parallel()
	env := config.NewResolver(config.MapSource{"EXTRA_PROJECT": "acme-kiosk"})
	r, err := reads.For(t.Context(), company(), env, reads.Deps{Atlas: atlas, Connections: connections})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string][]string{
		"hub":          {"repo": {"acme/docs"}},
		"google_cloud": {"project": {"acme-identity", "acme-kiosk", "acme-web"}},
	}
	if !reflect.DeepEqual(r.Bounds.Values, want) {
		t.Errorf("the bound values are %v, want %v", r.Bounds.Values, want)
	}
	if of := slices.Collect(maps.Keys(r.Probers)); len(r.Probes) != 0 || !slices.Equal(of, []string{"hub"}) || len(r.Bounds.Seats) != 0 {
		t.Errorf("a company whose hub alone can be read offered probes %v, probers %v and seats %v",
			r.Probes, of, r.Bounds.Seats)
	}
}

// A LOOKALIKE HOST IS NOT A COMPANY HOST: a zone holds its own names and no
// name that merely ends in its text or carries it as a prefix, and an
// address the atlas holds is that one host alone.
func TestALookalikeHostIsNotACompanyHost(t *testing.T) {
	t.Parallel()
	r, err := reads.ForRuns(t.Context(), company(), nil, reads.Deps{Atlas: atlas})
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
				t.Errorf("internal/check/reads imports %s", imp)
			}
		}
	}
}
