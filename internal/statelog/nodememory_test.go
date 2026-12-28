package statelog_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// THE REMEDY GIVES THE NODE'S OWN FIGURES, AND THE REFERENCE GIVES NONE. What
// a Gitlet node keeps differs by its memory and what it runs, so a figure
// printed for every node is wrong on most: the alarm says this node's, leaving
// out a line it does not keep, and the reference and the woken seat's prompt
// say the table's words alone.
//
// Mutation: drop onNode from the rule, print a zero line, or have Describe
// evaluate the rule.
func TestTheMaintenanceRemedyGivesTheNodesOwnMemory(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	refused := statelog.Reading{CodeMaintenanceRefused: 1, CodeMaintenanceLargest: 1}
	remedy := func(r statelog.Reading) string {
		t.Helper()
		for _, a := range statelog.Evaluate(r) {
			if a.Kind == statelog.KindCodeMaintenanceRefused {
				return a.Remedy
			}
		}
		t.Fatalf("%s did not fire over %+v", statelog.KindCodeMaintenanceRefused, r)
		return ""
	}
	_, table, ok := statelog.Describe(statelog.KindCodeMaintenanceRefused)
	if !ok {
		t.Fatalf("the table has no %s", statelog.KindCodeMaintenanceRefused)
	}
	if got := remedy(refused); got != table {
		t.Errorf("a node that divided no memory says %q, want the table's words alone", got)
	}

	sized := refused
	sized.NodeMemory = statelog.NodeMemory{Memory: 8192 * mib, Runtime: 167 * mib, Answers: 284 * mib,
		PageCache: 512 * mib, ReadLane: 256 * mib, Transfers: 4, PerTransfer: 224 * mib, Floor: 375 * mib,
		Needed: 2100 * mib}
	want := table + " When it started, this node had 8.0 GiB of memory and set aside 167.0 MiB for the Go " +
		"runtime's pools and buffers, 284.0 MiB for the answers in flight, 512.0 MiB for the store's page cache, " +
		"256.0 MiB for its read lane, 224.0 MiB for each of its 4 transfers and 375.0 MiB for its background " +
		"work's floor; what was left serves git and adds to the background work. It needs at least 2.1 GiB to " +
		"keep that floor."
	if got := remedy(sized); got != want {
		t.Errorf("the remedy is\n%q\nwant\n%q", got, want)
	}

	sized.NodeMemory.Boxes, sized.NodeMemory.Rebuild = 900*mib, 64*mib
	for _, line := range []string{"900.0 MiB for its boxes' runs", "64.0 MiB for its boxes' session rebuilds"} {
		if got := remedy(sized); !strings.Contains(got, line) {
			t.Errorf("the remedy of a node hosting boxes does not say %q: %s", line, got)
		}
	}
	sized.NodeMemory.Parent = 10 * mib
	if got, line := remedy(sized), "10.0 MiB for the engine's parent process"; !strings.Contains(got, line) {
		t.Errorf("the remedy of a node whose engine has a parent does not say %q: %s", line, got)
	}
	sized.NodeMemory.Programs = 1024 * mib
	if got, line := remedy(sized), "1.0 GiB for its modules' programs"; !strings.Contains(got, line) {
		t.Errorf("the remedy of a node that runs modules' programs does not say %q: %s", line, got)
	}
	sized.NodeMemory.Assistant = 512 * mib
	if got, line := remedy(sized), "512.0 MiB for Ask Crewlet's box"; !strings.Contains(got, line) {
		t.Errorf("the remedy of a node that answers questions from a box does not say %q: %s", line, got)
	}
	sized.NodeMemory.Email = 3360 * mib
	if got, line := remedy(sized), "3.3 GiB for the agents' email"; !strings.Contains(got, line) {
		t.Errorf("the remedy of a mail server does not say %q: %s", line, got)
	}
	if reference := statelog.AlarmReference(); strings.Contains(reference, "When it started, this node had") {
		t.Error("the alarm reference prints one node's memory")
	}
}
