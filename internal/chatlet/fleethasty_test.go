package chatlet_test

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/statelog"
)

// readmitsAtOnce is on's operator, who evicted gone, re-anchored on, and readmits gone BEFORE IT TOOK ANYBODY'S SNAPSHOT. That is
// refused, and from there they do what the refusal says and nothing else: its first way, or its second where they keep what gone
// holds. It answers all they were told.
func (w *fleetWorld) readmitsAtOnce(on, gone *fleetNode, keep bool) (told string, err error) {
	op := w.op()
	_, err = on.gates(gone.id, true, op)
	refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
	if !is {
		return "", fmt.Errorf("the readmission of %s before it took a snapshot: %w, want it refused", gone.id, err)
	}
	told = refused.Error() + "\n" + refused.Remedy().Detail
	first, second := "let it take the snapshot of a node that is at the log's current generation, and readmit it then",
		"force the readmission, which changes no node's rows, and re-anchor the log on "+gone.id
	if !strings.Contains(told, first) || !strings.Contains(told, second) || !strings.Contains(told, "gives up what only its own rows hold") {
		return told, fmt.Errorf("the refusal names not both ways, or not what the first gives up: %s", told)
	}
	if !keep {
		gone.beat(true, map[string]bool{on.id: true})
		_, err = on.gates(gone.id, true, w.op())
		return told, err
	}
	if _, err = on.gatesForced(gone.id, true, true, op); err != nil {
		return told, err
	}
	said, err := gone.followsItsAnswers()
	return told + "\n" + said, err
}

// followsItsAnswers re-anchors on n, and stops a node, evicts one that is stopped, or gives a flag only once an answer asks for it,
// each once. The nodes it stopped run again afterwards, and are readmitted once they took n's snapshot.
func (n *fleetNode) followsItsAnswers() (told string, err error) {
	w, force, discard := n.w, false, false
	var stopped, evicted []string
	defer func() {
		for _, id := range stopped {
			w.runs[id] = true
		}
		for _, m := range w.nodes {
			if err == nil && slices.Contains(evicted, m.id) {
				m.beat(true, w.runs)
				if _, err = n.gates(m.id, true, w.op()); err != nil {
					err = fmt.Errorf("%s took the snapshot of %s and isn't readmitted: %w", m.id, n.id, err)
				}
			}
		}
	}()
	for range 12 {
		w.log.forget()
		if n.sync(); n.up() {
			return told, nil
		}
		if _, err = n.reanchorsAs(force, false, discard); err == nil {
			continue
		}
		told += "\n" + err.Error()
		var stops bool
		for _, m := range w.nodes {
			for _, step := range stopsThem {
				if whom := step.FindStringSubmatch(err.Error()); m != n && w.runs[m.id] && whom != nil && strings.Contains(whom[1], `"`+m.id+`"`) {
					w.runs[m.id], stops = false, true
					stopped = append(stopped, m.id)
				}
			}
			if m != n && w.runs[m.id] && regexp.MustCompile(`"`+m.id+`" is to go for good, stop it first and re-run`).MatchString(err.Error()) {
				w.runs[m.id], stops = false, true
				stopped = append(stopped, m.id)
			}
		}
		out := ""
		if gone := regexp.MustCompile("gone for good is evicted \\(`crewlet retention evict (\\w+) -confirm").FindStringSubmatch(err.Error()); gone != nil &&
			slices.Contains(stopped, gone[1]) && !slices.Contains(evicted, gone[1]) {
			out = gone[1]
		}
		switch {
		case stops:
		case out != "" && !strings.Contains(err.Error(), "it can evict nobody"):
			if _, refused := n.gates(out, false, w.op()); refused != nil {
				return told, fmt.Errorf("%s is told to evict %s, which is refused: %w", n.id, out, refused)
			}
			evicted = append(evicted, out)
		case !discard && strings.Contains(err.Error(), "discard flag"):
			discard = true
		case !force && strings.Contains(err.Error(), "force flag"):
			force = true
		default:
			return told, fmt.Errorf("%s is told no way on: %w", n.id, err)
		}
	}
	return told, fmt.Errorf("%s does as it is told and is told again: %s", n.id, told)
}
