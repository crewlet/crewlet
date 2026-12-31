package sandbox

import "slices"

// WHAT ITS HARNESS COUNTS A SESSION AT BEFORE ITS NEXT REQUEST
// ([ResumedCount]). Before a request, a resumed run's first included, a harness
// compares its count of the session with a point of its own, which its box says
// (boxpoint.go), and there COMPACTS the session to a summary: what a brief
// counts as held may be gone. So the count is bounded FROM ABOVE wherever a
// copy is read whole ([SessionCapture.ResumedCount],
// [LaunchRecord.ResumedCount]), a continuation not proven whole told as cut off
// (internal/agent/runner's firstRequest); what the bound cannot see is a
// [CountMark]. NEVER CARRIED: a carried count could under-state a grown copy.

// CountMark is why a [ResumedCount] holds no bound: what a whole read of the
// main thread could not bound by its bytes, or why it was not read whole. Every
// mark reads as a session that may compact at its first request.
type CountMark string

const (
	// CountUnread is a thread not read whole: no session or no file for its
	// id, a job not over, no main thread or no regular file, an archive member
	// named absolutely, with `..` or twice, a line the line layer refuses, a
	// thread past its bound or a line past the layer's bounds, a read or look
	// error, the wait spent, no chained line, a newest restart whose uuid does
	// not read, or a runner reading none.
	CountUnread CountMark = "unread"
	// CountRelease is a thread from a Claude Code release the count's rules were
	// not read in: none named, or one below internal/sandbox/executor's
	// claudeCountFloor (2.1.310); or a Codex or OpenCode session from
	// one below the floor its box continues (codexReads, openCodeReads), or none
	// named; or a Qwen Code session from any release but the one measured.
	CountRelease CountMark = "release"
	// CountPrecompact is a session holding a saved compaction Claude Code swaps
	// in for a summary where its threshold fires
	// (`projects/<project>/<session>/precompact.json`, or the sibling
	// `<session>.precompact.json`).
	CountPrecompact CountMark = "precompact"
	// CountCompacted is a thread whose last main compact boundary has no
	// counted reply after it: the segment the compaction preserved sits before
	// the boundary, off the chain the count reads, yet the harness sends it;
	// or a Codex compaction Codex stated no figure after; or a Qwen Code
	// compression whose figure or history does not read; or a Copilot CLI
	// compaction that states no figure, nor any line after it.
	CountCompacted CountMark = "compacted"
	// CountMasked is a Qwen Code session whose tool answers may reach the size
	// past which its first request clears the oldest. Each is replaced by a
	// stub the model reads instead, which the request is no longer whole
	// without.
	CountMasked CountMark = "masked"
	// CountUnanchored is an OpenCode session with no counted reply since its
	// start or its newest completed compaction: OpenCode then estimates the
	// system prompt, the tools and every message, which no export holds; or a
	// Codex session whose rollout states no figure.
	CountUnanchored CountMark = "unanchored"
	// CountUsage is a reply since the last boundary whose usage does not read
	// as Claude Code counts it, or one with no usage and no message id; or a
	// Qwen Code session with no reply or compression stating a figure; or a
	// Copilot CLI one with no request stating its tools' size, or with neither a
	// figure nor a system prompt.
	CountUsage CountMark = "usage"
	// CountCleared is a reply since the last boundary saying the server cleared
	// old tool results: Claude Code counts those tokens back, and no line
	// states them; or a Copilot CLI request since the figure it last stated,
	// refused for its size, which it cut its oldest messages from: a resume
	// hands them all over again, to the same refusal.
	CountCleared CountMark = "cleared"
	// CountPDF is a PDF read after the counted reply, which Claude Code counts
	// at 3,000 tokens a page, unbounded by its bytes; or a PDF file in an
	// OpenCode session after its counted reply.
	CountPDF CountMark = "pdf"
	// CountMedia is an image or a document after the counted reply, which
	// Claude Code counts at a flat 2,000 tokens, unbounded by its bytes; or any
	// other file in an OpenCode session after its counted reply (a person's
	// message's files, a tool's answer that is no text), whose estimate is not
	// its bytes; or an image or audio in what a Codex session's figure leaves
	// out, which Codex estimates by its pixels or length; or twenty tool-answer
	// images in a Qwen Code session, which its first request compacts at
	// whatever its count; or an image in a Copilot CLI session since the figure
	// it last stated.
	CountMedia CountMark = "media"
)

// CountMarks are the marks this build writes, IN PRECEDENCE ORDER: a count
// that is marked keeps the first of them that applies, one word.
var CountMarks = []CountMark{CountUnread, CountRelease, CountPrecompact, CountCompacted, CountMasked,
	CountUnanchored, CountUsage, CountCleared, CountPDF, CountMedia}

