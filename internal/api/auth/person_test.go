package auth_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// A PERSON THE ENGINE WORKS FOR IS WHO THEIR OWN SESSION SAYS THEY ARE, field
// for field but the credential: what waits on them is read as they would read
// it, and nothing that asks a proof or a sign-in passes. Whatever ends their
// sign-ins leaves them who they are; whatever refuses every request of theirs
// answers nobody; and what this node cannot tell is never either.
//
// Mutation: take the seat off their row, or leave the posture off their
// grants, and a duty reads what their own requests are refused.
func TestAPersonIsWhoTheirOwnSessionSaysTheyAre(t *testing.T) {
	t.Parallel()
	s := newSignedIn(t)
	g := s.guard()
	byCookie := s.call(g, http.MethodGet, "/agents", s.withCookie)
	if byCookie.how != iam.Resolved {
		t.Fatalf("the cookie resolved %v", byCookie.how)
	}
	id := uuid.MustParse(sessionPerson)
	got, how := g.Person(t.Context(), id)
	if how != iam.Resolved {
		t.Fatalf("a person who may act resolved %v", how)
	}
	want := byCookie.principal
	want.Via, want.ReauthAt = "", fleettime.Lapse{}
	samePrincipal(t, got, want)

	for _, tc := range []struct {
		name  string
		world func(*signedIn)
		want  iam.Resolution
	}{
		{"they signed out everywhere", func(s *signedIn) { s.dir.identity.Person.Epoch = 9 }, iam.Resolved},
		{"every session was ended", func(s *signedIn) { s.dir.identity.Generation = 9 }, iam.Resolved},
		{"they hold no seat", func(s *signedIn) { s.dir.identity.Person.Seat = "" }, iam.Resolved},
		{"they are suspended", func(s *signedIn) {
			s.dir.identity.Person.Stage = iam.StageSuspended
		}, iam.Anonymous},
		{"nobody has that id", func(s *signedIn) {
			s.dir.identity.Person = session.PersonRow{}
		}, iam.Anonymous},
		{"their seat is gone from the chart", func(s *signedIn) { s.chart.seats = nil }, iam.Anonymous},
		{"the chart could not be read", func(s *signedIn) {
			s.chart.err = errors.New("no company yet")
		}, iam.Unknown},
		{"the directory could not be read", func(s *signedIn) {
			s.dir.err = errors.New("the estate is not open")
		}, iam.Unknown},
		{"this node holds a record about them it cannot read", func(s *signedIn) {
			s.dir.identity.Deferred = true
		}, iam.Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newSignedIn(t)
			tc.world(s)
			if _, how := s.guard().Person(t.Context(), id); how != tc.want {
				t.Errorf("resolved %v, want %v", how, tc.want)
			}
		})
	}
	t.Run("on a node that signs nobody in", func(t *testing.T) {
		t.Parallel()
		if _, how := auth.New(&config.Bootstrap{}, fleettime.New(nil, nil)).Person(t.Context(), id); how != iam.Unknown {
			t.Errorf("resolved %v, want %v", how, iam.Unknown)
		}
	})
}
