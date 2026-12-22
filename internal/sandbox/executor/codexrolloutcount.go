package executor

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/crewlet/crewlet/internal/jsonscan"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT CODEX COUNTS A SESSION AT BEFORE ITS NEXT REQUEST, read off the rollout
// a capture packed ([codexCounting.line]) and never less than it. The next
// request of a carried session always opens a turn (`exec resume` is one), and
// before a turn Codex 0.171.0 compares with its limit the newest token_count's
// last_token_usage.total_tokens AND its own estimate of what that figure may
// leave out ([codexItems]): the items a turn that failed left after the model's
// newest, and the reasoning of the turns before the last (its
// context_manager/history.rs, and measured). The new turn's brief it does not
// count. A rollout with no such figure, or a compaction after the newest, holds
// what no rollout states (the system prompt and tools), so the count is marked.

// codexChargeBytes is the fewest bytes Codex's own estimate counts as a
// token: it estimates a text at its UTF-8 length over four, rounded up
// (CODEX-MEASURE §16.4).
const codexChargeBytes sandbox.Charge = 4

// codexCountRead reports whether release is one whose count rule this build
// read: a SET, never a range, as each harness's is ([openCodeCountRead]).
func codexCountRead(release string) bool { return release == codexCarryRelease }

// codexCounting is one walk's account of a rollout for the count, what it rests
// on and the meter's figure ([codexCounting.line]).
type codexCounting struct {
	// anchored says a token_count stated Codex's figure, base, reasoned that it
	// holds the reasoning of every turn, and compacted that a compaction ended
	// after it.
	anchored, reasoned, compacted bool
	base                          int64
	// items is what the session's items since its newest compaction add to base.
	items codexItems
	// figure is the input of the newest request that stated one.
	figure int64
	// hash is the `comp_hash` of the model the newest turn ran on, "" for one
	// its catalogue gives none, or none a record may carry: Codex summarises a
	// session first, on that model and whatever its count, for a turn on one of
	// another ([codexPointOf]).
	hash string
	// restart names the newest compaction, "" for none; unnamed says its
	// window id did not read as one a count carries.
	restart string
	unnamed bool
}

// codexItems is what a run of a session's items, in their order from its start
// or from a compaction, adds to Codex's newest figure ([codexCounting.count]).
type codexItems struct {
	// wrote says the model wrote one of them, and tail is no less than Codex's
	// estimate of those after its newest: none where it wrote none, since Codex
	// then takes its figure for them all. media says one of the tail holds an
	// image or audio, which it estimates by its pixels or its length.
	wrote, media bool
	tail         int64
	// older is Codex's estimate of the encrypted reasoning before the newest
	// message that opens a turn, and newer of that since.
	older, newer int64
}

// take adds item, the session's next. EVERY MESSAGE THE MODEL DID NOT WRITE
// OPENS A TURN here, where Codex passes over one of its own (the working
// directory, a hook's words): so older may hold more than Codex counts, never
// less.
func (h *codexItems) take(item *codexCountItem) {
	switch {
	case codexModelWrote(item.typ, item.role):
		h.wrote, h.media, h.tail = true, false, 0
		if item.typ == "reasoning" {
			h.newer += codexReasoningTokens(item.sealed)
		}
	case h.wrote:
		h.media = h.media || item.media
		h.tail += codexChargeBytes.Tokens(item.size)
	}
	if item.typ == "agent_message" || item.typ == "message" && item.role == "user" {
		h.older, h.newer = h.older+h.newer, 0
	}
}

// codexModelWrote reports whether Codex takes an item of kind, by role, for its
// model's own (its is_model_generated_item): what answers a request
// ([codexReply]), a call its provider runs, and a remote compaction's summary.
func codexModelWrote(kind, role string) bool {
	switch kind {
	case "tool_search_call", "image_generation_call", "compaction", "compaction_summary", "context_compaction":
		return true
	}
	return codexReply(kind, role)
}

