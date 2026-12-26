package executor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// chainReading is the resume's model ([threadChain]) as a reading of the one
// walk ([walkThread]): every whole line to See, every refused one to Unread,
// and the handle of the line last seen kept for [hookReading], composed after
// it. End is its caller's, at the walk's end, under the read's context.
type chainReading struct {
	c    *threadChain
	last chainHandle
}

var (
	_ threadReading = (*chainReading)(nil)
	_ recordKeeper  = (*chainReading)(nil)
)

func (r *chainReading) line(l threadLine) { r.last, _, _ = r.c.See(l) }

func (r *chainReading) refused(fault *threadLineError) {
	r.last = noChainRecord
	r.c.Unread(fault)
}

func (r *chainReading) end(bool, error) {}

// records is how many items the chain holds ([recordKeeper]), its call ids
// among them: a few records may carry a thread's calls.
func (r *chainReading) records() int { return r.c.items() }

// hookEvent is the event of a hook's firing a take is asked at: the zero
// value is neither, which no take is held at.
type hookEvent uint8

const (
	hookEventNone hookEvent = iota
	hookEventBatch
	hookEventStop
)

// hookEventOf is the event a hook record or an ask names.
func hookEventOf(event string) hookEvent {
	switch event {
	case claudeEventToolBatch:
		return hookEventBatch
	case claudeEventFinish:
		return hookEventStop
	}
	return hookEventNone
}

// askedEventOf is the Claude Code hook event a serve at boundary answered
// ([sandbox.AskedTake.Boundary]): PostToolBatch after a step's calls, Stop at
// the finish.
func askedEventOf(boundary types.SteerBoundary) hookEvent {
	switch boundary {
	case types.SteerBoundaryToolBatch:
		return hookEventBatch
	case types.SteerBoundaryFinish:
		return hookEventStop
	}
	return hookEventNone
}

// hookTake is what one walk keeps of one asked take: its pair's firing, by the
// digest of its toolUseID and its event, the two records' handles, the system
// message's line, the uuids of the context and of the tool result a batch's
// rides (result), and the line of the last restart as the pair closed, or of the
// compactions since that kept it ([hookReading.keep]); the reply the pair closed
// after (before), how many records are followed under it, and whether a reply of
// the model under it proves the model had it (answered, by that reply's record)
// or no later one can (lost); and the firing of the first success whose stdout
// names it. Fixed in size, whatever the thread holds (the package doc's "A hook's
// note, confirmed off its job's main thread").
type hookTake struct {
	firing, stdout     [32]byte
	event, stdoutEvent hookEvent
	system, context    chainHandle
	systemLine         int
	// closedAfter holds beside the walk by parent, which alone would prove too
	// much: after a `/compact` that kept only a later record, the thread goes on
	// under that record, so the next reply hangs under this pair too, and its
	// request does not carry the words (measured on 2.1.330 and 2.1.358).
	closedAfter           int
	before                [32]byte
	followed              int
	answer                [16]byte
	contextID, result     [16]byte
	opened, closed        bool
	answered, lost        bool
	named, namedElsewhere bool
}

// takeFollowMax is how many records under one take's pair a reading follows
// for the reply that proves it read. That reply is the request's right after
// the pair, a few of the harness's own records on, so 256 passes any thread
// it writes, and all the takes' at once are 2^15 uuids.
const takeFollowMax = 256

// hookReading reads, in the one walk beside [chainReading], which of the
// asked takes the job's main thread shows a hook handed its model, and which
// it proves were not ([hookReading.receipts]). The rules and why each holds
// are the package doc's "A hook's note, confirmed off its job's main thread".
type hookReading struct {
	chain  *chainReading
	tokens []string
	takes  []hookTake

	// under is, by uuid, the takes whose pair a record hangs under: a pair's
	// context, then each later record whose parent is in it, so neither what
	// lies before a pair nor the chain's bounds bear on it.
	under map[[16]byte]takeSet
	// reply is the id of the last main reply, by digest, and result the uuid
	// of the last main user record, a batch's last tool result as its hook fires.
	reply  [32]byte
	result [16]byte

	restarts                 threadRestarts
	lastRestart, lastCleared int
	// lastBoundary is the main thread's last compaction boundary's line, and
	// boundary its record.
	lastBoundary             int
	boundary                 chainHandle
	stray, malformed, broken bool
	torn                     bool
	err, askErr              error
}

var _ lineAsker = (*hookReading)(nil)

