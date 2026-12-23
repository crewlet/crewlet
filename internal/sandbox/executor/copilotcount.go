package executor

import (
	"context"
	"io"
	"path"

	"github.com/crewlet/crewlet/internal/jsonscan"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT COPILOT CLI COUNTS A CONTINUED SESSION AT, at its first request: its OWN
// estimate of all that request carries (1.0.129, measured), no figure of its
// provider's. Its journal states that estimate in parts: the system prompt's
// and the conversation's as a run ends and as a compaction is applied, the
// tools' with each request. So the count is the newest of the first, the most
// any request stated the tools at, and a token a byte for each line written
// since, which alone bounds a run cut off before it stated any. Copilot took
// up a session at exactly that where the run before ended itself, and below it
// where one was killed, compacted or had its journal split. READ BY THE FIGURES
// THEMSELVES, not by a release: one that stops stating them is marked, never
// counted short.

// copilotInterruptedBytes is the line a resume of 1.0.129 writes for a call
// the run before left without a result, "Tool execution was interrupted before
// a result was recorded…" (577 bytes, measured), counted a token a byte.
const copilotInterruptedBytes = 577

// copilotCounting is one walk's account of a Copilot journal for its count
// ([copilotCounting.line]): what Copilot last stated the session at, where it
// has, and whether that is what a compaction left without a figure; the bytes
// of every main line since that may be a message; whether those hold a system
// prompt, and an image; whether a request since was cut to fit its provider,
// and whether the run being read made it; the most any request stated its tools
// at; the calls no result followed; the model it was last on and the context
// size that was held to ([copilotCounting.anchor]); the newest restart; and what
// the walk could not read.
type copilotCounting struct {
	stated, compacted, prompted, image bool
	cut, cutting                       bool
	base, tail, tools, open            int64
	model, tier                        recordWord
	restarted                          bool
	restart                            recordWord
	marks                              countMarks
	l                                  copilotNoteLine
	figures                            copilotFigures
	size                               byteTally
	// summary is the newest summary the walk reads, where a read asks it
	// ([newCopilotCounting]).
	summary *summaryRead
}

// newCopilotCounting is a count of a Copilot journal, its newest summary read
// into summary on the same walk where that is not nil.
func newCopilotCounting(summary *summaryRead) *copilotCounting {
	c := &copilotCounting{summary: summary}
	c.l.figures = &c.figures
	if summary != nil {
		c.l.summary = summary.newWords()
	}
	return c
}

// copilotFigures is what the count alone reads of a line, nil on a walk that
// counts nothing: its id; the attempt a completed compaction names; the model
// and the context size a line sets the session to; what Copilot states the
// system prompt, the conversation and a request's tools at, 0 for none
// ([lineWalk.copilotFigure]); the calls a reply asks; and whether it hands the
// model an image.
type copilotFigures struct {
	id, attempt, model, tier    recordWord
	system, conversation, tools int64
	calls                       int64
	image                       bool
}

func (f *copilotFigures) reset() {
	if f != nil {
		*f = copilotFigures{}
	}
}

// resetData drops what the line's data said, its data starting over.
func (f *copilotFigures) resetData() {
	if f != nil {
		*f = copilotFigures{id: f.id}
	}
}

// resetUsage drops what the line's usage said, its usage starting over.
func (f *copilotFigures) resetUsage() {
	if f != nil {
		f.tools = 0
	}
}

// member reads one member of the line, its data apart.
func (f *copilotFigures) member(w *lineWalk, name string, k jsonscan.Kind) error {
	if f == nil || name != "id" {
		return w.skip(k)
	}
	var err error
	f.id, _, err = w.idField(k)
	return err
}

// data reads one member of the data of a line of type typ.
func (f *copilotFigures) data(w *lineWalk, typ, name string, k jsonscan.Kind) (err error) {
	switch {
	case f == nil:
		return w.skip(k)
	case name == "compactionAttemptId":
		f.attempt, _, err = w.idField(k)
	case name == "selectedModel", name == "newModel":
		f.model, _, err = w.idField(k)
	case name == "contextTier":
		f.tier, _, err = w.idField(k)
	case name == "systemTokens":
		f.system, err = w.copilotFigure(k)
	case name == "conversationTokens":
		f.conversation, err = w.copilotFigure(k)
	case name == "toolRequests":
		f.calls, err = w.elementCount(k)
	case name == "attachments":
		err = f.images(w, k)
	case name == "result":
		_, err = w.objectField(k, func(name string, k jsonscan.Kind) error {
			if name != "binaryResultsForLlm" {
				return w.skip(k)
			}
			return f.images(w, k)
		})
	case name == "data" && typ == copilotAsset && k == jsonscan.String:
		// AN IMAGE'S BYTES, past any bound a line of text has.
		return w.passString(true)
	default:
		return w.skip(k)
	}
	return err
}

// images reads the list the value k begins, which holds an image where it holds
// anything.
func (f *copilotFigures) images(w *lineWalk, k jsonscan.Kind) error {
	n, err := w.elementCount(k)
	f.image = f.image || n > 0
	return err
}

// usage reads one member of a request's usage.
func (f *copilotFigures) usage(w *lineWalk, name string, k jsonscan.Kind) (err error) {
	if f == nil || name != "toolTokenCount" {
		return w.skip(k)
	}
	f.tools, err = w.copilotFigure(k)
	return err
}

// copilotAsset is the type of the line that holds an image a session shows its
// model, which every line showing it names.
const copilotAsset = "session.binary_asset"

// copilotFigure is the figure the value k begins states, 0 for one that states
// none: absent, of another kind, or no whole number above zero.
func (w *lineWalk) copilotFigure(k jsonscan.Kind) (int64, error) {
	n, ok, err := w.intField(k)
	if !ok {
		n = 0
	}
	return max(n, 0), err
}

// elementCount is how many elements the list the value k begins holds, 0 for a
// value of another kind.
func (w *lineWalk) elementCount(k jsonscan.Kind) (int64, error) {
	if k != jsonscan.ArrayStart {
		return 0, w.skip(k)
	}
	var n int64
	err := w.elements(func(k jsonscan.Kind) (bool, error) {
		n++
		return true, w.skip(k)
	})
	return n, err
}

// tee takes each line's bytes, which the count charges.
func (c *copilotCounting) tee(trim *lineTrim) io.Writer { return io.MultiWriter(trim, &c.size) }

// start starts the next line.
func (c *copilotCounting) start() { c.size = 0 }

// record reads the line's members.
func (c *copilotCounting) record(w *lineWalk) error { return c.l.read(w) }

// pastBase is never: the count keeps a line's few words and no more, and a
// summary's words take the read's slot themselves ([summaryClaim]).
func (*copilotCounting) pastBase() bool { return false }

// keepsTorn is always: no gate cuts the journal ([copilotSessionGate]), and
// Copilot, repairing it as it resumes, drops only a line cut off within.
func (*copilotCounting) keepsTorn() bool { return true }

// line takes one line of the main agent's: one stating the session's size
// starts the count over there, and any other that may be a message adds its
// bytes. A subagent's line adds nothing: what it hands back is a line of the
// main agent's.
func (c *copilotCounting) line(object bool) {
	l, line := &c.l, noteLine{object: object}
	if c.summary != nil {
		l.summarised(line, c.summary)
	}
	// NO KIND, OR A MEMBER OF ANOTHER ONE THAN ITS FIELD, which reads for its
	// kind alone and so for no figure.
	if whole := l.whole; !l.decoded(line) || !whole {
		c.marks = c.marks.with(sandbox.CountUnread)
		return
	}
	if !l.AgentID.empty() {
		return
	}
	switch l.Type {
	case "session.start", "session.resume":
		c.model, c.tier, c.cutting = c.figures.model, c.figures.tier, false
	case "session.model_change":
		c.model, c.tier = c.figures.model, c.figures.tier
	case "session.compaction_complete":
		if l.Data.Failed {
			break
		}
		c.restart, c.restarted = c.figures.attempt, true
		// ONE WITH NO FIGURE leaves the count unsaid until a later line states
		// one: what a compaction hands the model beside its summary is on no
		// line.
		c.compacted = !c.state()
		return
	case "session.shutdown":
		if c.state() {
			return
		}
	case "session.context_cleared", "session.truncation", "session.snapshot_rewind":
		// THE BRIEF MAY BE GONE with what each took out, so each restarts the
		// thread, while the count, which holds what it took, stays above.
		c.restart, c.restarted = c.figures.id, true
		// A TRUNCATION CUT THE REQUEST, NOT THE SESSION: the provider refused its
		// size, and Copilot left the oldest messages out for as long as the run
		// lasted. A resume hands over all of them (measured on 1.0.129), to be
		// refused again where the provider takes no more than it did.
		if l.Type == "session.truncation" {
			c.cut, c.cutting = true, true
		}
	case "session.usage_record":
		if l.Data.Usage.InteractionType == copilotMainRequest {
			c.tools = max(c.tools, c.figures.tools)
		}
	case "system.message":
		c.prompted = true
	case "assistant.message":
		c.open += c.figures.calls
	case "tool.execution_complete":
		c.open = max(0, c.open-1)
	}
	c.image = c.image || c.figures.image || l.Type == copilotAsset
	if copilotMessage(*l) {
		// ITS BREAK TOO, which the walk hands no tee.
		c.tail += int64(c.size) + 1
	}
}

// state starts the count over at what the line states the system prompt and
// the conversation at, an image in it counted; false where it states neither,
// or states what a run that cut its requests had left.
func (c *copilotCounting) state() bool {
	f := &c.figures
	if c.cutting || f.system == 0 || f.conversation == 0 {
		return false
	}
	c.stated, c.compacted, c.image, c.cut = true, false, false, false
	c.base, c.tail = f.system+f.conversation, 0
	return true
}

// count is the count c read, under marks the read set before the walk, with
// taken bytes put back ([chatCounter]): what Copilot last stated the session
// at, the lines since, the tools, and the line a resume writes for each call
// left without a result. [sandbox.CountCompacted] for a compaction no figure
// followed, [sandbox.CountUsage] where no request stated its tools, or nothing
// states or holds the system prompt, [sandbox.CountCleared] where a request
// since the figure was cut to fit its provider, for that run alone, and
// [sandbox.CountMedia] for an image since the figure, which Copilot counts by a
// rule no line states.
func (c *copilotCounting) count(marks countMarks, taken int64) *sandbox.ResumedCount {
	marks |= c.marks
	// A RESTART NO COUNT CARRIES, as [qwenCounting.count] reads one.
	if c.restarted && (c.restart.empty() || c.restart.long || len(c.restart.text) > sandbox.RestartIDMaxBytes) {
		marks = marks.with(sandbox.CountUnread)
	}
	if c.compacted {
		marks = marks.with(sandbox.CountCompacted)
	}
	if c.tools == 0 || !c.stated && !c.prompted {
		marks = marks.with(sandbox.CountUsage)
	}
	if c.cut {
		marks = marks.with(sandbox.CountCleared)
	}
	if c.image {
		marks = marks.with(sandbox.CountMedia)
	}
	return marks.counted(c.base+c.tail+c.tools+c.open*copilotInterruptedBytes+taken, c.restart.text)
}

// anchor is what c's count was made under ([copilotAnchor]), "" where the
// journal names no model, or one no record carries: its prompt and its tools
// are its model's (measured on 1.0.129), and a resume stays at the session's own
// context size, whatever the person's settings say by then.
func (c *copilotCounting) anchor() string {
	if c.model.long || c.tier.long {
		return ""
	}
	return copilotAnchor(c.tier.text, c.model.text)
}

// copilotJournal reports whether an archive's member named name is session's
// journal ([copilotEventsMember]).
func copilotJournal(session, name string) bool {
	return copilotEventsMember(name) && path.Clean(name) == path.Join(copilotSessionState, session, "events.jsonl")
}

// meter reads a Copilot archive for the take's meter ([carrier.meter]): the
// count of session's journal, its bound no estimate of the next request (the
// launch's floor reads none).
func (Copilot) meter(ctx context.Context, r io.Reader, session, release string, large *passBudget) (meterReading,
	error) {

	c := newCopilotCounting(nil)
	read, err := chatMeter(ctx, c, r, func(name string) bool { return copilotJournal(session, name) }, release,
		release, large)
	read.anchor = c.anchor()
	return read, err
}

// charges reports whether member is session's journal, the one member the
// meter counts ([carrier.charges]).
func (Copilot) charges(session, member string) bool { return copilotJournal(session, member) }
