// Package runstep is what went wrong in a seat's run, step by step, as the
// reviewer of its round is told it: the calls that failed and the ones made
// over and over, each with how often and what its failure said.
//
// # Why the reviewer is told
//
// A review judges a round on the calls its run made to the seat's tools and on
// the run's own account. What the run did in its shell and its editor is in
// neither, so a review could not tell a check that passed from one that never
// started. The transcript holds it and is not handed over: it is long, its
// middle is left out past a bound, and it is full of other people's words.
//
// # What a step is
//
// ONE CALL, however often it was made: a tool and the whole of what it was
// given, which its one line here may not hold, told apart by a digest of both.
// Two edits of a file are two calls, and the second is no sign that the first
// worked. A call whose stream does not say what it was given is a step of its
// own each time, since no two of them are known to be the same. Steps of two
// jobs are never merged: each says what one run did.
//
// A result counts WHERE ITS CALL WAS MADE. A command left running in the
// background has none until it ends, by when the run may have made the call
// again, and never one where nothing says how it ended: such a call is neither
// one that failed nor one that worked.
//
// A step is TOLD where it failed, or where it was made [Repeated] times or
// more. Of a failure, the first line and the last that says something: most are
// commands (192 of the 219 failures in the 212 Claude Code sessions measured),
// and a command opens on what it was doing and says why it failed at its end.
//
// And HOW LATE in its run, which is what tells a failure the run got past from
// the one it ended on. Of the 190 different calls that failed in those sessions,
// 7 were made again and worked: an agent past a failure has changed the command,
// so [Step.Worked] alone would read as a run that failed throughout.
//
// # Who writes one
//
// The executor's decoders ([Tally]), as each reads its harness's stream, so the
// transcript's bound hides no step. Every text is redacted WHOLE before it is
// cut ([activityline.Redacted]), kept to one line and to its bound; the digest a
// call is known by never leaves its tally. They are a tool's words, so anybody's:
// a reader hands them to a model fenced.
//
// The run's record, as it takes the steps in, puts on each what ran it: the
// harness, its release and the kind of box ([Step.Harness]). A turn's jobs may
// differ in all three, and a person asked about a failing call needs them.
//
// # What a review says of one
//
// A review may MARK a step, naming whose fault it looks like and why ([Mark]). It
// is a model's reading of what a tool printed, so evidence for a person: nothing
// is changed or filed on it, and it has no part in the review's decision, which
// is read without it (ADR-2982).
//
// # When two steps are one problem
//
// A mark names the PROBLEM its step is ([Mark.Problem]), so a problem that comes
// back in other runs can be counted without comparing anybody's words. It is a
// digest of the program the box lacks, where a shell says so; else of the plain
// words of the error's last line; or of the call's, where that line says too
// little or only that something failed. Paths, numbers and quoted names are what
// differ between two runs that met one problem. The tool, the exit code, the shell
// a command was handed to and the directory it first steps into are left out,
// since harnesses state one command differently. 202 failures of 220 Claude Code
// sessions fall into 95 problems by it, 13 of them met in three sessions or more.
//
// # Bounds
//
// A list is at most [MaxSteps] steps within [MaxListBytes], its newest, with
// how many it leaves out: about twice the most different failing calls any
// measured session had (nine), at about the size such a step weighs. A tally
// tells [maxCalls] different calls apart and holds [maxTold] steps, forgetting
// the oldest of either past that: under one MiB, beside the 160 that reading a
// run's box may already hold.
package runstep

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/textcut"
)