// unreadTakes is why no walk is made for ask's takes, "" where one is: past
// [maxAskedTakes], a hook record's masks cannot name them, so a later build's
// longer list is refused before the thread is opened.
func unreadTakes(ask sandbox.MainThreadAsk) string {
	if len(ask.Takes) > maxAskedTakes {
		return fmt.Sprintf("%v: %d asked, %d held", errAskedPastMasks, len(ask.Takes), maxAskedTakes)
	}
	return ""
}

// newHookReading reads takes off the handles chain files; past
// [maxAskedTakes] of them, which [unreadTakes] refuses first, it decides none
// ([threadReader.Asking]).
func newHookReading(chain *chainReading, takes []sandbox.AskedTake) *hookReading {
	r := &hookReading{chain: chain, tokens: make([]string, len(takes)), takes: make([]hookTake, len(takes)),
		under: map[[16]byte]takeSet{}}
	for i, take := range takes {
		r.tokens[i] = claudeTakeToken(take.Take)
	}
	return r
}

// ask asks reader for the takes' tokens; a refusal decides none of them.
func (r *hookReading) ask(reader *threadReader) { r.askErr = reader.Asking(r.tokens) }

func (r *hookReading) line(l threadLine) {
	before := r.lastRestart
	if r.restarts.See(l.Head) {
		r.lastRestart = l.N
	}
	if !l.Head.Main() || !l.Head.Chained() {
		return
	}
	id, under := r.follow(l)
	r.withdraw(l)
	switch l.Head.Type {
	case recordSystem:
		if l.Head.Subtype == subtypeCompactBoundary {
			r.lastBoundary, r.boundary = l.N, r.chain.last
			r.keep(l, id, before)
		}
	case recordUser:
		r.result = id
	case recordAssistant:
		// A REPLY WHOSE REQUEST CLEARED TOOL RESULTS may have cleared a batch's
		// note with its result, so every batch pair before it is read as
		// before a restart; a reply that does not read, as one that did.
		cleared, err := l.ToolResultsCleared()
		if cleared || err != nil {
			r.lastCleared = l.N
		}
		r.answer(l, id, under, cleared || err != nil)
	case recordAttachment:
		r.attachment(l, id, r.chain.last)
	}
}

// follow is l's uuid, zero where it is no canonical one, and the takes whose
// pair l hangs under, which it files l under too. A UUID GIVEN AGAIN stands for
// both its records, so it keeps only the takes both hang under, where the first
// hangs under a pair; one whose first hangs under none is not known given
// before, and counts by the second alone (no session is known to write it).
func (r *hookReading) follow(l threadLine) (id [16]byte, under takeSet) {
	if parent, _ := writtenParent(l.Head); parent.named {
		under = r.under[parent.uuid]
	}
	text, err := l.UUID()
	id, canonical := uuidBytes(text)
	if err != nil || !canonical {
		return [16]byte{}, under
	}
	if given, again := r.under[id]; again {
		for i := range given {
			given[i] &= under[i]
		}
		r.under[id] = given
		return id, under
	}
	r.file(id, under)
	return id, under
}

// file files the record of uuid id under takes, each but one that follows
// [takeFollowMax] records already.
func (r *hookReading) file(id [16]byte, takes takeSet) {
	filed := r.under[id]
	for i := range r.takes {
		if t := &r.takes[i]; takes.has(i) && !filed.has(i) && t.followed < takeFollowMax {
			filed.add(i)
			t.followed++
		}
	}
	if !filed.none() {
		r.under[id] = filed
	}
}

// keep carries over l, a compaction's boundary of uuid id, every pair whose
// words its `preservedMessages` names: the requests after it carry them whole
// (#3526, measured), so a reply under l proves the message read. THE ONE RESTART
// THAT LOSES NOT EVERY PAIR, and it brings back none that a restart before it,
// the last on line before, lost. A Stop's pair is named by its context's uuid, a
// batch's by its tool result's too, which it rides: a list of half of it, one
// that does not read or lists what is no record, or a segment names none.
func (r *hookReading) keep(l threadLine, id [16]byte, before int) {
	kept, err := l.Preserved()
	if err != nil || kept.Nowhere || id == ([16]byte{}) {
		return
	}
	names := func(u [16]byte) bool { return u != [16]byte{} && slices.Contains(kept.UUIDs, u) }
	var carried takeSet
	for i := range r.takes {
		t := &r.takes[i]
		if t.closed && t.closedAfter == before && names(t.contextID) && (t.event != hookEventBatch || names(t.result)) {
			t.closedAfter = l.N
			carried.add(i)
		}
	}
	r.file(id, carried)
}

