package queries_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// assignedModel is an Advisor's model no case runs, lookPages documentation none reads and
// lookTree source none reads.
type (
	assignedModel struct{ modelpass.Models }
	lookPages     struct{ modelpass.Docs }
	lookTree      struct{ modelpass.Source }
)

// A LOOK IS HANDED ALL IT NAMES ITS CAUSES FROM: the company it is charged to, the reads it
// may ask, what the engine reads for it, and the documentation and the source of this build.
// Mutations: leave either of the last two out, and a look says what the engine does from
// memory.
func TestALookIsHandedWhatItReads(t *testing.T) {
	t.Parallel()
	surface, _ := configSurface(t, companyDoc)
	docs, source := &lookPages{}, &lookTree{}
	s := queries.Sources{FleetTime: fleettime.New(nil, nil), Config: surface, AdvisorModel: assignedModel{}, EngineDocs: docs,
		EngineSource: source}
	look, ok := s.AdvisorDuty(nil, nil, nil, nil).Look.(*modelpass.LookService)
	if !ok {
		t.Fatal("an Advisor with a model has no look")
	}
	findings := []advisor.Lookable{{Explainable: advisor.Explainable{ID: "f-1"}}}
	got, err := look.Read(t.Context(), time.Now().UTC(), findings)
	if err != nil {
		t.Fatal(err)
	}
	if got.Company == nil || got.Reads == nil || len(got.First) == 0 || len(got.Findings) != 1 || got.Docs != modelpass.Docs(docs) ||
		got.Source != modelpass.Source(source) {
		t.Errorf("a look is handed %+v, want the company, its reads, its finding, the documentation and the source", got)
	}
}

// A LOOK MAY NAME EVERY SERVER THAT IS ALIVE, and one a finding of its own is about, which may
// be gone. Where nobody can say which are alive it goes on without them, since that may be
// what it looks into. Mutations: leave out the one that is gone; end the look with the store.
func TestALookMayNameTheServersItIsAbout(t *testing.T) {
	t.Parallel()
	surface, _ := configSurface(t, companyDoc)
	backend := coordmemory.New()
	for _, node := range []string{"data-1", "data-2"} {
		presentWith(t, backend, node, coord.NodeStatus{})
	}
	about := func(kind advisor.SubjectKind, name string) advisor.Lookable {
		return advisor.Lookable{Explainable: advisor.Explainable{ID: name}, Subject: advisor.Subject{Kind: kind, Name: name}}
	}
	findings := []advisor.Lookable{about(advisor.SubjectNode, "data-9"), about(advisor.SubjectNode, "data-1"),
		about(advisor.SubjectAlarm, "apply_lag")}
	for name, tc := range map[string]struct {
		store coord.Backend
		want  []string
	}{
		"the store answers":          {backend, []string{"data-1", "data-2", "data-9"}},
		"the store does not answer":  {unreadableLeases{backend}, []string{"data-1", "data-9"}},
		"a node with no fleet store": {nil, []string{"data-1", "data-9"}},
	} {
		s := queries.Sources{FleetTime: fleettime.New(nil, nil), Config: surface, AdvisorModel: assignedModel{}, Coord: tc.store}
		got, err := s.AdvisorDuty(nil, nil, nil, nil).Look.(*modelpass.LookService).Read(t.Context(), time.Now().UTC(), findings)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if servers := slices.Sorted(slices.Values(got.Servers)); !slices.Equal(servers, tc.want) {
			t.Errorf("%s: a look may name %v, want %v", name, servers, tc.want)
		}
	}
}