// Valid reports whether this build knows m. A word it does not know, a later
// build's, is still a mark: it reads as a session that may compact.
func (m CountMark) Valid() bool { return slices.Contains(CountMarks, m) }

// maxCountMarkBytes is the longest mark a record carries ([ResumedCount.Mark]):
// this build's longest is ten (`precompact`), the rest room for a later build's.
// A capture's stamp naming a longer one is refused ([SessionCapture.Bounded]) and
// a job's record writes it as [CountUnread] ([LaunchRecord.counted]), so the
// row's widest count (TestTheWholeRowFitsItsBudget) is a bound.
const maxCountMarkBytes = 32

// RestartIDMaxBytes is the longest restart identity a count names
// ([ResumedCount.Restart]): a uuid's thirty-six, as every chained record of a
// Claude Code thread carries, and an OpenCode message id's thirty. A newest
// restart whose identity is longer, empty, absent or unreadable is no
// identity, and its count is [CountUnread].
const RestartIDMaxBytes = 36

// MaxCountAnchorBytes is the longest anchor a count names beside it
// ([SessionCapture.CountAnchor], [LaunchRecord.CountAnchor]): sixty-four
// bytes, a provider id OpenCode reads from a configuration key (`anthropic`,
// `openrouter`, a company's own name for a local server), a Copilot model beside
// its context size (`long_context/claude-opus-5.6`) or the one a Claude Code reply
// names (`claude-haiku-4-5-20251001`) with room to spare.
const MaxCountAnchorBytes = 64

// ValidCountAnchor reports whether a is an anchor a record may carry beside
// a count: none (""), or at most [MaxCountAnchorBytes] bytes, each printable
// ASCII but the five encoding/json escapes (`"`, `\`, `<`, `>` and `&`), so the
// record writes it as itself and the row's model of its widest record
// (TestTheWholeRowFitsItsBudget) is exact. An anchor that is none of these is
// none a reader of the session keeps: its count is [CountUnread], or, where a
// count holds without one (Claude Code's), names none.
func ValidCountAnchor(a string) bool {
	if len(a) > MaxCountAnchorBytes {
		return false
	}
	for i := 0; i < len(a); i++ {
		switch c := a[i]; {
		case c < 0x20 || c > 0x7e, c == '"', c == '\\', c == '<', c == '>', c == '&':
			return false
		}
	}
	return true
}

// ResumedCount is at least what its harness counts a session at before its next
// request, without the brief and what the box hands over beside it, read whole
// off the session's own record by its runner (internal/sandbox/executor: Claude
// Code's resumedReading, OpenCode's openCodeCountReading, Codex's codexCounting,
// Qwen Code's qwenCounting, Copilot CLI's copilotCounting), or why no bound
// could be read; and the thread's newest restart. CLOSED: a later build adds a
// key beside it on its record (wirekeys.go's other way), never a field, so it
// carries no Extra.
type ResumedCount struct {
	// Tokens is the bound; 0 where Mark says there is none.
	Tokens int64 `json:"tokens,omitempty"`
	// Mark is what the bound could not see, "" where Tokens is one.
	Mark CountMark `json:"mark,omitempty"`
	// Restart is the uuid of the main thread's newest record where the session
	// its resume hands its model starts over (the line layer's restart rule; an
	// OpenCode session's newest compaction message, openCodeRestart; a Copilot
	// CLI one's newest compaction, or what else took words out), "" for none. A
	// job whose newest differs from its launch's ([LaunchRecord.BasisRestart])
	// restarted after its brief.
	//
	// NIL ONLY WHERE THE THREAD WAS NOT READ WHOLE, OR NOT BY ITS RELEASE'S
	// RULES ([ResumedCount.Restarted]): [CountUnread], [CountRelease], and the
	// box's [CountPrecompact] found before it opened the thread. Every other
	// mark leaves the restart exact, a launch's known basis: read as none, one
	// the thread already held would read as the job's own ([RestartedSince]).
	Restart *string `json:"restart,omitempty"`
}

// Bound is the count's bound, false where there is none: no count (nil), a
// mark, or a figure that is no count of a session (at or below 0).
func (c *ResumedCount) Bound() (int64, bool) {
	if c == nil || c.Mark != "" || c.Tokens <= 0 {
		return 0, false
	}
	return c.Tokens, true
}

// Restarted is the uuid of the newest restart of the thread the count read, ""
// where it restarts nowhere, and whether that is known: false for no count, and
// for one whose read did not see the thread whole, or not by the rules of its
// release ([ResumedCount.Restart]).
func (c *ResumedCount) Restarted() (string, bool) {
	if c == nil || c.Restart == nil {
		return "", false
	}
	return *c.Restart, true
}

