package coord_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// A RUNNER LEASE COUNTS ON ITS CLASS'S ONE COUNTER, for the taker's reason:
// every process start claims one, never leased again once the process ends,
// and a counter per process would keep a record per start for the life of the
// deployment.
//
// Mutation: drop ClassAssistantRunner from coord.CounterResource, red.
func TestARunnerLeaseCountsOnItsClassCounter(t *testing.T) {
	t.Parallel()
	for _, incarnation := range []string{"node-a:boot-1", "node-a:boot-2", "node-b:boot-1"} {
		resource := coord.AssistantRunnerResource(incarnation)
		if got := coord.CounterResource(resource); got != string(coord.ClassAssistantRunner) {
			t.Errorf("%s counts on %q, want its class's %q", resource, got, coord.ClassAssistantRunner)
		}
		if name, ok := coord.ClassAssistantRunner.Name(resource); !ok || name != incarnation {
			t.Errorf("%s names %q, %v; want the incarnation whole", resource, name, ok)
		}
		if err := coord.CheckResource(resource); err != nil {
			t.Errorf("%s is no resource a store keys: %v", resource, err)
		}
	}
}
