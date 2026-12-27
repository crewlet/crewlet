package kv

import (
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// ONE CHECK THAT DOESN'T DECODE HIDES NO OTHER in the list, and read by itself it is an
// error and not an absence, which would end its sign-in. Mutation: fail the list on it.
func TestACheckThatDoesntDecodeHidesNoOther(t *testing.T) {
	t.Parallel()
	_, nc := listeningServer(t)
	store := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx := t.Context()
	whole, _, err := store.CreateIssuerCheck(ctx, coord.IssuerCheck{ID: uuid.New(), Sealed: "sealed",
		Answered: fleettime.New(nil, nil).Proved()})
	if err != nil {
		t.Fatal(err)
	}
	odd := uuid.New()
	if _, err := store.issuerChecks.Put(ctx, coord.IssuerCheckKey(odd.String()), []byte(`{not json`)); err != nil {
		t.Fatal(err)
	}
	if all, err := store.ListIssuerChecks(ctx); err != nil || len(all) != 1 || all[0].ID != whole.ID {
		t.Errorf("listed %+v, %v, want the whole one", all, err)
	}
	if got, found, err := store.IssuerCheck(ctx, odd); err == nil {
		t.Errorf("the odd one reads %+v, %v, want an error", got, found)
	}
}
