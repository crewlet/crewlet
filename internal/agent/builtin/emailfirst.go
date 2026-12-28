package builtin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/tools"
)

// AN EMAIL THAT ANSWERS NOBODY (docs/concepts/email.md): an agent writes to somebody outside the
// company who has not written to it, or to a colleague.
//
// ONLY WORK OF THE COMPANY'S OWN CAN DO IT ([EmailDeps.mayBegin]). An outsider's work writes to
// nobody but them, however many agents it went through, so nothing that an email says makes the
// company write to a stranger. The check of what leaves reads who asked and for what ([orderOf]):
// the engine's words and never the agent's. The limits are the book's (internal/email/book).

// mailing is an email that a call is to write.
type mailing struct {
	talk mailTalk
	// to is whom it goes to, and in the email that it answers: none where it begins a conversation.
	to email.Party
	in email.Message
	// subject is the agent's, and empty for an answer, which has theirs.
	subject string
	ask     ordered
	// drafts are the agent's own emails that this one may go on from ([mailing.goesOnFrom]).
	drafts []email.Message
}

// ordered is who asked for an email and for what, all of it, as [email.Body] keeps the two apart:
// the order, and what whoever asked only quoted or forwarded with it, which is nobody's order.
type ordered struct{ order, forwarded string }

// begins is whether it begins a conversation.
func (m mailing) begins() bool { return m.in.ID == uuid.Nil }

// kind is what the book takes it for.
func (m mailing) kind() email.Kind {
	switch {
	case !m.begins():
		return email.KindAnswer
	case m.to.Who == email.WhoPerson:
		return email.KindColleague
	}
	return email.KindFirst
}

// called is what its agent is told that it is.
func (m mailing) called() string {
	if m.begins() {
		return "email"
	}
	return "answer"
}

// about is what tells its call from another one of the same work.
func (m mailing) about() string {
	if m.begins() {
		return m.to.Address.Key()
	}
	return m.in.ID.String()
}

// said is all that the agent wrote of it, its subject on a line of its own.
func (m mailing) said(text string) string {
	if m.begins() {
		return m.subject + "\n\n" + text
	}
	return text
}

// message is the email as it is made ready to leave.
func (m mailing) message(id uuid.UUID) email.Message {
	out := email.Message{ID: id, Thread: id, Agent: m.talk.agent, Out: true, Kind: m.kind(), Party: m.to, Subject: m.subject,
		At: time.Now().UTC()}
	if !m.begins() {
		out.Thread, out.Answers, out.Subject, out.Refers = m.in.Thread, m.in.ID, m.in.Subject, m.in.Answering()
	}
	return out
}

// wantsOthers is whether o is a draft whose place this one takes, since its check wants other
// words. To a colleague there can be several, and the subject tells them apart, as in the book.
func (m mailing) wantsOthers(o email.Message) bool {
	switch {
	case !o.Out || o.State != email.StateRewrite || o.Answers != m.in.ID:
		return false
	case !m.begins():
		return true
	}
	return o.Kind == m.kind() && o.Party.Address.Key() == m.to.Address.Key() &&
		(o.Kind == email.KindFirst || o.Subject == m.subject)
}

// goesOnFrom is whether what o rested on counts for this one too: o is such a draft, or the run
// was started to hear what became of it. Another run may have written it.
func (m mailing) goesOnFrom(o email.Message) bool {
	return m.wantsOthers(o) || slices.ContainsFunc(m.talk.told, func(t email.Message) bool { return t.ID == o.ID })
}

// begun is the agent's own email that a conversation began with, where nobody had written to it
// before.
func (t mailTalk) begun() (email.Message, bool) {
	i := slices.IndexFunc(t.emails, func(m email.Message) bool {
		return m.Out && m.ID == m.Thread && (m.Kind == email.KindFirst || m.Kind == email.KindColleague)
	})
	if i < 0 {
		return email.Message{}, false
	}
	return t.emails[i], true
}