const (
	// Repeated is how often a call is made before that alone has it told: of
	// 29,763 different calls measured, 1.7% were made three times or more and
	// 0.17% ten times or more, so below ten it is a retry or a second look.
	Repeated = 10

	// MaxSteps bounds how many steps a list holds.
	MaxSteps = 20

	// MaxListBytes bounds what a list weighs as JSON writes it: a run's record
	// holds one between its jobs.
	MaxListBytes = 7 << 10

	// ToolLimit bounds a tool's name, in bytes: a vendor's model API takes at
	// most 64, and a harness adds its server's name before a tool of the seat's.
	ToolLimit = 128

	// LineLimit bounds each line of a step, in bytes, as the transcript's own
	// lines are.
	LineLimit = activityline.DetailLimit

	// maxCalls is how many different calls a tally tells apart at once, more
	// than twice the calls the longest measured session made (1,503).
	maxCalls = 4096

	// maxTold is how many steps a tally holds: six lists' worth, so a step a
	// list leaves out is still counted right when it fails again.
	maxTold = 6 * MaxSteps

	// maxOpen is how many calls a tally waits on for their results, as the
	// decoders feeding it do.
	maxOpen = 1024
)

// Cut is the last line of an error whose harness kept only its start: what that
// start ends on is no line the error ended on.
const Cut = "[the rest of the output was cut]"

// Step is one call of a run, and what became of the times it was made.
type Step struct {
	// Tool is the tool as the run's harness names it.
	Tool string `json:"tool" untrusted:"name"`

	// Call is the first line of what it was given: a command, a path. Empty
	// where the harness's stream does not say.
	Call string `json:"call,omitempty" untrusted:"fence"`

	// Made is how often the run made the call, Failed how many of those
	// failed, and Worked whether one made after the last to fail went well.
	Made   int  `json:"made"`
	Failed int  `json:"failed"`
	Worked bool `json:"worked"`

	// At is the last of them to fail, or the last made where none did, by its
	// number in its run as the run's transcript numbers it, and Of how many
	// calls the run made.
	At int `json:"at"`
	Of int `json:"of"`

	// First is the first line of why it last failed, and Last the last line
	// that says something, empty where First is all there was and [Cut] where
	// nobody can tell.
	First string `json:"first,omitempty" untrusted:"fence"`
	Last  string `json:"last,omitempty" untrusted:"fence"`

	// Harness is the harness that made the call, Release the version it gave of
	// itself, and RunIn the kind of box it ran in (config.Placement): what a tool
	// is named, and how it fails, is that harness's and moves with its release.
	// Set as a run's record takes the step in, each empty where it is not known.
	Harness string `json:"harness,omitempty"`
	Release string `json:"release,omitempty"`
	RunIn   string `json:"run_in,omitempty"`
}

// told reports whether s belongs on a list.
func (s Step) told() bool { return s.Failed > 0 || s.Made >= Repeated }

// counts reports whether s's figures are ones a [Tally] could have made.
func (s Step) counts() bool {
	return s.Failed >= 0 && s.Failed <= s.Made && s.Made <= s.Of && s.At >= 1 && s.At <= s.Of &&
		(s.Failed > 0 || !s.Worked)
}

// Tally counts a run's calls as its stream is read. Its zero value is ready;
// one reader feeds it.
//
// CHEAP TO MEASURE, HOWEVER LONG THE RUN: the reading of a live run holds one,
// and is charged what it holds after every read. So only the calls still
// running and the steps to tell are held in words. Every other call is a count
// by its digest, in a map with no pointer to follow.
type Tally struct {
	// calls is each different call no step tells yet. Nothing is deleted from
	// it, since a map is charged at its entries ([Tally.makeRoom]).
	calls map[identity]count
	// open is the calls whose result is still to come, and told the steps.
	open []call
	told []told
	// made is the highest number a call had, and dropped how many steps were
	// forgotten.
	made, dropped int
}

// identity is a call's digest: long enough that no two of a run share one.
type identity [16]byte

// count is how often a call was made, the number of the last, and of the last
// that went well.
type count struct{ made, last, worked int }

// call is one call, its tool and what it was given as a step says them.
type call struct {
	id          identity
	seq         int
	tool, given string
	// said is whether the stream said what it was given.
	said bool
}

// told is a step, and the number of the last of its calls that went well.
type told struct {
	id     identity
	worked int
	Step
}

