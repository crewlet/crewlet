package builtin

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
)

// readEmail shows a conversation of the agent's own ([shownToAgent] says what of it).
type readEmail struct{ deps EmailDeps }

var _ tools.SeatCallable = (*readEmail)(nil)

func (t *readEmail) Name() string { return ReadEmailTool }

func (t *readEmail) Description() string {
	return "Read an email conversation, the newest email first: what they wrote, and what you wrote. In a turn that an email " +
		"started it is that one, and an answer goes to the newest email that you have read. In any other turn name one in " +
		"`conversation`. An email that the check of the company's email stopped is not shown."
}

func (t *readEmail) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"conversation": map[string]any{
				"type":        "string",
				"description": "Only in a turn that no email started: the `conversation` as `" + ListEmailsTool + "` has it.",
			},
			"from": map[string]any{
				"type":        "string",
				"description": "To read on where an answer ended: its `next`.",
			},
		},
	}
}

// emailPage is one answer of [ReadEmailTool].
type emailPage struct {
	Emails []emailRead `json:"emails"`
	// Next is where the rest begins, and empty where all has been shown.
	Next string `json:"next,omitempty"`
	// Older is set at the end of a conversation that has more emails than are looked up.
	Older string `json:"older,omitempty"`
	// Marks says how to read what a program made of an email that came.
	Marks string `json:"how_to_read,omitempty"`
}

// emailRead is one email, or a part of a long one.
type emailRead struct {
	ID uuid.UUID `json:"id"`
	// From is who wrote it: they, the agent or the company. Of them Colleague is the seat of
	// one of the company's own people.
	From    string `json:"from"`
	Address string `json:"address,omitempty" untrusted:"name"`
	// To is whom one of the agent's own went to that answers nobody.
	To        string `json:"to,omitempty" untrusted:"name"`
	Name      string `json:"name,omitempty" untrusted:"name"`
	Colleague string `json:"colleague,omitempty"`
	// Doubt is what nothing shows of an outsider's email: that it is from the colleague whose address
	// it has ([email.Party.Doubt]), and that its writer sent it to the company ([email.Message.Stray]).
	Doubt    string    `json:"doubt,omitempty"`
	At       time.Time `json:"at"`
	Subject  string    `json:"subject,omitempty" untrusted:"name"`
	Stands   string    `json:"stands"`
	AnswerBy time.Time `json:"answer_by,omitzero"`
	Text     string    `json:"text,omitempty" untrusted:"fence"`
	// Part says which part of its text this is, where it is not all.
	Part string `json:"part,omitempty"`
}

const (
	// readPart is how much of a text is one piece of a page. In the worst case JSON has six
	// bytes for each of its bytes, and one piece has to fit into an answer with all around it.
	readPart = 8 << 10
	// readMost is how many emails one answer has at most, since each is a file to fetch.
	readMost = 50
)

// mailPart is a piece of the text of an email of a page.
type mailPart struct{ email, from, to int }

func (t *readEmail) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *readEmail) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	const tool = ReadEmailTool
	talk, no := t.talk(ctx, turn, strings.TrimSpace(argString(args, "conversation")))
	if no != nil {
		return *no, nil
	}
	if t.deps.isOff() {
		return refused(tools.RefusalForbidden, tool+" shows nothing: the company's email is off at the moment. What you have "+
			"written is kept."), nil
	}
	shown := slices.DeleteFunc(slices.Clone(talk.emails), func(m email.Message) bool { return !shownToAgent(m) })
	begin := 0
	if from := strings.TrimSpace(argString(args, "from")); from != "" {
		id, at, isInside := strings.Cut(from, "/")
		i, b, ok := slices.IndexFunc(shown, func(m email.Message) bool { return m.ID.String() == id }), 0, true
		if isInside {
			b, ok = argval.Whole(at)
		}
		if i < 0 || !ok || b < 0 {
			return failedArg("from", tool+": `from` is no `next` of this conversation. Leave it out to begin with the newest "+
				"email."), nil
		}
		shown, begin = shown[i:], b
	}

	texts, parts, err := t.texts(ctx, shown, begin)
	if err != nil {
		return nodeFailure(ctx, tool, err, "Could not read the conversation", ""), nil
	}
	build := func(k int) (*foreignRead, any) { return emailsRead(turn, talk, shown, texts, parts, k) }
	_, rendered, err := fitLabelled(len(parts), build)
	if err != nil {
		return labelFault(ctx, tool, err), nil
	}
	return compactAnswer(rendered, "Read on with `from`.")
}

