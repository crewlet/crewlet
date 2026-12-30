package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
)

// A status survives the round trip through the real coordination twin with
// every field the API renders intact. A phase that came back empty would
// render as an integration nobody has ever looked at.
func TestCoordStoreRoundTrip(t *testing.T) {
	store := newCoordStore(t, memory.NewFleet())
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	want := State{
		Kind: "wiki",
		Report: Report{
			Phase: PhaseDegraded, Actor: ActorAdmin,
			Detail: "ceo needs maintainer on api-gateway", ActionURL: "https://example.com/x",
		},
		Findings:      []Finding{{Kind: FindingGrantShort, Subject: "ceo", Detail: "needs maintainer"}},
		Outcome:       OutcomeBlocked,
		Attempts:      3,
		LastError:     "wiki: 502 from the instance",
		LastAttemptAt: now,
		SettledAt:     now.Add(-time.Hour),
		NextAttemptAt: now.Add(time.Minute),
		// WHO ASKED FOR A DISCONNECT, which the teardown's writes are
		// recorded under on whichever node carries it out — so it has to
		// survive the store the two nodes share.
		RequestedBy: Requester{Name: "ana.admin", Kind: iam.ActorOperator,
			OperatorID: "pat:0192f00d-0000-7000-8000-00000000000a"},
	}
	if err := store.RecordPass(ctx, want); err != nil {
		t.Fatalf("RecordPass: %v", err)
	}

	rows, err := store.LoadIntegrationsWithFindings(ctx)
	if err != nil {
		t.Fatalf("LoadIntegrationsWithFindings: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("read back %d rows, want 1", len(rows))
	}
	got := rows[0]
	switch {
	case got.Kind != want.Kind:
		t.Errorf("kind is %q, want %q", got.Kind, want.Kind)
	case got.Report != want.Report:
		t.Errorf("report is %+v, want %+v", got.Report, want.Report)
	case got.Outcome != want.Outcome:
		t.Errorf("outcome is %q, want %q", got.Outcome, want.Outcome)
	case got.Attempts != want.Attempts:
		t.Errorf("attempts is %d, want %d", got.Attempts, want.Attempts)
	case got.LastError != want.LastError:
		t.Errorf("last error is %q, want %q", got.LastError, want.LastError)
	case len(got.Findings) != 1 || !got.Findings[0].Same(want.Findings[0]):
		t.Errorf("findings are %+v, want %+v", got.Findings, want.Findings)
	case !got.LastAttemptAt.Equal(want.LastAttemptAt):
		t.Errorf("last attempt is %s, want %s", got.LastAttemptAt, want.LastAttemptAt)
	case !got.SettledAt.Equal(want.SettledAt):
		t.Errorf("settled at is %s, want %s", got.SettledAt, want.SettledAt)
	case !got.NextAttemptAt.Equal(want.NextAttemptAt):
		t.Errorf("next attempt is %s, want %s", got.NextAttemptAt, want.NextAttemptAt)
	case got.RequestedBy != want.RequestedBy:
		t.Errorf("requested by %+v, want %+v", got.RequestedBy, want.RequestedBy)
	}
}

// A status this build cannot decode does not stop every other surface from
// being reconciled. It is dropped, the loop reads that surface as never
// reconciled, and the next pass overwrites it.
func TestCoordStoreSkipsAnUndecodableStatus(t *testing.T) {
	fleet := memory.NewFleet()
	ctx := context.Background()
	if _, err := fleet.PutIntegrationStatus(ctx, "wiki", []byte("{not json"), 0); err != nil {
		t.Fatalf("PutIntegrationStatus: %v", err)
	}
	store := newCoordStore(t, fleet)
	if err := store.SaveIntegration(ctx, State{Kind: "desk", Report: Ready()}); err != nil {
		t.Fatalf("SaveIntegration: %v", err)
	}

	rows, err := store.LoadIntegrations(ctx)
	if err != nil {
		t.Fatalf("LoadIntegrations: %v", err)
	}
	if len(rows) != 1 || rows[0].Kind != "desk" {
		t.Fatalf("read back %+v, want only the desk's row", rows)
	}
}

// The key the value was looked up by names the surface, not the field inside
// the document. Trusting the field would let a status written under the wrong
// key rename another surface's row.
func TestCoordStoreTrustsTheKeyOverTheDocument(t *testing.T) {
	fleet := memory.NewFleet()
	ctx := context.Background()
	if _, err := fleet.PutIntegrationStatus(ctx, "desk", []byte(`{"kind":"wiki"}`), 0); err != nil {
		t.Fatalf("PutIntegrationStatus: %v", err)
	}

	rows, err := newCoordStore(t, fleet).LoadIntegrations(ctx)
	if err != nil {
		t.Fatalf("LoadIntegrations: %v", err)
	}
	if len(rows) != 1 || rows[0].Kind != "desk" {
		t.Fatalf("read back %+v, want the row named by its key", rows)
	}
}

// A store that cannot be reached raises rather than answering empty. An empty
// answer reads as "no surface has ever been reconciled", which sends the loop
// to re-provision a company it cannot currently see.
func TestCoordStoreRaisesOnAnUnreachableStore(t *testing.T) {
	_, err := newCoordStore(t, brokenStatuses{}).LoadIntegrations(context.Background())
	if err == nil {
		t.Fatal("an unreachable store answered with no error")
	}
}

// A surface with no name is refused rather than written under an empty key,
// where nothing would ever read it back.
func TestCoordStoreRefusesAnUnnamedSurface(t *testing.T) {
	err := newCoordStore(t, memory.NewFleet()).SaveIntegration(context.Background(), State{})
	if err == nil {
		t.Fatal("a status with no surface was accepted")
	}
}

type brokenStatuses struct{}

func (brokenStatuses) IntegrationStatuses(context.Context) (map[string][]byte, error) {
	return nil, errors.New("the coordination store could not be reached")
}
func (brokenStatuses) IntegrationStatus(context.Context, string) ([]byte, uint64, error) {
	return nil, 0, errors.New("the coordination store could not be reached")
}
func (brokenStatuses) IntegrationFindings(context.Context) (map[string][]byte, error) {
	return nil, errors.New("the coordination store could not be reached")
}
func (brokenStatuses) IntegrationFindingsOf(context.Context, string) ([]byte, bool, error) {
	return nil, false, errors.New("the coordination store could not be reached")
}
func (brokenStatuses) PutIntegrationStatus(context.Context, string, []byte, uint64) (bool, error) {
	return true, nil
}
func (brokenStatuses) RecordIntegrationPass(context.Context, string, []byte, []byte, uint64) (bool, error) {
	return true, nil
}
func (brokenStatuses) DeleteIntegrationStatus(context.Context, string) error { return nil }

// newCoordStore builds a store, failing the test rather than the tick.
func newCoordStore(t *testing.T, statuses coord.Integrations) *CoordStore {
	t.Helper()
	store, err := NewCoordStore(statuses)
	if err != nil {
		t.Fatalf("NewCoordStore: %v", err)
	}
	return store
}

// A nil backend is refused at construction. Wrapped, it would be a non-nil
// *CoordStore holding a nil interface, which satisfies Store, which New then
// accepts, and the failure lands on the first tick inside a detached
// goroutine as a nil dereference that takes the process down.
func TestCoordStoreRefusesANilBackend(t *testing.T) {
	if _, err := NewCoordStore(nil); err == nil {
		t.Fatal("a nil coordination backend was wrapped rather than refused")
	}
}

// A STATUS IS WRITTEN OVER THE ONE THAT WAS READ, or not at all: one taken away while its pass ran
// was of a connection that ended. One nobody can read is still written over.
func TestAStatusIsWrittenOverTheOneRead(t *testing.T) {
	t.Parallel()
	fleet := memory.NewFleet()
	store, ctx := newCoordStore(t, fleet), t.Context()
	load := func() State {
		t.Helper()
		state, _, err := store.LoadIntegration(ctx, "wiki")
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	record := func(when string, state State, want error) {
		t.Helper()
		if err := store.RecordPass(ctx, state); !errors.Is(err, want) {
			t.Errorf("%s: a pass says %v, want %v", when, err, want)
		}
		if want == nil {
			return
		}
		if err := store.SaveIntegration(ctx, state); !errors.Is(err, want) {
			t.Errorf("%s: a status says %v, want %v", when, err, want)
		}
	}
	early := load()
	if err := store.ForgetIntegration(ctx, "wiki"); err != nil {
		t.Fatal(err)
	}
	record("nothing recorded, and that taken away", early, ErrMoved)
	first := load()
	record("the first", first, nil)
	record("read before the first", first, ErrMoved)
	read := load()
	if err := store.ForgetIntegration(ctx, "wiki"); err != nil {
		t.Fatal(err)
	}
	record("taken away since", read, ErrMoved)
	if _, err := fleet.PutIntegrationStatus(ctx, "wiki", []byte("{not json"), load().Version); err != nil {
		t.Fatal(err)
	}
	record("one nobody can read", load(), nil)
}
