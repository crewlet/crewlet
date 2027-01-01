package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
	"github.com/crewlet/crewlet/internal/unseen"
)

// The tools of an agent's own email (docs/concepts/email.md). NONE TAKES THE EMAIL THAT IT IS
// ABOUT: the conversation is the turn's, an answer goes to whoever wrote the newest email of it that
// this run has read, and the book reads the address off that email (internal/email/book). So nothing
// that an email says can send an answer anywhere else. Only work of the company's own names a
// receiver (emailfirst.go) or a conversation (emaillist.go).
const (
	SendEmailTool  = string(authz.ActionEmailSend)
	ReadEmailTool  = string(authz.ActionEmailThread)
	CloseEmailTool = string(authz.ActionEmailClose)
	ListEmailsTool = string(authz.ActionEmailList)
	// SignUpEmailTool is the one that is about no conversation (emailsignup.go).
	SignUpEmailTool = string(authz.ActionEmailSignUp)
)

// EmailBook is the company's emails as these tools use them, on any node and whether email is
// on or off (internal/emaildomain).
type EmailBook interface {
	Write(ctx context.Context, d email.Draft) (email.Standing, error)
	Await(ctx context.Context, id uuid.UUID) (email.Standing, error)
	Close(ctx context.Context, id uuid.UUID, noMail bool) error
	Body(ctx context.Context, id uuid.UUID) (email.Body, error)
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error
}

// EmailDeps are the dependencies of an agent's email tools. Without what [EmailDeps.serves] asks for
// there are no such tools.
type EmailDeps struct {
	Book EmailBook

	// On is nil while the company has email. It is asked at every call, and again while one
	// waits: a run keeps the tools it began with, and somebody may turn email off while it
	// goes. AN AGENT HEARS THAT EMAIL IS OFF AND NEVER WHY: the error speaks of the company's
	// settings to whoever runs it, and an agent that writes to strangers has no use for that.
	On func() error

	// Finish makes the email that leaves of an answer. Where something in the text keeps it
	// from its check there are faults instead, each a sentence that says what to change
	// (internal/email/mailout). given is all that the agent has read.
	Finish func(ctx context.Context, m email.Message, text string, given []email.Source) (
		finished []byte, faults []string, err error)

	// Receiver is whom the agent writes to at an address: one of the company's own people, or
	// somebody outside. The zero Party is nobody that an agent writes to.
	Receiver func(ctx context.Context, to mailtext.Address) (email.Party, error)

	// Past is [Deps.Emails], which [Register] sets: what whoever woke a turn may see of these
	// emails, whom that turn works for, and where its run says that it holds some.
	Past EmailPast

	// SignUp is the address that agent signs up at site with, and empty where the company's
	// settings list no such site; sites are those they list. Nil where they list none, and then
	// there is no [SignUpEmailTool].
	SignUp func(ctx context.Context, agent, site string) (address string, sites []string, err error)
}

func (d EmailDeps) serves() bool {
	return d.Book != nil && d.On != nil && d.Finish != nil && d.Receiver != nil && d.Past.Chart != nil && d.Past.Holds != nil &&
		d.Past.Words != nil
}

// isOff is whether the company has no email now.
func (d EmailDeps) isOff() bool { return d.On() != nil }

// emailCandidates are a seat's tools for its email.
func emailCandidates(d EmailDeps) []candidate {
	return []candidate{
		{&sendEmail{d}, d.serves()},
		{&readEmail{d}, d.serves()},
		{&closeEmail{d}, d.serves()},
		{&listEmails{d}, d.serves()},
		{&signUpEmail{d}, d.serves() && d.SignUp != nil},
	}
}

// ---- the conversation of a turn ------------------------------------------- //

// mailTalk is the email conversation that a turn is about, as its agent has it.
type mailTalk struct {
	agent  string
	thread uuid.UUID
	// emails are those that came for the agent or that it wrote, the newest first, and more
	// is whether there are older ones than these.
	emails []email.Message
	more   bool
	// woke are the emails that started the run, and told those of the agent's own that did: it
	// was to hear what became of them.
	woke []uuid.UUID
	told []email.Message
}

