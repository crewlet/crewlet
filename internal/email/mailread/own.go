package mailread

import (
	"slices"
	"strings"
)

// OwnWords parts [Message.Text] in what its writer says themselves and the words that they only
// quote or pass on: those of earlier messages and of files. THE SUBJECT IS THEIR OWN ONLY WHERE THE
// EMAIL GOES ON FROM NONE, since any other has it from there. answers is whether its header names
// one that it answers. In neither part are the names of files and the subject of an answer that
// quotes nothing, and a text alone has no heading.
//
// An earlier message is told as in the copy. So one that somebody pasted in, and that no mark of a
// mail program stands around, is among their own words.
func OwnWords(text string, answers bool) (own, others string) {
	const leftOut = "[...]" // in the place of what they quote between their own words
	var subject, mine, theirs []string
	goesOn, says, part := answers, false, &subject
	for line := range strings.SplitSeq(text, "\n") {
		remark, marked := strings.CutPrefix(line, markOpen)
		is := func(begins string) bool { return marked && strings.HasPrefix(remark, begins) }
		switch {
		case is("file "), is("cut, "):
			continue
		case is("text of file "):
			part = &theirs
		case is("message in file "), is("quoted"):
			part, goesOn = &theirs, true
		case is("text"):
			part = &mine
		case part == &mine && strings.HasPrefix(line, ">"):
			theirs, goesOn = append(theirs, line), true
			if line = leftOut; mine[len(mine)-1] == leftOut {
				continue
			}
		case part == &mine:
			says = says || line != ""
		}
		*part = append(*part, line)
	}
	if !says {
		mine = nil
	}
	if goesOn {
		if len(theirs) > 0 {
			theirs = slices.Concat(subject, theirs)
		}
		subject, mine = nil, mine[min(1, len(mine)):]
	}
	// Lines alone go from the ends: a blank before a quote sign says that nothing is quoted there.
	return strings.Trim(strings.Join(slices.Concat(subject, mine), "\n"), "\n"), strings.Trim(strings.Join(theirs, "\n"), "\n")
}