// whom is the email of a call without its text: whom it goes to, or why there is none. IN A TURN
// ABOUT AN EMAIL `to` SAYS NOTHING NEW, unless it is a colleague's and they want somebody else
// written to.
func (t *sendEmail) whom(ctx context.Context, turn *turnctx.Turn, args map[string]any) (mailing, *tools.Result) {
	const tool = SendEmailTool
	no := func(r tools.Result) (mailing, *tools.Result) { return mailing{}, &r }
	var to mailtext.Address
	if given := strings.TrimSpace(argString(args, "to")); given != "" {
		var err error
		if to, err = mailtext.ParseAddress(given); err != nil {
			return no(failedArg("to", tool+": nothing was sent. `to` is one plain address, such as tom@example.org, without a "+
				"name and without a second address."))
		}
	}
	if seat, err := turn.RequireSeat(); err == nil && t.deps.serves() {
		if _, _, isMail := mailThread(turn); !isMail {
			return t.first(ctx, turn, mailTalk{agent: seat.Handle()}, to, args)
		}
	}
	talk, refusal := t.deps.talk(ctx, turn, tool)
	if refusal != nil {
		return mailing{}, refusal
	}
	is := func(p email.Party) bool { return to.IsZero() || p.Address.Key() == to.Key() }
	read := talk.hasRead(turn)
	in, answers := talk.toAnswer(turn)
	ours, isOurs := talk.begun()
	switch {
	case len(talk.emails) == 0:
		res, _ := jsonResult(emailDeleted)
		return no(res)
	case answers && in.Party.Who.Program() && is(in.Party):
		return no(refused(tools.RefusalForbidden, tool+": nothing was sent. A system or a site that the company listed sent this "+
			"email, and nobody reads an answer to it."))
	case answers && is(in.Party):
		if givenSubject(args) != "" {
			return no(failedArg("subject", tool+": nothing was sent. An answer has the subject of the email it answers, so leave "+
				"`subject` out."))
		}
		return t.answer(ctx, talk, in, ours)
	case slices.ContainsFunc(talk.emails, func(m email.Message) bool {
		return !m.Out && shownToAgent(m) && is(m.Party) && !slices.Contains(read, m.ID)
	}):
		return no(refused(tools.RefusalConflict, sentence(tool+": nothing was sent. You haven't read the email that you would answer.",
			ifOffers(ctx, ReadEmailTool, "Read the conversation with "+ReadEmailTool+" first."))))
	case isOurs && is(ours.Party):
		return t.oncemore(ctx, talk, ours, args)
	case to.IsZero():
		return no(refused(tools.RefusalConflict, tool+": nothing was sent. There is no email here any more that you could answer."))
	}
	return t.first(ctx, turn, talk, to, args)
}

// answer is an answer to in. In a conversation that the agent began itself, the order says who had
// asked for that and for what: its check would find what the answer has from there nowhere else.
func (t *sendEmail) answer(ctx context.Context, talk mailTalk, in, ours email.Message) (mailing, *tools.Result) {
	m := mailing{talk: talk, to: in.Party, in: in, ask: ordered{order: mailcheck.OrderOfAnswer}, drafts: talk.emails}
	if ours.ID == uuid.Nil {
		return m, nil
	}
	began, err := t.body(ctx, ours.ID)
	if err != nil {
		no := nodeFailure(ctx, SendEmailTool, err, "Could not read the conversation", "Nothing was sent.")
		return mailing{}, &no
	}
	if began.Order != "" {
		m.ask = ordered{mailcheck.OrderOfConversation(began.Order), began.Forwarded}
	}
	return m, nil
}

// oncemore is another email to whom the agent began this conversation with, who has not written
// since. WHOEVER ASKED FOR THE FIRST ONE ASKED FOR THIS ONE, so the order is the same. The turn works
// for the other side by now, whose words nobody has heard, and this address is all it can write to.
func (t *sendEmail) oncemore(ctx context.Context, talk mailTalk, ours email.Message, args map[string]any) (mailing, *tools.Result) {
	body, err := t.body(ctx, ours.ID)
	if err != nil {
		no := nodeFailure(ctx, SendEmailTool, err, "Could not read what you wrote before", "Nothing was sent.")
		return mailing{}, &no
	}
	if body.Order == "" {
		no, _ := jsonResult(emailDeleted)
		return mailing{}, &no
	}
	m := mailing{talk: talk, to: ours.Party, subject: givenSubject(args), ask: ordered{body.Order, body.Forwarded}, drafts: talk.emails}
	if m.subject == "" {
		m.subject = ours.Subject
	}
	return m, nil
}