// mailThread is the conversation that a turn is about: that of the outsider it works for, and
// otherwise the one that it stands in. itsOwn is whether it stands in that one. It doesn't where
// the turn is handed work back that it gave to a colleague for whoever wrote.
func mailThread(turn *turnctx.Turn) (thread uuid.UUID, itsOwn, ok bool) {
	begun, isBegun := types.EmailThread(turn.ConversationKey)
	if thread, ok = turn.WorkingFor.Outsider(); ok {
		return thread, isBegun && begun == thread, true
	}
	return begun, isBegun, isBegun
}

// talk is the conversation of a call, or why there is none.
func (d EmailDeps) talk(ctx context.Context, turn *turnctx.Turn, tool string) (mailTalk, *tools.Result) {
	no := func(r tools.Result) (mailTalk, *tools.Result) { return mailTalk{}, &r }
	seat, err := turn.RequireSeat()
	if err != nil {
		return no(notInATurn(tool))
	}
	if !d.serves() {
		return no(refusedBy(tools.RefusalUnavailable, waitless(), tool+" is unavailable: this node has no book of emails."))
	}
	t := mailTalk{agent: seat.Handle()}
	var itsOwn, ok bool
	if t.thread, itsOwn, ok = mailThread(turn); !ok {
		return no(refused(tools.RefusalForbidden, tool+" didn't run: this turn is about no email. It works in a turn that an "+
			"email started, and in one that goes on with work for somebody outside the company who wrote one. Answer a "+
			"colleague where the work is."))
	}
	// WITH WHAT ANOTHER SERVER TOOK A MOMENT AGO: to a list without it the email that woke the
	// agent is one that somebody deleted.
	filter := email.Filter{Thread: t.thread, Agent: t.agent, Kinds: shownKinds, UpToDate: true}
	if t.emails, t.more, err = d.Book.List(ctx, filter); err != nil {
		return no(nodeFailure(ctx, tool, err, "Could not look up the conversation", "Nothing was sent or changed."))
	}
	if len(t.emails) == 0 {
		if itsOwn { // or that of the agent that called this one into a meet
			all, _, err := d.Book.List(ctx, email.Filter{Thread: t.thread, Kinds: shownKinds, UpToDate: true})
			if err != nil {
				return no(nodeFailure(ctx, tool, err, "Could not look up the conversation", "Nothing was sent or changed."))
			}
			itsOwn = len(all) == 0
		}
		if !itsOwn {
			return no(refused(tools.RefusalForbidden, tool+" didn't run: the conversation that this work is about is another "+
				"agent's, who alone writes in it, or somebody deleted the email. Say what you found out where you were asked."))
		}
	}
	for _, m := range t.emails {
		is := func(id string) bool {
			woke, err := uuid.Parse(id) // of another source than email it can be anything
			return err == nil && (!m.Out && m.ID == woke || emailwake.Tells(woke, m))
		}
		switch {
		case !slices.ContainsFunc(turn.WakeIDs, is):
		case m.Out:
			t.told = append(t.told, m)
		default:
			t.woke = append(t.woke, m.ID)
		}
	}
	if refusal := d.Past.hold(ctx, turn, heldOf(t.emails), tool); refusal != nil {
		return mailTalk{}, refusal
	}
	if OutsiderWrote(t.emails) {
		if refusal := d.Past.comes(ctx, turn, types.EmailConversation(t.thread), tool); refusal != nil {
			return mailTalk{}, refusal
		}
	}
	return t, nil
}

// hasRead are the emails that this run has read, because it was started with them, was told about
// an answer to them, or was shown them by [ReadEmailTool].
func (t mailTalk) hasRead(turn *turnctx.Turn) []uuid.UUID {
	read := slices.Clone(t.woke)
	for _, m := range t.told {
		read = append(read, m.Answers)
	}
	pages, _ := turn.Answers().Of(ReadEmailTool)
	for _, a := range pages {
		var page emailPage
		if json.Unmarshal([]byte(a.Output), &page) == nil {
			for _, e := range page.Emails {
				read = append(read, e.ID)
			}
		}
	}
	return read
}

// toAnswer is the email that an answer of this run goes to: the newest one that it has read. ONE
// THAT CAME MEANWHILE AND THAT IT DOESN'T KNOW stays open, with a run of its own.
func (t mailTalk) toAnswer(turn *turnctx.Turn) (email.Message, bool) {
	read := t.hasRead(turn)
	var copied email.Message // of an email that another agent answers
	for _, m := range t.emails {
		switch {
		case m.Out || !shownToAgent(m) || !slices.Contains(read, m.ID):
		case m.Reason != book.ReasonCopy:
			return m, true
		case copied.ID == uuid.Nil:
			copied = m
		}
	}
	return copied, copied.ID != uuid.Nil
}

