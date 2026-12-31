package prompts

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// WakeHeadOpen and WakeHeadClose are the heading a wake opens with either side
// of its writer ([WakeMessage]): the session reader tells a wake by it, and the
// run's standing instruction quotes it (internal/sandbox/executor's
// wakeHeadOpen, held equal by a test).
const (
	WakeHeadOpen  = "## A message from "
	WakeHeadClose = " about this work, sent while this turn was running"
)

// wakeNameMax bounds a writer's name and another conversation's identity as a
// wake's heading and line show them, in characters: as a wake files them
// ([steer.MaxNameRunes]), so neither crowds the writer's own words out.
const wakeNameMax = steer.MaxNameRunes

// WakeMessage is w as the model of the run it was handed to reads it, b the
// run's session's fence token: a heading naming its writer; the engine's line
// saying who they are to this turn, whom they wrote for and whose permissions
// the run holds ([wakeStanding]); its line saying where it was written, whether
// it asks for an answer, how many characters of it are not shown (w.Cut), which
// earlier runs read it and never answered (w.Earlier), whether the run's own seat
// ([wakeGiven]) or another run of it ([wakeHandedOver]) gave it, and its id, or
// that the run handed it back ([wakeHandle]); then the writer's words, fenced.
//
// ONLY WHAT THE RUN CANNOT KNOW, as statements the engine decides from identity:
// what to do with somebody else's message is the seat's contract's to say, once
// ([ExecutorHeader]).
func WakeMessage(w steer.Wake, b provenance.Boundary, conversation string) string {
	writer := WakeWriter(w, b)
	if w.Happened != nil {
		return eventMessage(w, b, writer)
	}
	if w.InAMeet() {
		return meetMessage(w, b, writer)
	}
	line := "It was written in this turn's conversation"
	if w.Conversation == "" || w.Conversation != conversation {
		line = "It was written in another conversation, " + wakeName(b, w.Conversation, "unnamed") + ","
	}
	if w.OwesAnswer {
		line += " and asks for an answer there."
	} else {
		line += " and asks for no answer."
	}
	if w.Cut > 0 {
		line += " " + strconv.Itoa(w.Cut) + " more characters of it are there."
	}
	line += wakeEarlier(w, b) + wakePlace(w, b) + wakeGiven(w) + wakeHandedOver(w) + " " + wakeHandle(w)
	fenced := provenance.Fence(b, w.Label.Source, w.Label.Trust, w.Label.Authors, w.Text)
	return carried(WakeHeadOpen + writer + WakeHeadClose + "\n" + strings.Join(wakeStanding(w, b, writer), " ") +
		"\n" + line + "\n\n" + fenced)
}

// wakePlace is what w was written on ([wakeOn]), and that it may be on one part of
// it its source does not name, which the run finds where it was written.
func wakePlace(w steer.Wake, b provenance.Boundary) string {
	said := wakeOn(w, b)
	switch {
	case w.Unplaced && provenance.Place(b, w.On) != "":
		said += " It may be on one part of that: its thread shows which."
	case w.Unplaced:
		said += " It may be on one part of its item: its thread shows which."
	}
	return said
}

// wakeOn is the engine's sentence on what w was written on: its item's title
// and the part of it, each quoted, the title said to be one, since it is
// somebody's words and could read as the message's; "" where it names none.
// OUTSIDE THE FENCE, which holds the message's words alone.
func wakeOn(w steer.Wake, b provenance.Boundary) string {
	title, on := provenance.Quoted(b, w.Title, wakeNameMax), provenance.Place(b, w.On)
	switch {
	case title != "" && on != "":
		return " It is on " + on + " of the item titled " + title + "."
	case on != "":
		return " It is on " + on + "."
	case title != "":
		return " It is on the item titled " + title + "."
	}
	return ""
}