// Call counts the call numbered seq, of tool with given, the words its step says,
// and what, all that tells it from another call of its tool, none where the
// stream does not say. One told again before its result is that call, now with
// what it was given: a harness may say so only with the result.
func (t *Tally) Call(seq int, tool string, given activityline.Redacted, what []byte) {
	c := call{id: identify(seq, tool, what), seq: seq, tool: toolName(tool), given: line(given.First(LineLimit)),
		said: len(what) > 0}
	switch at := t.running(seq); {
	case at >= 0 && t.open[at].said:
		return
	case at >= 0:
		t.open[at] = c
	case len(t.open) < maxOpen:
		t.open = append(t.open, c)
	}
	t.made = max(t.made, seq)
	if c.said {
		t.count(c)
	}
}

// count counts c, a call whose input is known, and has it told from the
// [Repeated]th time it is made.
func (t *Tally) count(c call) {
	s := t.step(c.id)
	if s != nil {
		s.Made++
	} else {
		n, seen := t.calls[c.id]
		if !seen {
			t.makeRoom()
		}
		n.made, n.last = n.made+1, c.seq
		t.calls[c.id] = n
		if n.made < Repeated {
			return
		}
		s = t.tell(c)
	}
	if s.Failed == 0 {
		s.At = c.seq
	}
}

// OK counts the call numbered seq as one that went well.
func (t *Tally) OK(seq int) {
	c, _ := t.answered(seq)
	if s := t.step(c.id); s != nil {
		s.worked = max(s.worked, seq)
		s.Worked = s.Failed > 0 && s.worked > s.At
	} else if n, counted := t.calls[c.id]; counted {
		n.worked = max(n.worked, seq)
		t.calls[c.id] = n
	}
}

// Failed counts the call numbered seq as one that failed, and keeps why. A
// result whose call was never read names no step.
//
// THE LAST TO FAIL IS THE LAST MADE, however late its result comes: a command
// left in the background may be told as failed only once a later try has worked.
func (t *Tally) Failed(seq int, why activityline.Redacted) {
	c, ok := t.answered(seq)
	if !ok {
		return
	}
	s := t.step(c.id)
	if s == nil {
		s = t.tell(c)
	}
	s.Failed++
	// At least as often as it failed, where its count was forgotten meanwhile.
	s.Made = max(s.Made, s.Failed)
	if s.Failed == 1 || seq > s.At {
		s.At = seq
		s.says(why)
	}
	s.Worked = s.worked > s.At
}

// Retell replaces why the call numbered seq failed, where a harness first says
// that it did and only later how it ended, and its step still tells that one.
func (t *Tally) Retell(seq int, why activityline.Redacted) {
	for i := range t.told {
		if s := &t.told[i]; s.Failed > 0 && s.At == seq {
			s.says(why)
		}
	}
}

// says has s tell why.
func (s *told) says(why activityline.Redacted) {
	s.First, s.Last = line(why.First(LineLimit)), line(lastTelling(string(why)))
}

// Steps is the steps to tell, oldest first, and how many are left out.
func (t *Tally) Steps() (steps []Step, dropped int) {
	for _, s := range t.told {
		s.Of = t.made
		steps = append(steps, s.Step)
	}
	slices.SortFunc(steps, func(a, b Step) int { return cmp.Compare(a.At, b.At) })
	steps, dropped = Keep(steps)
	return steps, dropped + t.dropped
}

// step is the step told of the call id, nil where none is.
func (t *Tally) step(id identity) *told {
	for i := range t.told {
		if t.told[i].id == id {
			return &t.told[i]
		}
	}
	return nil
}

// tell adds the step c is one of, in the place of the oldest where the tally
// holds as many as it may.
func (t *Tally) tell(c call) *told {
	if len(t.told) == maxTold {
		oldest := 0
		for i, s := range t.told {
			if s.At < t.told[oldest].At {
				oldest = i
			}
		}
		t.told = slices.Delete(t.told, oldest, oldest+1)
		t.dropped++
	}
	n := t.calls[c.id]
	t.told = append(t.told, told{id: c.id, worked: n.worked, Step: Step{Tool: c.tool, Call: c.given, Made: n.made}})
	return &t.told[len(t.told)-1]
}