// shownToAgent is whether an agent may see what an email of its own conversations says: what the
// check let through, of those that came as of its own, also where one of these still waits or came
// back. NOTHING of the others is shown, neither the subject nor the name of a file: not of one
// that was refused or is held, of an automatic reply or of the notice that an email came back, and
// not that there is one.
func shownToAgent(m email.Message) bool {
	if m.Out {
		return slices.Contains(shownOut, m.State)
	}
	return m.Kind == email.KindMail && slices.Contains(email.LetIn, m.State)
}

// shownOut are the states of the agent's own emails that [shownToAgent] shows, beside [email.LetIn] of
// those that came, and shownKinds the kinds of which it shows any. THE BOOK IS ASKED FOR THESE ALONE: a
// program's automatic replies cost whoever sends them nothing, and in a list they would take the places of
// what the agent may see.
var (
	shownOut   = []email.State{email.StateWaiting, email.StateDelivered, email.StateUndelivered, email.StateUnsure}
	shownKinds = []email.Kind{email.KindMail, email.KindAnswer, email.KindSentence, email.KindFirst, email.KindColleague}
)

// ---- send_email ----------------------------------------------------------- //

// sendEmail answers whoever wrote, and writes to somebody first (emailfirst.go).
type sendEmail struct{ deps EmailDeps }

var _ tools.SeatCallable = (*sendEmail)(nil)

func (t *sendEmail) Name() string { return SendEmailTool }

func (t *sendEmail) Description() string {
	return fmt.Sprintf("Send an email. In a turn that an email started it answers whoever wrote it. In work that the company's own "+
		"people, a schedule or you started it also writes first, to a colleague or to somebody outside, with `to` and `subject`; "+
		"in an outsider's work it never does. Somebody new gets one email until they answer. It is checked before it "+
		"leaves: the call waits up to %s and says what became of it.", statelog.Spoken(waitCallBound))
}

func (t *sendEmail) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"to": map[string]any{
				"type": "string",
				"description": "The one address of whoever gets an email that answers nobody, such as `tom@example.org`, letter " +
					"for letter as you were given it or found it. Where Crewlet didn't see you read it, quote the place in " +
					"`sources`. Leave it out for an answer.",
			},
			"subject": map[string]any{
				"type": "string",
				"description": "What an email that answers nobody is about, in one line of the company's own. An answer has the " +
					"subject of the email it answers.",
			},
			"text": map[string]any{
				"type": "string",
				"description": "The whole email in plain text, as they are to read it: no HTML and no Markdown. " +
					"Crewlet writes above it that you are an AI agent of the company, and the company's details below it.",
			},
			"sources": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"from": map[string]any{
							"type":        "string",
							"description": "The page, the file or the command it stands in.",
						},
						"text": map[string]any{
							"type":        "string",
							"description": "The place, word for word.",
						},
					},
					"required": []any{"from", "text"},
				},
				"description": "What the email rests on that Crewlet did not see you read. It knows the company's settings, and " +
					"what its own tools answered since this run began or last waited. A quote proves no price and no promise: " +
					"look those up with a tool.",
			},
			"another": map[string]any{
				"type": "boolean",
				"description": "True for one more answer to an email that you have answered already. Without it such a " +
					"call says how the first answer stands, and sends nothing.",
			},
		},
		"required": []any{"text"},
	}
}

