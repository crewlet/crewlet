package setupapi_test

import (
	"errors"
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
// not answer, one never read, or an access read that failed reads unread: a
// failed read says nothing of the reader, so no step is done again on it, and
// no run is taken at its word. Mutation: judge by the document's Scope again,
// and the empty listing reads done; read an unanswered listing or a failed
// access read as missing, and the plan runs the step again; read either as
// unchecked, and a run finishes the step.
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
		answerErr  error
	}{
		{"an empty listing", nil, true, "", false, "missing",
			"reaches none of \"com.example.app\" yet, though the listing answered", nil},
		{"a listing without the document's app", []string{"com.example.other"}, true, "", false, "missing",
			"but not \"com.example.app\"", nil},
		{"a listing holding it", []string{"com.example.app", "com.example.other"}, true, "", false, "done",
			"reaches 2 entries", nil},
		{"a refused listing", nil, false, "Google Play does not let the company reader list your apps yet.",
			false, "missing", "does not let the company reader", nil},
		{"an unanswered listing", nil, false, "Google Play did not answer the listing.", true, "unread",
			"did not answer", nil},
		{"a listing never read", nil, false, "", false, "unread", "could not read", nil},
		{"an access read that failed", []string{"com.example.app"}, true, "", false, "unread",
			"could not read what the company reader reaches", errors.New("the ledger did not answer")},
	} {
		s := newSurface(t)
		s.access.answerErr = c.answerErr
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
