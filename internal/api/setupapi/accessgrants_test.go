package setupapi_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// googleCloudCompany is a company on Google Cloud with its SRE on Administer.
const googleCloudCompany = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": {"google_cloud": {"enabled": true, "provisioning": {
    "identity_project": "acme-crewlet-id",
    "provider": "projects/123456789012/locations/global/workloadIdentityPools/crewlet/providers/crewlet-engine",
    "federation_key": "${GOOGLE_CLOUD_FEDERATION_KEY}"}}},
  "roles": [
    {"name": "SRE", "handle": "sre", "llm": "zulu",
     "integrations": {"google_cloud": {"enabled": true, "level": "administer", "projects": ["acme-prod"]}}},
    {"name": "CTO", "handle": "cto", "llm": "zulu"},
    {"name": "Owner", "handle": "owner", "kind": "human"}
  ]
}`

// googleCloudOptions is Google Cloud's levels and a few groups of its live
// catalogue: Pub/Sub's reader and editor, and the DNS administrator, which the provisioner does
// not hold.
var googleCloudOptions = []seataccess.Options{{Lane: seataccess.LaneGoogleCloud, Live: true,
	Levels: []seataccess.Level{{ID: "viewer", Name: "Viewer"}, {ID: "operator", Name: "Operator"},
		{ID: "administer", Name: "Administer", Administers: true}},
	Grants: []seataccess.GrantEntry{
		{ID: "roles/pubsub.viewer", Name: "roles/pubsub.viewer", Group: "Projects", ScopeKind: "project"},
		{ID: "roles/pubsub.editor", Name: "roles/pubsub.editor", Group: "Projects", ScopeKind: "project", Write: true},
		{ID: "roles/dns.admin", Name: "roles/dns.admin", Group: "Projects", ScopeKind: "project", Write: true,
			Unavailable: "The provisioner token does not hold roles/dns.admin", Missing: []string{"roles/dns.admin"}},
	},
	GrantScope: []string{"acme-prod"},
}}

func newGoogleCloudSurface(t *testing.T) *surface {
	t.Helper()
	s := newSurface(t)
	s.access.options = googleCloudOptions
	s.seedDocument(t, googleCloudCompany)
	return s
}

// sreGrants is the SRE's Google Cloud grants in the fleet's active revision.
func (s *surface) sreGrants(t *testing.T) []seataccess.Grant {
	t.Helper()
	for r := range s.activeCompany(t).EachRole() {
		if r.Seat().Handle() == "sre" {
			return desiredOf(r, seataccess.LaneGoogleCloud).Grants
		}
	}
	t.Fatal("no sre seat")
	return nil
}

// A GRANT IS STAMPED BY THE ENGINE, NEVER BY THE BODY: a grant added on the
// tab is saved with a fresh id, the person saving it as its author and the
// time it was saved on the fleet's clock, whatever the body claimed, and
// recorded for the audit; one sent back edited in place is refused, so who
// granted what stays what the engine recorded. Mutation: keep the body's
// granted_by and the stored author is whoever the body named.
func TestAGrantIsStampedByTheEngineNeverByTheBody(t *testing.T) {
	t.Parallel()
	s := newGoogleCloudSurface(t)
	body := `{"seats": {"sre": {"google_cloud": {"enabled": true, "level": "administer", "scope": ["acme-prod"], "grants": [
	  {"id": "", "permission": "roles/pubsub.viewer", "scope": ["acme-prod"], "granted_by": "mallory",
	   "granted_at": "2020-01-01T00:00:00Z", "reason": "read the order events"}]}}}}`
	if res := s.do(t, http.MethodPut, "/setup/integrations/google_cloud/access", body, nil); res.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", res.Code, res.Body)
	}
	grants := s.sreGrants(t)
	if len(grants) != 1 {
		t.Fatalf("grants = %+v, want the one added", grants)
	}
	g := grants[0]
	if !strings.HasPrefix(g.ID, "g") || len(g.ID) != 11 || g.GrantedBy == "" || g.GrantedBy == "mallory" ||
		!g.GrantedAt.Equal(pinned) {
		t.Errorf("grant = %+v, want an engine id, the caller as its author and now as its time", g)
	}
	if len(s.access.grants) != 1 || len(s.access.grants[0].Added) != 1 {
		t.Errorf("recorded %+v, want the one grant added", s.access.grants)
	}

	edited := `{"seats": {"sre": {"google_cloud": {"enabled": true, "level": "administer", "scope": ["acme-prod"], "grants": [
	  {"id": "` + g.ID + `", "permission": "roles/pubsub.viewer", "scope": ["acme-prod"],
	   "granted_by": "` + g.GrantedBy + `", "granted_at": "` + g.GrantedAt.Format(time.RFC3339Nano) + `",
	   "expires_at": "2099-01-01T00:00:00Z", "reason": "read the order events"}]}}}}`
	res := s.do(t, http.MethodPut, "/setup/integrations/google_cloud/access", edited, nil)
	if res.Code != http.StatusBadRequest || decode(t, res)["field"] != string(seataccess.FieldGrants) {
		t.Errorf("an edited grant = %d %s, want 400 on its grants", res.Code, res.Body)
	}
}

// A GRANT THE CATALOGUE CANNOT GIVE IS REFUSED beside the grants control: one
// the provisioner does not hold, one the catalogue does not list, and one on a
// project outside the company's. Mutation: drop grantRefusal from checkDraft and
// each lands in the document.
func TestAGrantTheCatalogueCannotGiveIsRefused(t *testing.T) {
	t.Parallel()
	s := newGoogleCloudSurface(t)
	for name, grant := range map[string]string{
		"unheld":   `{"permission": "roles/dns.admin", "reason": "edit a record"}`,
		"unlisted": `{"permission": "IAMManager", "reason": "make keys"}`,
		"outside":  `{"permission": "roles/pubsub.viewer", "scope": ["acme-lab"], "reason": "read"}`,
	} {
		body := `{"seats": {"sre": {"google_cloud": {"enabled": true, "level": "administer", "scope": ["acme-prod"], "grants": [` + grant + `]}}}}`
		res := s.do(t, http.MethodPut, "/setup/integrations/google_cloud/access", body, nil)
		if res.Code != http.StatusBadRequest || decode(t, res)["field"] != string(seataccess.FieldGrants) {
			t.Errorf("%s: PUT = %d %s, want 400 on the grants", name, res.Code, res.Body)
		}
	}
	if got := s.sreGrants(t); len(got) != 0 {
		t.Errorf("refused grants landed: %+v", got)
	}
}

// A WRITE GRANT ASKS WHAT ADMINISTER ASKS: an administrator's machine token adds a
// read grant, and is refused a write grant, which only a person present with
// a fresh sign-in hands out. Mutation: drop RaisesGrant from NeedsStepUp and
// the token grants roles/pubsub.editor.
func TestAWriteGrantIsAskedOfAPerson(t *testing.T) {
	t.Parallel()
	s := newGoogleCloudSurface(t)
	token := iam.Principal{ID: uuid.New(), Login: iam.TokenLogin("ci"), Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: iam.AllGrants, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour),
		Via: iam.MachineTokenPrefix + "ci"}
	read := `{"seats": {"sre": {"google_cloud": {"enabled": true, "level": "administer", "scope": ["acme-prod"], "grants": [
	  {"permission": "roles/pubsub.viewer", "reason": "read the order events"}]}}}}`
	if res := s.doAs(t, token, http.MethodPut, "/setup/integrations/google_cloud/access", read, nil); res.Code != http.StatusOK {
		t.Fatalf("a token adding a read grant = %d %s, want 200", res.Code, res.Body)
	}
	held := s.sreGrants(t)[0]
	write := `{"seats": {"sre": {"google_cloud": {"enabled": true, "level": "administer", "scope": ["acme-prod"], "grants": [
	  {"id": "` + held.ID + `", "permission": "roles/pubsub.viewer", "granted_by": "` + held.GrantedBy + `",
	   "granted_at": "` + held.GrantedAt.Format(time.RFC3339Nano) + `", "reason": "read the order events"},
	  {"permission": "roles/pubsub.editor", "scope": ["acme-prod"], "reason": "add an event"}]}}}}`
	res := s.doAs(t, token, http.MethodPut, "/setup/integrations/google_cloud/access", write, nil)
	if res.Code != http.StatusForbidden {
		t.Fatalf("a token adding a write grant = %d %s, want 403", res.Code, res.Body)
	}
}

// A REQUEST'S GRANT IS BUILT FROM THE REQUEST: the agent's own reason and the
// hours it asked for, whatever the body says, so the person's choice of
// temporary or permanent is all a body decides; a request another agent made,
// or one already settled, is refused. Mutation: keep the body's reason or
// expiry and a person's draft decides what the agent's request granted.
func TestARequestsGrantIsBuiltFromTheRequest(t *testing.T) {
	t.Parallel()
	s := newGoogleCloudSurface(t)
	s.access.requests = map[string]seataccess.GrantRequest{"abcdefghij": {
		ID: "abcdefghij", Kind: integration.KindGoogleCloud, Lane: seataccess.LaneGoogleCloud, Handle: "sre",
		Permission: "roles/pubsub.editor", Scope: []string{"acme-prod"}, Hours: 4,
		Reason: "a topic for the new backend", Item: "OPS-1", Ask: "owner", AskedAt: time.Now(),
	}}
	body := `{"seats": {"sre": {"google_cloud": {"enabled": true, "level": "administer", "scope": ["acme-prod"], "grants": [
	  {"permission": "roles/pubsub.editor", "scope": ["acme-prod"], "expires_at": "2099-01-01T00:00:00Z",
	   "reason": "something else", "request": "abcdefghij"}]}}}}`
	if res := s.do(t, http.MethodPut, "/setup/integrations/google_cloud/access", body, nil); res.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", res.Code, res.Body)
	}
	g := s.sreGrants(t)[0]
	if g.Reason != "a topic for the new backend" || g.ExpiresAt == nil || g.Request != "abcdefghij" ||
		g.ExpiresAt.Shown().Sub(g.GrantedAt) != 4*time.Hour { //fixedwait:stated two instants the save stamped on one reading
		t.Errorf("grant = %+v, want the request's reason, four hours and its id", g)
	}

	s.access.requests["bbbbbbbbbb"] = seataccess.GrantRequest{ID: "bbbbbbbbbb", Kind: integration.KindGoogleCloud,
		Lane: seataccess.LaneGoogleCloud, Handle: "cto", Permission: "roles/pubsub.viewer", Hours: 4, Reason: "x"}
	for name, request := range map[string]string{"another agent's": "bbbbbbbbbb", "settled": "cccccccccc"} {
		body := `{"seats": {"sre": {"google_cloud": {"enabled": true, "level": "administer", "scope": ["acme-prod"], "grants": [
		  {"id": "` + g.ID + `", "permission": "roles/pubsub.editor", "scope": ["acme-prod"],
		   "expires_at": "` + g.ExpiresAt.Shown().Format(time.RFC3339Nano) + `", "granted_by": "` + g.GrantedBy + `",
		   "granted_at": "` + g.GrantedAt.Format(time.RFC3339Nano) + `", "reason": "` + g.Reason + `",
		   "request": "abcdefghij"},
		  {"permission": "roles/pubsub.viewer", "reason": "x", "request": "` + request + `"}]}}}}`
		res := s.do(t, http.MethodPut, "/setup/integrations/google_cloud/access", body, nil)
		if res.Code != http.StatusBadRequest || res.Body.Len() == 0 ||
			decode(t, res)["error"] != string(httpjson.CodeAccessNotOffered) {
			t.Errorf("%s request: PUT = %d %s, want it refused", name, res.Code, res.Body)
		}
	}
}

// founderAsking is an administrator's context, as the answer's route hands it.
func founderAsking() context.Context {
	return iam.WithPrincipal(context.Background(), iam.Principal{
		ID: uuid.MustParse("018f3a9c-0000-7000-8000-00000000f001"), Kind: iam.KindPerson,
		Login: "founder", Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin},
		ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour), Via: "session:browser",
	})
}

// topicRequest is a stored request for roles/pubsub.editor on acme-prod.
func topicRequest(id, handle string) seataccess.GrantRequest {
	return seataccess.GrantRequest{ID: id, Kind: integration.KindGoogleCloud, Lane: seataccess.LaneGoogleCloud,
		Handle: handle, Permission: "roles/pubsub.editor", Scope: []string{"acme-prod"}, Hours: 4,
		Reason: "add the library route's topic", Item: "ENG-58", Ask: "owner",
		AskedAt: time.Now().UTC()}
}

// CHOOSING A REQUEST'S GRANT SAVES THE GRANT THE STORED REQUEST ASKS FOR, once,
// asking admit before the write. Mutation: ask admit after the write and this fails.
func TestChoosingARequestsGrantSavesTheGrantItAsked(t *testing.T) {
	t.Parallel()
	s := newGoogleCloudSurface(t)
	s.access.requests = map[string]seataccess.GrantRequest{"abcde12345": topicRequest("abcde12345", "sre")}
	var raised []bool
	admit := func(raise bool) error {
		raised = append(raised, raise)
		if n := len(s.sreGrants(t)); n != 0 {
			t.Errorf("admit was asked after %d grants were written", n)
		}
		return nil
	}
	if err := s.setup.SaveRequestedGrant(founderAsking(), "sre", "abcde12345", false, admit); err != nil {
		t.Fatalf("save: %v", err)
	}
	grants := s.sreGrants(t)
	if len(grants) != 1 {
		t.Fatalf("grants = %+v, want the one the request asked for", grants)
	}
	g := grants[0]
	if g.Permission != "roles/pubsub.editor" || !slices.Equal(g.Scope, []string{"acme-prod"}) ||
		g.Request != "abcde12345" || g.Reason != "add the library route's topic" ||
		g.GrantedBy == "" || g.ExpiresAt == nil ||
		g.ExpiresAt.Shown().Sub(g.GrantedAt) != 4*time.Hour { //fixedwait:stated two instants the save stamped on one reading
		t.Errorf("grant = %+v, want the request's permission, scope, reason and four hours", g)
	}
	if !slices.Equal(raised, []bool{true}) {
		t.Errorf("admit was handed %v, want one raise for a write permission", raised)
	}
	if len(s.access.grants) != 1 || len(s.access.grants[0].Added) != 1 || len(s.access.syncs) != 1 ||
		!slices.Equal(s.access.syncs[0].Handles, []string{"sre"}) {
		t.Errorf("recorded %+v and synced %+v, want the grant recorded and the SRE synced",
			s.access.grants, s.access.syncs)
	}
	revision := s.active(t).ID
	if err := s.setup.SaveRequestedGrant(founderAsking(), "sre", "abcde12345", false, admit); err != nil ||
		s.active(t).ID != revision || len(raised) != 1 {
		t.Errorf("choosing it again = %v, revision %s from %s, admit asked %d times; want "+
			"nothing saved twice", err, s.active(t).ID, revision, len(raised))
	}
}

// A REQUEST'S GRANT THAT CANNOT BE SAVED AS ASKED WRITES NOTHING.
func TestARequestsGrantThatCannotBeSavedWritesNothing(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused: step up")
	dns := topicRequest("dnsdnsdns1", "sre")
	dns.Permission, dns.Scope = "roles/dns.admin", nil
	for _, c := range []struct {
		name  string
		asker string
		id    string
		admit error
		is    func(error) bool
	}{
		{"another agent's", "cto", "abcde12345", nil, isGrantRefused},
		{"lapsed or settled", "sre", "zzzzz99999", nil,
			func(err error) bool { return errors.Is(err, seataccess.ErrNoRequest) }},
		{"one the connection lacks", "sre", "dnsdnsdns1", nil, isGrantRefused},
		{"refused by admit", "sre", "abcde12345", refused,
			func(err error) bool { return errors.Is(err, refused) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newGoogleCloudSurface(t)
			s.access.requests = map[string]seataccess.GrantRequest{
				"abcde12345": topicRequest("abcde12345", "sre"), "dnsdnsdns1": dns}
			revision := s.active(t).ID
			err := s.setup.SaveRequestedGrant(founderAsking(), c.asker, c.id, false,
				func(bool) error { return c.admit })
			if !c.is(err) {
				t.Errorf("save = %v", err)
			}
			if s.active(t).ID != revision || len(s.sreGrants(t)) != 0 || len(s.access.grants) != 0 {
				t.Errorf("a refused save wrote revision %s over %s with grants %+v", s.active(t).ID,
					revision, s.sreGrants(t))
			}
		})
	}
}

// isGrantRefused reports a save refused for what it asked.
func isGrantRefused(err error) bool {
	var refused *seataccess.GrantRefused
	return errors.As(err, &refused)
}