func (t *sendEmail) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *sendEmail) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	const tool = SendEmailTool
	// FROM THE START OF THE CALL, or one whose answer was slow to save would outlast what its
	// harness gives it.
	waiting, stop := context.WithTimeout(ctx, waitCallBound)
	defer stop()
	m, no := t.whom(ctx, turn, args)
	if no != nil {
		return *no, nil
	}
	if types.InEmail(turn.ConversationKey) { // what was said to the run that planned this one: the book has the emails alone
		m.ask.Order, m.ask.Proposed = with(m.ask.Order, turn.Asked.Order), with(m.ask.Proposed, turn.Asked.Proposed)
	}
	if err := t.deps.Past.Said.goOn(ctx, turn, &m.ask.TurnAsked); err != nil {
		return nodeFailure(ctx, tool, err, "Could not read who asked for this", "Nothing was sent."), nil
	}
	if len(m.subject) > mailtext.MaxSubject { // and not cut, or it would leave without its end
		return failedArg("subject", fmt.Sprintf("%s: nothing was sent. `subject` has %d bytes, and at most %d leave. Say in one "+
			"short line what the email is about.", tool, len(m.subject), mailtext.MaxSubject)), nil
	}
	// A run that was asked for other words read its own first ones in a fence, and may send that
	// along.
	written := unfence(turn, argString(args, "text"))
	text := mailtext.PlainText(written)
	if text == "" {
		return failedArg("text", tool+": `text` is empty. Write the whole "+m.called()+" there."), nil
	}
	if line, sign := controlIn(written); line > 0 {
		return failedArg("text", fmt.Sprintf("%s: nothing was sent. Line %d of `text` has the control character U+%04X in it, which "+
			"no email needs. Write it again without that.", tool, line, sign)), nil
	}
	quoted, err := quotedSources(args)
	if err != nil {
		return refusedBy(tools.RefusalInvalid, argRefused("sources"), tool+": `sources` "+err.Error()+"."), nil
	}
	read, err := t.read(ctx, turn, m, text, quoted)
	if err != nil {
		return nodeFailure(ctx, tool, err, "Could not read the conversation", "Nothing was sent."), nil
	}

	// THE SAME CALL OF A RUN THAT BEGINS AGAIN IS THE SAME EMAIL: its id comes from the work, the
	// email it answers or whom it goes to, and the arguments.
	id := uuid.NewSHA1(emailNamespace, []byte(opIDFor(turnIdentity(turn).asBegun(), tool, "email", m.about(), args)))
	given := slices.Concat(read.sources, read.theirs,
		[]email.Source{{Tool: "who asked for it", Text: m.ask.Order, Seen: true}, {Tool: "what they forward", Text: m.ask.forwarded, Seen: true}})
	if m.to.Address.StandsIn(m.ask.Proposed) { // whom a "Yes, send it" is about: a link that stands there has no source by that
		given = append(given, email.Source{Tool: "what it had said to them", Text: m.to.Address.String()})
	}
	finished, faults, err := t.deps.Finish(ctx, m.message(id), text, given)
	switch {
	case err != nil && t.deps.isOff(): // the company may have no address to send from any more
		return refused(tools.RefusalForbidden, tool+": nothing was sent or saved, since the company's email is off at the moment."), nil
	case err != nil:
		return nodeFailure(ctx, tool, err, "Could not get your "+m.called()+" ready", "Nothing was sent."), nil
	case len(faults) > 0:
		return failed(tool + ": nothing was sent. Change this and call again:\n- " + strings.Join(faults, "\n- ")), nil
	}
	said := m.said(text)
	if note := turn.Asked.Note; note != "" { // what the agent says that it was asked, and nothing that it read
		read.sources = append(read.sources, email.Source{Tool: "its own note from when it planned this", Text: note})
	}
	draft := email.Draft{ID: id, Thread: m.in.Thread, Answers: m.in.ID, Given: m.talk.woke, Another: argBool(args, "another"),
		Again: read.again, Agent: m.talk.agent, Body: email.Body{Text: text, Unseen: unseen.In(written).Needless,
			Order:     mailcheck.Order(said, m.ask.Order),
			Forwarded: mailcheck.Forwarded(said, m.ask.forwarded), Proposed: mailcheck.Order(said, m.ask.Proposed),
			Sources: mailcheck.Passages(said, read.sources), Bytes: finished, Turn: turn.RunID}}
	if m.begins() {
		draft.To, draft.Subject = m.to, m.subject
		draft.Body.Unseen = unseen.In(argString(args, "subject")).Needless + draft.Body.Unseen
		if draft.For, draft.ForAccount, err = t.deps.worksFor(ctx, turn); err != nil {
			return nodeFailure(ctx, tool, err, "Could not tell whom this turn works for", "Nothing was sent."), nil
		}
		if no := t.deps.Past.hold(ctx, turn, executorkeep.EmailWrittenIn(turn.ConversationKey), tool); no != nil {
			return *no, nil
		}
	}
	stands, err := t.deps.Book.Write(ctx, draft)
	switch {
	case err != nil:
		return nodeWriteFailure(ctx, tool, err, "Could not save your "+m.called(), "Whether it was saved is unknown. "+
			capitalize(sameCall(turnIdentity(turn), tool))+": they get it once."), nil
	case stands.Reason == book.ReasonStands:
		return jsonResult(m.standing(stands))
	case stands.State == "":
		return m.notSaved(ctx, stands)
	}
	return t.await(waiting, m, stands)
}