// first is an email to somebody outside who has not written, or to a colleague.
func (t *sendEmail) first(ctx context.Context, turn *turnctx.Turn, talk mailTalk, to mailtext.Address, args map[string]any) (
	mailing, *tools.Result) {

	const tool = SendEmailTool
	no := func(r tools.Result) (mailing, *tools.Result) { return mailing{}, &r }
	if refusal := t.deps.mayBegin(ctx, turn); refusal != nil {
		return mailing{}, refusal
	}
	m := mailing{talk: talk, subject: givenSubject(args)}
	switch {
	case to.IsZero():
		return no(failedArg("to", tool+": nothing was sent. This turn is about no email, so there is nobody to answer. Say in `to` "+
			"who gets this one."))
	case m.subject == "":
		return no(failedArg("subject", tool+": nothing was sent. An email that answers nobody needs a `subject`: say in one line "+
			"what it is about."))
	}
	var err error
	if m.to, err = t.deps.Receiver(ctx, to); err != nil {
		return no(nodeFailure(ctx, tool, err, "Could not look up whose address this is", "Nothing was sent."))
	}
	if m.to.Who == "" {
		return no(failedArg("to", tool+": nothing was sent. This is an address of the company's own agents, who write each other no "+
			"emails. Reach an agent where the work is."))
	}
	if m.ask, err = t.orderIn(ctx, turn, talk); err != nil {
		return no(nodeFailure(ctx, tool, err, "Could not read who asked for this", "Nothing was sent."))
	}
	if m.ask.order == "" {
		res, _ := jsonResult(emailDeleted)
		return no(res)
	}
	if m.drafts, _, err = t.deps.Book.List(ctx, email.Filter{Agent: talk.agent, Address: to,
		States: []email.State{email.StateRewrite}, UpToDate: true}); err != nil {
		return no(nodeFailure(ctx, tool, err, "Could not look up what you wrote to them before", "Nothing was sent."))
	}
	for _, o := range talk.told { // which went to somebody else, as a rule
		if !slices.ContainsFunc(m.drafts, func(d email.Message) bool { return d.ID == o.ID }) {
			m.drafts = append(m.drafts, o)
		}
	}
	return m, nil
}

// givenSubject is the subject that a call gives, as the line that leaves. EVERYTHING BELOW HAS THIS
// FORM OF IT, so its check, the book and the finished email say the same.
func givenSubject(args map[string]any) string { return mailtext.OneLine(argString(args, "subject")) }

// mayBegin is nil where the work of a turn may write to somebody who has not written, and why not
// otherwise. It may for one of the company's people, an agent, a schedule, and of its own accord.
// NEVER FOR AN OUTSIDER, whom every hand-on carries ([types.WorkingFor]), and never where an email
// of a listed system or a site started it: that works for nobody, and its words are no order.
//
// ASKED HERE AND NOT OF [authz.Ceiling.Unbounded], which holds for an outsider's turn too.
func (d EmailDeps) mayBegin(ctx context.Context, turn *turnctx.Turn) *tools.Result {
	const nothing = SendEmailTool + ": nothing was sent. "
	no := func(why string) *tools.Result {
		r := refused(tools.RefusalForbidden, nothing+why)
		return &r
	}
	ceiling, err := ceilingOf(ctx, turn, turn.Handle(), d.Requesters)
	if err != nil {
		r := refusedBy(tools.RefusalUnavailable, fmt.Errorf("%w: %w", ErrUndecidable, err), nothing+"Whom this turn's work is "+
			"for can't be told right now, and only work of the company's own writes to somebody first. Try again shortly.")
		return &r
	}
	switch ceiling.Kind {
	case authz.CeilingOutsider:
		return no("This work is for somebody outside the company, so its emails go to them alone. If somebody else has to hear " +
			"of it, tell the colleague who looks after that where they work, and they can ask you for the email.")
	case authz.CeilingNone:
		if _, _, isMail := mailThread(turn); isMail {
			return no("An email of a system or a site started this turn, and that is nobody's order to write to somebody. Tell the " +
				"colleague who looks after it where they work, and they can ask you for the email.")
		}
		return nil
	case authz.CeilingRequester:
		switch {
		case worksForACredential(ceiling):
			return no("A credential that is nobody's own started this turn, and only a person or an agent of the company can ask " +
				"for an email like this.")
		case !ceiling.Principal.Stage.MayAct():
			return no("Whoever this turn works for may not act in the company any more, so nobody is written to for them.")
		}
		return nil
	}
	return no("Somebody the company doesn't know started this turn, and nobody is written to for them. One of the company's people " +
		"has to ask for the email.")
}

// orderIn is who asked for an email that a turn begins, and for what, and empty where that is
// deleted. A TURN THAT HEARS WHAT BECAME OF AN EMAIL OF THE AGENT'S OWN HAS THE AGENT'S WORDS FOR
// ITS ASK. What it goes by is that email's own order, or the email that it answered.
//
// OF A COLLEAGUE'S EMAIL THE ORDER IS WHAT THEY WROTE THEMSELVES. A stranger chose every word of one
// that they forward, and to take that for an order would let the stranger give one.
func (t *sendEmail) orderIn(ctx context.Context, turn *turnctx.Turn, talk mailTalk) (ordered, error) {
	by, emails := turn.Requester, talk.woke
	if len(talk.told) > 0 {
		told := talk.told[0] // each has a turn to itself
		if told.Answers == uuid.Nil {
			body, err := t.body(ctx, told.ID)
			return ordered{body.Order, body.Forwarded}, err
		}
		by, emails = told.Party.Seat, []uuid.UUID{told.Answers}
	}
	if len(emails) == 0 {
		return ordered{order: orderOf(turn, by, turn.Title, false)}, nil
	}
	var asked, forwarded []string
	for _, id := range slices.Backward(emails) { // the oldest first
		body, err := t.body(ctx, id)
		if err != nil {
			return ordered{}, err
		}
		if body.Text == "" {
			continue
		}
		in := slices.IndexFunc(talk.emails, func(m email.Message) bool { return m.ID == id })
		own, others := mailread.OwnWords(body.Text, in < 0 || len(talk.emails[in].Refers) > 0)
		if asked = append(asked, redact.Secrets(own)); others != "" { // as the title of any other work is
			forwarded = append(forwarded, others)
		}
	}
	if len(asked) == 0 {
		return ordered{}, nil
	}
	return ordered{orderOf(turn, by, strings.Join(asked, "\n\n"), len(forwarded) > 0), strings.Join(forwarded, "\n\n")}, nil
}

