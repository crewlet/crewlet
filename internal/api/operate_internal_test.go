package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
)

// AN ENGINE SERVES ITS CURRENT OPERATE VERSION AND THE ONE BEFORE IT, never
// more: two releases of one operator meet engines of two releases, and a third
// version kept is a surface nobody tests against.
func TestAnEngineServesAtMostTwoOperateVersions(t *testing.T) {
	t.Parallel()
	names := OperateVersions()
	if len(names) == 0 || len(names) > 2 {
		t.Fatalf("this engine serves operate versions %v, want the current one and at most "+
			"the one before it", names)
	}
	if got := capabilities().Operate; !slices.Equal(got, names) {
		t.Errorf("the capabilities document lists %v, and the engine serves %v", got, names)
	}
}

// EVERY ROUTE OF A VERSION IS UNDER ITS OWN PREFIX, so a caller asking for one
// version is never answered by another, and the scope a version serves is the
// list this case states: a route added to it is added here on purpose.
func TestEachOperateVersionServesExactlyItsRoutes(t *testing.T) {
	t.Parallel()
	want := map[string][]string{
		"v1": {
			"GET /operate/v1/health", "GET /operate/v1/revision", "GET /operate/v1/fleet",
			"GET /operate/v1/integrations", "GET /operate/v1/usage", "GET /operate/v1/usage/totals",
			"GET /operate/v1/gauges", "GET /operate/v1/members",
			"GET /operate/v1/schedule", "POST /operate/v1/backup", "POST /operate/v1/drain",
			"POST /operate/v1/stop-boxes", "GET /operate/v1/limits", "PUT /operate/v1/limits",
			"POST /operate/v1/exports", "GET /operate/v1/exports", "GET /operate/v1/exports/{id}",
		},
	}
	for _, v := range operateVersions {
		var got []string
		v.routes(&App{}, func(pattern string, _ http.HandlerFunc) {
			_, path, _ := strings.Cut(pattern, " ")
			if !strings.HasPrefix(path, auth.OperatePrefix+v.name+"/") {
				t.Errorf("%s mounts %s outside its prefix", v.name, pattern)
			}
			got = append(got, pattern)
		})
		slices.Sort(got)
		expected := slices.Clone(want[v.name])
		slices.Sort(expected)
		if !slices.Equal(got, expected) {
			t.Errorf("operate %s serves %v, want %v", v.name, got, expected)
		}
	}
}

// A WRITE ON THE OPERATE SURFACE IS ONE THAT RUNS THE DEPLOYMENT. None names
// the company document, the secret store or the directory, whose writes belong
// to the people running the company.
func TestNoOperateWriteReachesTheDocumentSecretsOrDirectory(t *testing.T) {
	t.Parallel()
	for _, v := range operateVersions {
		v.routes(&App{}, func(pattern string, _ http.HandlerFunc) {
			method, path, _ := strings.Cut(pattern, " ")
			if method == http.MethodGet {
				return
			}
			for _, forbidden := range []string{"config", "secret", "iam", "people", "seat",
				"invite", "token", "invalidate"} {
				if strings.Contains(path, forbidden) {
					t.Errorf("operate %s writes %s, which names %q", v.name, pattern, forbidden)
				}
			}
		})
	}
}

// EVERY FEATURE THE DOCUMENT LISTS IS DISTINCT, so a reader switching one on
// by name is never told it twice under two spellings.
func TestTheCapabilitiesListEachFeatureOnce(t *testing.T) {
	t.Parallel()
	seen := map[OperateFeature]bool{}
	for _, f := range capabilities().Features {
		if seen[f] {
			t.Errorf("feature %q is listed twice", f)
		}
		seen[f] = true
	}
	if capabilities().Schema != CapabilitiesSchema {
		t.Errorf("the document says schema %d, want %d", capabilities().Schema, CapabilitiesSchema)
	}
}
