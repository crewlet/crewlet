package artifacts

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// RuntimeContract is the page runtime contract this source builds: the one a
// page is published on unless its author pins another, and the one a host tells
// a page. The dashboard's source names it too (RUNTIME_CONTRACT), and
// internal/artifactupload's TestTheEngineAndTheDashboardNameOneContract holds
// the two together.
//
// A CONSTANT, NEVER THE NEWEST CONTRACT EMBEDDED: an engine built without its
// runtime still embeds the older ones, which are committed (package static), and
// would publish on one of those with nothing said.
const RuntimeContract = "1.0.0"

// RuntimeMissing says why an engine can't run a page on contract, one its binary
// does not hold, and what changes that: the words a page is refused in at its
// publish (internal/artifactupload), as it is opened (internal/artifactserve)
// and as a seat renders it. holdsOwn is whether the binary holds
// [RuntimeContract].
//
// EACH ANSWER HAS A REMEDY OF ITS OWN: an engine built without the runtime needs
// another build, and one older than the page, as a node is while an upgrade
// rolls through the fleet, needs that upgrade. No remedy exists for an older
// contract, which every engine since is held to carry (static/runtime_test.go).
func RuntimeMissing(contract string, holdsOwn bool) string {
	own, _ := ParseRelease(RuntimeContract)
	asked, exact := ParseRelease(contract)
	switch {
	case !exact:
		return fmt.Sprintf("%q is no page runtime contract, which is an exact version such as %s",
			contract, RuntimeContract)
	case !holdsOwn:
		// The runtime is build output no commit on main carries, so a plain
		// `go build` embeds none.
		return "this engine was built without the page runtime; an operator installs a release, " +
			"which carries it (an archive, the image `ghcr.io/crewlet/crewlet`, or `go install " +
			"github.com/crewlet/crewlet/cmd/crewlet@latest`), or builds the engine in a checkout " +
			"with `make crewlet`"
	case slices.Compare(asked[:], own[:]) > 0:
		return fmt.Sprintf("the page needs runtime contract %s and this engine runs up to %s; an "+
			"operator upgrades this node to a release that has it", contract, RuntimeContract)
	}
	return fmt.Sprintf("the page needs runtime contract %s, and this engine, whose own is %s, "+
		"does not carry it", contract, RuntimeContract)
}

// ParseRelease reads an exact version, three numbers with no leading zero, as a
// runtime contract and a kit release are both named, or answers false.
func ParseRelease(version string) ([3]int, bool) {
	parts := strings.Split(version, ".")
	var out [3]int
	if len(parts) != len(out) {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || strconv.Itoa(n) != p || n < 0 {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}
