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
// company document names: a reader whose listing answered empty reads missing
// naming the app to look for, one that lists apps but not the document's
// reads missing naming it, and one that lists it reads done. A listing that
// was refused reads missing with the vendor's reason, while one the vendor did
// not answer, or that was never read, reads unread: a failed read says
// nothing of the reader, so no step is done again on it, and no run is taken
// at its word. Mutation: judge by the document's Scope again, and the empty
// listing reads done; read an unanswered listing as missing, and the plan
// runs the step again; read it as unchecked, and a run finishes the step.
func TestTheCompanyReaderIsCheckedByItsOwnListing(t *testing.T) {
	t.Parallel()
	const path = "/setup/integrations/google_play/requirements/reader/check"
	for _, c := range []struct {
		name       string
		listed     []string
		live       bool
		unlisted   string
		unanswered bool
		outcome    string
		contains   string
	}{
		{"an empty listing", nil, true, "", false, "missing",
			"reaches none of \"com.example.app\" yet, though the listing answered"},
		{"a listing without the document's app", []string{"com.example.other"}, true, "", false, "missing",
			"but not \"com.example.app\""},
		{"a listing holding it", []string{"com.example.app", "com.example.other"}, true, "", false, "done",
			"reaches 2 entries"},
		{"a refused listing", nil, false, "Google Play does not let the company reader list your apps yet.",
			false, "missing", "does not let the company reader"},
		{"an unanswered listing", nil, false, "Google Play did not answer the listing.", true, "unread",
			"did not answer"},
		{"a listing never read", nil, false, "", false, "unread", "could not read"},
	} {
		s := newSurface(t)
		s.access.options = []seataccess.Options{{Lane: seataccess.LaneGooglePlay, Scoped: true, ScopeLive: c.live,
			Scope: []string{"com.example.app"}, ScopeDocument: true, ScopeListed: c.listed,
			ScopeUnlisted: c.unlisted, ScopeUnanswered: c.unanswered}}
		s.seedDocument(t, googlePlayCompany)
		res := s.do(t, http.MethodGet, path, "", nil)
		body := decode(t, res)
		said, _ := body["said"].(string)
		if res.Code != http.StatusOK || body["outcome"] != c.outcome || !strings.Contains(said, c.contains) {
			t.Errorf("%s: check = %d %v, want %s saying %q", c.name, res.Code, body, c.outcome, c.contains)
		}
	}
}
