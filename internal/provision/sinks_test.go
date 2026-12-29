package provision_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/provision"
	"github.com/crewlet/crewlet/internal/secrets"
)

// fleetStore is the company's secret store, as a sink writing it directly
// sees it: the fleet's, on a coordination store, under a keyring of its own.
func fleetStore(t *testing.T) *fleetsecrets.Store {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	cipher, err := secrets.NewCipher(secrets.Keyring{
		ActiveID: "k1", Keys: map[string][]byte{"k1": key},
	})
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return fleetsecrets.New(coordmem.NewFleet(), cipher)
}

// runFor is the party a run is for: a person through their own machine token,
// so each part of what a sealed row records is distinct.
var runFor = secrets.Author{Name: "jane.doe", Kind: "operator",
	OperatorID: "pat:0192f00d-0000-7000-8000-00000000000a"}

// A MINTED CREDENTIAL RECORDS THE PARTY THE RUN WAS FOR, whole, and says it
// was minted: an operator listing their secrets months later reads who
// connected the integration and through what. Mutation: record the name
// alone and the credential half fails.
func TestAMintedCredentialRecordsWhoTheRunWasFor(t *testing.T) {
	t.Parallel()
	values := fleetStore(t)
	if err := provision.NewSecretStoreSink(values, runFor).Record(t.Context(),
		"GL_BOT_TOKEN", "glpat-minted"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	rows, err := values.List(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v (%v)", rows, err)
	}
	got := secrets.Author{Name: rows[0].UpdatedBy, Kind: rows[0].UpdatedByKind,
		OperatorID: rows[0].OperatorID}
	if got != runFor || rows[0].Source != secrets.SourceProvision {
		t.Errorf("the row records %+v from %q, want %+v from %q", got,
			rows[0].Source, runFor, secrets.SourceProvision)
	}
}

// A RECORDED CREDENTIAL IS DURABLE BEFORE Record RETURNS. Buffering to a
// flush opens a window where a token exists at the third-party app and
// nowhere else: a crash there leaves it live, unrecorded, and nobody knows to
// revoke it.
func TestARecordedCredentialIsDurableImmediately(t *testing.T) {
	t.Parallel()
	values := fleetStore(t)
	sink := provision.NewSecretStoreSink(values, runFor)
	if err := sink.Record(t.Context(), "GITLAB_TOKEN_SWE", "glpat-abc"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// READ BEFORE FLUSH, deliberately.
	if got, err := values.Get(t.Context(), "GITLAB_TOKEN_SWE"); err != nil || got != "glpat-abc" {
		t.Fatalf("before Flush the value is %q (%v), want it already durable", got, err)
	}
	if err := sink.Flush(t.Context()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

// unreadableValues is a secret store that cannot be read.
type unreadableValues struct{ provision.SecretStore }

func (unreadableValues) Get(context.Context, string) (string, error) {
	return "", errors.New("the store is unreachable")
}

// A STORE THAT COULD NOT SAY IS NOT ONE THAT HOLDS NOTHING: a caller mints
// over a value it is told is missing, which revokes the one every agent uses.
// Mutation: answer a failed read as absent and the last case fails.
func TestAReadBackTellsNothingHeldFromAStoreThatCouldNotSay(t *testing.T) {
	t.Parallel()
	values := fleetStore(t)
	sink := provision.NewSecretStoreSink(values, runFor)
	if err := sink.Record(t.Context(), "TOKEN", " held\n"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if got, ok, err := sink.Value(t.Context(), "TOKEN"); got != "held" || !ok || err != nil {
		t.Errorf("a held value read back as (%q, %v, %v)", got, ok, err)
	}
	if got, ok, err := sink.Value(t.Context(), "NOTHING"); got != "" || ok || err != nil {
		t.Errorf("a name nothing holds read back as (%q, %v, %v)", got, ok, err)
	}
	lost := provision.NewSecretStoreSink(unreadableValues{}, runFor)
	if _, ok, err := lost.Value(t.Context(), "TOKEN"); ok || err == nil {
		t.Errorf("an unreadable store answered (%v, %v), want its error", ok, err)
	}
}

// refusingValues is a secret store that will not delete.
type refusingValues struct{ provision.SecretStore }

func (refusingValues) Unset(context.Context, string) (bool, error) {
	return false, errors.New("the store is unreachable")
}

// FORGETTING IS NOT BEST EFFORT. A teardown deleted the accounts, and these
// values are dead; its caller runs INSIDE the vendor step, before the block is
// dropped. So a failure has to be returned: it holds the surface in PhaseDisconnecting and the next tick
// tries again. Swallowed, the block drops with the credentials still sealed
// and the retry that would have caught it never runs.
func TestForgettingReportsWhatItCouldNotDelete(t *testing.T) {
	t.Parallel()
	sink := provision.NewSecretStoreSink(refusingValues{}, runFor)

	err := sink.Forget(t.Context(), "SRE_GITLAB_TOKEN", "SRE_GITLAB_EMAIL")

	if err == nil {
		t.Fatal("a refused deletion was swallowed, so the disconnect finishes " +
			"with the credentials still sealed and still resolving")
	}
	// THE NAMES, so an operator can finish by hand. Without them the message
	// says something went wrong and not what is still live.
	for _, name := range []string{"SRE_GITLAB_TOKEN", "SRE_GITLAB_EMAIL"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("Forget = %v, which does not name %s", err, name)
		}
	}
}