// codexReasoningTokens is Codex's estimate of a reasoning item whose encrypted
// content is n bytes of base64: what that decodes to, less 650 bytes of its
// envelope (its estimate_reasoning_length).
func codexReasoningTokens(n int64) int64 { return codexChargeBytes.Tokens(n*3/4 - 650) }

// codexCountItem is what the count reads of one of a session's items, the
// payload of a `response_item` line or an item a compaction kept: its type and
// role, its size as written, which no estimate Codex makes of it passes but a
// medium's, how long its encrypted content is, and whether it holds a medium.
type codexCountItem struct {
	typ, role    string
	size, sealed int64
	media        bool
}

// member reads the item's member name, and reports whether it is one the count
// reads (one that is not is left unread) and whether its decode takes it.
func (i *codexCountItem) member(w *lineWalk, name string, k jsonscan.Kind) (mine, ok bool, err error) {
	switch name {
	case "type":
		i.typ, ok, err = w.wordField(k)
	case "role":
		i.role, ok, err = w.wordField(k)
	case "encrypted_content":
		i.sealed, ok, err = w.textLength(k)
	case "content", "output":
		var media bool
		media, err = codexHoldsMedia(w, k)
		i.media, ok = i.media || media, true
	default:
		return false, true, nil
	}
	return true, ok, err
}

// codexHoldsMedia passes over the value k begins, a message's content or a
// call's output, and reports whether it is a list with an image or audio in it.
func codexHoldsMedia(w *lineWalk, k jsonscan.Kind) (bool, error) {
	if k != jsonscan.ArrayStart {
		return false, w.skip(k)
	}
	media := false
	err := w.elements(func(k jsonscan.Kind) (bool, error) {
		if k != jsonscan.ObjectStart {
			return true, w.skip(k)
		}
		return true, w.passObject(func(kind string) {
			media = media || kind == "input_image" || kind == "input_audio"
		})
	})
	return media, err
}

// codexCountLine is what the count reads of one rollout line on the notes walk
// ([codexCountLine.read]), each member by its whole-line decode's field
// ([fieldKind]): its type and ordinal, and its payload's [codexCountPayload].
// A line one member refuses is read as none.
type codexCountLine struct {
	// compaction, where a read asks the newest summary, is the line's.
	compaction *codexCompaction
	typ        string
	ordinal    int64
	took       bool
	codexCountPayload
}

// codexCountPayload is what the count reads of a line's payload: the item it
// is, its type every payload's; a token count's last usage and whether that
// holds the reasoning of every turn; a turn's compaction hash; and a
// compaction's window id, with what the items it kept come to. Each word is
// held to [transcriptNameMaxBytes] (windowLong says the id ran past; a hash
// that did is none).
type codexCountPayload struct {
	item                 codexCountItem
	info, last, reasoned bool
	input, total         int64
	hash                 string
	windowID             string
	windowLong           bool
	kept                 codexItems
}

// read reads the line's members, its opening brace current.
func (l *codexCountLine) read(w *lineWalk) error {
	*l = codexCountLine{took: true, compaction: l.compaction}
	l.compaction.start()
	return w.members(func(name string, k jsonscan.Kind) error {
		var ok bool
		var err error
		switch name {
		case "type":
			l.typ, ok, err = w.wordField(k)
			l.compaction.envelopeTook(ok)
		case "ordinal":
			l.ordinal, ok, err = w.intField(k)
		case "payload":
			l.codexCountPayload = codexCountPayload{}
			l.compaction.payloadStart()
			l.item.size, ok, err = w.sizedObjectField(k, l.payloadMember(w))
			l.compaction.payloadTook(ok)
		case "timestamp", "metadata":
			return l.compaction.envelopeField(w, name, k)
		default:
			return w.skip(k)
		}
		l.took = l.took && ok
		return err
	})
}