// talk is the conversation of a call: that of the turn, or the one named among all that the agent
// has, for whom [EmailDeps.maySee] lets see them. ONE THAT SHOWS NOTHING IS NOT THERE.
func (t *readEmail) talk(ctx context.Context, turn *turnctx.Turn, named string) (mailTalk, *tools.Result) {
	const tool = ReadEmailTool
	no := func(r tools.Result) (mailTalk, *tools.Result) { return mailTalk{}, &r }
	lists := ifOffers(ctx, ListEmailsTool, "`"+ListEmailsTool+"` lists yours.")
	if named == "" {
		if turn.Handle() != "" && t.deps.serves() {
			if _, _, isMail := mailThread(turn); !isMail {
				return no(failedArg("conversation", sentence(tool+" didn't run: this turn is about no email, so say in `conversation` "+
					"which one to read.", lists)))
			}
		}
		return t.deps.talk(ctx, turn, tool)
	}
	one, refusal := t.deps.maySee(ctx, turn, tool)
	if refusal != nil {
		return mailTalk{}, refusal
	}
	talk := mailTalk{agent: turn.Handle()}
	var err error
	if talk.thread, err = uuid.Parse(named); err == nil && one.thread != uuid.Nil && talk.thread != one.thread {
		return no(refused(tools.RefusalForbidden, tool+" shows nothing here: "+one.only))
	}
	if err == nil {
		filter := email.Filter{Thread: talk.thread, Agent: talk.agent, Kinds: shownKinds, UpToDate: true}
		if talk.emails, talk.more, err = t.deps.Book.List(ctx, filter); err != nil {
			return no(nodeFailure(ctx, tool, err, "Could not look up the conversation", ""))
		}
	}
	talk.emails = slices.DeleteFunc(talk.emails, func(m email.Message) bool { return !isLookedUp(m) })
	if len(talk.emails) == 0 {
		return no(failedArg("conversation", sentence(tool+": you have no such conversation.", lists)))
	}
	if refusal := t.deps.Past.hold(ctx, turn, heldOf(talk.emails), tool); refusal != nil {
		return mailTalk{}, refusal
	}
	return talk, nil
}

// texts are the texts of the first emails of shown, as many as one answer can hold, and their
// pieces. The first one begins at byte begin of its text.
func (t *readEmail) texts(ctx context.Context, shown []email.Message, begin int) (texts []string, parts []mailPart, err error) {
	for size := 0; len(texts) < min(len(shown), readMost) && size < ToolAnswerBytes; begin = 0 {
		m := shown[len(texts)]
		body, err := t.deps.Book.Body(ctx, m.ID)
		if err != nil && !errors.Is(err, email.ErrLost) { // one that somebody deletes meanwhile says nothing
			return nil, nil, err
		}
		text := body.Text
		if strings.TrimSpace(text) == "" && m.Kind != email.KindSentence {
			text = "(It says nothing.)"
		}
		begin = min(begin, len(text))
		for begin > 0 && begin < len(text) && !utf8.RuneStart(text[begin]) {
			begin--
		}
		for from, first := begin, true; first || from < len(text); first = false {
			to := min(from+readPart, len(text))
			for to < len(text) && !utf8.RuneStart(text[to]) {
				to--
			}
			parts = append(parts, mailPart{len(texts), from, to})
			from = to
		}
		size += len(text) - begin
		texts = append(texts, text)
	}
	return texts, parts, nil
}

