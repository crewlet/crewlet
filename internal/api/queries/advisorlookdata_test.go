package queries_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// assignedModel is an Advisor's model no case runs, and lookPages documentation none reads.
type (
	assignedModel struct{ modelpass.Models }
	lookPages     struct{ modelpass.Docs }
)

// A LOOK IS HANDED ALL IT NAMES ITS CAUSES FROM: the company it is charged to, the reads it
// may ask, what the engine reads for it, and the documentation this build carries. Mutation:
// leave the documentation out, and a look says what a setting does from memory.
func TestALookIsHandedWhatItReads(t *testing.T) {
	t.Parallel()
	surface, _ := configSurface(t, companyDoc)
	docs := &lookPages{}
	s := queries.Sources{FleetTime: fleettime.New(nil, nil), Config: surface, AdvisorModel: assignedModel{}, EngineDocs: docs}
	look, ok := s.AdvisorDuty(nil, nil, nil).Look.(*modelpass.LookService)
	if !ok {
		t.Fatal("an Advisor with a model has no look")
	}
	findings := []advisor.Lookable{{Explainable: advisor.Explainable{ID: "f-1"}}}
	got, err := look.Read(t.Context(), time.Now().UTC(), findings)
	if err != nil {
		t.Fatal(err)
	}
	if got.Company == nil || got.Reads == nil || len(got.First) == 0 || len(got.Findings) != 1 || got.Docs != modelpass.Docs(docs) {
		t.Errorf("a look is handed %+v, want the company, its reads, its finding and the documentation", got)
	}
}