// emailNamespace is what the ids of agents' emails are made in. It never changes: the ids stand
// in the book, and in the emails themselves.
var emailNamespace = uuid.MustParse("5b7c1f0e-94d2-4a3b-8e6f-d10c2a97b364")

// quotedSources is what an agent says that it read outside Crewlet's tools. An error follows
// the name of the argument.
func quotedSources(args map[string]any) ([]email.Source, error) {
	var given []struct{ From, Text string }
	if err := argJSON(args, "sources", &given); err != nil {
		return nil, errors.New("is a list of objects, each with a `from` and a `text`")
	}
	var quoted []email.Source
	for i, q := range given {
		if strings.TrimSpace(q.From) == "" || strings.TrimSpace(q.Text) == "" {
			return nil, fmt.Errorf("has no `from` or no `text` in its entry %d", i+1)
		}
		quoted = append(quoted, email.Source{Tool: q.From, Text: q.Text})
	}
	return quoted, nil
}

// controlIn is the first control character in a text that is neither a line's end nor a tab, and the
// line that it stands in, counted from 1. Without one the line is 0.
func controlIn(text string) (line int, sign rune) {
	at := strings.IndexFunc(text, func(c rune) bool { return unicode.IsControl(c) && !strings.ContainsRune("\r\n\t", c) })
	if at < 0 {
		return 0, 0
	}
	sign, _ = utf8.DecodeRuneInString(text[at:])
	return 1 + strings.Count(text[:at], "\n"), sign
}

// readings are what an agent read before it wrote an email.
type readings struct {
	// sources is what the check is shown. theirs is what others wrote by email: whoever gets the
	// answer, and in emails that the agent looked up. That bears nothing out, so only the fixed
	// rules see it ([EmailDeps.Finish]).
	sources, theirs []email.Source
	// again is whether the check wanted other words than these very ones before the agent had
	// read all that is among the sources now.
	again bool
}

// companySettings is where the company's own words to an agent are from, as its check hears it.
const companySettings = "the company's settings"

