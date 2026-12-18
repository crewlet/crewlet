package artifactsdomain

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A COMMENT'S WAKE IS WRITTEN FOR A SEAT'S PIN OR NOT AT ALL (ADR-0109): every
// comment write checks its routing snapshot (checkNotify), and refuses a
// carrier whose pin no turn holds (types.WorkingFor.PinFault) while a good one
// passes. Mutation: drop the pin from checkNotify, and the faulty one is kept.
func TestACommentsWakeIsWrittenForASeatsPinOrNotAtAll(t *testing.T) {
	t.Parallel()
	faulty := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantAdmin}}
	pinned := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &[]iam.Grant{iam.GrantArtifacts}}
	if err := checkNotify(CommentNotify{WorkingFor: faulty}); !errors.Is(err, ErrInvalid) ||
		!errors.Is(err, types.ErrPinInvalid) {
		t.Errorf("a wake written for a faulty pin is checked as %v, want refused", err)
	}
	if err := checkNotify(CommentNotify{WorkingFor: pinned}); err != nil {
		t.Errorf("a wake written for a seat's pin is checked as %v, want kept", err)
	}
}
