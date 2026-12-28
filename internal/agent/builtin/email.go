package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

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
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
)

// The tools of an agent's own email (docs/concepts/email.md). NONE TAKES A RECEIVER, or the
// email that it is about: the conversation is the turn's, an answer goes to whoever wrote the
// newest email of it that this run has read, and the book reads the address off that email
// (internal/email/book). So nothing that an email says can send an answer anywhere else.
const (
	SendEmailTool  = string(authz.ActionEmailSend)
	ReadEmailTool  = string(authz.ActionEmailThread)
	CloseEmailTool = string(authz.ActionEmailClose)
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

// EmailDeps are the dependencies of an agent's email tools. Without all three of them there
// are no such tools.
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

	// SignUp is the address that agent signs up at site with, and empty where the company's
	// settings list no such site; sites are those they list. Nil where they list none, and then
	// there is no [SignUpEmailTool].
	SignUp func(ctx context.Context, agent, site string) (address string, sites []string, err error)
}

func (d EmailDeps) serves() bool { return d.Book != nil && d.On != nil && d.Finish != nil }

// emailCandidates are a seat's tools for its email.
func emailCandidates(d EmailDeps) []candidate {
	return []candidate{
		{&sendEmail{d}, d.serves()},
		{&readEmail{d}, d.serves()},
		{&closeEmail{d}, d.serves()},
		{&signUpEmail{d}, d.serves() && d.SignUp != nil},
	}
}

// ---- the conversation of a turn ------------------------------------------- //

// mailTalk is the email conversation that a turn is about, as its agent has it.
type mailTalk struct {
	agent string
	// thread is the conversation, and itsOwn whether an email of it started the turn. It
	// didn't where the turn is handed work back that it gave to a colleague for whoever wrote.
	thread uuid.UUID
	itsOwn bool
	// emails are those that came for the agent or that it wrote, the newest first, and more
	// is whether there are older ones than these.
	emails []email.Message
	more   bool
	// woke are the emails that started the run, and told is one of the agent's own, where the
	// run was started to tell what became of it.
	woke []uuid.UUID
	told email.Message
}

// mailThread is the conversation that a turn is about: that of the outsider it works for, and
// otherwise the one that an email started it in.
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
	var ok bool
	if t.thread, t.itsOwn, ok = mailThread(turn); !ok {
		return no(refused(tools.RefusalForbidden, tool+" didn't run: this turn is about no email. It works in a turn that "+
			"an email started, and in one that goes on with work for whoever wrote it."))
	}
	if t.emails, t.more, err = d.Book.List(ctx, email.Filter{Thread: t.thread, Agent: t.agent}); err != nil {
		return no(nodeFailure(ctx, tool, err, "Could not look up the conversation", "Nothing was sent or changed."))
	}
	if len(t.emails) == 0 && !t.itsOwn {
		return no(refused(tools.RefusalForbidden, tool+" didn't run: this work is for somebody who wrote an email to another "+
			"agent, and only that agent can answer it. Say what you found out where you were asked."))
	}
	for _, id := range turn.WakeIDs {
		woke, err := uuid.Parse(id)
		if err != nil {
			continue // it was no email
		}
		for _, m := range t.emails {
			switch {
			case !m.Out && m.ID == woke:
				t.woke = append(t.woke, m.ID)
			case m.Out && emailwake.WakeID(emailwake.Of(m, "", "")) == woke:
				t.told = m
			}
		}
	}
	return t, nil
}