// wakeGiven is the sentence on a wake the run's own seat gave it
// ([steer.Wake.Given]), "" for any other and for one the run handed back. THE RUN
// JUDGES IT TOO: nothing the engine matched says it is this run's.
func wakeGiven(w steer.Wake) string {
	if !w.Given || w.HandedBack {
		return ""
	}
	return " This seat judged it part of what this run is doing by what it is about, not by anything it names: " +
		"where it is not, hand it back with `" + toolname.HandBack + "`."
}

// wakeEarlier is the engine's statements on the runs that read w before this one, ""
// for none: but the last where it gave w to this run, which [wakeHandedOver] says.
func wakeEarlier(w steer.Wake, b provenance.Boundary) string {
	runs := w.Earlier
	if w.HandedOver && len(runs) > 0 {
		runs = runs[:len(runs)-1]
	}
	said := ""
	for _, r := range runs {
		said += " " + earlierRead(EarlierRun{Turn: r.Turn, Outcome: r.Outcome, StoppedBy: r.StoppedBy,
			GaveTo: r.GaveTo}, "this message", b)
	}
	return said
}

// wakeHandedOver is the sentences on a wake another run of the seat gave this one
// ([steer.Wake.HandedOver]), "" for any other: whose it was, that it may have been
// acted on, and that this run owes what it asks, whoever wrote it. One this run
// handed back it owes no longer ([wakeHandle]).
func wakeHandedOver(w steer.Wake) string {
	if !w.HandedOver {
		return ""
	}
	giver := "Another run of this seat"
	if n := len(w.Earlier); n > 0 {
		giver = "Your run `" + w.Earlier[n-1].Turn + "`"
	}
	said := " " + giver + " was working on this and gave it to this run. It may already have acted on it."
	if !w.HandedBack {
		said += " This run now owes what it asks for, beside its own task, or hands it back with `" +
			toolname.HandBack + "`."
	}
	return said
}

// eventMessage is w, an event about the run's work ([steer.Wake.Happened]), as
// [WakeMessage] hands it over: the engine's sentence on what happened, what it
// names a line each and quoted, who did it, what the engine asks with it
// ([steer.Wake.Brief]), and the words it carries, if any, inside their fence.
// NOBODY IS SAID TO HAVE WRITTEN IT: whoever closed an issue need not have written
// the description it carries, whose fence names its writer.
func eventMessage(w steer.Wake, b provenance.Boundary, writer string) string {
	said := eventLines(*w.Happened, b, "where it happened")
	line := ""
	if somebodyDid(w) {
		line = " Done by " + wakeActor(w, b) + "."
	}
	if w.OwesAnswer && w.Brief == "" {
		// AN ANSWER OR AN ACT: an assignment is answered by working its item. What
		// the engine asks with it says how itself.
		line += " It asks for an answer or an act where it happened."
	}
	if holds := runsFor(w.RunsFor, b); holds != "" {
		line += " " + holds
	}
	said = append(said, strings.TrimSpace(line+wakeEarlier(w, b)+wakeGiven(w)+wakeHandedOver(w)+" "+wakeHandle(w)))
	if w.Brief != "" {
		said = append(said, "", provenance.Neutralise(b, w.Brief))
	}
	if w.Text != "" {
		said = append(said, "", eventText(w, b))
	}
	return carried(WakeHeadOpen + writer + WakeHeadClose + "\n" + strings.Join(said, "\n"))
}

// eventLines is the engine's sentence on what happened, then what it names, a
// line each and quoted; left says of those it had no room for where they are.
func eventLines(what types.NotificationEvent, b provenance.Boundary, left string) []string {
	said := []string{what.Did}
	for _, f := range what.Facts {
		said = append(said, "- "+f.Label+": "+cmp.Or(provenance.Quoted(b, f.Value, types.MaxFactRunes), "unnamed"))
	}
	if what.Left > 0 {
		said = append(said, "- and "+strconv.Itoa(what.Left)+" more, "+left)
	}
	return said
}

