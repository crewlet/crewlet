package types

import (
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD HEARS A ROW'S ANNOUNCED WRITE BY THE TYPE THE ENGINE PUBLISHES
// IT AS: spelled otherwise there, an open trace never asks for its turn again
// as a hold's record is written, and shows the hold only at its next read.
//
// Mutation: spell contract/wire.ts's RECORDED_EVENT_TYPE otherwise, or rename
// the type, and this names it.
func TestTheDashboardHearsARowsAnnouncedWrite(t *testing.T) {
	t.Parallel()
	got, err := clientsource.Scalar(clientsource.Tree(t), "RECORDED_EVENT_TYPE")
	if err != nil {
		t.Fatal(err)
	}
	if want := (EventRecorded{}).EventType(); got != want {
		t.Errorf("contract/wire.ts's RECORDED_EVENT_TYPE is %q and a row's announced write is published as %q",
			got, want)
	}
}
