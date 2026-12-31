package authapi_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// clock is the instant every case here reads, so a deadline a case asserts is
// one it chose rather than one the wall clock happened to give.
var clock = time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)

// bootstrapFor is a Tier A that would serve this surface: an external URL, an
// admin posture and a keyring.
func bootstrapFor(t *testing.T) config.Bootstrap {
	t.Helper()
	b := config.DefaultBootstrap()
	b.API.Host = "127.0.0.1"
	b.API.ExternalURL = "https://crewlet.example.com"
	b.API.Auth.Admin = iam.AdminServe
	b.API.Auth.Tokens = []config.APIToken{
		{ID: "ops", Token: "a-token-long-enough-for-the-floor", Grants: iam.AllGrants},
	}
	// A SECOND FACTOR OFFERED, NOT REQUIRED (allowed here, chosen by
	// [passwordCompany]); the cases about a required one say so (`requiring`).
	b.API.Auth.Limits.SecondFactor = iam.SecondFactorOptional
	return b
}

// passwordCompany is the company every case's sign-in policy is read from: one
// letting people sign in with a password alone where the node allows it.
var passwordCompany = config.Company{SignIn: config.SignIn{RequireSecondFactor: new(false)}}

// surface builds the sign-in surface over fakes.
//
// EVERY DEPENDENCY IS A FAKE and none is nil, which is what the constructor
// requires: a surface built around a missing half is a wiring mistake it
// refuses by name rather than a posture.
func surface(t *testing.T) *authapi.Service {
	t.Helper()
	return build(t, bootstrapFor(t))
}

// build is the shared construction over a Tier A a case chose.
func build(t *testing.T, b config.Bootstrap) *authapi.Service {
	t.Helper()
	return buildWith(t, b, nil)
}

// buildWith is [build] with one or more of the fakes replaced, for a case whose
// subject is what a seam ANSWERS rather than which routes exist.
func buildWith(t *testing.T, b config.Bootstrap,
	replace func(*authapi.Options)) *authapi.Service {

	t.Helper()
	svc, err := tryBuild(t, b, replace)
	if err != nil {
		t.Fatalf("authapi.New: %v", err)
	}
	return svc
}

// tryBuild is [buildWith] answering what [authapi.New] refused, for a case
// whose subject is the refusal.
func tryBuild(t *testing.T, b config.Bootstrap,
	replace func(*authapi.Options)) (*authapi.Service, error) {

	t.Helper()
	signer := fixtureSigner(t)
	throttle := credential.NewThrottle(credential.ThrottleDeps{
		Now: func() time.Time { return clock },
		// NO WAIT IN A TEST, because the curve's wait is a wall-clock
		// sleep: the curve has its own cases in internal/iam/credential,
		// and paying it here would make every repeated refusal take it.
		Sleep: func(context.Context, time.Duration) {},
	})
	opts := authapi.Options{
		Bootstrap: &b,
		Directory: stubDirectory{},
		Writer:    stubWriter{},
		Signer:    signer,
		Hasher:    credential.NewHasher(credential.Default(), 1),
		Throttle:  throttle,
		Blinder:   fixtureBlinder(t),
		Sealer:    stubSealer{},
		Sessions:  stubSessions{},
		Clients:   auth.NewClients(&b),
		Audit:     &recordingAudit{},
		Devices:   noDevices{},
		Marks:     memory.NewFleet(),
		Keys:      ring("k1", "k1"),
		Now:       func() time.Time { return clock },
	}
	if replace != nil {
		replace(&opts)
	}
	if opts.SignIn == nil {
		// READ PER SIGN-IN, so a case changing the Tier A it was handed
		// changes what the surface enforces.
		boot := opts.Bootstrap
		opts.SignIn = func() config.SignInPolicy { return boot.API.Auth.SignInPolicy(&passwordCompany) }
	}
	if opts.Behalf == nil {
		// THE CASE'S OWN WRITER, whoever a gesture is made by: a case about
		// who a record names as its author sets one of its own.
		writer := opts.Writer
		opts.Behalf = func(iam.Principal) authapi.Writer { return writer }
	}
	if opts.Ends == nil {
		// A SIGN-OUT THROUGH THE SAME WRITER, as on a node whose own copy is
		// in service, and as whoever the case records its gestures under.
		opts.Ends = opts.Writer
	}
	if opts.EndsFor == nil {
		behalf := opts.Behalf
		opts.EndsFor = func(p iam.Principal) authapi.Ender { return behalf(p) }
	}
	if opts.Elsewhere == nil {
		// NO CASE HERE LOOKS UP ELSEWHERE unless it says so, and one that did
		// by mistake is a panic rather than a write nobody counts.
		opts.Elsewhere = func(iam.Principal) authapi.Opener { return nil }
	}
	if opts.Account == nil {
		// WHOEVER A CASE SIGNS IN STAYS SIGNED IN, unless it says otherwise.
		behalf := opts.Behalf
		opts.Account = func(p iam.Principal) authapi.AccountWriter { return behalf(p) }
	}
	if opts.OutOfService == nil {
		opts.OutOfService = func(context.Context) bool { return false }
	}
	if opts.AccountElsewhere == nil {
		opts.AccountElsewhere = func(iam.Principal) authapi.AccountWriter { return nil }
	}
	svc, err := authapi.New(opts)
	if err != nil {
		return nil, err
	}
	// THE WORK A SURFACE RUNS AFTER ITS ANSWERS ENDS WITH THE CASE, as it
	// ends with the listener on a node: cut at once, since a case that
	// needs a rewrite to land waits for it itself.
	t.Cleanup(func() {
		cut, cancel := context.WithCancel(context.Background())
		cancel()
		svc.Stop(cut)
	})
	return svc, nil
}

