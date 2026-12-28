package configapi_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// byEngine is the author an in-process write records.
var byEngine = iam.Actor{Name: "grant expiry", Kind: iam.ActorSystem}

// goalEdit sets a seat's goal, the smallest change a seat write can make.
func goalEdit(handle, goal string) configapi.SeatEdit {
	return configapi.SeatEdit{Handle: handle, Edit: func(r *config.Role) error {
		r.Goal = goal
		return nil
	}}
}

// SEVERAL SEATS ARE ONE REVISION.
//
// A save of an integration's Agents tab changes several seats at once, and it
// is one decision: one revision, one activation, one history line. The seats
// sit at the root and two units deep, and every one of them is changed.
func TestSeveralSeatsAreWrittenAsOneRevision(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	base := s.seed(t, orgDoc)

	applied, err := s.service().ApplySeats(t.Context(), configapi.ApplySeatsRequest{
		Seats:   []configapi.SeatEdit{goalEdit("ceo", "set direction"), goalEdit("staff-eng", "own the build")},
		Summary: "two goals", By: byEngine, Expect: base,
	})
	if err != nil {
		t.Fatalf("ApplySeats: %v", err)
	}
	if applied.Parent != base {
		t.Errorf("the revision was built on %q, want the one the edit named (%q)",
			applied.Parent, base)
	}
	for handle, want := range map[string]string{"ceo": "set direction", "staff-eng": "own the build"} {
		if got := entityOf(t, s, configapi.EntityRoles, handle)["goal"]; got != want {
			t.Errorf("%s's goal = %v, want %q", handle, got, want)
		}
	}
	if got := entityOf(t, s, configapi.EntityRoles, "cto")["goal"]; got != nil {
		t.Errorf("a seat the write did not name changed: goal = %v", got)
	}
	revisions, err := s.service().Revisions(t.Context(), 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(revisions) != 2 {
		t.Errorf("the write stored %d revisions after the seed, want one", len(revisions)-1)
	}
}

// A SEAT WRITE IS REFUSED WHOLE, AND STALE IS REFUSED BEFORE ANYTHING.
//
// A seat the document does not carry, a seat named twice, an edit that fails
// and a revision the caller did not read each refuse the write, and the fleet
// stays on the seed.
func TestASeatWriteIsRefusedWhole(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	base := s.seed(t, orgDoc)
	refused := errors.New("the edit refuses")
	for name, tc := range map[string]struct {
		seats  []configapi.SeatEdit
		expect string
		want   func(error) bool
	}{
		"no such seat": {
			seats: []configapi.SeatEdit{goalEdit("ceo", "x"), goalEdit("nobody", "y")},
			want:  func(err error) bool { return errors.Is(err, configapi.ErrNoSuchEntity) },
		},
		"named twice": {
			seats: []configapi.SeatEdit{goalEdit("ceo", "x"), goalEdit("ceo", "y")},
			want:  func(err error) bool { return errors.Is(err, configapi.ErrSeatNamedTwice) },
		},
		"an edit refuses": {
			seats: []configapi.SeatEdit{goalEdit("ceo", "x"), {Handle: "cto",
				Edit: func(*config.Role) error { return refused }}},
			want: func(err error) bool { return errors.Is(err, refused) },
		},
		"stale": {
			seats: []configapi.SeatEdit{goalEdit("ceo", "x")}, expect: "not-the-base",
			want: func(err error) bool {
				var raced *configapi.RacedError
				return errors.As(err, &raced)
			},
		},
	} {
		_, err := s.service().ApplySeats(t.Context(), configapi.ApplySeatsRequest{
			Seats: tc.seats, Summary: name, By: byEngine, Expect: tc.expect,
		})
		if err == nil || !tc.want(err) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if now, _ := s.service().ActiveRevision(t.Context()); now != base {
		t.Errorf("a refused write moved the fleet to %s", now)
	}
}

// A CHECK OF SEVERAL SEATS STORES NOTHING and answers the company it would.
func TestCheckSeatsStoresNothing(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	base := s.seed(t, orgDoc)
	checked, err := s.service().CheckSeats(t.Context(), configapi.ApplySeatsRequest{
		Seats: []configapi.SeatEdit{goalEdit("cto", "ship")}, By: byEngine, Expect: base,
	})
	if err != nil {
		t.Fatalf("CheckSeats: %v", err)
	}
	if checked.Base != base {
		t.Errorf("the check was built on %q, want %q", checked.Base, base)
	}
	found := false
	for r := range checked.Company.EachRole() {
		if r.Seat().Handle() == "cto" {
			found = r.Goal == "ship"
		}
	}
	if !found {
		t.Error("the checked company does not carry the edit")
	}
	if now, _ := s.service().ActiveRevision(t.Context()); now != base {
		t.Errorf("a check moved the fleet to %s", now)
	}
}

// cloudSeatDoc is a company whose CTO is on at Google Cloud.
const cloudSeatDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
integrations:
  google_cloud:
    enabled: true
    provisioning: {identity_project: acme-crewlet-id, federation_key: "${CREWLET_GOOGLE_CLOUD_KEY}"}
roles:
  - name: CTO
    handle: cto
    llm: zulu
    integrations:
      google_cloud: {enabled: true, level: viewer, projects: [acme-web]}
`

// A DISCONNECT GIVES UP THE INTEGRATION'S CONSENT GRANT once its block is
// gone, handing the engine the document from before, whose client secret the
// revocation authenticates with, and answers what became of it.
//
// Mutation: hand the engine the disconnected document, or skip the give-up,
// and this is red.
func TestADisconnectGivesUpTheIntegrationsConsentGrant(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, cloudSeatDoc)
	out, err := s.service().Disconnect(t.Context(), configapi.DisconnectRequest{
		Kind: "google_cloud", Summary: "disconnect google cloud", By: iam.Actor{Name: "jane", Kind: iam.ActorHuman}})
	if err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	before := s.oauth.givenUp["google_cloud"]
	if before == nil || before.Integrations.GoogleCloud == nil {
		t.Fatalf("the engine was handed %+v, want the document before the disconnect", before)
	}
	if out.Consent == nil || out.Consent.Revocation != "shared" || out.Consent.Said == "" {
		t.Fatalf("the disconnect answered %+v, want what became of the sign-in", out.Consent)
	}
}
