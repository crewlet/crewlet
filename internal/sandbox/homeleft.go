package sandbox

import "slices"

// HomeLeft is what the clear before a job's launch found a killed run had left
// in its harness's home and could not take out or put back, because the box's
// record of it was lost (a run left a directory, link or fifo where the record
// is kept): the job's transcript says so ([RunHandle.HomeLeft],
// [LaunchRecord.HomeLeft]), and the clear guesses at nothing it cannot name.
type HomeLeft struct {
	// Harness is the runner whose run left it, as it names itself
	// ("muse-code"), at most [HomeLeftHarnessMaxBytes].
	Harness string `json:"harness"`

	// What is what of that harness's home may remain.
	What HomeLeftKind `json:"what"`
}

// HomeLeftKind is what of a harness's home a lost record leaves as a killed
// run wrote it.
type HomeLeftKind string

const (
	// HomeLeftServers is the MCP servers the run added to the home's settings,
	// beside the home's own.
	HomeLeftServers HomeLeftKind = "servers"

	// HomeLeftSettings is the home's own settings or configuration file, held
	// while the run's stood in its place: the run's may remain in it.
	HomeLeftSettings HomeLeftKind = "settings"

	// HomeLeftInstructions is the home's own instruction file, held while the
	// run's stood in its place: the run's may remain in it.
	HomeLeftInstructions HomeLeftKind = "instructions"

	// HomeLeftSkills is the copies of a checkout's skills the run put in the
	// home's skills directory: its list of them was lost.
	HomeLeftSkills HomeLeftKind = "skills"

	// HomeLeftHeld is the home's own settings as the run's launch held them,
	// set aside beside the live file, which stays as it stands: the run's
	// record of what it added there was lost, so nothing in it is taken out.
	HomeLeftHeld HomeLeftKind = "held"
)

// HomeLeftKinds is every [HomeLeftKind] this build names.
var HomeLeftKinds = []HomeLeftKind{HomeLeftServers, HomeLeftSettings, HomeLeftInstructions, HomeLeftSkills,
	HomeLeftHeld}

// Valid reports whether k is one this build names.
func (k HomeLeftKind) Valid() bool { return slices.Contains(HomeLeftKinds, k) }

const (
	// HomeLeftHarnessMaxBytes bounds [HomeLeft.Harness]: every runner's name
	// is a few words joined by `-`, well within it.
	HomeLeftHarnessMaxBytes = 32

	// HomeLeftHarnessesMax is the most runners a record names a [HomeLeft]
	// for, past the eleven the executor registers (a test holds the two).
	HomeLeftHarnessesMax = 16
)

// Valid reports whether h names a runner within its bound and a kind this
// build names.
func (h HomeLeft) Valid() bool {
	return h.Harness != "" && len(h.Harness) <= HomeLeftHarnessMaxBytes && h.What.Valid()
}

// homeLeftOnce is each valid pair of hs once, in the order first handed: what
// an attach writes, so the record holds at most every kind for every runner
// ([homeLeftRowBytes]).
func homeLeftOnce(hs []HomeLeft) []HomeLeft {
	var once []HomeLeft
	for _, h := range hs {
		if h.Valid() && !slices.Contains(once, h) && len(once) < HomeLeftHarnessesMax*len(HomeLeftKinds) {
			once = append(once, h)
		}
	}
	return once
}
