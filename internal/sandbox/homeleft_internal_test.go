package sandbox

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
)

// WHAT A CLEAR LEFT IN A HOME REACHES THE JOB'S COLLECTION, each kind this
// build names once: the attach writes the launch's [RunHandle.HomeLeft] onto
// the job's record, and every later read of the job is handed it from there,
// so the node that collects the job says it in the transcript whichever node
// launched it. A pair repeated, a kind no build names, or a runner's name
// empty or past its bound, is not written.
//
// Mutations, each red: drop it at the attach; drop it from Handle; write it
// as handed.
func TestWhatAClearLeftInAHomeReachesTheJobsCollection(t *testing.T) {
	t.Parallel()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	if _, err := store.BeginLaunch(t.Context(), PendingRun{TurnID: "t1", AgentHandle: "swe"}, Fence{}); err != nil {
		t.Fatal(err)
	}
	settings, servers := HomeLeft{Harness: "muse-code", What: HomeLeftSettings}, HomeLeft{Harness: "kimi-code",
		What: HomeLeftServers}
	handed := []HomeLeft{settings, {Harness: "muse-code", What: "unnamed"}, servers, settings, {What: HomeLeftServers},
		{Harness: strings.Repeat("x", HomeLeftHarnessMaxBytes+1), What: HomeLeftServers}}
	if err := store.AttachSandbox(t.Context(), "t1", BoxRef{SandboxID: "box-1", CommandID: "cmd-1",
		HomeLeft: handed}, Fence{}); err != nil {
		t.Fatal(err)
	}
	run, _, err := store.Get(t.Context(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := run.Handle().HomeLeft, []HomeLeft{settings, servers}; !slices.Equal(got, want) {
		t.Errorf("the job's handle says the clear left %q, want %q", got, want)
	}
}

// WHAT A CLEAR LEFT IN A HOME FITS THE FIGURE MOVED OUT FOR IT: every kind
// this build names, once, as an attach writes them, weighs no more than
// homeLeftRowBytes.
//
// Mutation: let the attach write a pair twice, or past every kind for
// HomeLeftHarnessesMax runners, or lower homeLeftRowBytes, and this goes red.
func TestWhatAClearLeftInAHomeFitsItsFigure(t *testing.T) {
	t.Parallel()
	run := worstRow(t)
	without := run
	without.Launch.HomeLeft = nil
	weight := encoded(t, run) - encoded(t, without)
	t.Logf("what a clear left in a home weighs %d of its %d", weight, homeLeftRowBytes)
	if weight == 0 || weight > homeLeftRowBytes {
		t.Errorf("what a clear left in a home weighs %d, past the %d moved out for it, or nothing", weight,
			homeLeftRowBytes)
	}
}

// AN OLDER BUILD'S WRITE KEEPS WHAT A CLEAR LEFT IN A HOME: a fleet
// mid-upgrade rewrites the job's record on a build that does not know the
// field, and the collecting node on this build still says it.
//
// Mutation: tag the field `json:"-"`, and this goes red.
func TestAnOlderBuildsWriteKeepsWhatAClearLeftInAHome(t *testing.T) {
	t.Parallel()
	carriedByAnOlderBuild(t, reflect.TypeFor[LaunchRecord](), []string{"home_left"},
		LaunchRecord{HomeLeft: []HomeLeft{{Harness: "kimi-code", What: HomeLeftServers}}}, func(raw []byte) any {
			var back LaunchRecord
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatal(err)
			}
			return back.HomeLeft
		})
}
