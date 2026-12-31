package engine_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// peopleDoc is [companyDoc] with a free human seat for each person these cases
// create (ADR-0032), so a case expecting the blind-key refusal is not refused
// over the seat instead.
const peopleDoc = companyDoc + `
  - name: Ada Lovelace
    handle: ada-lovelace
    kind: human
  - name: Grace Hopper
    handle: grace-hopper
    kind: human
`

// identityEngine is a node running the identity domain on a company declaring
// a human seat per person, with the company's secret store it mints into.
func identityEngine(t *testing.T) (*engine.Engine, *fleetsecrets.Estate) {
	t.Helper()
	boot := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	})
	e := newEngine(t, engine.Options{Bootstrap: boot,
		Company: parsedCompany(t, peopleDoc)})
	if e.IAMWriter() == nil {
		t.Fatal("the node runs no identity domain")
	}
	return e, fleetsecrets.New(e.Backends().Fleet, peersCipher(t, boot, e.Backends().Fleet)).Estate()
}

// enrolAddress creates one person with an address on a human seat through the
// node's own admin writer, the record that blinds the address. The person is
// derived from the operation's key ([iamdomain.CreatedPersonID]), and the key
// is MINTED with its instant, for the reason [statelog.NewOpID] gives.
func enrolAddress(t *testing.T, e *engine.Engine, login, email, seat string) (string, error) {
	t.Helper()
	key := statelog.NewOpID(time.Now(), "")
	id, err := iamdomain.CreatedPersonID(key)
	if err != nil {
		t.Fatalf("derive the created person: %v", err)
	}
	_, err = e.IAMWriter().Create(t.Context(), iamdomain.Creation{
		PersonID: id, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: login, Email: email, Login: login, Seat: seat,
		LinkExpiresAt: fleettime.StoredDeadline(time.Now().Add(credential.EnrolmentLinkLifetime)),
		OpID:          key, Reason: "the first person",
	})
	return id, err
}

// THE FIRST ADDRESS A COMPANY BLINDS MINTS ITS KEY, and every later blind is
// derived under the stored one.
//
// A real node and its own writer, not a writer handed a key by the test: an
// enrolment with an address on a fresh company must mint the key itself.
func TestTheFirstAddressAnEngineBlindsMintsTheCompanysKey(t *testing.T) {
	t.Parallel()
	e, store := identityEngine(t)

	// THE CONTROL: a fresh company has no key, so what follows is a mint.
	if _, err := store.Get(t.Context(), iamdomain.BlindKeyName); !errors.Is(err,
		secrets.ErrNotFound) {
		t.Fatalf("a fresh company already holds %s (%v)", iamdomain.BlindKeyName, err)
	}

	id, err := enrolAddress(t, e, "ada.lovelace", "ada@example.com", "ada-lovelace")
	if err != nil {
		t.Fatalf("enrol somebody with an address on a fresh company: %v", err)
	}
	stored, err := store.Get(t.Context(), iamdomain.BlindKeyName)
	if err != nil {
		t.Fatalf("the enrolment minted no key: %v", err)
	}

	// THE NODE DERIVES UNDER THE STORED KEY, the only one a peer can read.
	blinder, err := e.PersonBlinder().Blinder(t.Context())
	if err != nil {
		t.Fatalf("resolve the blinder: %v", err)
	}
	blind, err := blinder.Email("ada@example.com")
	if err != nil {
		t.Fatalf("blind: %v", err)
	}
	fromStore, err := iamdomain.NewBlinder([]byte(stored))
	if err != nil {
		t.Fatalf("the stored key is not one a blinder accepts: %v", err)
	}
	if peer, _ := fromStore.Email("ada@example.com"); peer != blind {
		t.Error("this node blinds under a key other than the stored one, so " +
			"no peer can match an address it wrote")
	}
	found, err := e.IAM().SignIn(t.Context(), "", blind)
	if err != nil {
		t.Fatalf("resolve by address: %v", err)
	}
	if found.Person.ID != id {
		t.Errorf("a sign-in by address resolved %q, want the person enrolled (%s)",
			found.Person.ID, id)
	}
}

