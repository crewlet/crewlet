package coord_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// AN UPLOAD'S LEASES COUNT ON THEIR CLASS'S ONE COUNTER, for the taker's
// reason: an upload is never leased again once it ends, and a counter per
// upload would leave a record per upload in the ageless epochs bucket for the
// life of the deployment.
//
// Mutation: drop either class from coord.CounterResource, and each upload
// counts on its own.
func TestAnUploadsLeasesCountOnTheirClassCounters(t *testing.T) {
	t.Parallel()
	for _, upload := range []string{uuid.NewString(), uuid.NewString()} {
		for resource, class := range map[string]coord.Class{
			coord.UploadFinalizeResource(upload): coord.ClassUploadFinalize,
			coord.UploadWindowResource(upload):   coord.ClassUploadWindow,
		} {
			if got := coord.CounterResource(resource); got != string(class) {
				t.Errorf("%s counts on %q, want its class's %q", resource, got, class)
			}
			if err := coord.CheckResource(resource); err != nil {
				t.Errorf("%s is no resource a store keys: %v", resource, err)
			}
		}
	}
}