// somebodyDid reports whether the event w tells of names who did it: NOBODY IS
// NAMED where nobody did, an alarm clearing or a monitor's alert.
func somebodyDid(w steer.Wake) bool {
	return w.Relation != steer.RelationEngine &&
		(w.Relation != steer.RelationOutside || w.Account != "" || w.Name != "")
}

// eventText is the words the event w carries, inside their fence.
func eventText(w steer.Wake, b provenance.Boundary) string {
	carries := "The text it carries:"
	if w.Cut > 0 {
		carries = "The text it carries, " + strconv.Itoa(w.Cut) + " characters of it left out:"
	}
	return carries + "\n" + provenance.Fence(b, w.Label.Source, w.Label.Trust, w.Label.Authors, w.Text)
}

// wakeHandle is the sentence naming w by the id `hand_back_message` takes, or,
// for one this run handed back, saying so: on the message's line, since its
// heading ends as the session reader tells a wake by.
func wakeHandle(w steer.Wake) string {
	if w.HandedBack {
		return "This run handed it back with `" + toolname.HandBack + "`, and owes it nothing."
	}
	return "Its id is `" + w.ID + "`."
}

// wakeStanding is the engine's statements on w's writer, each a sentence: their
// relation to this turn (w.Relation), whom they wrote for (w.WritesFor), and
// whose permissions the run holds (w.RunsFor). THE RELATION IS THAT OF WHOM THEY
// WROTE FOR, but under another pin the writer's own, so the writer is said only what
// holds of them: one writing for the requester, or for a lead, is said to write for
// them, and whom the run works for to be that, whomever they wrote it for.
func wakeStanding(w steer.Wake, b provenance.Boundary, writer string) []string {
	carried := w.WritesForAnother() && !w.OtherPin
	forLead := carried && w.Relation == steer.RelationLead
	var said []string
	switch w.Relation {
	case steer.RelationSelf:
		said = append(said, "It is the record of this seat's own action, or of its outcome.")
	case steer.RelationEngine:
		said = append(said, "It is the engine's own record: nobody in the company wrote it.")
	case steer.RelationOwnRun:
		said = append(said, writer+" is this same agent in a session of its own, and not whom this turn works for.")
	default:
		of := w.Relation.Said(writer)
		switch {
		case ownOutsider(w):
			of = writer + " is outside the company, and is whom this turn works for."
		case w.Relation == steer.RelationRequester && carried:
			of = writer + " wrote it for whom this turn works for, under this run's permissions."
		case w.FromRequester() && carried:
			of = writer + " is whom this turn works for, but did not write it for themselves."
		case w.FromRequester():
			of = steer.RelationRequester.Said(writer)
		case forLead:
			of = steer.RelationColleague.Said(writer)
		}
		if of != "" {
			said = append(said, of)
		}
	}
	switch wrote := writesFor(w.WritesFor, b); {
	case w.OtherPin:
		said = append(said, writer+" wrote it for whom this turn works for, under other permissions than "+
			"this run's.")
	case w.Relation == steer.RelationRequester && carried:
	case forLead:
		said = append(said, writer+" wrote it "+wrote+", who leads this seat.")
	case wrote != "":
		said = append(said, writer+" wrote it "+wrote+".")
	}
	if holds := runsFor(w.RunsFor, b); holds != "" {
		said = append(said, holds)
	}
	return said
}

// writesFor is whom a wake was written for as its line says it, "" for
// nobody carried.
func writesFor(p steer.Principal, b provenance.Boundary) string {
	switch p.Kind {
	case types.ActsAsSeat:
		return "for " + wakeName(b, p.Name, "a seat")
	case types.ActsAsCredential:
		return "for the credential " + wakeName(b, p.Name, "unnamed")
	case types.ActsAsNobody:
		return "as this seat's own work"
	case types.ActsAsOutsider:
		return "for " + types.OutsiderSaid
	case types.ActsAsStranger:
		return "for somebody outside the company"
	}
	return ""
}