// payloadMember reads one member of the line's payload.
func (l *codexCountLine) payloadMember(w *lineWalk) func(name string, k jsonscan.Kind) error {
	return func(name string, k jsonscan.Kind) error {
		mine, ok, err := l.item.member(w, name, k)
		if mine {
			l.took = l.took && ok
			return err
		}
		switch name {
		case "window_id":
			var id recordWord
			id, ok, err = w.idField(k)
			l.windowID, l.windowLong = id.text, id.long
		case "comp_hash":
			var hash recordWord
			hash, ok, err = w.idField(k)
			l.hash = hash.text
		case "info":
			l.info, l.last, l.reasoned, l.input, l.total = k == jsonscan.ObjectStart, false, false, 0, 0
			ok, err = w.objectField(k, l.infoMember(w))
		case "replacement_history":
			l.kept = codexItems{}
			ok, err = w.listField(k, l.keptItem(w))
		case "message":
			return l.compaction.messageField(w, k, l.typ)
		default:
			return w.skip(k)
		}
		l.took = l.took && ok
		return err
	}
}

// keptItem reads one of the items a compaction kept, into what they come to.
func (l *codexCountLine) keptItem(w *lineWalk) func(k jsonscan.Kind) error {
	return func(k jsonscan.Kind) error {
		var item codexCountItem
		size, ok, err := w.sizedObjectField(k, func(name string, k jsonscan.Kind) error {
			mine, ok, err := item.member(w, name, k)
			if !mine {
				return w.skipMember(name, k)
			}
			l.took = l.took && ok
			return err
		})
		item.size = size
		l.kept.take(&item)
		l.took = l.took && ok
		return err
	}
}

// infoMember reads one member of a token count's info.
func (l *codexCountLine) infoMember(w *lineWalk) func(name string, k jsonscan.Kind) error {
	return func(name string, k jsonscan.Kind) error {
		var ok bool
		var err error
		switch name {
		case "last_token_usage":
			l.last, l.input, l.total = k == jsonscan.ObjectStart, 0, 0
			ok, err = w.objectField(k, l.usageMember(w))
		case "last_usage_includes_reasoning":
			l.reasoned, ok, err = w.flagField(k)
		default:
			return w.skip(k)
		}
		l.took = l.took && ok
		return err
	}
}

// usageMember reads one member of a token count's last usage.
func (l *codexCountLine) usageMember(w *lineWalk) func(name string, k jsonscan.Kind) error {
	return func(name string, k jsonscan.Kind) error {
		var ok bool
		var err error
		switch name {
		case "input_tokens":
			l.input, ok, err = w.intField(k)
		case "total_tokens":
			l.total, ok, err = w.intField(k)
		default:
			return w.skip(k)
		}
		l.took = l.took && ok
		return err
	}
}

// line takes one rollout line: THE ONE RULE of Codex's count, as measured
// (CODEX-MEASURE §16.4): the newest token_count's last total, per request and
// never the cumulative one, rewritten by Codex as its estimate of the history
// a compaction replaced; and what the items a resume rebuilds the session from
// add to it, which a compaction's own list starts over.
func (c *codexCounting) line(l *codexCountLine) {
	switch {
	case l.typ == "response_item":
		c.items.take(&l.item)
	case l.typ == "inter_agent_communication":
		// Another agent's message, which a resume makes an item of its own.
		c.items.take(&codexCountItem{typ: "agent_message", size: l.item.size})
	case l.typ == "compacted":
		c.items = l.kept
		// A WINDOW ID NO COUNT CARRIES (past [sandbox.RestartIDMaxBytes]) leaves
		// the restart unnamed and the count unread, never named by the ordinal:
		// a count the restart's identity cannot follow is no bound. Only a
		// compaction of no id is named by its ordinal.
		c.compacted, c.restart = true, l.windowID
		c.unnamed = l.windowLong || len(l.windowID) > sandbox.RestartIDMaxBytes
		switch {
		case c.unnamed:
			c.restart = ""
		case c.restart == "":
			c.restart = "ordinal-" + strconv.FormatInt(l.ordinal, 10)
		}
	case l.typ == "event_msg" && l.item.typ == "token_count" && l.info && l.last:
		c.anchored, c.reasoned, c.compacted, c.base = true, l.reasoned, false, max(l.total, 0)
		if l.input > 0 {
			c.figure = l.input
		}
	case l.typ == "turn_context":
		c.hash = ""
		if sandbox.ValidCountAnchor(l.hash) {
			c.hash = l.hash
		}
	}
}

