package prompts

// runMemoryHeading opens what a brief says of the memory its run was laid:
// beside "## Your memory", which reads the same for every run of the seat, so
// what is the run's own goes in the half of the prompt allowed to move.
const runMemoryHeading = "## Your memory in this run"

// RunMemory is what a launch laid its run's memory for.
type RunMemory struct {
	// Project is the name a note about the run's project alone is labelled with,
	// "" for a run on none; Unnamed is one on a project whose name a brief
	// cannot give, which it says nothing of.
	Project string
	Unnamed bool

	// Unsorted is that an index of the seat's holds more than its notes' lines, so
	// its order stood: said, or one heading would switch the order off for good
	// with nobody the wiser.
	Unsorted bool
}

// MemoryOfRun is the brief's section for a run laid m, "" where it says nothing.
func MemoryOfRun(m RunMemory) string {
	var text string
	switch {
	case m.Project != "":
		text = "\nThis run's project is `" + m.Project + "`: the name for a note about this project alone."
	case !m.Unnamed:
		text = "\nThis run belongs to no project. Leave `project:` out of its notes, unless a note is about one."
	}
	if m.Unsorted {
		text += "\nA `MEMORY.md` of yours could not be sorted for this run: it has a heading or other text between " +
			"its lines, or lines at different depths. With one line per note and nothing between them, the next " +
			"run gets it sorted."
	}
	if text == "" {
		return ""
	}
	return runMemoryHeading + text
}