// runsFor is the sentence saying whose permissions a wake's run holds, ""
// where the wake names nobody.
func runsFor(p steer.Principal, b provenance.Boundary) string {
	const only = ": acting on this message uses only those."
	switch p.Kind {
	case types.ActsAsSeat:
		return "This run works for " + wakeName(b, p.Name, "a seat") + " and holds their permissions" + only
	case types.ActsAsCredential:
		return "This run works for the credential " + wakeName(b, p.Name, "unnamed") + " and holds its apps" +
			only
	case types.ActsAsNobody:
		return "This run is the seat's own work and holds the seat's own permissions" + only
	case types.ActsAsOutsider:
		return "This run works for " + types.OutsiderSaid + ", and holds the seat's own permissions" + only
	case types.ActsAsStranger:
		return "This run works for somebody outside the company and holds no app: acting on this message " +
			"uses none."
	}
	return ""
}

// WakeWriter is w's writer as its heading names them ([WakeMessage]), b the
// run's session's fence token: what a hook's transcript line names them by too,
// so no name can open a line a session's reader takes for a heading. An
// outside writer leads with their platform and account, the name they chose
// after it, each it may have chosen quoted ([quotedName]). The seat's own
// record and the engine's name no person.
//
// AN EVENT'S IS THE ENGINE, which states it: whoever caused it is named beneath
// ([eventMessage]), as having done it.
func WakeWriter(w steer.Wake, b provenance.Boundary) string {
	if w.Happened != nil {
		return "the engine"
	}
	return wakeActor(w, b)
}

// wakeActor is who wrote w, or did what it tells of, as the engine names them.
func wakeActor(w steer.Wake, b provenance.Boundary) string {
	switch {
	case w.Relation == steer.RelationSelf:
		return "this seat"
	case w.Relation == steer.RelationEngine:
		return "the engine"
	case w.Relation == steer.RelationOwnRun:
		return ownRun(b, cmp.Or(w.Name, w.By))
	case w.Relation != steer.RelationOutside && !ownOutsider(w):
		return wakeName(b, cmp.Or(w.Name, w.By), "somebody")
	}
	writer := "somebody outside the company"
	if w.Account != "" {
		writer = wakeName(b, w.Platform, "a vendor's") + " account " + quotedName(b, w.Account)
	}
	if wakeName(b, w.Name, "") != "" && w.Name != w.Account {
		writer += " (shown as " + quotedName(b, w.Name) + ")"
	}
	return writer
}

// ownOutsider reports whether w is the words of the very outsider its run works for: no
// seat, person or credential wrote it ([steer.Wake.By]), so its heading names them by
// their account, as anybody's from outside.
func ownOutsider(w steer.Wake) bool {
	return w.Relation == steer.RelationRequester && w.By == "" && w.WritesFor.Kind == types.ActsAsOutsider
}

// ownRun is another run of the reader's own seat as a meet's lines name it, by
// the key it is addressed by there: a run's, or the seat's handle for the run that
// called the meet, which alone would read as the reader's own name.
func ownRun(b provenance.Boundary, key string) string {
	return "another run of this seat (" + wakeName(b, key, "unnamed") + ")"
}

// quotedName is a name its writer chose as a wake's header shows it: with every
// quote and backslash in it escaped ([provenance.Quoted]), so nothing in it can
// close the quote and read on in the engine's voice; unnamed, unquoted, where
// nothing of it is left to show.
func quotedName(b provenance.Boundary, name string) string {
	return cmp.Or(provenance.Quoted(b, name, wakeNameMax), "unnamed")
}

// MeetWeigh is what a model is to make of a message in a meet it did not write, a
// colleague's, a person's or another run's of its own seat: the meet is where they settle
// a question about shared work, so a message there may ask something of this turn.
const MeetWeigh = "It may ask something of you: weigh it against your task and whom you work for."

// MeetEngineSaid is what a model is to make of the engine's message in a meet
// (a seat that left, the meet's close), stamped [steer.RelationEngine].
const MeetEngineSaid = "It is the engine's record of the meet."