// Worse is the count a continuation of c's or o's copy, whichever its harness
// resumes, is judged by: none where either is none, since either may be
// resumed; else the first mark in precedence, since a mark is no bound; else
// the larger bound. The restart is c's: of a capture and the copy in its job's
// box, the capture names the restart the launch is compared with.
func (c *ResumedCount) Worse(o *ResumedCount) *ResumedCount {
	if c == nil || o == nil {
		return nil
	}
	out := *c
	switch {
	case c.Mark != "" || o.Mark != "":
		out.Tokens, out.Mark = 0, firstMark(c.Mark, o.Mark)
	default:
		out.Tokens = max(c.Tokens, o.Tokens)
	}
	return &out
}

// firstMark is whichever of a and b comes first in [CountMarks], "" where
// neither is a mark; a word this build does not know comes after every one it
// knows, and is kept where it is the only mark.
func firstMark(a, b CountMark) CountMark {
	rank := func(m CountMark) int {
		if i := slices.Index(CountMarks, m); i >= 0 {
			return i
		}
		return len(CountMarks)
	}
	switch {
	case a == "":
		return b
	case b == "":
		return a
	case rank(b) < rank(a):
		return b
	}
	return a
}

// bounded is c as a record carries it: a mark longer than [maxCountMarkBytes]
// as [CountUnread], which reads the same; a restart uuid longer than
// [RestartIDMaxBytes] as none read and the count [CountUnread] WHATEVER ITS
// MARK, as a thread read with an unreadable restart uuid is, so no record keeps
// a mark that leaves the identity known beside no restart ([ResumedCount.Restart]).
func (c *ResumedCount) bounded() *ResumedCount {
	if c == nil {
		return nil
	}
	out := *c
	if len(out.Mark) > maxCountMarkBytes {
		out.Tokens, out.Mark = 0, CountUnread
	}
	if out.Restart != nil && len(*out.Restart) > RestartIDMaxBytes {
		out.Tokens, out.Mark, out.Restart = 0, CountUnread, nil
	}
	return &out
}

// anchored is c as a record carries it beside anchor ([ResumedCount.bounded]),
// and that anchor: one no record may carry ([ValidCountAnchor]) is none, and the
// count beside it [CountUnread], its identity with it, as a reader of the
// session writes a count whose anchor does not read; nil for no count, whatever
// anchor is.
func (c *ResumedCount) anchored(anchor string) (*ResumedCount, string) {
	if c == nil {
		return nil, ""
	}
	out := c.bounded()
	if !ValidCountAnchor(anchor) {
		out.Tokens, out.Mark, out.Restart = 0, CountUnread, nil
		return out, ""
	}
	return out, anchor
}

// same reports whether c and o say the same of a session's count, a nil one
// none at all.
func (c *ResumedCount) same(o *ResumedCount) bool {
	switch {
	case c == nil || o == nil:
		return c == o
	case (c.Restart == nil) != (o.Restart == nil):
		return false
	case c.Restart != nil && *c.Restart != *o.Restart:
		return false
	}
	return c.Tokens == o.Tokens && c.Mark == o.Mark
}

// RestartedSince reports whether a session whose thread last restarted at
// basis, as the job's launch knew it ([LaunchRecord.RestartBasis]), restarted
// again in that job, as count, a whole read of the job's copy, finds it. A
// restart the job appended lies after its brief, its first record, and a resume
// hands its model nothing before a restart but what it left, so the next run
// may lack the brief.
//
// BY IDENTITY, NEVER BY COUNT: the harness trims a long thread to its last
// compaction on, so a thread can hold fewer restarts than its basis and still
// have restarted; the trim keeps the newest restart. TRUE WHEREVER IT CANNOT
// READ: no count, one not read whole or not by its release's rules
// ([ResumedCount.Restarted]), or an unknown basis and any restart at all.
func RestartedSince(basis *string, count *ResumedCount) bool {
	newest, read := count.Restarted()
	switch {
	case !read:
		return true
	case basis == nil:
		return newest != ""
	}
	return newest != *basis
}

// RestartBasis is the newest restart of the session l's job took up, as its
// launch knew it ([LaunchRecord.BasisRestart]): a thread that restarts nowhere
// where the job's box said it started a session of its own, whatever the launch
// handed it, and else what the launch recorded, nil where that is not known.
func (l LaunchRecord) RestartBasis() *string {
	if l.SessionStart == SessionStartFresh {
		return new("")
	}
	return l.BasisRestart
}

// restartOf is the newest restart a count read, as a basis records it
// ([PriorBox.Restart]): nil where it was not read.
func restartOf(c *ResumedCount) *string {
	newest, read := c.Restarted()
	if !read {
		return nil
	}
	return &newest
}