// running is where the call numbered seq is among those still to answer, -1
// where it is none of them.
func (t *Tally) running(seq int) int {
	return slices.IndexFunc(t.open, func(c call) bool { return c.seq == seq })
}

// answered takes the call numbered seq off the ones still to answer, and
// reports whether it was one.
func (t *Tally) answered(seq int) (c call, ok bool) {
	at := t.running(seq)
	if at < 0 {
		return call{}, false
	}
	c = t.open[at]
	t.open = slices.Delete(t.open, at, at+1)
	return c, true
}

// makeRoom has room for one more count, forgetting the older half of a full
// tally's: into a map made again, never by deleting ([Tally]).
func (t *Tally) makeRoom() {
	if t.calls == nil {
		t.calls = map[identity]count{}
	}
	if len(t.calls) < maxCalls {
		return
	}
	last := make([]int, 0, len(t.calls))
	for _, n := range t.calls {
		last = append(last, n.last)
	}
	slices.Sort(last)
	newer := map[identity]count{}
	for id, n := range t.calls {
		if n.last >= last[len(last)/2] {
			newer[id] = n
		}
	}
	t.calls = newer
}

// identify is what makes a call the same one again.
func identify(seq int, tool string, what []byte) identity {
	h := sha256.New()
	h.Write([]byte(tool))
	h.Write([]byte{0})
	h.Write(what)
	if len(what) == 0 {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(seq)))
	}
	return identity(h.Sum(nil)[:len(identity{})])
}

// lastTelling is the last line of text past its first that has more than one
// word, or the last with any: an error often ends on a bare `FAIL` or a closing
// brace (16 of 172 measured).
func lastTelling(text string) string {
	_, rest, _ := strings.Cut(text, "\n")
	word := ""
	for rest != "" {
		at := strings.LastIndexByte(rest, '\n')
		said := strings.TrimSpace(rest[at+1:])
		rest = rest[:max(at, 0)]
		if strings.IndexFunc(said, unicode.IsSpace) >= 0 {
			return said
		}
		word = cmp.Or(word, said)
	}
	return word
}

// Keep is the newest of steps, given oldest first, that one list holds, and how
// many it leaves out: S is a [Step], or one with what its list writes beside it.
func Keep[S any](steps []S) (kept []S, dropped int) {
	from, size := len(steps), 0
	for from > 0 && len(steps)-from < MaxSteps {
		// Strings, counts, a flag and what was read as JSON: it always encodes.
		raw, _ := json.Marshal(steps[from-1])
		if size += len(raw) + 1; size > MaxListBytes {
			break
		}
		from--
	}
	if from == len(steps) {
		return nil, from
	}
	return steps[from:], from
}

// Bound is the list a reader that trusts no runner keeps of steps, dropped being
// how many the runner says it left out: every text redacted again, on one line
// and within its bound, and a step no tally could have told gone. A list
// bounded once is kept as it is.
func Bound(steps []Step, dropped int) ([]Step, int) {
	var held []Step
	for _, s := range steps {
		if !s.counts() || !s.told() {
			continue
		}
		s.Tool = toolName(s.Tool)
		s.Call, s.First, s.Last = again(s.Call), again(s.First), again(s.Last)
		held = append(held, s)
	}
	kept, left := Keep(held)
	return kept, max(dropped, 0) + left
}

func toolName(s string) string {
	return cmp.Or(within(string(activityline.Redact(s)), ToolLimit), "tool")
}

func again(s string) string { return line(string(activityline.Redact(s))) }

func line(s string) string { return within(s, LineLimit) }

// within is s on one line of at most limit bytes, A COPY: a part of a tool's
// output held as it was cut keeps the whole output in memory with it.
func within(s string, limit int) string { return strings.Clone(textcut.Within(oneLine(s), limit)) }

// oneLine is s with everything a reader may take for a line's end, and every
// other control character, as a space: a tool's words may not write a step.
func oneLine(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s))
}
