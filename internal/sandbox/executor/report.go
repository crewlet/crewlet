package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// FindingsInstruction is the standing instruction requiring a durable report,
// the last part of the system text [finalSystem] composes, followed only by
// [withNoteInstruction]. A run's streamed final message can be lost when the
// process group dies, or never exist on a tool-only run, so Collect reads the
// run's result at a known path instead.
//
// It asks for a `Delivered:` line per branch pushed and pull or merge request
// opened ([deliveredRefs]), the only account the engine can read on any host:
// a pushed branch has no URL, and a scraped URL may be one the run only read.
// Pushes to the Gitlet repositories in native are left out: the engine reports
// them from its push record (sandbox.Result.Pushed), which the box cannot write.
func FindingsInstruction(findingsPath string, native []string) string {
	delivered := "- A line of its own for each branch you pushed and each pull or merge request you opened " +
		"yourself, like `Delivered: fix/retry-backoff` or `Delivered: https://git.example.com/acme/api/pull/42`, " +
		"with nothing else on it."
	if len(native) > 0 {
		delivered += " Your pushes to " + words.And(native) + " on Gitlet are reported for you: leave them out."
	}
	return strings.Join([]string{
		"\n## Before you finish: your report",
		"Write it to `" + findingsPath + "` before you end your turn, even if you also say it: this run's " +
			"result is read from that file.",
		"- What you did, what you verified (the tests you ran and their results) and what remains.",
		delivered,
	}, "\n")
}