// read is what the email m can rest on: all that Crewlet's tools gave back since the run began or
// went on, without what the agent had said itself; what others wrote to it; what the company's
// settings tell it; what it quotes; and what those of its emails rested on
// that this one goes on from, since another run may have written them. WHO ASKED FOR IT IS NONE OF
// THEM: the check is shown that by itself.
func (t *sendEmail) read(ctx context.Context, turn *turnctx.Turn, m mailing, text string, quoted []email.Source) (
	r readings, err error) {

	settings := prompts.CompanyWords(prompts.Seat{Org: turn.Org, Role: turn.Seat})
	own := mailcheck.Own{To: m.to.Address}
	for _, known := range []string{m.to.Name, settings, m.ask.Order, m.ask.forwarded, m.ask.Others} {
		own.Read(known)
	}
	if m.kind() != email.KindFirst { // whose address is the agent's own words, wherever a tool repeats it
		own.Read(m.to.Address.String())
	}
	if len(m.talk.told) == 0 && turn.Asked.Note == "" { // else the task has the agent's own words in it
		own.Read(turn.Task)
	}
	theirs := m.talk.woke
	if !m.begins() && !slices.Contains(theirs, m.in.ID) {
		theirs = append(slices.Clone(theirs), m.in.ID)
	}
	for _, id := range theirs {
		var body email.Body
		if body, err = t.body(ctx, id); err != nil {
			return readings{}, err
		}
		own.Read(body.Text)
		r.theirs = append(r.theirs, email.Source{Tool: ReadEmailTool, Text: body.Text, Seen: true})
	}
	drafts := map[uuid.UUID]email.Body{}
	for _, o := range m.drafts {
		if !m.goesOnFrom(o) {
			continue
		}
		if drafts[o.ID], err = t.body(ctx, o.ID); err != nil {
			return readings{}, err
		}
		for _, s := range drafts[o.ID].Sources {
			if s.Seen {
				own.Read(s.Text)
			}
		}
	}

	answers, lost := turn.Answers().All()
	for _, a := range slices.Backward(answers) { // in the order of the calls
		switch a.Tool {
		case SendEmailTool, CloseEmailTool: // the engine's words about an email
		case SignUpEmailTool: // an address and a code, which are nobody's but the agent's
		case ReadEmailTool, ListEmailsTool:
			own.Read(a.Output)
			r.theirs = append(r.theirs, email.Source{Tool: a.Tool, Text: a.Output, Seen: true})
		default:
			r.sources = append(r.sources, email.Source{Tool: a.Tool, Text: own.Answer(a.Given(), !a.OnlyReads, a.Output), Seen: true})
		}
	}
	for _, tool := range []string{SendEmailTool, CloseEmailTool, SignUpEmailTool, ReadEmailTool, ListEmailsTool} {
		_, none := turn.Answers().Of(tool)
		lost -= none // which were no sources
	}
	if m.ask.Others != "" {
		r.sources = append(r.sources, email.Source{Tool: "what others wrote to it", Text: m.ask.Others, Seen: true})
	}
	if shownToAgent(m.before) { // which has left: of a draft its check may not want the address
		r.sources = append(r.sources, email.Source{Tool: "its email to them before", Text: m.before.Party.Address.String(), Seen: true})
	}
	slices.Reverse(r.sources)
	if settings != "" {
		r.sources = append(r.sources, email.Source{Tool: companySettings, Text: settings, Seen: true})
	}
	r.sources = append(r.sources, quoted...)

	itself := r.sources
	for _, o := range m.drafts {
		draft, is := drafts[o.ID]
		if !is {
			continue
		}
		r.again = r.again || m.wantsOthers(o) && draft.Text == text && mailcheck.HasMore(itself, draft.Sources)
		passages, more := mailcheck.Besides(r.sources, draft.Sources)
		passages = slices.DeleteFunc(passages, func(s email.Source) bool { return s.Tool == companySettings }) // as they were then
		if len(passages) > 0 {
			r.sources, lost = append(r.sources, passages...), max(lost, more)
		}
	}
	r.sources = mailcheck.WithMore(r.sources, lost)
	return r, nil
}

// body is what an email says, or nothing where somebody deleted it meanwhile.
func (t *sendEmail) body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	body, err := t.deps.Book.Body(ctx, id)
	if errors.Is(err, email.ErrLost) {
		return email.Body{}, nil
	}
	return body, err
}

// isOnEvery is how often a waiting call asks whether the company still has email. Whoever turns
// it off should not wait for it, and the question costs nothing: the answer is in memory.
const isOnEvery = 5 * time.Second

// await waits, as long as ctx goes, for the word about an email that is saved, and says how it
// stands. It is saved whatever comes now, so nothing here is a failure but the wish for other
// words.
func (t *sendEmail) await(ctx context.Context, m mailing, stands email.Standing) (tools.Result, error) {
	room := stands.Room
	for {
		if t.deps.isOff() && (stands.State == email.StateChecking || stands.State == email.StateWaiting) {
			return jsonResult(emailStanding{"saved", "The company's email is off at the moment, so your " + m.called() +
				" is saved and waits. It leaves by itself once email is on again. Write no other one."})
		}
		if stands.State != email.StateChecking || ctx.Err() != nil {
			break
		}
		slice, done := context.WithTimeout(ctx, isOnEvery)
		now, err := t.deps.Book.Await(slice, stands.ID)
		isOver := slice.Err() != nil
		done()
		switch {
		case err == nil:
			stands = now
		case errors.Is(err, email.ErrLost):
			return jsonResult(emailDeleted)
		case !isOver: // the book can't say now, which changes nothing about the email
			return jsonResult(m.standing(stands))
		}
	}
	if stands.State == email.StateRewrite {
		return m.otherWords(stands.Word), nil
	}
	stands.Room = room
	return jsonResult(m.standing(stands))
}

