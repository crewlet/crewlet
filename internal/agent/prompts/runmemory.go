package prompts

// runMemoryHeading opens what a brief says of the memory its run was laid:
// beside "## Your memory", which reads the same for every run of the seat, so
// what is the run's own goes in the half of the prompt allowed to move.
const runMemoryHeading = "## Your memory in this run"

// MemoryOfRun is that section for a run on project, "" for one on none: the name
// a note about its project alone is labelled with. Unsorted says an index of the
// seat's holds more than its notes' lines, so its order stood: said, or one
// heading would switch the order off for good with nobody the wiser.
func MemoryOfRun(project string, unsorted bool) string {
	text := runMemoryHeading + "\nThis run belongs to no project: name none in a note, unless the note itself is about one."
	if project != "" {
		text = runMemoryHeading + "\nThis run's project is `" + project + "`: the name for a note about this project alone."
	}
	if unsorted {
		text += "\nA `MEMORY.md` of yours could not be sorted for this run: it has a heading or other text between " +
			"its lines, or names a note twice. With one line per note and nothing between them, the next run gets it sorted."
	}
	return text
}
