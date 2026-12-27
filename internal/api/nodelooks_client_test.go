package api_test

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/selfprofile"
)

// A NODE'S PAGE READS EXACTLY WHAT THE NODE SAYS OF ITSELF: each interface member for member, and each closed set value
// for value, both ways. An owner or a thing left unseen that the page doesn't know is one that it says nothing of.
//
// Mutations, each red: rename a field on one side alone; declare one that the engine leaves out as always there; add an
// owner or a level to the engine alone.
func TestTheDashboardReadsExactlyWhatANodeSaysOfItself(t *testing.T) {
	t.Parallel()
	heldBothWays(t, "NodeLogAnswer", reflect.TypeFor[queries.NodeLog](), 9)
	heldBothWays(t, "NodeLogName", reflect.TypeFor[nodelog.Name](), 6)
	heldBothWays(t, "NodeLogLine", reflect.TypeFor[nodelog.Line](), 7)

	heldBothWays(t, "NodeProgramsAnswer", reflect.TypeFor[queries.NodePrograms](), 9)
	heldBothWays(t, "NodeProgram", reflect.TypeFor[machine.Program](), 15)
	heldBothWays(t, "NodeProgramsRest", reflect.TypeFor[machine.Rest](), 4)
	heldBothWays(t, "MachineCPU", reflect.TypeFor[machine.CPU](), 6)
	heldBothWays(t, "MachineMemory", reflect.TypeFor[machine.Memory](), 6)
	heldBothWays(t, "MachinePressure", reflect.TypeFor[machine.Pressure](), 3)
	heldBothWays(t, "MachineShare", reflect.TypeFor[machine.Share](), 2)

	heldBothWays(t, "NodeProfileAnswer", reflect.TypeFor[queries.NodeProfile](), 12)
	heldBothWays(t, "ProfilePlace", reflect.TypeFor[selfprofile.Path](), 3)
	heldBothWays(t, "ProfileBusy", reflect.TypeFor[selfprofile.Busy](), 4)
	heldBothWays(t, "ProfileWaits", reflect.TypeFor[selfprofile.Waits](), 2)
	heldBothWays(t, "ProfileLocks", reflect.TypeFor[selfprofile.Locks](), 2)
	heldBothWays(t, "ProfileHeld", reflect.TypeFor[selfprofile.Held](), 4)
	heldBothWays(t, "ProfileGoroutines", reflect.TypeFor[selfprofile.Goroutines](), 3)
	heldBothWays(t, "ProfileWaiting", reflect.TypeFor[selfprofile.Waiting](), 6)
	heldBothWays(t, "ProfileMemory", reflect.TypeFor[selfprofile.Memory](), 7)
	heldBothWays(t, "ProfileHolding", reflect.TypeFor[selfprofile.Holding](), 4)

	tree := clientsource.Tree(t)
	holdStrings(t, tree, "NODE_LOG_LEVELS", backendNames(nodelog.Levels), "level of a line")
	holdStrings(t, tree, "PROGRAM_OWNERS", backendNames(machine.Owners), "owner of a program")
	holdStrings(t, tree, "PROGRAMS_UNSEEN", backendNames(machine.EveryUnseen), "thing left unseen")
}