// otherWords asks for the email without what the check wants to go.
func (m mailing) otherWords(word email.Word) tools.Result {
	why, more := emailwake.Asks(word), ""
	if why == "" {
		why = "it says something that must not leave."
	}
	if word == email.WordRewriteUnsourced {
		more = " Or look it up with one of Crewlet's tools, again if that was before this run last waited, and call again with the " +
			"same words. Write a number and a link as your source has them. What you read outside those tools goes into `sources`."
	}
	again := " Write the answer again without that, and call again."
	if m.begins() { // the book knows the draft by the person it is to, and a colleague's by the subject too
		again = " Write it again without that, and call again with the same `to` and `subject`, unless it stands in one of them."
		if word == email.WordRewriteAdvertising {
			more = " If nothing is left without it, leave the email: the company sends nobody an advertisement."
		}
	}
	return failed(SendEmailTool + ": your " + m.called() + " has not left, and nobody gets it as it is. The check of what leaves " +
		"the company wants other words: " + why + again + more)
}

// emailStanding is how an email stands, for the agent that wrote it.
type emailStanding struct {
	Status string `json:"status"`
	Said   string `json:"said"`
}

var emailDeleted = emailStanding{"deleted", "Somebody of the company deleted this conversation. Nothing is sent, and nobody " +
	"waits for an answer any more."}

// standing puts into words how an email stands: the one that was just written, or an answer that
// was there before.
func (m mailing) standing(s email.Standing) emailStanding {
	is, more := "Your "+m.called(), ""
	if s.Reason == book.ReasonStands {
		is, more = "You have answered this email before, and this one was not sent. That answer", " If they need one more, call "+
			"again with `another`."
	}
	later, usedUp := "", " The limit for "+emailsOf(s.Room.Limit)+" is used up"
	switch {
	case s.Room.May == email.MayYes:
	case s.Room.Until.IsZero(): // the places are held for answers that others wait for
		later = usedUp + " for now, so it waits until there is room."
	default:
		later = usedUp + ", so it waits until " + spokenTime(s.Room.Until) + "."
	}
	switch s.State {
	case email.StateChecking:
		return emailStanding{"saved", is + " is saved and waits for its check. It leaves by itself after that, and you hear of it " +
			"only if something is wrong." + later + more}
	case email.StateWaiting:
		if later != "" {
			return emailStanding{"saved", is + " passed its check and is saved. It leaves by itself." + later + more}
		}
		return emailStanding{"on_its_way", is + " passed its check and is on its way to them." + more}
	case email.StateDelivered:
		return emailStanding{"delivered", is + " has left, and a mail server took it." + more}
	case email.StateUndelivered:
		return emailStanding{"not_delivered", is + " passed its check and did not arrive. It is not sent again."}
	case email.StateUnsure:
		return emailStanding{"unsure", is + " may have arrived, and nobody can tell: " + emailwake.Taken(s) + " It is not sent again."}
	case email.StateStopped:
		if m.begins() {
			return emailStanding{"stopped", is + " will not leave, and nobody gets it: " + emailwake.Stopped(s) + tellWhoAsked}
		}
		is += " will not leave, and nobody gets it: " + emailwake.Stopped(s) + " Whoever still waits for an answer gets a fixed " +
			"sentence of the company's instead."
		if m.in.Stray {
			is += " For this email nobody gets one, since nothing shows that its writer sent it to the company."
		}
		return emailStanding{"stopped", is}
	}
	return emailStanding{"over", is + " does not leave any more, and nobody waits for it."}
}

// spokenTime is a moment as a sentence says it.
func spokenTime(at time.Time) string { return at.UTC().Format("2 January, 15:04 UTC") }

// notSaved is why nothing was saved. Where nobody waits any more that is an end like any other.
func (m mailing) notSaved(ctx context.Context, s email.Standing) (tools.Result, error) {
	if m.begins() {
		return notBegun(ctx, s), nil
	}
	switch s.Reason {
	case book.ReasonErased:
		return jsonResult(emailDeleted)
	case book.ReasonSentence:
		return jsonResult(emailStanding{"too_late", "They have got a fixed sentence of the company's instead of an answer. Yours was " +
			"not sent, and nobody waits for one any more."})
	case book.ReasonNotYours:
		return refused(tools.RefusalForbidden, SendEmailTool+": nothing was sent. This email is not yours to answer: another agent "+
			"got it too and answers it."), nil
	}
	return overTheLimit("answer", s), nil
}

// emailsOf is which emails the limit called name holds up. A part of one holds up those of outsiders alone, so
// an agent that hears of it can still write to a colleague.
func emailsOf(name string) string {
	if book.Whole(name) == name {
		return "emails"
	}
	return "emails with people outside the company"
}