// meetMessage is [WakeMessage] for a message said in a meet: under a wake's
// heading naming the member that said it, the engine's statements on that member
// ([wakeStanding]), the meet and the message's place in its one order, whether
// it asks for an answer, and what to make of it ([MeetWeigh]), with what the
// run was never sent of the meet; then its words inside their fence. The line
// before the fence ends on a whole sentence, so the meet's tools add how to
// answer after it.
func meetMessage(w steer.Wake, b provenance.Boundary, writer string) string {
	said := wakeStanding(w, b, writer)
	told := meetTold{writer: writer, engine: w.Relation == steer.RelationEngine, meet: w.Meet, seq: w.Seq,
		kind: w.MeetKind, asks: w.OwesAnswer, since: w.MeetSince, awaits: w.MeetAwaits, now: w.MeetNow}
	if w.ByKind == iam.ActorHuman || w.ByKind == iam.ActorOperator {
		told.person = w.By
	}
	line := told.said(b)
	if w.Cut > 0 {
		line += " " + strconv.Itoa(w.Cut) + " more characters of it are in the meet."
	}
	head := WakeHeadOpen + writer + WakeHeadClose + "\n"
	if len(said) > 0 {
		head += strings.Join(said, " ") + "\n"
	}
	fenced := provenance.Fence(b, w.Label.Source, w.Label.Trust, w.Label.Authors, w.Text)
	return carried(head + line + " " + told.weigh() + "\n\n" + fenced)
}

// MeetBrief is the brief of a turn a meet's message starts: the line and the
// weighing a running turn's note of it reads ([meetMessage]), then its words
// inside the turn's fence. The writer is named by its key, as the trigger
// carries it, one of the turn's own seat as another run of it ([ownRun]).
func MeetBrief(msg types.MeetMessage, b provenance.Boundary) string {
	engine := msg.From == ""
	writer := "the engine"
	switch {
	case engine:
	case msg.FromRunOf(types.MeetSeatOf(msg.For)):
		writer = ownRun(b, msg.From)
	default:
		writer = wakeName(b, msg.From, "a seat")
	}
	_, words, label := msg.Quoted()
	told := meetTold{writer: writer, engine: engine, meet: msg.MeetID.String(), seq: msg.Seq, kind: msg.Kind,
		asks: msg.AsksAnswer, since: msg.Since, awaits: msg.Awaits}
	if msg.FromKind != "" {
		told.person = msg.From
	}
	return told.said(b) + " " + told.weigh() + "\n\n" +
		provenance.Fence(b, label.Source, label.Trust, label.Authors, words)
}

// meetTold is a meet's message as the lines over its words tell of it: who said it,
// as its reader knows them, person where that is one, by the name the meet addresses
// them by, and the rest as [types.MeetMessage] and [steer.Wake] hold it.
type meetTold struct {
	writer string
	engine bool
	person string
	meet   string
	seq    int
	kind   types.MeetMessageKind
	asks   bool
	since  int
	awaits types.MeetAwaits
	now    steer.MeetNow
}

// said is the line a meet's message is told under: who said it, in which meet,
// its place in the meet's one order and what it is there, and, for a member's or a
// person's, whether it asks for an answer ([meetTold.asked]) and that what the turn says
// back goes with speak_in_meet, or that nobody there waits for it any more ([meetOver]).
// Of a person, that they are one ([types.MeetPersonSaid]). An outcome asks for the
// reader's word on it, which [meetTold.weigh] says.
func (m meetTold) said(b provenance.Boundary) string {
	meet, at := "meet "+wakeName(b, m.meet, "unnamed"), ", message "+strconv.Itoa(m.seq)+"."
	line := m.writer + " said this in " + meet + at
	switch m.kind {
	case types.MeetKindOutcome:
		line = m.writer + " put this outcome to " + meet + at
	case types.MeetKindMissing:
		line = m.writer + " is not done with the outcome of " + meet + ", and says what is missing" + at
	}
	switch {
	case m.engine:
	case m.now != steer.MeetOpen:
		line += m.asked() + meetOver(m.now)
	case m.person != "":
		line += meetAnswerBy + " " + types.MeetPersonSaid(wakeName(b, m.person, "unnamed"))
	case m.kind != types.MeetKindOutcome:
		line += m.asked() + meetAnswerBy
	}
	return line
}