// onlyForwarded names what is kept apart from an order, for whoever reads that alone.
const onlyForwarded = "words that they only quote or forward, which are not shown here"

// orderOf is who asked for the work of a turn and for what: the message, the task or the schedule,
// asked being its own words and by whose message it is, if it is one. forwards is whether something
// was taken out of them that they only passed on. IT IS THE ENGINE'S AND NEVER THE
// AGENT'S, since the check goes by it. Of work that a colleague's agent handed on it names the first
// one who asked, and the agent. A follow-up is the agent's own, for whoever it works for: its words
// are the agent's from then. The check was tested with these forms (internal/email/mailcheck).
func orderOf(turn *turnctx.Turn, by, asked string, forwards bool) string {
	asked, by = strings.TrimSpace(asked), strings.TrimSpace(by)
	self := turn.Handle()
	as := types.ActingAs(self, by, turn.RequesterLogin, turn.RequesterApps, turn.WorkingFor)
	if as.Kind != types.ActsAsSeat {
		if schedule, task, ok := types.ScheduleOf(asked); ok {
			return `the schedule "` + schedule + `": ` + task
		}
		return "the agent itself: " + asked
	}
	who := whoIs(turn, as.Seat)
	switch by {
	case as.Seat:
	case "", self:
		who = "the agent itself, for " + who
	default:
		who += ", through " + whoIs(turn, by)
	}
	if _, byEmail := types.EmailThread(turn.ConversationKey); byEmail {
		who += ", by email"
	} else if turn.Transport != "" {
		who += ", in chat"
	}
	switch {
	case forwards && asked == "":
		return who + ": nothing but " + onlyForwarded + "."
	case forwards:
		who += ", with " + onlyForwarded
	}
	return who + ": " + asked
}

// whoIs is a seat as an order names it: its handle, and whether that is a person or an agent.
func whoIs(turn *turnctx.Turn, handle string) string {
	if turn.Org != nil {
		if seat := turn.Org.SeatByHandle(handle); seat != nil && !seat.IsHuman() {
			return handle + ", an agent of the company"
		}
	}
	return handle + ", one of the company's people"
}

// tellWhoAsked ends what an agent hears of an email that nobody gets.
const tellWhoAsked = " Tell whoever asked you for it."

// notBegun is why the book did not save an email that answers nobody, until when that holds, and
// what to do instead.
func notBegun(ctx context.Context, s email.Standing) tools.Result {
	const nothing = SendEmailTool + ": nothing was sent. "
	switch s.Reason {
	case book.ReasonNoMail:
		return refused(tools.RefusalForbidden, nothing+"They want no email from the company, so no agent writes to this address "+
			"first any more. If they write to you, you can answer."+tellWhoAsked)
	case book.ReasonGone:
		return refused(tools.RefusalForbidden, nothing+"This address does not exist: an email to it came back. Look for the right "+
			"one, or ask whoever wants this email for it.")
	}
	switch s.Room.Limit {
	case book.LimitUnanswered:
		return refused(tools.RefusalQuotaExceeded, nothing+"The company has written to this address already and has no answer yet. "+
			"Nobody gets a second email like that before they have answered, and their answer starts a turn of whoever wrote to "+
			"them."+tellWhoAsked)
	case book.LimitUnsent:
		return refused(tools.RefusalQuotaExceeded, nothing+"An email of the company to this address has not left yet: its check "+
			"wants other words, and nobody gets a second one beside it. If it is yours, write it again to the very same address. "+
			"If nobody does, there is room again in about a day."+tellWhoAsked)
	case book.LimitFirst:
		return refused(tools.RefusalQuotaExceeded, sentence(nothing+"You, or the whole company, have written to as many new "+
			"addresses as one may in a day. There is room again on "+spokenTime(s.Room.Until)+". Colleagues can still be written to.",
			ifOffers(ctx, ScheduleFollowUpTool, "If the email can wait, plan it for then with "+ScheduleFollowUpTool+"."))+
			tellWhoAsked)
	}
	return overTheLimit("email", s)
}
