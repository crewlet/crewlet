package setupapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/seataccess"
)

// googlePlayCompany is a company whose Google Play document names one app,
// signed in through Google Cloud's identity project.
const googlePlayCompany = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": {
    "google_cloud": {"enabled": true, "provisioning": {"identity_project": "acme-crewlet-id",
      "provider": "projects/123456789012/locations/global/workloadIdentityPools/crewlet/providers/crewlet-engine",
      "federation_key": "${GOOGLE_CLOUD_FEDERATION_KEY}"}},
    "google_play": {"enabled": true, "apps": ["com.example.app"]}},
  "roles": [
    {"name": "SRE", "handle": "sre", "llm": "zulu"},
    {"name": "Owner", "handle": "owner", "kind": "human"}
  ]
}`

// THE COMPANY READER IS CHECKED BY ITS OWN LISTING, never by the apps the
// company document names: a reader whose listing is empty reads missing
// although the document names an app, one that lists apps but not the
// document's reads missing naming it, and one that lists it reads done.
// Mutation: judge by the document's Scope again, as the check did, and the
// empty listing reads done.
func TestTheCompanyReaderIsCheckedByItsOwnListing(t *testing.T) {
	t.Parallel()
	const path = "/setup/integrations/google_play/requirements/reader/check"
	for _, c := range []struct {
		name     string
		listed   []string
		outcome  string
		contains string
	}{
		{"an empty listing", nil, "missing", "reaches nothing yet"},
		{"a listing without the document's app", []string{"com.example.other"}, "missing", "but not \"com.example.app\""},
		{"a listing holding it", []string{"com.example.app", "com.example.other"}, "done", "reaches 2 entries"},
	} {
		s := newSurface(t)
		s.access.options = []seataccess.Options{{Lane: seataccess.LaneGooglePlay, Scoped: true, ScopeLive: true,
			Scope: []string{"com.example.app"}, ScopeDocument: true, ScopeListed: c.listed}}
		s.seedDocument(t, googlePlayCompany)
		res := s.do(t, http.MethodGet, path, "", nil)
		body := decode(t, res)
		said, _ := body["said"].(string)
		if res.Code != http.StatusOK || body["outcome"] != c.outcome || !strings.Contains(said, c.contains) {
			t.Errorf("%s: check = %d %v, want %s saying %q", c.name, res.Code, body, c.outcome, c.contains)
		}
	}
}