// count is the count c read, under marks the read set before the walk.
func (c *codexCounting) count(marks countMarks) *sandbox.ResumedCount {
	switch {
	case c.unnamed:
		marks = marks.with(sandbox.CountUnread)
	case !c.anchored:
		marks = marks.with(sandbox.CountUnanchored)
	case c.compacted:
		marks = marks.with(sandbox.CountCompacted)
	case c.items.media:
		marks = marks.with(sandbox.CountMedia)
	}
	restart := c.restart
	out := &sandbox.ResumedCount{Restart: &restart}
	switch mark := marks.first(); mark {
	case "":
		out.Tokens = c.base + c.items.tail
		if !c.reasoned {
			out.Tokens += c.items.older
		}
	case sandbox.CountUnread, sandbox.CountRelease:
		out.Mark, out.Restart = mark, nil
	default:
		out.Mark = mark
	}
	return out
}

// errCodexArchive is an archive that holds no one Codex rollout.
var errCodexArchive = errors.New("executor: the archive holds no one Codex rollout")

// codexMeter reads a Codex archive, as kept, once within ctx: the figure,
// Codex's count of the session by the rules of release with its anchor, and the
// estimate of its next request, the count's bound; and, into summary where it is not nil,
// the newest compaction's summary. An archive that does not read to its end,
// or holds no one rollout, has no figure and an unread count.
func codexMeter(ctx context.Context, r io.Reader, release string, summary *summaryRead) (meterReading, error) {
	var marks countMarks
	if !codexCountRead(release) {
		marks = marks.with(sandbox.CountRelease)
	}
	var c codexCounting
	err := codexArchiveRollout(r, func(rollout io.Reader) error { return c.read(ctx, rollout, summary) })
	if err != nil {
		return meterReading{count: (&codexCounting{}).count(marks.with(sandbox.CountUnread))}, err
	}
	read := meterReading{tokens: c.figure, count: c.count(marks), anchor: c.hash}
	if n, ok := read.count.Bound(); ok {
		read.next = sandbox.NextRequest{Tokens: n}
	}
	return read, nil
}

// read reads a rollout's lines into c on the notes walk ([lineWalk.setupNotes]),
// and each compaction's into summary where it is not nil ([codexCompaction]),
// holding no line: a torn last line is never read, and a line past its bound
// fails the read ([errCodexRolloutLine]).
func (c *codexCounting) read(ctx context.Context, rollout io.Reader, summary *summaryRead) error {
	var w lineWalk
	w.setupNotes(bufio.NewReaderSize(rollout, lineChunkBytes), codexWalkBound)
	w.passImages()
	var l codexCountLine
	if summary != nil {
		l.compaction = &codexCompaction{message: *summary.newWords()}
	}
	for n := 1; ; n++ {
		line, err := w.noteLine(ctx, func() error { return l.read(&w) })
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			return fmt.Errorf("executor: reading codex rollout line %d: %w", n, err)
		case line.none, line.torn:
			return nil
		case line.past:
			return fmt.Errorf("%w: line %d", errCodexRolloutLine, n)
		}
		if line.object && l.took {
			c.line(&l)
		}
		if summary != nil && line.object {
			l.compaction.into(summary, l.typ, false)
		}
		if line.ended {
			return nil
		}
	}
}