// withdraw takes back the proof of every take whose answer l's retraction list
// names, or may name: a reply its harness withdrew, as a refused one, is none
// the conversation went on from. A later reply under the pair proves it again,
// but where the list names, or may name, the pair's own context: no later request
// carries it, though a reply before had it.
func (r *hookReading) withdraw(l threadLine) {
	retracted, err := l.Retracted()
	names, all := retracted.Prefixes()
	if err == nil && all && len(names) == 0 {
		return
	}
	for i := range r.takes {
		t := &r.takes[i]
		if err != nil || !all || slices.Contains(names, [chainPrefixBytes]byte(t.answer[:chainPrefixBytes])) {
			t.answered = false
		}
		if t.closed && (err != nil || !all || slices.Contains(names, [chainPrefixBytes]byte(t.contextID[:chainPrefixBytes]))) {
			t.lost = true
		}
	}
}

// attachment reads l, a main-thread chained attachment record of uuid id whose
// handle in the chain is h.
func (r *hookReading) attachment(l threadLine, id [16]byte, h chainHandle) {
	kind, err := l.AttachmentType()
	if _, formErr := l.AttachmentWellFormed(); err != nil || formErr != nil {
		r.malformed = true
		return
	}
	if kind != hookSuccess && kind != hookSystemMessage && kind != hookAdditionalContext {
		return
	}
	firing, isString := l.AttachmentToolUseID()
	name, err := l.HookEvent()
	if !isString || err != nil {
		r.malformed = true
		return
	}
	event := hookEventOf(name)
	content, stdout := l.HookTakes()
	switch kind {
	case hookSystemMessage:
		r.open(content, firing, event, h, l.N)
		return
	case hookSuccess:
		r.said(stdout, firing, event)
	case hookAdditionalContext:
		r.close(firing, event, id, h)
	}
	if !content.none() {
		r.stray = true
	}
}

// open is a system message of firing at event, record h on line n, naming
// named: each opens its take's pair, unless another firing did, or the event is
// none a take is asked at, either a stray name.
func (r *hookReading) open(named takeSet, firing [32]byte, event hookEvent, h chainHandle, n int) {
	for i := range r.takes {
		if !named.has(i) {
			continue
		}
		t := &r.takes[i]
		if event == hookEventNone || t.opened {
			r.stray = true
			continue
		}
		t.opened, t.firing, t.event, t.system, t.systemLine = true, firing, event, h, n
	}
}

// close is an additional context of firing at event, record h of uuid id: it
// closes every pair that firing's system message opened before it, and the
// records under it are followed from here on.
func (r *hookReading) close(firing [32]byte, event hookEvent, id [16]byte, h chainHandle) {
	var closed takeSet
	for i := range r.takes {
		t := &r.takes[i]
		if t.opened && !t.closed && t.firing == firing && t.event == event {
			t.closed, t.context, t.contextID, t.closedAfter, t.before = true, h, id, r.lastRestart, r.reply
			t.result = r.result
			closed.add(i)
		}
	}
	if id != ([16]byte{}) {
		r.file(id, closed)
	}
}

// answer is a main reply on line l, of uuid id, under the pairs of under;
// cleared is whether its request cleared tool results or says so unreadably. It
// ANSWERS every pair it hangs under that no restart came after but compactions
// that kept it, the proof its request carried the note, but a batch's where it
// cleared, which loses it for every later reply too, one before it withdrawn or
// not. A reply its harness or a mod wrote ([threadLine.ModOutput]) proves
// nothing, nor does a later piece of the reply the pair closed after, whose
// request went before.
func (r *hookReading) answer(l threadLine, id [16]byte, under takeSet, cleared bool) {
	failed, failedErr := l.APIError()
	model, modelErr := l.Model()
	mod, modErr := l.ModOutput()
	if failed || failedErr != nil || modelErr != nil || model == "<synthetic>" || mod || modErr != nil {
		return
	}
	said, err := l.MessageID()
	if err != nil {
		return
	}
	r.reply = sha256.Sum256([]byte(said))
	for i := range r.takes {
		t := &r.takes[i]
		switch {
		case !t.closed || t.lost || t.closedAfter != r.lastRestart:
		case cleared && t.event == hookEventBatch:
			t.lost = true
		case t.answered:
		case under.has(i) && t.before != r.reply && id != ([16]byte{}):
			t.answered, t.answer = true, id
		}
	}
}

// said is a success of firing at event whose stdout names named, kept to be
// held to each take's own pair at the end.
func (r *hookReading) said(named takeSet, firing [32]byte, event hookEvent) {
	for i := range r.takes {
		if !named.has(i) {
			continue
		}
		t := &r.takes[i]
		switch {
		case !t.named:
			t.named, t.stdout, t.stdoutEvent = true, firing, event
		case t.stdout != firing || t.stdoutEvent != event:
			t.namedElsewhere = true
		}
	}
}

