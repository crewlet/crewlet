package artifactupload

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/memory"
)

// A RECORD OF ANOTHER FORMAT IS REFUSED, older or newer: a build that read an
// older record would hold no lease the older run took and run beside it, and
// an older build reading a newer one would read no claim at all
// ([recordVersion]). So in a rolling upgrade an upload is finished by one
// build or refused, never by two runs at once.
//
// Mutation: refuse only a newer format in readRecord, and the older record is
// read.
func TestARecordOfAnotherFormatIsRefused(t *testing.T) {
	t.Parallel()
	s := &Service{res: memory.NewFleet()}
	for _, v := range []int{recordVersion - 1, recordVersion + 1} {
		id := uuid.NewString()
		raw := fmt.Appendf(nil, `{"v":%d,"id":%q,"principal":"ada","purpose":"publish","state":"open","files":[]}`, v, id)
		if _, err := s.res.SwapUploadRecord(t.Context(), id, raw, 0); err != nil {
			t.Fatal(err)
		}
		var other *OtherBuildRecord
		if r, _, err := s.readRecord(t.Context(), id); !errors.As(err, &other) {
			t.Errorf("a record of format %d was read as %+v, %v; want it refused as another build's", v, r, err)
		}
	}
	id := uuid.NewString()
	if _, err := s.writeRecord(t.Context(), &record{ID: id, Principal: "ada", Purpose: purposePublish,
		State: stateOpen}, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.readRecord(t.Context(), id); err != nil {
		t.Fatalf("a record of this build's own format was refused: %v", err)
	}
}