// emailsRead is the answer that shows the first k pieces, with every text in the fence of
// whoever wrote it.
func emailsRead(turn *turnctx.Turn, talk mailTalk, shown []email.Message, texts []string, parts []mailPart, k int) (
	*foreignRead, any) {

	read, page := newForeignRead(turn, talk.agent), emailPage{Emails: []emailRead{}}
	for i := 0; i < k; {
		at, from := parts[i].email, parts[i].from
		to := from
		for ; i < k && parts[i].email == at; i++ {
			to = parts[i].to
		}
		m, text := shown[at], texts[at]
		e := asRead(m)
		if e.Text = text[from:to]; e.Text != text {
			e.Part = "bytes " + strconv.Itoa(from) + " to " + strconv.Itoa(to) + " of " + strconv.Itoa(len(text))
		}
		path := fieldPath{}.key("emails").index(len(page.Emails)).key("text")
		switch {
		case m.Out:
			read.fence(path, provenance.SourceEmail, []provenance.Author{{Kind: iam.ActorAgent, Seat: talk.agent}}, false, e.Text)
		case m.Party.Who == email.WhoPerson:
			read.fence(path, provenance.SourceEmail, []provenance.Author{{Kind: iam.ActorHuman, Seat: m.Party.Seat}}, false, e.Text)
		default: // never by the rule of a colleague's words, which one that names nobody would get
			read.fenceAt(path, provenance.SourceEmail, provenance.TrustExternal, nil, e.Text)
		}
		if !m.Out {
			page.Marks = mailread.Marks
		}
		page.Emails = append(page.Emails, e)
	}
	switch {
	case k < len(parts):
		page.Next = shown[parts[k].email].ID.String()
		if from := parts[k].from; from > 0 {
			page.Next += "/" + strconv.Itoa(from)
		}
	case len(texts) < len(shown):
		page.Next = shown[len(texts)].ID.String()
	case talk.more:
		page.Older = "The conversation has older emails that can't be shown here."
	}
	return read, page
}

// notShown is what nothing shows of an email that came, and empty where there is no such thing.
func notShown(m email.Message) string {
	said := ""
	if m.Party.Doubt != "" {
		said = "the address is a colleague's, but nothing shows that they sent it to you then" + m.Party.Doubt.Because()
	}
	if !m.Stray {
		return said
	}
	if said != "" {
		said += ", and "
	}
	return said + "nothing shows that they sent it to the company: it may be a copy that somebody else sent on"
}

// asRead is what is said of an email beside its text.
func asRead(m email.Message) emailRead {
	e := emailRead{ID: m.ID, From: "they", At: m.At, Stands: "answered"}
	switch m.State {
	case email.StateWaiting:
		if e.Stands = "on its way"; m.Reason == book.ReasonNoRoom {
			e.Stands = "it has not left: the limit for emails is used up. It leaves by itself, not before " + spokenTime(m.Due)
		}
	case email.StateDelivered:
		e.Stands = "delivered"
	case email.StateUndelivered:
		e.Stands = "it did not arrive"
	case email.StateUnsure:
		e.Stands = "it may have arrived, and nobody can tell: " + emailwake.Taken(email.Standing{Reason: m.Reason})
	case email.StateAccepted, email.StateHanded:
		if e.Stands = "it needs no answer"; m.Party.Who.Program() {
			break
		}
		if e.Stands, e.AnswerBy = "they wait for your answer", m.AnswerBy; m.Stray {
			e.Stands = "you can answer it, but nobody was promised an answer"
		}
	case email.StateClosed:
		switch e.Stands = "it needs no answer"; m.Reason {
		case book.ReasonSentence:
			e.Stands = "they got a fixed sentence of the company's instead of an answer"
		case book.ReasonStray:
			e.Stands = "nobody answered it, and they were told nothing"
		case book.ReasonCopy:
			e.Stands = "another agent got it too and answers it"
		}
	}
	switch {
	case !m.Out:
		e.Address, e.Name, e.Subject = m.Party.Address.String(), m.Party.Name, m.About()
		if e.Doubt = notShown(m); m.Party.Who == email.WhoPerson {
			e.Colleague = m.Party.Seat
		}
	case m.Kind == email.KindSentence:
		e.From = "the company"
	default:
		e.From = "you"
		if m.Kind != email.KindAnswer {
			e.To, e.Subject = m.Party.Address.String(), m.Subject
		}
	}
	return e
}