func (r *hookReading) refused(*threadLineError) { r.broken = true }

func (r *hookReading) end(torn bool, err error) { r.torn, r.err = torn, err }

// receipts decides each take ask asked once the walk has ended, Ending the
// chain under ctx: Held, Restarted, Absent, or none of these with Why (the
// package doc's "A hook's note, confirmed off its job's main thread"). Its
// caller walks for no take [unreadTakes] refuses.
func (r *hookReading) receipts(ctx context.Context, ask sandbox.MainThreadAsk) sandbox.TakeReceipts {
	if r.askErr != nil {
		return sandbox.TakeReceipts{Why: fmt.Sprintf("the takes were not asked of the thread: %v", r.askErr)}
	}
	if r.err != nil {
		return sandbox.TakeReceipts{Why: fmt.Sprintf("the thread was not read to its end: %v", r.err)}
	}
	chain, unheld := r.chain.c, ""
	if err := chain.End(ctx); err != nil {
		unheld = fmt.Sprintf("the resume's model of the thread was not decided: %v", err)
	} else if !claudeResumeRead(ask.Release) {
		unheld = fmt.Sprintf("the release that ran the job, %q, is older than %s, the oldest whose resume was read",
			ask.Release, holdingsWriterFloor)
	}
	var out sandbox.TakeReceipts
	why := func(take, reason string) {
		if out.Why == "" {
			out.Why = "take " + take + ": " + reason
		}
	}
	unplaced, unknown := chain.Unknown()
	stray := r.stray
	held := make([]bool, len(ask.Takes))
	var heldAt [hookEventStop + 1]bool
	for i, take := range ask.Takes {
		t, event := r.takes[i], askedEventOf(take.Boundary)
		if t.opened && (!t.closed || t.event != event) {
			stray = true
		}
		if t.named && (!t.opened || t.stdout != t.firing || t.stdoutEvent != t.event || t.namedElsewhere) {
			stray = true
		}
		if !t.opened || !t.closed || t.event != event || event == hookEventNone {
			continue
		}
		compacted := t.systemLine < r.lastBoundary
		alike := unheld == "" && !compacted && chain.Alike(t.system) && chain.Alike(t.context)
		handed := alike && chain.Sent(t.system) == handedYes && chain.Sent(t.context) == handedYes
		restarted := r.lastRestart > t.systemLine || (event == hookEventBatch && r.lastCleared > t.systemLine)
		switch {
		case handed && !restarted:
			held[i], heldAt[event] = true, true
			out.Held = append(out.Held, take.Take)
			// THE SERVE'S INSTANT: its hook runs once every call of the step is
			// answered, and the request that carries it waits on the hook.
			out.Saw(take.Take, take.At)
		case t.answered:
			out.Restarted = append(out.Restarted, take.Take)
			out.Saw(take.Take, take.At)
		case handed:
			out.Restarted = append(out.Restarted, take.Take)
		case unheld != "":
			why(take.Take, unheld+", and no reply of the model proves it read")
		case compacted:
			why(take.Take, "its pair lies before the last compaction, and no reply of the model proves it read")
		case !alike:
			why(take.Take, "the thread is not one every size path of the resume reads alike where its pair lies, "+
				"and no reply of the model proves it read")
		default:
			why(take.Take, "the resumed session's request does not hold its pair: "+string(chain.SentWhy(t.system))+", "+
				string(chain.SentWhy(t.context)))
		}
	}
	unproven := ""
	switch {
	case !ask.Ended:
		unproven = "the job's harness did not end its own run"
	case r.broken:
		unproven = "a line of the thread is no record"
	case r.torn:
		unproven = "the thread's last piece is torn"
	case r.lastRestart > 0:
		unproven = "the thread restarts"
	case r.malformed:
		unproven = "a hook record's fields are not of their type"
	case stray:
		unproven = "an asked take is named outside its own pair"
	case unknown:
		unproven = "the resume's model cannot place the thread: " + chain.unplaced(unplaced)
	}
	for i, take := range ask.Takes {
		t, event := r.takes[i], askedEventOf(take.Boundary)
		switch {
		case held[i], t.opened && t.closed && t.event == event && event != hookEventNone:
			continue
		case t.opened:
			why(take.Take, "its pair is split")
		case unproven != "":
			why(take.Take, unproven)
		case event == hookEventNone || !heldAt[event]:
			why(take.Take, "no other asked take at its event is held")
		default:
			out.Absent = append(out.Absent, take.Take)
		}
	}
	return out
}