// toAnswer is the email that an answer of this run goes to: the newest one that it has read,
// because it was started with it, was told about an answer to it, or was shown it by
// [ReadEmailTool]. ONE THAT CAME MEANWHILE AND THAT IT DOESN'T KNOW stays open, with a run of
// its own.
func (t mailTalk) toAnswer(turn *turnctx.Turn) (email.Message, bool) {
	read := append(slices.Clone(t.woke), t.told.Answers)
	pages, _ := turn.Answers().Of(ReadEmailTool)
	for _, a := range pages {
		var page emailPage
		if json.Unmarshal([]byte(a.Output), &page) == nil {
			for _, e := range page.Emails {
				read = append(read, e.ID)
			}
		}
	}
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

// shownToAgent is whether an agent may see what an email of its own conversations says: of
// those that came, what the check let through, and of its own what has left. NOTHING of the
// others is shown, neither the subject nor the name of a file: not of one that was refused, is
// held, that a program sent, or that came back, and not that there is one.
func shownToAgent(m email.Message) bool {
	if m.Out {
		return slices.Contains([]email.State{email.StateWaiting, email.StateDelivered, email.StateUndelivered,
			email.StateUnsure}, m.State)
	}
	return m.Kind == email.KindMail && slices.Contains([]email.State{email.StateAccepted, email.StateHanded,
		email.StateAnswered, email.StateClosed}, m.State)
}

// ---- send_email ----------------------------------------------------------- //

// sendEmail answers whoever wrote.
type sendEmail struct{ deps EmailDeps }

var _ tools.SeatCallable = (*sendEmail)(nil)

func (t *sendEmail) Name() string { return SendEmailTool }

func (t *sendEmail) Description() string {
	return fmt.Sprintf("Answer the email this turn is about. The answer goes to whoever wrote it, at the address they wrote "+
		"from, and to nobody else. It is checked before it leaves. The call waits up to %s for the word and says "+
		"what became of the answer: it is on its way, it needs other words, it was stopped, or it is saved and "+
		"leaves by itself once it is checked.", statelog.Spoken(waitCallBound))
}

func (t *sendEmail) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{
				"type": "string",
				"description": "The whole answer in plain text, as they are to read it: no HTML and no Markdown. " +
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
				"description": "What the answer rests on and you read outside Crewlet's tools. What those answered you in this " +
					"turn, and what the company told you, is known, so leave it out. A quote proves no price and no promise: " +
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
	talk, no := t.deps.talk(ctx, turn, tool)
	if no != nil {
		return *no, nil
	}
	in, ok := talk.toAnswer(turn)
	switch {
	case len(talk.emails) == 0:
		return jsonResult(emailDeleted)
	case !ok:
		return refused(tools.RefusalConflict, tool+": nothing was sent. You haven't read the email that you would answer. Read "+
			"the conversation with "+ReadEmailTool+" first."), nil
	case in.Party.Who.Program():
		return refused(tools.RefusalForbidden, tool+": nothing was sent. A system that the company listed sent this email, and "+
			"nobody reads an answer to it."), nil
	}
	// A run that was asked for other words read its own first ones in a fence, and may send that
	// along.
	text := strings.TrimSpace(unfence(turn, argString(args, "text")))
	if text == "" {
		return failedArg("text", tool+": `text` is empty. Write the whole answer there."), nil
	}
	quoted, err := quotedSources(args)
	if err != nil {
		return refusedBy(tools.RefusalInvalid, argRefused("sources"), tool+": `sources` "+err.Error()+"."), nil
	}
	read, err := t.read(ctx, turn, talk, in, quoted)
	if err != nil {
		return nodeFailure(ctx, tool, err, "Could not read the conversation", "Nothing was sent."), nil
	}

	// THE SAME CALL OF A RUN THAT BEGINS AGAIN IS THE SAME EMAIL: its id comes from the work, the
	// email it answers and the arguments.
	id := uuid.NewSHA1(emailNamespace, []byte(opIDFor(turnIdentity(turn).asBegun(), tool, "email", in.ID.String(), args)))
	finished, faults, err := t.deps.Finish(ctx, email.Message{ID: id, Thread: in.Thread, Answers: in.ID, Agent: talk.agent,
		Out: true, Kind: email.KindAnswer, Party: in.Party, Subject: in.Subject, Refers: in.Answering(), At: time.Now().UTC()},
		text, slices.Concat(read.sources, read.theirs))
	switch {
	case err != nil:
		return nodeFailure(ctx, tool, err, "Could not get your answer ready", "Nothing was sent."), nil
	case len(faults) > 0:
		return failed(tool + ": nothing was sent. Change this and call again:\n- " + strings.Join(faults, "\n- ")), nil
	}
	stands, err := t.deps.Book.Write(ctx, email.Draft{ID: id, Thread: in.Thread, Answers: in.ID, Given: talk.woke,
		Another: argBool(args, "another"), Agent: talk.agent, Body: email.Body{Text: text, Order: mailcheck.OrderOfAnswer,
			Sources: mailcheck.Passages(text, read.sources), Bytes: finished}})
	switch {
	case err != nil:
		return nodeWriteFailure(ctx, tool, err, "Could not save your answer", "Whether it was saved is unknown. Call again with "+
			"the same text: they get it once."), nil
	case stands.Reason == book.ReasonStands:
		return jsonResult(standing(stands))
	case stands.State == "":
		return notSaved(stands)
	}
	return t.await(waiting, stands)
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

// readings are what an agent read before it wrote an answer.
type readings struct {
	// sources is what the check is shown, and theirs what whoever wrote said. That bears
	// nothing out, so the check only compares it with the answer.
	sources, theirs []email.Source
}

// companySettings is where the company's own words to an agent are from, as its check hears it.
const companySettings = "the company's settings"

// read is what an answer to in can rest on: all that Crewlet's tools gave back in this turn,
// what the company's settings tell the agent, what the agent quotes, and what the draft rested
// on that this run was asked to write in other words, since another run wrote that one.
func (t *sendEmail) read(ctx context.Context, turn *turnctx.Turn, talk mailTalk, in email.Message,
	quoted []email.Source) (r readings, err error) {

	answers, _ := turn.Answers().All()
	for _, a := range answers {
		s := email.Source{Tool: a.Tool, Text: withoutItsOwn(a), Seen: true}
		switch a.Tool {
		case SendEmailTool, CloseEmailTool: // the engine's words about an email
		case SignUpEmailTool: // an address and a code, which are nobody's but the agent's
		case ReadEmailTool:
			r.theirs = append(r.theirs, s)
		default:
			r.sources = append(r.sources, s)
		}
	}
	if told := prompts.CompanyWords(prompts.Seat{Org: turn.Org, Role: turn.Seat}); told != "" {
		r.sources = append(r.sources, email.Source{Tool: companySettings, Text: told, Seen: true})
	}
	r.sources = append(r.sources, quoted...)
	theirs := talk.woke
	if !slices.Contains(theirs, in.ID) {
		theirs = append(slices.Clone(theirs), in.ID)
	}
	for _, id := range theirs {
		body, err := t.deps.Book.Body(ctx, id)
		if err != nil && !errors.Is(err, email.ErrLost) {
			return readings{}, err
		}
		r.theirs = append(r.theirs, email.Source{Tool: ReadEmailTool, Text: body.Text, Seen: true})
	}
	if talk.told.State == email.StateRewrite {
		draft, err := t.deps.Book.Body(ctx, talk.told.ID)
		if err != nil && !errors.Is(err, email.ErrLost) {
			return readings{}, err
		}
		// They stay last, with how many found no room there.
		r.sources = append(r.sources, slices.DeleteFunc(draft.Sources, func(s email.Source) bool { return s.Tool == companySettings })...)
	}
	return r, nil
}

const (
	// ownWords is from how many bytes on a text that an agent gave a tool counts as something
	// it says. What is shorter is most often what it asked about, an id, a name or a product,
	// and an answer that repeats it says so what it is about.
	ownWords = 80
	// ownMark stands in the place of such a text.
	ownMark = "[as the agent wrote it]"
)

// withoutItsOwn is what a tool answered, without what the agent gave it: many tools repeat
// that, and nobody's own words bear out what they say. A LINK GOES HOWEVER SHORT IT IS, or one
// that the agent made up would count as read once any tool has repeated it. A longer one that
// begins alike is another one, and stays.
func withoutItsOwn(a turnctx.Answer) string {
	text, links := plainJSON.Replace(a.Output), map[string]bool{}
	for said := range a.Given() {
		for _, l := range mailtext.Links(said) {
			links[l.Key] = true
		}
		if len(said) >= ownWords {
			escaped, _ := json.Marshal(said) // a string always has its JSON
			text = strings.ReplaceAll(text, plainJSON.Replace(string(escaped[1:len(escaped)-1])), ownMark)
			text = strings.ReplaceAll(text, said, ownMark)
		}
	}
	if len(links) == 0 {
		return text
	}
	var out strings.Builder
	end := 0
	for _, l := range mailtext.Links(text) {
		if links[l.Key] {
			out.WriteString(text[end:l.From] + ownMark)
			end = l.To
		}
	}
	return out.String() + text[end:]
}

// plainJSON takes back what a text in JSON has for the signs of a link, which not every tool
// writes alike.
var plainJSON = strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&", `\u003d`, "=", `\/`, "/")

// isOnEvery is how often a waiting call asks whether the company still has email. Whoever turns
// it off should not wait for it, and the question costs nothing: the answer is in memory.
const isOnEvery = 5 * time.Second

// await waits, as long as ctx goes, for the word about an answer that is saved, and says how it
// stands. It is saved whatever comes now, so nothing here is a failure but the wish for other
// words.
func (t *sendEmail) await(ctx context.Context, stands email.Standing) (tools.Result, error) {
	room := stands.Room
	for {
		if off := t.deps.On(); off != nil && (stands.State == email.StateChecking || stands.State == email.StateWaiting) {
			return jsonResult(emailStanding{"saved", "The company's email is off at the moment, so your answer is saved and waits. " +
				"It leaves by itself once email is on again. Write no other one."})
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
			return jsonResult(standing(stands))
		}
	}
	if stands.State == email.StateRewrite {
		return otherWords(stands.Word), nil
	}
	stands.Room = room
	return jsonResult(standing(stands))
}

// otherWords asks for the answer without what the check wants to go.
func otherWords(word email.Word) tools.Result {
	why, more := emailwake.Asks(word), ""
	if why == "" {
		why = "it says something that must not leave."
	}
	if word == email.WordRewriteUnsourced {
		more = " Write a number and a link as your source has them, and say nothing that you have no source for. What you read " +
			"outside Crewlet's tools goes into `sources`."
	}
	return failed(SendEmailTool + ": your answer has not left. The check of what leaves the company wants other words: " + why +
		" Write the answer again without that, and call again: they still wait." + more)
}

// emailStanding is how an answer stands, for the agent that wrote it.
type emailStanding struct {
	Status string `json:"status"`
	Said   string `json:"said"`
}

var emailDeleted = emailStanding{"deleted", "Somebody of the company deleted this conversation. Nothing is sent, and nobody " +
	"waits for an answer any more."}

// standing puts into words how an answer stands: the one that was just written, or one that
// was there before.
func standing(s email.Standing) emailStanding {
	is, more := "Your answer", ""
	if s.Reason == book.ReasonStands {
		is, more = "You have answered this email before, and this one was not sent. That answer", " If they need one more, call "+
			"again with `another`."
	}
	later := ""
	if s.Room.May == email.MayLater {
		later = " The limit for emails is used up, so it waits until " + spokenTime(s.Room.Until) + "."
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
		return emailStanding{"delivered", is + " has reached their mail server." + more}
	case email.StateUndelivered:
		return emailStanding{"not_delivered", is + " passed its check, and their mail server did not take it. It is not sent again."}
	case email.StateUnsure:
		return emailStanding{"unsure", is + " may have arrived, and nobody can tell: their mail server gave no answer. It is not sent " +
			"again."}
	case email.StateStopped:
		return emailStanding{"stopped", is + " will not leave: " + emailwake.Stopped(s) + " Whoever waited for it gets a fixed sentence " +
			"of the company's instead. Write no other one."}
	}
	return emailStanding{"over", is + " does not leave any more, and nobody waits for it."}
}

// spokenTime is a moment as a sentence says it.
func spokenTime(at time.Time) string { return at.UTC().Format("2 January, 15:04 UTC") }

// notSaved is why nothing was saved. Where nobody waits any more that is an end like any other.
func notSaved(s email.Standing) (tools.Result, error) {
	switch s.Reason {
	case book.ReasonErased:
		return jsonResult(emailDeleted)
	case book.ReasonSentence:
		return jsonResult(emailStanding{"too_late", "They have got a fixed sentence of the company's, since no answer came in time. " +
			"Yours was not sent, and nobody waits for it any more."})
	case book.ReasonNotYours:
		return refused(tools.RefusalForbidden, SendEmailTool+": nothing was sent. This email is not yours to answer: another agent "+
			"got it too and answers it."), nil
	}
	why := "a limit of the company's email is used up"
	switch s.Room.Limit {
	case book.LimitThread:
		why = "this conversation has had as many answers today as one gets in a day"
	case book.LimitSpace, book.LimitSpaceNew:
		why = "the company has no space left for emails"
	}
	if s.Room.May == email.MayLater && !s.Room.Until.IsZero() {
		why += ", until " + spokenTime(s.Room.Until)
	}
	return refused(tools.RefusalQuotaExceeded, SendEmailTool+": nothing was sent, and your answer was not saved: "+why+"."), nil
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
	if !ok && !talk.itsOwn {
		return refused(tools.RefusalConflict, tool+": nothing was changed. You haven't read the email that you would close. Read the "+
			"conversation with "+ReadEmailTool+" first."), nil
	}
	over := talk.woke
	if ok && !slices.Contains(over, in.ID) {
		over = append(slices.Clone(over), in.ID)
	}
	for _, id := range over {
		// One that is over already, or deleted, needs no end.
		if err := t.deps.Book.Close(ctx, id, reason == closeWantsNone); err != nil && !errors.Is(err, email.ErrLost) {
			return nodeWriteFailure(ctx, tool, err, "Could not note that this email gets no answer", "Whether it was noted is unknown. "+
				"Calling again is safe."), nil
		}
	}
	said := "Nobody waits for an answer to this email any more."
	if reason == closeWantsNone {
		said += " No agent writes to this address first from now on."
	}
	return jsonResult(emailStanding{"closed", said})
}