// A MISSING KEY IS NEVER MINTED OVER AN ESTATE THAT USED ONE.
//
// An estate holding a blind had a key, so a fresh one would orphan every
// address and let a second person claim each (the claim arbitrates on the
// blind). The node refuses by name, stores nothing, and refuses every address
// write until an operator restores the key.
func TestAMissingBlindKeyIsNeverMintedOverAnEstateThatUsedOne(t *testing.T) {
	t.Parallel()
	e, store := identityEngine(t)
	if _, err := enrolAddress(t, e, "ada.lovelace", "ada@example.com",
		"ada-lovelace"); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	// DELETED UNDER THE ENGINE, in the coordination store: no engine surface
	// deletes the key, so a deletion is somebody else's mistake.
	if removed, err := e.Backends().Fleet.DeleteSecret(t.Context(),
		iamdomain.BlindKeyName); err != nil || !removed {
		t.Fatalf("delete the key: removed=%v, %v", removed, err)
	}
	// A NODE THAT RESTARTED after the deletion, which holds no blinder.
	engine.ForgetPersonBlinderForTest(e)

	_, err := e.PersonBlinder().Blinder(t.Context())
	if !errors.Is(err, iamdomain.ErrNoBlindKey) {
		t.Fatalf("resolving a deleted key answered %v, want ErrNoBlindKey", err)
	}
	if _, err := store.Get(t.Context(), iamdomain.BlindKeyName); !errors.Is(err,
		secrets.ErrNotFound) {
		t.Fatalf("a key was minted over the deleted one (%v), so every stored "+
			"address is now unmatchable and claimable again", err)
	}
	if _, err := enrolAddress(t, e, "grace.hopper", "grace@example.com",
		"grace-hopper"); !errors.Is(err,
		iamdomain.ErrNoBlindKey) {
		t.Errorf("an enrolment with an address answered %v, want the refusal "+
			"naming the key", err)
	}
}

// silentKey is a fleet whose store doesn't answer for the identity estate's key
// until it is let.
type silentKey struct {
	stampedFleet
	answers atomic.Bool
}

func (f *silentKey) Secret(ctx context.Context, name string) (coord.SecretRecord, bool, error) {
	if name == iamdomain.BlindKeyName && !f.answers.Load() {
		return coord.SecretRecord{}, false, fmt.Errorf("%w: read a secret: %w", coord.ErrUnavailable,
			context.DeadlineExceeded)
	}
	return f.stampedFleet.Secret(ctx, name)
}

// bare is what the identity API is built over that these cases don't use.
type bare struct{}

func (bare) SignOut(context.Context, string) ([]fleetkeys.Waiting, error) { return nil, nil }
func (bare) HumanSeats() ([]session.Seat, bool)                           { return nil, true }
func (bare) Emit(context.Context, events.Payload)                         {}

// A FIRST INVITATION THAT THE COORDINATION STORE DIDN'T ANSWER FOR IS ASKED AGAIN.
// A company's first address makes its key, which that store keeps, so the store's
// silence reaches whoever invites: as a `503` that says when to come back, and the
// same request under the same key is made once it answers.
//
// Mutation: answer the store's silence as a fault, and this reads a 500.
func TestAFirstInvitationTheStoreDidNotAnswerForIsAskedAgain(t *testing.T) {
	t.Parallel()
	boot := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	})
	back, err := openBackends(t, boot)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	silent := &silentKey{stampedFleet: back.Fleet}
	borrowed := *back
	borrowed.Fleet = silent
	e := newEngine(t, engine.Options{Bootstrap: boot, Backends: &borrowed, Company: parsedCompany(t, peopleDoc)})
	api, err := iamapi.New(iamapi.Options{
		Directory: e.PeopleRows(), Fleet: e.FleetTime(), Opener: e.PersonSealer(),
		Authority: func(p iam.Principal) iamapi.Writer {
			return e.PeopleWriter(e.IAMWriter(), p, func(context.Context) auth.LineageSettings {
				// WHAT THE GUARD SAYS OF A CALLER ON THIS NODE'S OWN TOKEN.
				return auth.LineageSettings{Admin: iam.AdminServe, StepUp: time.Hour,
					Token: config.APIToken{ID: "ops", Grants: p.Grants}}
			})
		},
		Keys: bare{}, Seats: bare{}, Audit: bare{}, TokenIDs: func() []string { return nil },
		ExternalBase: "https://crewlet.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err = api.Routes(mux); err != nil {
		t.Fatal(err)
	}
	key := uuid.Must(uuid.NewV7()).String()
	invite := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/iam/invitations", strings.NewReader(
			`{"email":"ada@example.com","seat":"ada-lovelace","grants":["admin"]}`))
		req.Header.Set(opkey.Header, key)
		req = req.WithContext(iam.WithPrincipal(t.Context(), iam.Principal{Login: iam.TokenLogin("ops"),
			Kind: iam.KindMachine, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}, ReauthAt: e.FleetTime().LapseIn(time.Hour)}))
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, req)
		return answer
	}

	if got := invite(); got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") == "" {
		t.Fatalf("an invitation the store didn't answer for = %d (Retry-After %q): %s, want 503 with one",
			got.Code, got.Header().Get("Retry-After"), got.Body)
	}
	silent.answers.Store(true)
	if got := invite(); got.Code != http.StatusCreated {
		t.Errorf("the same invitation once it answers = %d: %s, want 201", got.Code, got.Body)
	}
}
