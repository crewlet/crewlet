package executor

import "strings"

// openCodeReads reports whether what this build reads of an OpenCode session
// (its count, its newest summary, the calls it holds), of where a box compacts
// one, and its save beside a running server is read of release's: the box's word
// on its harness, blanks trimmed. THE FLOOR AND EVERY LATER RELEASE
// ([OpenCode.releases]), never a list of them, which each release would leave
// behind. WHAT A RELEASE WRITES ANEW IS TOLD BY ITS FORM: an export that holds a
// message, a status or a usage this build does not know is no count
// ([openCodeCountReading]) and no reading ([openCodeHoldingsWalk]), each saying
// so. The package doc ("The OpenCode releases the count reads") has what no form
// tells, and what holds it.
func openCodeReads(release string) bool {
	ok, _ := OpenCode{}.releases().inPlace(strings.TrimSpace(release))
	return ok
}