// fixtureSigner is the signer every surface here is built with, so a case can
// read back a cookie the surface minted.
func fixtureSigner(t *testing.T) *session.Signer {
	t.Helper()
	return signerOn(t, func() time.Time { return clock })
}

// signerOn is [fixtureSigner] on a clock the case moves.
func signerOn(t *testing.T, now func() time.Time) *session.Signer {
	t.Helper()
	return signerWith(t, fleettime.New(now, nil))
}

// signerWith is [signerOn] on a fleet clock of the case's own.
func signerWith(t *testing.T, fleet fleettime.Clock) *session.Signer {
	t.Helper()
	signer, err := session.New(session.Options{
		Material: runtoken.Material{
			ActiveID: "k1",
			Keys:     []runtoken.KeyMaterial{{ID: "k1", Material: "a-fixture-signing-key"}},
		},
		Clock: fleet,
	})
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	return signer
}

type stubDirectory struct{}

func (stubDirectory) SessionsToSignOut(context.Context, string, string, fleettime.Clock, uint64) (
	[]iamdomain.SessionRecord, bool, error) {
	return nil, true, nil
}

func (stubDirectory) IdentityLogEnd(context.Context) (uint64, error) { return 0, nil }

func (stubDirectory) PersonByLogin(context.Context, string) (iamdomain.Sighting, error) {
	return iamdomain.Sighting{}, nil
}

func (stubDirectory) SignIn(context.Context, string, string) (iamdomain.SignIn, error) {
	return iamdomain.SignIn{}, nil
}

func (stubDirectory) IssuerHolder(context.Context, string, uint64) (string, bool, error) {
	return "", true, nil
}

func (stubDirectory) SignInByIssuer(context.Context, string, iamdomain.Through) (iamdomain.IssuerSignIn, error) {
	return iamdomain.IssuerSignIn{}, nil
}

// InvitationByID answers nobody issued it, on rows that vouch for that — as a
// node holding the whole identity log does.
func (stubDirectory) InvitationByID(context.Context, string) (iamdomain.InvitationRow, error) {
	return iamdomain.InvitationRow{Vouched: true}, nil
}

func (stubDirectory) SessionStanding(context.Context, string, fleettime.Clock) (string, bool, error) {
	return "", false, nil
}

// ResetByID is [stubDirectory.InvitationByID] for a reset link.
func (stubDirectory) ResetByID(context.Context, string) (iamdomain.ResetRow, error) {
	return iamdomain.ResetRow{Vouched: true}, nil
}

func (stubDirectory) Person(_ context.Context, id string) (iamdomain.PersonRow, error) {
	return iamdomain.PersonRow{}, fmt.Errorf("%w: %s", iamdomain.ErrNotFound, id)
}

// Requester answers that nobody holds the seat.
func (stubDirectory) Requester(context.Context, string) (iamdomain.Requester, bool, error) {
	return iamdomain.Requester{}, false, nil
}

type stubWriter struct{}

// applied is a write that landed at a position and was applied here — what a
// stub answers for a write whose outcome is not what its case is about. A
// zero Result is NOT that: its outcome is none of the three, and this surface
// builds nothing on a write it cannot call landed.
func applied(at statelog.Position) statelog.Result {
	return statelog.Result{Outcome: statelog.OutcomeApplied, Position: at,
		OpID: "op:" + at.String()}
}

func (stubWriter) OpenSession(context.Context, iamdomain.SessionStart) (iamdomain.SessionOpened, error) {
	return iamdomain.SessionOpened{Result: applied(statelog.Position{})}, nil
}

func (stubWriter) CloseSession(context.Context, string, string, string, string) (statelog.Result, error) {
	return applied(statelog.Position{}), nil
}

func (stubWriter) Revoke(context.Context, string, string, string) (statelog.Result, error) {
	return applied(statelog.Position{}), nil
}