// asked is whether a member's message asks its reader for an answer, or did where its
// meet is told of later. An outcome and what is missing in one ask by what they are, and
// a person marks no message as asking, so none of these is said to ask for nothing.
func (m meetTold) asked() string {
	open := m.now == steer.MeetOpen
	switch {
	case m.kind == types.MeetKindOutcome, m.kind == types.MeetKindMissing, m.person != "":
		return ""
	case m.asks && open:
		return " It asks you for an answer."
	case m.asks:
		return " It asked you for an answer."
	case open:
		return " It asks for no answer."
	}
	return " It asked for no answer."
}

// meetAnswerBy is how a turn says anything back to a message in a meet: in the meet,
// where everyone in it and a person at its page read it, never on the work.
const meetAnswerBy = " Anything you say back goes in the meet, with `" + toolname.SpeakInMeet + "`."

// meetOver is what is said of an answer to a member's message whose meet stands at
// now since: NEVER AS ONE STILL AWAITED in a meet that closed or that the run left,
// which takes no word of it.
func meetOver(now steer.MeetNow) string {
	read := "`" + toolname.ReadMeet + "`"
	switch now {
	case steer.MeetClosed:
		return " The meet has closed since: " + read + " shows how it ended, and what still matters of your " +
			"answer goes where the work is."
	case steer.MeetLeft:
		return " This run has left the meet since: what still matters of your answer goes where the work is."
	}
	return " Whether the meet is still open could not be read just now: " + read + " shows it. While it is, " +
		"anything you say back goes there, with `" + toolname.SpeakInMeet + "`."
}

// weigh is what to make of a meet's message: a member's may ask something
// ([MeetWeigh]), the engine's is its record ([MeetEngineSaid]). Then what its reader
// was never sent ([types.MeetSinceSaid]), and, while the meet is open, the outcome it
// waits for the reader's word on ([types.MeetAwaits.Said]).
func (m meetTold) weigh() string {
	weigh := MeetWeigh
	if m.engine {
		weigh = MeetEngineSaid
	}
	if missed := types.MeetSinceSaid(m.seq, m.since); missed != "" {
		weigh += " " + missed
	}
	if awaited := m.awaits.Said(); awaited != "" && m.now == steer.MeetOpen {
		weigh += " " + awaited
	}
	return weigh
}

// wakeName is name as a wake's heading or line shows it ([provenance.OneLine]): at
// most [wakeNameMax] characters of it, and nobody where it names none. A line break
// in a writer's name could otherwise end the heading and open another.
func wakeName(b provenance.Boundary, name, nobody string) string {
	return cmp.Or(provenance.OneLine(b, name, wakeNameMax), nobody)
}

// wakesAgainHeader opens the wakes a session is told again that it may not show
// ([WakesReadAgain]).
const wakesAgainHeader = "## Messages about this work that the session above may not show"

// WakesReadAgain is the section that tells a continued session again the wakes
// its job was handed that it may not show, each rendered as [WakeMessage]
// renders it, "" for none: told as ones it MAY ALREADY SHOW, one message
// wherever shown, as [NotesReadAgain] tells notes, since a model reading one
// twice could act on it twice. COUNTED: a message the session never had can
// follow them (runner's toldWakes), and only the count says where they end.
func WakesReadAgain(messages []string) string {
	if len(messages) == 0 {
		return ""
	}
	which := "The message below was"
	if len(messages) > 1 {
		which = "The " + strconv.Itoa(len(messages)) + " messages below, in order, were"
	}
	return wakesAgainHeader + "\n" + which + " handed to this turn. One shown both above and here is ONE" +
		" message, sent once: act on it once.\n\n" + strings.Join(messages, "\n\n")
}
