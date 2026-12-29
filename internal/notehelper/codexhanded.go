package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/provenance"
)

// A RUN'S AGENT IS HANDED ITS SUB-AGENTS' RESULTS IN THE NEXT MESSAGE ITS SCRIPT
// GIVES IT, a further turn's brief or the engine's note. Codex gives its model a v2
// one's itself, but never with the request a turn opens with, so an agent that
// answers at once answers without it (measured on 0.171.0 and 0.180.0). A v1 one
// given more work since its last result leaves none until it is waited for (measured
// on 0.171.0), and one whose own caller has ended leaves it with that caller. Each
// end is handed ONCE (-handed), so one no turn takes up opens no turn after turn.

// handedBytes bounds the results one message hands over, all told: some 64,000
// tokens, which a model's window takes beside the work it holds, and well within the
// 1,048,576 characters Codex takes as one message (0.180.0's source).
const handedBytes = 256 << 10

// handedEnd is an end of a sub-agent's that a message handed over: the line of its
// rollout it is at ([rolloutRead.task]), and how many lines the run's own had then.
type handedEnd struct {
	End  int `json:"end"`
	Held int `json:"held"`
}

// readHandedEnds is the newest end of each sub-agent's, by thread, that the run's
// messages handed over, none where the file at path is not there yet.
func readHandedEnds(path string) (map[string]handedEnd, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var handed map[string]handedEnd
	if err == nil {
		err = json.Unmarshal(raw, &handed)
	}
	if err != nil {
		return nil, fmt.Errorf("what the run's turns were handed, -handed %s: %w", path, err)
	}
	return handed, nil
}

// heard reports whether a message handed over sub-agent id's newest end (own's) and
// the run's model has answered since: a response, or, of a provider whose rollout
// states none, a task that ended on no failure.
func (s settled) heard(id string, own rolloutRead) bool {
	h, ok := s.handed[id]
	return ok && h.End == own.task && max(s.run.lastResponse, s.run.answered) >= h.Held
}

// hand is what the next message says of each result the run's agent has not been
// given and no message handed over ([handedResult.words]), kept at path as handed
// over; "" where there is none.
func (s settled) hand(path string) (string, error) {
	handed := map[string]handedEnd{}
	maps.Copy(handed, s.handed)
	var results []handedResult
	for _, id := range s.undelivered() {
		t, own := s.spawned[id], s.own[id]
		if last, ok := handed[id]; t.active() || ok && last.End == own.task {
			continue
		}
		handed[id] = handedEnd{End: own.task, Held: s.run.lines}
		results = append(results, newHandedResult(t, id, own, s.run))
	}
	if len(results) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(handed)
	if err == nil {
		err = os.WriteFile(path, raw, 0o600)
	}
	if err != nil {
		return "", fmt.Errorf("what the run's turns were handed, -handed %s: %w", path, err)
	}
	most, boundary := handedShare(results), provenance.NewBoundary()
	said := make([]string, 0, len(results))
	for _, r := range results {
		said = append(said, r.words(boundary, most))
	}
	return strings.Join(said, "\n\n"), nil
}

// followUp writes the brief of the turn that hands over what [settled.hand] says,
// or removes it where that is nothing.
func (s settled) followUp(brief, handed string) error {
	results, err := s.hand(handed)
	switch {
	case err != nil:
		return err
	case results == "":
		err = os.Remove(brief)
	default:
		err = os.WriteFile(brief, []byte("Your sub-agents have finished.\n\n"+results+
			"\n\nGive your final answer to the task, including what they found.\n"), 0o600)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the brief of the run's next turn, -follow-up %s: %w", brief, err)
	}
	return nil
}

// handedResult is a finished sub-agent's result to hand over: what the run's agents
// call it, how its newest task ended and on what, and whether the run's own rollout
// holds it already, for the next request to carry.
type handedResult struct {
	name  string
	ended taskEnd
	text  carried
	ahead bool
}

func newHandedResult(t loadedThread, id string, own, run rolloutRead) handedResult {
	r := handedResult{name: t.name(id), ended: own.ended}
	if r.ahead = run.ahead(r.name, own); r.ahead || own.endAt < 0 {
		return r
	}
	text, err := endingText(t.Path, own.endAt)
	if err != nil {
		r.ended = endUnread
	}
	r.text = text
	return r
}

// endingText is the text of the task_complete line at the offset at of the rollout
// at path ([lastMessage]), as far as [handedBytes] of it, each escaped at most.
func endingText(path string, at int64) (carried, error) {
	f, err := os.Open(path) //nolint:gosec // a rollout the run's app-server named, in the box's own home
	if err != nil {
		return carried{}, err
	}
	defer func() { _ = f.Close() }()
	if _, err = f.Seek(at, io.SeekStart); err != nil {
		return carried{}, err
	}
	line, _, err := readHead(bufio.NewReader(f), rolloutHead+6*handedBytes)
	if err != nil {
		return carried{}, err
	}
	text, _ := lastMessage(line)
	return text, nil
}

// handedShare is how much of a result is handed over where they pass [handedBytes]
// between them: each of the longest ones the same, all of a shorter one.
func handedShare(results []handedResult) int {
	sizes := make([]int, 0, len(results))
	for _, r := range results {
		sizes = append(sizes, len(r.text.text))
	}
	slices.Sort(sizes)
	left := handedBytes
	for i, size := range sizes {
		if share := left / (len(sizes) - i); size > share {
			return share
		}
		left -= size
	}
	return handedBytes
}

// words is what a message says of r: its text fenced as its sub-agent's own words,
// in boundary, as far as most bytes of it.
func (r handedResult) words(boundary provenance.Boundary, most int) string {
	did := "answered"
	switch {
	case r.ahead:
		return "The result of " + r.name + " is above."
	case r.ended == endEmpty:
		return "Sub-agent " + r.name + " ended without an answer."
	case r.ended == endAborted:
		return "Sub-agent " + r.name + " was stopped before it finished."
	case r.ended == endFailed:
		did = "failed"
	case r.ended != endText:
		return "Sub-agent " + r.name + " ended, and what it answered could not be read."
	}
	text, whole := r.text.text, r.text.whole
	if len(text) > most {
		text, whole = strings.ToValidUTF8(text[:most], ""), false
	}
	if !whole {
		did += ", at more length than fits here; its start"
	}
	return "Sub-agent " + r.name + " " + did + ":\n" + provenance.Executor("").Fence(boundary, text)
}
