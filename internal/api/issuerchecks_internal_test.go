package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/issuercheck"
	"github.com/crewlet/crewlet/internal/oidc"
)

// noIssuer answers nobody, and seals nothing.
type noIssuer struct{}

func (noIssuer) Issuer() string   { return "https://issuer.example.com" }
func (noIssuer) ClientID() string { return "crewlet" }
func (noIssuer) Renew(_ context.Context, held oidc.RefreshToken, _ string) (oidc.Refresh, error) {
	return oidc.Refresh{Token: held}, oidc.ErrUnreachable
}
func (noIssuer) Encrypt(plaintext, _ string) (string, error) { return plaintext, nil }
func (noIssuer) Decrypt(token, _ string) (string, error)     { return token, nil }

// A HEALTH BODY SAYS HOW THE ISSUER'S SIGN-INS STAND on the node that asks the issuer,
// naming the setting that brings a refresh token where one is missing, and says nothing
// on any other node: a zero there would read as nobody signed in.
//
// Mutation: answer it whether or not the lease is held, or drop the setting's name.
func TestAHealthBodySaysHowTheIssuersSignInsStand(t *testing.T) {
	t.Parallel()
	held := false
	duty, err := issuercheck.New(issuercheck.Options{
		Issuer: noIssuer{}, Cipher: noIssuer{}, Records: memory.NewFleet(), Fleet: fleettime.New(nil, nil),
		Sessions: func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
			return []iamdomain.IssuerCheckedSession{{Lineage: "a", PersonID: "b", Check: session.IssuerCheck{
				ID: uuid.NewString(), Since: fleettime.New(nil, nil).Proved()}}}, true, nil
		},
		End:   func(context.Context, iamdomain.IssuerCheckedSession, issuercheck.Why) error { return nil },
		Grace: func() time.Duration { return time.Hour },
		Claim: func(context.Context, bool) (bool, error) { return held, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	a := &App{issuerChecks: duty}
	if err := duty.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := a.issuerChecksHealth(); got != nil {
		t.Errorf("a node that doesn't ask the issuer answers %+v, want nothing", got)
	}
	held = true
	if err := duty.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := a.issuerChecksHealth()
	if got == nil || got.SignIns != 1 || got.Unanswered != 0 || got.Unasked != 1 ||
		!strings.Contains(got.Detail, "api.auth.oidc.offline_access") {
		t.Errorf("answered %+v, want one sign-in with nothing to ask with and the setting named", got)
	}
	if got := (&App{}).issuerChecksHealth(); got != nil {
		t.Errorf("a node with no issuer answers %+v", got)
	}
}
