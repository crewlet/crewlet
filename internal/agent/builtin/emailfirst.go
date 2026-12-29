package builtin

import (
	"context"
	"errors"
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
	// before is the agent's own email that this one comes after, where nobody has answered that: it
	// goes to the same address, which is no choice of the agent's any more.
	before email.Message
	ask    ordered
	// drafts are the agent's own emails that this one may go on from ([mailing.goesOnFrom]).
	drafts []email.Message
}

// ordered is who asked for an email and for what, all of it, as [email.Body] keeps it apart, and what
// whoever asked only quoted or forwarded with it, which is nobody's order.
type ordered struct {
	types.TurnAsked
	forwarded string
}

// orderedOf is what the book keeps of who asked for an email.
func orderedOf(b email.Body) ordered {
	return ordered{types.TurnAsked{Asked: types.Asked{Order: b.Order, Proposed: b.Proposed}}, b.Forwarded}
}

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

// said is all that the agent wrote of it: its subject on a line of its own, and whom it goes to where
// the agent chose that.
func (m mailing) said(text string) string {
	switch m.kind() {
	case email.KindFirst:
		return m.to.Address.String() + "\n" + m.subject + "\n\n" + text
	case email.KindColleague:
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

// isTheirs is whether a turn of the conversation, which has an email, works for whoever is on its other
// side: one that their email started, and what was planned there. ONE THAT HEARS OF AN EMAIL WHICH THE
// AGENT WROTE FIRST WORKS FOR WHOEVER ASKED FOR THAT (internal/emailwake), and that can be somebody else.
func (t mailTalk) isTheirs(turn *turnctx.Turn) bool {
	switch as, side := t.worksAs(turn), t.emails[0].Party; as.Kind {
	case types.ActsAsOutsider:
		return true
	case types.ActsAsSeat:
		return as.Seat == side.Seat
	default:
		return side.Who.Program()
	}
}

// worksAs is whom a turn of the conversation works for.
func (t mailTalk) worksAs(turn *turnctx.Turn) types.ActsAs {
	return types.ActingAs(t.agent, turn.Requester, turn.RequesterLogin, turn.RequesterApps, turn.WorkingFor)
}

// aboutBegun is the email that the agent began the conversation with, and whether a turn works for whoever
// asked for that one: it hears what became of it, or comes of a turn that did. THE BOOK SAYS WHO THAT IS
// BY NOW: other words for one address are one email, whoever asked for them.
func (t mailTalk) aboutBegun(turn *turnctx.Turn) (ours email.Message, about bool) {
	ours, isOurs := t.begun()
	return ours, isOurs && t.worksAs(turn).Same(types.ActingAs(t.agent, "", "", nil, ours.For))
}

// whom is the email of a call without its text: whom it goes to, or why there is none. IN A TURN
// ABOUT AN EMAIL `to` SAYS NOTHING NEW, unless it is the company's own work and somebody else is to
// be written to.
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
	if len(talk.emails) == 0 {
		res, _ := jsonResult(emailDeleted)
		return no(res)
	}
	is := func(p email.Party) bool { return to.IsZero() || p.Address.Key() == to.Key() }
	wrote := func(by func(email.Party) bool) bool {
		return slices.ContainsFunc(talk.emails, func(m email.Message) bool { return !m.Out && shownToAgent(m) && by(m.Party) })
	}
	read := talk.hasRead(turn)
	in, answers := talk.toAnswer(turn)
	ours, about := talk.aboutBegun(turn)
	theirs, isOurs := talk.isTheirs(turn), ours.ID != uuid.Nil
	switch {
	case !theirs && wrote(is): // WHAT THIS TURN KNOWS IS FOR WHOEVER ASKED, and an answer for whoever wrote
		return no(refused(tools.RefusalConflict, tool+": nothing was sent. They have written to you since, and an email of theirs "+
			"starts a turn of its own. Answer it there."))
	case !theirs && wrote(func(p email.Party) bool { return p.Who == email.WhoOutsider }):
		// THEIR WORDS STAND IN THIS SESSION, and what somebody outside writes sends no email to anybody else.
		return no(refused(tools.RefusalForbidden, tool+": nothing was sent. Somebody outside the company has written in this "+
			"conversation since, and work with their words in it writes to nobody else. If somebody has to be written to, tell "+
			"whoever asked you, and they can ask you for that email."))
	case !theirs && isOurs && !about:
		return no(refused(tools.RefusalConflict, tool+": nothing was sent. Somebody else has asked you since for an email to the "+
			"address that this turn is about, and that one took the place of yours. Tell whoever asked you for yours."))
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
	case about && is(ours.Party):
		return t.oncemore(ctx, turn, talk, ours, args)
	case to.IsZero() || isOurs && is(ours.Party):
		return no(refused(tools.RefusalConflict, tool+": nothing was sent. There is no email here any more that you could answer."))
	}
	return t.first(ctx, turn, talk, to, args)
}

// answer is an answer to in. In a conversation that the agent began itself, the order says who had
// asked for that and for what: its check would find what the answer has from there nowhere else.
func (t *sendEmail) answer(ctx context.Context, talk mailTalk, in, ours email.Message) (mailing, *tools.Result) {
	m := mailing{talk: talk, to: in.Party, in: in, drafts: talk.emails}
	m.ask.Order = mailcheck.OrderOfAnswer
	if ours.ID == uuid.Nil {
		return m, nil
	}
	began, err := t.body(ctx, ours.ID)
	if err != nil {
		no := nodeFailure(ctx, SendEmailTool, err, "Could not read the conversation", "Nothing was sent.")
		return mailing{}, &no
	}
	if began.Order != "" {
		m.ask = orderedOf(began)
		m.ask.Order = mailcheck.OrderOfConversation(began.Order)
	}
	return m, nil
}

// oncemore is another email to whom the agent began this conversation with, who has not written
// since. WHOEVER ASKED FOR THE FIRST ONE ASKED FOR THIS ONE, so the order is the same, and they have
// to be somebody still for whom an email is begun.
func (t *sendEmail) oncemore(ctx context.Context, turn *turnctx.Turn, talk mailTalk, ours email.Message, args map[string]any) (
	mailing, *tools.Result) {

	if refusal := t.deps.mayBegin(ctx, turn, talk, true); refusal != nil {
		return mailing{}, refusal
	}
	body, err := t.body(ctx, ours.ID)
	if err != nil {
		no := nodeFailure(ctx, SendEmailTool, err, "Could not read what you wrote before", "Nothing was sent.")
		return mailing{}, &no
	}
	if body.Order == "" {
		no, _ := jsonResult(emailDeleted)
		return mailing{}, &no
	}
	m := mailing{talk: talk, to: ours.Party, subject: givenSubject(args), before: ours, ask: orderedOf(body), drafts: talk.emails}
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
	if refusal := t.deps.mayBegin(ctx, turn, talk, false); refusal != nil {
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
	if m.ask.Order == "" {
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
// otherwise. It may for one of the company's people, an agent, a schedule, and of its own accord,
// which it is still where it hears of an email that it wrote so. NEVER FOR AN OUTSIDER, whom every
// hand-on carries ([types.WorkingFor]), and never where an email of a listed system or a site started
// it: that works for nobody, and its words are no order. AND WHERE AN OUTSIDER'S WORDS CAME WITH THE
// WORK ([types.WorkingFor.WordsOf]) only once one of the company's people has written to this run
// themselves ([SaidSince.to]), which is then the order. One that goes again had that word already.
//
// ASKED HERE AND NOT OF [authz.Ceiling.Unbounded], which holds for an outsider's turn too.
func (d EmailDeps) mayBegin(ctx context.Context, turn *turnctx.Turn, talk mailTalk, again bool) *tools.Result {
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
	// apart is why a turn whose work came with an outsider's words begins none, and nil for any other.
	apart := func() *tools.Result {
		if ceiling.WordsOf == "" || again {
			return nil
		}
		said, err := d.SaidSince.to(ctx, turn)
		switch {
		case err != nil:
			r := nodeFailure(ctx, SendEmailTool, err, "Could not read what you were told since", "Nothing was sent.")
			return &r
		case slices.ContainsFunc(said, func(s Said) bool { return s.Orders }):
			return nil
		case ceiling.WordsOf == types.WordsUntold:
			return no("It can't be told whether the words of somebody outside the company are in this work, and with those in it, " +
				"it writes to nobody first. " + askAPerson)
		}
		return no("The words of somebody outside the company are in this work, so it writes to nobody first. " + askAPerson)
	}
	switch ceiling.Kind {
	case authz.CeilingOutsider:
		return no("This work is for somebody outside the company, so its emails go to them alone. If somebody else has to hear " +
			"of it, tell one of the company's people, where they work, and they can ask you for the email. An agent can't.")
	case authz.CeilingNone:
		_, isOurs := talk.begun()
		if _, _, isMail := mailThread(turn); isMail && !isOurs {
			return no("An email of a system or a site started this turn, and that is nobody's order to write to somebody. Tell one of " +
				"the company's people, where they work, and they can ask you for the email. An agent can't.")
		}
		return apart()
	case authz.CeilingRequester:
		switch {
		case worksForACredential(ceiling):
			return no("A credential that is nobody's own started this turn, and only a person or an agent of the company can ask " +
				"for an email like this.")
		case !ceiling.Principal.Stage.MayAct():
			return no("Whoever this turn works for may not act in the company any more, so nobody is written to for them.")
		}
		return apart()
	}
	return no("Somebody the company doesn't know started this turn, and nobody is written to for them. One of the company's people " +
		"has to ask for the email.")
}

// worksFor is whom an email is written for that a turn begins, within what they hold here, as all that
// it hands on is ([workingForOf]), and their account. Where the turn works for nobody that is the agent,
// by its own seat: an email that names nobody is told as a stranger's.
func (d EmailDeps) worksFor(ctx context.Context, turn *turnctx.Turn) (by *types.WorkingFor, account string, err error) {
	ceiling, err := ceilingOf(ctx, turn, turn.Handle(), d.Requesters)
	if err != nil {
		return nil, "", err
	}
	if by = workingForOf(ceiling); by == nil {
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: turn.Handle()}, "", nil
	}
	if id := ceiling.Principal.ID; id != uuid.Nil {
		account = id.String()
	}
	return by, account, nil
}

// askAPerson ends why work with an outsider's words begins no email with what helps: a person's answer
// to a question of this run is an order in it, and any other message of theirs starts work of its own.
const askAPerson = "Ask one of the company's people whether it is to be sent, and to whom: what they write to you themselves is " +
	"the order. An agent's word is none."

// orderIn is who asked for an email that a turn begins, and for what, and empty where that is deleted. IN
// AN EMAIL'S CONVERSATION THE BOOK SAYS IT, since the turn's own ask names nobody there, or is what the
// agent wrote ([AskedOf]). A turn for whoever is on the other side goes by the email of theirs that it has
// read, or that had come by when it was planned or a meet went on there. One for whoever asked for the
// email that the agent began with goes by the order of that one.
func (t *sendEmail) orderIn(ctx context.Context, turn *turnctx.Turn, talk mailTalk) (asked ordered, err error) {
	planned := turn.Asked.Planned
	switch {
	case !types.InEmail(turn.ConversationKey):
		if asked.TurnAsked = turn.Asked; asked.Order == "" {
			err = errors.New("builtin: the turn began without a word of who asked for it")
		}
	case talk.isTheirs(turn):
		read := talk.hasRead(turn)
		asked, err = t.orderByEmail(ctx, turn, talk, func(m email.Message) bool {
			return slices.Contains(read, m.ID) || len(turn.Meets) > 0 || !planned.IsZero() && !m.At.After(planned)
		})
	}
	if ours, about := talk.aboutBegun(turn); about && err == nil && asked.Order == "" {
		var body email.Body
		body, err = t.body(ctx, ours.ID)
		asked = orderedOf(body)
	}
	if asked.Order != "" && !planned.IsZero() {
		asked.Order += plannedOn(planned)
	}
	return asked, err
}

// maxAskedEmails is how many emails of a conversation with a colleague an order is made of, the newest
// ones. Each is read from the book, and what somebody asks for stands in the last few.
const maxAskedEmails = 10

// orderByEmail is what a colleague asked for in an email conversation, from the newest email of theirs
// that is one the turn goes by. THEY SAY IT IN SEVERAL, as in "Yes, send it": so theirs before that
// one are in the order too, and what the agent had written between them stands beside it.
//
// THE ORDER IS WHAT THEY WROTE THEMSELVES. A stranger chose every word of an email that they forward,
// and to take that for an order would let the stranger give one.
func (t *sendEmail) orderByEmail(ctx context.Context, turn *turnctx.Turn, talk mailTalk, goesBy func(email.Message) bool) (
	ordered, error) {

	from := slices.IndexFunc(talk.emails, func(m email.Message) bool { return !m.Out && shownToAgent(m) && goesBy(m) })
	if from < 0 {
		return ordered{}, nil
	}
	by, found := talk.emails[from].Party.Seat, false
	var asked, forwarded, proposed []string
	for _, m := range slices.Backward(talk.emails[from:min(from+maxAskedEmails, len(talk.emails))]) { // the oldest first
		if !shownToAgent(m) || m.Party.Seat != by {
			continue
		}
		body, err := t.body(ctx, m.ID)
		switch {
		case err != nil:
			return ordered{}, err
		case body.Text == "":
			continue
		case m.Out:
			proposed = append(proposed, body.Text)
			continue
		}
		found = true
		own, others := mailread.OwnWords(body.Text, len(m.Refers) > 0)
		if own != "" {
			asked = append(asked, redact.Secrets(own)) // as the ask of any other work is
		}
		if others != "" {
			forwarded = append(forwarded, others)
		}
	}
	if !found {
		return ordered{}, nil
	}
	const between = "\n\n"
	apart := ""
	if len(forwarded) > 0 {
		apart = onlyForwarded
	}
	order := orderOf(turn, by, strings.Join(asked, between), apart)
	return ordered{types.TurnAsked{Asked: types.Asked{Order: order, Proposed: strings.Join(proposed, between)}},
		strings.Join(forwarded, between)}, nil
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