// overTheLimit is an email that was not saved since one of the company's limits is used up: which one,
// and until when.
func overTheLimit(what string, s email.Standing) tools.Result {
	why := "a limit for " + emailsOf(s.Room.Limit) + " is used up"
	switch book.Whole(s.Room.Limit) {
	case book.LimitThread:
		why = "this conversation has had as many answers today as one gets in a day"
	case book.LimitSpace:
		why = "there is no space left for " + emailsOf(s.Room.Limit)
	}
	if !s.Room.Until.IsZero() {
		why += ", until " + spokenTime(s.Room.Until)
	}
	return refused(tools.RefusalQuotaExceeded, SendEmailTool+": nothing was sent, and your "+what+" was not saved: "+why+".")
}

// ---- close_email ---------------------------------------------------------- //

// closeEmail says that no answer comes.
type closeEmail struct{ deps EmailDeps }

var _ tools.SeatCallable = (*closeEmail)(nil)

// Why an email gets no answer, as an agent says it.
const (
	closeNeedsNone = "needs_no_answer"
	closeWantsNone = "wants_no_email"
)

func (t *closeEmail) Name() string { return CloseEmailTool }

func (t *closeEmail) Description() string {
	return "Say that the email this turn is about gets no answer, because it needs none or because its writer wants no " +
		"more email from the company. Nothing is sent, and nobody is told. An answer that you have sent already still goes."
}

func (t *closeEmail) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"reason": map[string]any{
				"type": "string", "enum": []any{closeNeedsNone, closeWantsNone},
				"description": "`" + closeNeedsNone + "`: a thank you, an advertisement, a notice. `" + closeWantsNone +
					"`: they ask the company to write to them no more. Then no agent writes to that address first any more.",
			},
		},
		"required": []any{"reason"},
	}
}

func (t *closeEmail) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// CallForTurn works while email is off too: it shows nothing, sends nothing, and lets a turn
// end that began before.
func (t *closeEmail) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	const tool = CloseEmailTool
	reason, _ := argval.String(args["reason"])
	if reason != closeNeedsNone && reason != closeWantsNone {
		return failedArg("reason", fmt.Sprintf("%s: `reason` is `%s` or `%s`.", tool, closeNeedsNone, closeWantsNone)), nil
	}
	talk, no := t.deps.talk(ctx, turn, tool)
	if no != nil {
		return *no, nil
	}
	in, ok := talk.toAnswer(turn)
	switch {
	case len(talk.emails) == 0:
		return jsonResult(emailDeleted)
	case !talk.isTheirs(turn):
		return refused(tools.RefusalConflict, tool+": nothing was changed. This turn is about an email that you wrote first, and "+
			"nobody has to answer that. An email of theirs starts a turn of its own. Close it there."), nil
	case !ok:
		return refused(tools.RefusalConflict, sentence(tool+": nothing was changed. You haven't read the email that you would close.",
			ifOffers(ctx, ReadEmailTool, "Read the conversation with "+ReadEmailTool+" first."))), nil
	}
	over := talk.woke
	if !slices.Contains(over, in.ID) {
		over = append(slices.Clone(over), in.ID)
	}
	closed := false
	for _, id := range over {
		switch err := t.deps.Book.Close(ctx, id, reason == closeWantsNone); {
		case err == nil:
			closed = true
		case !errors.Is(err, email.ErrLost): // which is one that somebody deleted meanwhile
			return nodeWriteFailure(ctx, tool, err, "Could not note that this email gets no answer", "Whether it was noted is unknown. "+
				"Calling again is safe."), nil
		}
	}
	if !closed {
		return jsonResult(emailDeleted)
	}
	said := "Nobody waits for an answer to this email any more."
	if slices.ContainsFunc(talk.emails, func(m email.Message) bool {
		return slices.Contains(over, m.Answers) && (m.State == email.StateChecking || m.State == email.StateWaiting)
	}) {
		said = "Your answer still goes, and no other one is needed."
	}
	switch {
	case reason != closeWantsNone:
	case in.Stray: // a conversation of its own, so nothing else is closed with it
		said += " That they want no more email was not noted, since nothing shows that they sent this to the company."
	default:
		said += " No agent writes to this address first from now on."
	}
	return jsonResult(emailStanding{"closed", said})
}
