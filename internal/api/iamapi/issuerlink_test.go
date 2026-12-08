package iamapi_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// AN ADMINISTRATOR REMOVES A PERSON'S SINGLE SIGN-ON LINK, AND THEIR SESSIONS
// END WITH IT, as a second factor's reset ends them (ADR-0185): the link is
// cleared as post-state, never set, and the revocation follows it. A person who
// holds no link is told so and nobody's sessions end; a revocation that does not
// land is reported beside the link that did; a person who is no administrator
// is refused before anything is written.
//
// Mutation: revoke before clearing, or revoke over ErrNotLinked, and a row here
// finds a write it did not ask for.
func TestAnAdministratorRemovesALinkAndEndsItsSessions(t *testing.T) {
	t.Parallel()
	target := "/iam/people/" + bob.String() + "/issuer-link"

	t.Run("a linked person", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		got := r.as(administrator(), http.MethodDelete, target, nil)
		if got.status != http.StatusOK {
			t.Fatalf("answered %d: %v", got.status, got.body)
		}
		if !slices.Equal(r.writer.calls, []string{"link", "revoke"}) {
			t.Errorf("wrote %v, want the link cleared and then the sessions revoked", r.writer.calls)
		}
		if len(r.writer.links) != 1 || r.writer.links[0].PersonID != bob.String() ||
			r.writer.links[0].Issuer != "" {
			t.Errorf("asked %+v, want bob's link cleared", r.writer.links)
		}
	})

	t.Run("a person with no link", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.writer.refusals = map[string]error{"link": iamdomain.ErrNotLinked}
		got := r.as(administrator(), http.MethodDelete, target, nil)
		if got.status != http.StatusNotFound {
			t.Errorf("answered %d: %v, want 404", got.status, got.body)
		}
		if slices.Contains(r.writer.calls, "revoke") {
			t.Error("ended the sessions of a person who held no link")
		}
	})

	t.Run("a revocation that does not land", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.writer.outcomes = map[string]statelog.Outcome{"revoke": statelog.OutcomeUnknown}
		got := r.as(administrator(), http.MethodDelete, target, nil)
		if got.status == http.StatusOK {
			t.Fatalf("answered 200 for sessions that may still be open: %v", got.body)
		}
		if detail := fmt.Sprint(got.body["detail"]); detail == "" ||
			!slices.Contains(r.writer.calls, "link") {
			t.Errorf("answered %v after %v, want the cleared link reported beside the revocation", got.body,
				r.writer.calls)
		}
	})

	t.Run("a person who is no administrator", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		got := r.as(ordinary(), http.MethodDelete, target, nil)
		if got.status != http.StatusForbidden {
			t.Errorf("answered %d: %v, want 403", got.status, got.body)
		}
		if len(r.writer.calls) != 0 {
			t.Errorf("wrote %v for a caller who may not", r.writer.calls)
		}
	})
}
