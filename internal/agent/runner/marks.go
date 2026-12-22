package runner

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/tools/argval"
	"github.com/crewlet/crewlet/internal/words"
)

// marksArg is the argument a review's marks ride in.
const marksArg = "marks"

// readMarks is given, a review's marks as they were sent, as marks of steps,
// the list the reviewer was shown: one a step, the last it gave, in the list's
// order. And why each it leaves out could not be read.
//
// NEVER A REFUSAL: the decision they ride beside is taken by then, and a mark
// that sent it back would cost the turn a request, and past the review's few a
// whole round, over what is only evidence (ADR-2982).
func readMarks(given any, steps []runstep.Step) (marks []runstep.Mark, dropped []string) {
	if given == nil {
		return nil, nil
	}
	list, ok := argval.List(given)
	if !ok {
		return nil, []string{fmt.Sprintf("the marks are no list but a %T", given)}
	}
	byStep := map[int]runstep.Mark{}
	for i, v := range list {
		n, mark, err := readMark(v, steps)
		if err != nil {
			dropped = append(dropped, fmt.Sprintf("mark %d: %v", i+1, err))
			continue
		}
		byStep[n] = mark
	}
	for n := range steps {
		if mark, ok := byStep[n]; ok {
			marks = append(marks, mark)
		}
	}
	return marks, dropped
}

// readMark is one mark and which of steps it is of. Each value is read by the
// reader the call's own check reads by ([argval]), so a mark that check has
// nothing to say of is one this keeps. An error goes to the log, so it quotes
// none of what the model wrote.
func readMark(v any, steps []runstep.Step) (n int, _ runstep.Mark, _ error) {
	m, ok := argval.Object(v)
	if !ok {
		return 0, runstep.Mark{}, fmt.Errorf("not an object but a %T", v)
	}
	n, ok = argval.Whole(m["step"])
	if !ok || n < 1 || n > len(steps) {
		return 0, runstep.Mark{}, fmt.Errorf("its step is none of the %d the review was shown", len(steps))
	}
	said, _ := argval.String(m["cause"])
	cause := runstep.Cause(said)
	if !cause.Valid() {
		return 0, runstep.Mark{}, fmt.Errorf("its cause is not one of %s", words.Or(runstep.Causes))
	}
	why, _ := argval.String(m["why"])
	return n - 1, runstep.NewMark(steps[n-1], cause, why), nil
}