func (stubWriter) Redeem(context.Context, iamdomain.Redemption) (iamdomain.Redeemed, error) {
	return iamdomain.Redeemed{Result: applied(statelog.Position{})}, nil
}

func (stubWriter) SpendSecondFactor(context.Context, iamdomain.FactorSpend) (iamdomain.FactorSpent, error) {
	return iamdomain.FactorSpent{Result: applied(statelog.Position{})}, nil
}

func (stubWriter) SetCredentials(context.Context, iamdomain.CredentialSet) (statelog.Result, error) {
	return applied(statelog.Position{}), nil
}

func (stubWriter) SetPassword(context.Context, iamdomain.PasswordSet) (statelog.Result, error) {
	return applied(statelog.Position{}), nil
}

func (stubWriter) EnrolAuthenticator(context.Context, iamdomain.AuthenticatorEnrolment) (statelog.Result, error) {
	return applied(statelog.Position{}), nil
}

func (stubWriter) ReplaceRecoveryCodes(context.Context, iamdomain.RecoveryCodes) (statelog.Result, error) {
	return applied(statelog.Position{}), nil
}

func (stubWriter) ChangeOwnPassword(context.Context, iamdomain.OwnPassword) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: applied(statelog.Position{})}, nil
}

func (stubWriter) SetIssuerLink(context.Context, iamdomain.IssuerLinkEdit) (statelog.Result, error) {
	return applied(statelog.Position{}), nil
}

// fixtureBlinder is a real blinder over a fixture key: the surface resolves one
// per request, and a blinder already in hand is its own source.
func fixtureBlinder(t *testing.T) *iamdomain.Blinder {
	t.Helper()
	blinder, err := iamdomain.NewBlinder([]byte(strings.Repeat("k",
		iamdomain.MinBlindKeyBytes)))
	if err != nil {
		t.Fatalf("blinder: %v", err)
	}
	return blinder
}

// stubSealer opens every invitation's address as one fixed value, and seals a
// credential secret for real — through the domain's own [iamdomain.Sealer] over
// one fixture keyring — so a seed sealed for one person's credential opens as
// that credential and as nothing else, exactly as a running node's answers.
type stubSealer struct{ address string }

func (s stubSealer) OpenInvitation(string, string) (string, error) {
	return s.address, nil
}

func (stubSealer) SealCredential(person, credentialID string, field iamdomain.Field,
	plaintext string) (string, error) {

	return fixtureSealer.SealCredential(person, credentialID, field, plaintext)
}

func (stubSealer) OpenCredential(person, credentialID string, field iamdomain.Field,
	sealed string) (string, error) {

	return fixtureSealer.OpenCredential(person, credentialID, field, sealed)
}

func (stubSealer) Open(person string, field iamdomain.Field, sealed string) (string, error) {
	return fixtureSealer.Open(person, field, sealed)
}

func (stubSealer) Holds(keyID string) bool { return fixtureSealer.Holds(keyID) }

// fixtureSealer is the domain's sealer over the one key [stubSealer] seals
// under.
var fixtureSealer = func() *iamdomain.Sealer {
	cipher, err := secrets.NewCipher(secrets.Keyring{
		ActiveID: "k1", Keys: map[string][]byte{"k1": []byte(strings.Repeat("s", 32))},
	})
	if err != nil {
		panic(err)
	}
	sealer, err := iamdomain.NewSealer(cipher)
	if err != nil {
		panic(err)
	}
	return sealer
}()

// sealedSeed is a TOTP seed sealed as a person's credential, as enrolment
// stores it.
func sealedSeed(t *testing.T, person, credentialID, seed string) string {
	t.Helper()
	sealed, err := stubSealer{}.SealCredential(person, credentialID,
		iamdomain.FieldTOTP, seed)
	if err != nil {
		t.Fatalf("seal a seed: %v", err)
	}
	return sealed
}

// sealedPassword is a password's digest sealed as a person's credential, as
// every write of one stores it.
func sealedPassword(person, credentialID, digest string) string {
	sealed, err := fixtureSealer.SealCredential(person, credentialID,
		iamdomain.FieldPassword, digest)
	if err != nil {
		panic(err)
	}
	return sealed
}

// openedPassword is the digest [sealedPassword] sealed.
func openedPassword(t *testing.T, person string, held iamdomain.Credential) string {
	t.Helper()
	digest, err := fixtureSealer.OpenCredential(person, held.ID,
		iamdomain.FieldPassword, held.Verifier)
	if err != nil {
		t.Fatalf("open the password %s holds: %v", person, err)
	}
	return digest
}

type stubSessions struct{}

func (stubSessions) Resolve(context.Context, string, string) (session.Identity, error) {
	return session.Identity{}, nil
}