// codexArchiveRollout hands each the one rollout a gzipped Codex archive
// holds ([codexIsMember]); errCodexArchive where it holds none or more.
func codexArchiveRollout(r io.Reader, each func(io.Reader) error) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotGzip, err)
	}
	tr := tar.NewReader(zr)
	read := false
	for {
		h, err := tr.Next()
		switch {
		case errors.Is(err, io.EOF) && read:
			return nil
		case errors.Is(err, io.EOF):
			return errCodexArchive
		case err != nil:
			return fmt.Errorf("%w: %w", errNotTar, err)
		}
		if !codexIsMember(h.Name) {
			continue
		}
		if read || h.Typeflag != tar.TypeReg {
			return errCodexArchive
		}
		read = true
		if err := each(tr); err != nil {
			return err
		}
	}
}

// meter reads a Codex archive for the take's meter ([carrier.meter],
// [codexMeter]).
func (Codex) meter(ctx context.Context, r io.Reader, _, release string, _ *passBudget) (meterReading, error) {
	return codexMeter(ctx, r, release, nil)
}

var _ mainThreadHarness = Codex{}

// readMainThread is Codex's read of ask's session in box: the archive the
// job's script packed as the job ended ([codexCapture]), walked once for the
// count, the estimate and the newest summary ([codexMeter]), cheapest check
// first: a release whose rule was not read is [sandbox.CountRelease], and
// one whose summary was not read [summaryReleaseWhy], with no read; an
// archive the box holds none of is [sandbox.CountUnread].
func (Codex) readMainThread(ctx context.Context, box sandbox.Sandbox, paths Paths,
	ask sandbox.MainThreadAsk) sandbox.MainThreadReading {

	var reading sandbox.MainThreadReading
	counts := (ask.Count || ask.Next) && codexCountRead(ask.Release)
	if ask.Count && !codexCountRead(ask.Release) {
		reading.Count = &sandbox.ResumedCount{Mark: sandbox.CountRelease}
	}
	var large passBudget
	defer large.release()
	var summary *summaryRead
	if ask.Summary {
		if why := summaryReleaseWhy(ask.Release, codexCarryRelease); why != "" {
			reading.Summary = summaryUnread(why)
		} else {
			summary = &summaryRead{claim: newSummaryClaim(ctx, &large)}
		}
	}
	if !counts && summary == nil {
		return reading
	}
	body, err := box.OpenFile(ctx, paths.SessionCapture())
	if err != nil {
		if ask.Count && counts {
			reading.Count = &sandbox.ResumedCount{Mark: sandbox.CountUnread}
		}
		if summary != nil {
			reading.Summary = summaryUnread("the session's archive did not open: " + err.Error())
		}
		return reading
	}
	defer func() { _ = body.Close() }()
	read, err := codexMeter(ctx, body, ask.Release, summary)
	if ask.Count && counts {
		reading.Count, reading.Anchor = read.count, read.anchor
	}
	if ask.Next && counts {
		reading.Next = read.next
	}
	if summary != nil {
		if err != nil {
			summary.fail("the session's archive did not read to its end: " + err.Error())
		}
		reading.Summary = summary.reading()
	}
	return reading
}

// threadTraits is what Codex's main-thread read settles: the archive its
// script packs as it ends, which a cut-off copy may lack what it holds, so
// such a copy is not counted. Receipts come of its confirm off the rollout
// ([recordConfirmer]), which [Runner.ThreadTraits] adds.
func (Codex) threadTraits() sandbox.ThreadTraits {
	return sandbox.ThreadTraits{Reads: true, Summaries: true}
}

// sessionTraits is how a relaunch judges a Codex session: its calls keyed by
// their own call_id, which a resume replays unchanged, and a brief at
// [codexChargeBytes] (each measured, CODEX-MEASURE §16.4), under the point its
// box states ([Codex.readBoxPoint]).
func (Codex) sessionTraits() sandbox.SessionTraits {
	return sandbox.SessionTraits{CallKeying: sandbox.CallKeyingByCallID, Charge: codexChargeBytes}
}
