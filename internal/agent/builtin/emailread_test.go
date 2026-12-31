package builtin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/mail"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/tools"
)

// shelf is a book that lists what it is given, the newest first, in whatever state it is. Of kinds it
// lists those it is asked for, as every book does.
type shelf struct {
	emails []email.Message
	texts  map[uuid.UUID]string
	more   bool
	most   int // of emails in one list, where that is not all
}

func (s *shelf) List(_ context.Context, f email.Filter) ([]email.Message, bool, error) {
	after := 1 + slices.IndexFunc(s.emails, func(m email.Message) bool { return m.ID == f.BeforeID }) // 0 for none
	all := slices.DeleteFunc(slices.Clone(s.emails[after:]), func(m email.Message) bool {
		return f.Thread != uuid.Nil && m.Thread != f.Thread || m.Agent != f.Agent ||
			len(f.Kinds) > 0 && !slices.Contains(f.Kinds, m.Kind)
	})
	if s.most > 0 && len(all) > s.most {
		return all[:s.most], true, nil
	}
	return all, s.more, nil
}

func (s *shelf) Body(_ context.Context, id uuid.UUID) (email.Body, error) {
	return email.Body{Text: s.texts[id]}, nil
}

func (*shelf) Write(_ context.Context, d email.Draft) (email.Standing, error) {
	return email.Standing{ID: d.ID, State: email.StateWaiting}, nil
}
func (*shelf) Await(context.Context, uuid.UUID) (email.Standing, error) { return email.Standing{}, nil }
func (*shelf) Close(context.Context, uuid.UUID, bool) error             { return nil }
func (*shelf) End(context.Context, uuid.UUID, string, email.Outcome) error {
	return nil
}

// puts one more email behind the ones that are there.
func (s *shelf) puts(m email.Message, text string) email.Message {
	m.ID, m.At = uuid.New(), time.Date(2026, time.December, 7, 9, 0, 0, 0, time.UTC).Add(-time.Duration(len(s.emails))*time.Hour)
	if m.Thread == uuid.Nil {
		m.Thread = m.ID
	}
	if m.Agent == "" {
		m.Agent = "agent-cto"
	}
	if s.texts == nil {
		s.texts = map[uuid.UUID]string{}
	}
	s.emails, s.texts[m.ID] = append(s.emails, m), text
	return m
}

// readsOver is read_email over s, called in a turn that woke started.
func readsOver(t *testing.T, s *shelf, woke email.Message) (call func(from string) tools.Result, turn *turnctx.Turn) {
	t.Helper()
	deps := gated(fullDeps(t))
	deps.Email, deps.Emails = emailDepsOver(s), emailPastOver(&heldRows{})
	if woke.Out {
		woke.State = email.StateUnsure // as its agent heard of it: of one that is on its way it hears nothing
	}
	tool, turn := registered(t, deps, builtin.ReadEmailTool), (&mails{T: t}).turnOf(woke)
	return func(from string) tools.Result {
		args := map[string]any{}
		if from != "" {
			args["from"] = from
		}
		return callFor(t, tool, turn, args)
	}, turn
}

// readAnswer is what read_email shows.
type readAnswer struct {
	Emails []struct {
		ID                                                  uuid.UUID
		From, To, Address, Name, Colleague, Subject, Stands string
		Text, Part, Doubt                                   string
		AnswerBy                                            *time.Time `json:"answer_by"`
	}
	Next, Older string
	HowToRead   string `json:"how_to_read"`
}

func readAnswerOf(t *testing.T, res tools.Result) (a readAnswer) {
	t.Helper()
	if err := json.Unmarshal([]byte(res.Output), &a); err != nil || res.Failed {
		t.Fatalf("read_email answers %+v (%v), want a conversation", res, err)
	}
	return a
}

// AN AGENT READS ONLY WHAT THE CHECK LET THROUGH. Of an email that was refused, that nobody
// has taken yet, that is held, that a program sent, or that says that another one came back, it
// sees neither the text nor the subject nor the names of its files, and not that there is one. Of
// its own it sees what the check let leave, also where that still waits or came back: one that the
// check stopped, or that is to be written anew, is no part of the conversation. Another agent's
// emails are not there at all, though the turn works for the person who wrote them.
//
// Mutation: show one more state or one more kind, or leave the agent out of the question.
func TestAnAgentReadsOnlyWhatTheCheckLetThrough(t *testing.T) {
	t.Parallel()
	s := &shelf{}
	woke := s.puts(email.Message{Kind: email.KindMail, State: email.StateHanded, Party: partyOf(t, email.WhoOutsider),
		Subject: "The first"}, "the first text")
	theirs := []email.State{email.StateAccepted, email.StateHanded, email.StateAnswered, email.StateClosed}
	ours := []email.State{email.StateWaiting, email.StateDelivered, email.StateUndelivered, email.StateUnsure}
	n := 0
	want := map[string]bool{}
	for _, state := range email.States {
		for _, kind := range email.Kinds {
			for _, out := range []bool{false, true} {
				for _, agent := range []string{"agent-cto", "agent-ceo"} {
					n++
					word := fmt.Sprintf("word%03d.", n)
					let := slices.Contains(ours, state) && kind != email.KindAutomatic && kind != email.KindReturned
					if !out {
						let = kind == email.KindMail && slices.Contains(theirs, state)
					}
					want[word] = let && agent == "agent-cto"
					s.puts(email.Message{Thread: woke.Thread, Kind: kind, State: state, Out: out, Agent: agent, Party: woke.Party,
						Subject: "about " + word}, "says "+word+" Files: "+word+"pdf")
				}
			}
		}
	}
	call, _ := readsOver(t, s, woke)
	shown, from := "", ""
	for {
		res := call(from)
		shown += res.Output
		if from = readAnswerOf(t, res).Next; from == "" {
			break
		}
	}
	for word, let := range want {
		if got := strings.Contains(shown, word); got != let {
			t.Errorf("%s is shown: %v, want %v", describe(s, word), got, let)
		}
	}
	if !strings.Contains(shown, "the first text") {
		t.Errorf("the email that started the turn is not shown:\n%s", shown)
	}
	if strings.Contains(shown, "held") || strings.Contains(shown, "refused") {
		t.Errorf("the agent hears that there is something it doesn't see:\n%s", shown)
	}
}

// describe names the email of a shelf that says word.
func describe(s *shelf, word string) string {
	for _, m := range s.emails {
		if strings.Contains(m.Subject, word) {
			return fmt.Sprintf("a %s (out: %v) of %s that is %s", m.Kind, m.Out, m.Agent, m.State)
		}
	}
	return word
}

// EACH EMAIL SAYS WHOSE WORDS IT IS, and how it stands. An outsider's stand in the fence of
// somebody outside and a colleague's in theirs, a system's and a site's are nobody's of the
// company, and the whole answer says so once more. Only of somebody who still waits it is said
// that they do, and of one that a budget holds back, not that it is on its way. Of the fixed sentence
// there is no text. Of one of the agent's own that answers nobody it says to whom it went, and about what.
// Whoever writes from a colleague's address without a sign that they sent it here is an outsider, and it says why.
// Of an email that nothing shows was sent to the company it says that too, and that nobody waits.
//
// Mutation: fence every email as an outsider's, or a system's by the rule of a colleague's words; or
// leave out whom the agent wrote to, that an email has no room, that one is a stray, or why nobody can
// tell what became of one.
func TestEachEmailOfAConversationSaysWhoseItIs(t *testing.T) {
	t.Parallel()
	by := time.Date(2026, time.December, 8, 9, 0, 0, 0, time.UTC)
	outsiders, colleagues := partyOf(t, email.WhoOutsider), partyOf(t, email.WhoPerson)
	doubted := email.Party{Who: email.WhoOutsider, Address: colleagues.Address, Doubt: email.DoubtReceiver}
	for name, c := range map[string]struct {
		m                    email.Message
		from, stands, fenced string
	}{
		"an outsider who waits": {email.Message{State: email.StateHanded, AnswerBy: by, Party: outsiders},
			"they", "they wait for your answer", "source=email trust=external authors=unknown"},
		"a colleague who waits": {email.Message{State: email.StateHanded, AnswerBy: by, Party: colleagues},
			"they", "they wait for your answer", "source=email trust=colleague authors=human:founder"},
		"an outsider who doesn't": {email.Message{State: email.StateClosed, Reason: book.ReasonNoAnswer, Party: outsiders},
			"they", "it needs no answer", "source=email trust=external authors=unknown"},
		"a colleague's address, of which nothing shows that they sent it": {email.Message{State: email.StateHanded, AnswerBy: by, Party: doubted},
			"they", "they wait for your answer", "source=email trust=external authors=unknown"},
		"one that nothing shows was sent here": {email.Message{State: email.StateHanded, AnswerBy: by, Party: outsiders, Stray: true},
			"they", "you can answer it, but nobody was promised an answer", "source=email trust=external authors=unknown"},
		"the same from a colleague's address": {email.Message{State: email.StateAccepted, AnswerBy: by, Party: doubted, Stray: true},
			"they", "you can answer it, but nobody was promised an answer", "source=email trust=external authors=unknown"},
		"the same after its day": {email.Message{State: email.StateClosed, Reason: book.ReasonStray, Party: outsiders, Stray: true},
			"they", "nobody answered it, and they were told nothing", "source=email trust=external authors=unknown"},
		"an answer to such an address": {email.Message{State: email.StateDelivered, Out: true, Kind: email.KindAnswer, Party: doubted},
			"you", "delivered", "source=email trust=own authors=agent:agent-cto"},
		"a system": {email.Message{State: email.StateHanded, Party: partyOf(t, email.WhoSystem)},
			"they", "it needs no answer", "source=email trust=external authors=unknown"},
		"a site": {email.Message{State: email.StateAccepted, Party: partyOf(t, email.WhoSite)},
			"they", "it needs no answer", "source=email trust=external authors=unknown"},
		"a copy": {email.Message{State: email.StateClosed, Reason: book.ReasonCopy, Party: outsiders},
			"they", "another agent got it too and answers it", "source=email trust=external authors=unknown"},
		"one that got the sentence": {email.Message{State: email.StateClosed, Reason: book.ReasonSentence, Party: outsiders},
			"they", "they got a fixed sentence of the company's instead of an answer", "source=email trust=external authors=unknown"},
		"its own": {email.Message{State: email.StateDelivered, Out: true, Kind: email.KindAnswer, Party: outsiders},
			"you", "delivered", "source=email trust=own authors=agent:agent-cto"},
		"its own that answers nobody": {email.Message{State: email.StateDelivered, Out: true, Kind: email.KindFirst, Party: outsiders},
			"you", "delivered", "source=email trust=own authors=agent:agent-cto"},
		"its own to a colleague": {email.Message{State: email.StateWaiting, Out: true, Kind: email.KindColleague, Party: colleagues},
			"you", "on its way", "source=email trust=own authors=agent:agent-cto"},
		"its own that has no room": {email.Message{State: email.StateWaiting, Reason: book.ReasonNoRoom, Due: by, Out: true,
			Kind: email.KindAnswer, Party: outsiders}, "you",
			"it has not left: the limit for emails is used up. It leaves by itself, not before 8 December, 09:00 UTC",
			"source=email trust=own authors=agent:agent-cto"},
		"its own that may have arrived": {email.Message{State: email.StateUnsure, Reason: book.ReasonLeft, Out: true, Kind: email.KindColleague,
			Party: colleagues}, "you",
			"it may have arrived, and nobody can tell: a mail server took all of it once, and gave no answer. Nobody active in the company has this address any more.",
			"source=email trust=own authors=agent:agent-cto"},
		"the sentence": {email.Message{State: email.StateDelivered, Out: true, Kind: email.KindSentence, Party: outsiders},
			"the company", "delivered", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, text := &shelf{}, "Where is it?"
			if c.m.Kind == "" {
				c.m.Kind = email.KindMail
			}
			if c.fenced == "" {
				text = ""
			}
			c.m.Subject = "Our 【order】"
			call, _ := readsOver(t, s, s.puts(c.m, text))
			res := call("")
			a := readAnswerOf(t, res)
			if len(a.Emails) != 1 {
				t.Fatalf("%d emails are shown, want one: %s", len(a.Emails), res.Output)
			}
			e := a.Emails[0]
			// Whom one went to, and about what, is said of an email that answers nobody: of any other, the one
			// that it answers says both. Of theirs the brackets are plain ones, as in the copy of an email.
			to, subject := "", "Our [order]"
			switch begins := c.m.Kind == email.KindFirst || c.m.Kind == email.KindColleague; {
			case begins:
				to, subject = c.m.Party.Address.String(), c.m.Subject
			case c.m.Out:
				subject = ""
			}
			if e.From != c.from || e.Stands != c.stands || (e.AnswerBy != nil) != !c.m.AnswerBy.IsZero() ||
				(e.Address != "") == c.m.Out || (e.Colleague == "founder") != (!c.m.Out && c.m.Party.Who == email.WhoPerson) ||
				(a.HowToRead == "") != c.m.Out || e.To != to || e.Subject != subject {
				t.Errorf("the email is shown as %+v, read as %q", e, a.HowToRead)
			}
			var doubts []string
			if c.m.Party.Doubt != "" && !c.m.Out {
				doubts = append(doubts, "the address is a colleague's, but nothing shows that they sent it to you then, since neither To nor Cc names the agent")
			}
			if c.m.Stray {
				doubts = append(doubts, "nothing shows that they sent it to the company: it may be a copy that somebody else sent on")
			}
			if want := strings.Join(doubts, ", and "); e.Doubt != want {
				t.Errorf("what nothing shows of the email is told as %q, want %q", e.Doubt, want)
			}
			if text == "" {
				if e.Text != "" {
					t.Errorf("an email that has no text here shows %q", e.Text)
				}
				return
			}
			if opens, _, _ := strings.Cut(e.Text, "]\n"); !strings.HasSuffix(opens, " "+c.fenced) || unfenced(t, e.Text) != text {
				t.Errorf("its words stand as\n%s\nwant them under %q", e.Text, c.fenced)
			}
			var answer map[string]any
			if err := json.Unmarshal([]byte(res.Output), &answer); err != nil {
				t.Fatal(err)
			}
			_, label, _ := strings.Cut(c.fenced, "trust=")
			trust, author, _ := strings.Cut(label, " authors=")
			writers := 1
			if author == "unknown" {
				writers = 0
			}
			assertEnvelope(t, answer, provenance.Trust(trust), writers)
		})
	}
}

// A LONG CONVERSATION IS READ WHOLE, a piece at a time: every byte of every email is shown
// once, and a piece says which part of its text it is; no answer is longer than a run can hold,
// no letter is cut in two, and a place that is no answer's `next` is refused. Where the book lists less than there is, the agent hears it.
//
// Mutation: cut a text at its room, drop what found none, end where an answer has as many
// emails as it may, or go on behind the last piece.
func TestALongConversationIsReadWhole(t *testing.T) {
	t.Parallel()
	s := &shelf{more: true}
	var woke email.Message
	texts := map[uuid.UUID]string{}
	// Long ones, as many short ones as fill a few answers, and more very short ones than one answer
	// has emails.
	for i, size := range slices.Concat([]int{40, 300 << 10, 0, 9 << 10}, slices.Repeat([]int{700}, 60), slices.Repeat([]int{1}, 120)) {
		text := strings.Repeat(fmt.Sprintf("%d: Größe € \"q\" <b>\x01\n", i), size/20+1)
		if size == 0 {
			text = ""
		}
		m := s.puts(email.Message{Thread: woke.Thread, Kind: email.KindMail, State: email.StateAnswered, Party: partyOf(t, email.WhoOutsider)}, text)
		if texts[m.ID] = text; i == 0 {
			woke = m
		}
	}
	call, _ := readsOver(t, s, woke)
	read, order := map[uuid.UUID]string{}, []uuid.UUID{}
	calls := 0
	for from := ""; ; {
		res := call(from)
		a := readAnswerOf(t, res)
		if calls++; len(res.Output) > builtin.ToolAnswerBytes || len(a.Emails) == 0 || calls > 60 {
			t.Fatalf("answer %d has %d bytes and %d emails", calls, len(res.Output), len(a.Emails))
		}
		for _, e := range a.Emails {
			if len(order) == 0 || order[len(order)-1] != e.ID {
				order = append(order, e.ID)
			}
			text, part := unfenced(t, e.Text), ""
			if from, whole := len(read[e.ID]), len(texts[e.ID]); whole > 0 && len(text) < whole {
				part = fmt.Sprintf("bytes %d to %d of %d", from, from+len(text), whole)
			}
			if e.Part != part {
				t.Errorf("a piece of %d bytes says that it is %q, want %q", len(text), e.Part, part)
			}
			read[e.ID] += text
		}
		if from = a.Next; from == "" {
			if a.Older == "" {
				t.Error("nothing says that there are older emails than the book lists")
			}
			break
		}
	}
	if len(order) != len(s.emails) {
		t.Fatalf("%d emails are shown, want %d, each once", len(order), len(s.emails))
	}
	for i, m := range s.emails {
		want := texts[m.ID]
		if want == "" {
			want = "(It says nothing.)"
		}
		if order[i] != m.ID || read[m.ID] != want {
			t.Errorf("email %d is read as %d bytes, want its %d, in its place", i, len(read[m.ID]), len(want))
		}
	}
	t.Logf("%d emails were read in %d answers", len(order), calls)
	for _, from := range []string{"x", uuid.NewString(), s.emails[0].ID.String() + "/x", s.emails[0].ID.String() + "/-5"} {
		if res := call(from); tools.RefusalOf(res) != tools.RefusalInvalid || !strings.Contains(res.Output, "`from`") {
			t.Errorf("to read on from %q answers %+v, want the argument refused", from, res)
		}
	}
	if a := readAnswerOf(t, call(s.emails[0].ID.String()+"/99999999999")); len(a.Emails) == 0 || a.Emails[0].ID != s.emails[0].ID {
		t.Errorf("to read on behind the end of a text shows %+v", a)
	}
}

// AN ANSWER REPEATS THE SUBJECT WITH ITS WRITER'S BRACKETS, since some mail programs tell by it which thread an
// email belongs to. Wherever the agent is shown it, a plain bracket stands for each that could pass for a mark of
// the engine's.
//
// Mutation: answer with the subject that the agent is shown, or show it the one that is kept, in any of the three tools.
func TestAnAnswerRepeatsTheSubjectWithItsWritersBrackets(t *testing.T) {
	t.Parallel()
	const came, shown = "【重要】 Our order", "[重要] Our order"
	synctest.Test(t, func(t *testing.T) {
		m := newMails(t)
		about := func(who email.Who) email.Message {
			a := m.written(who, "Where is it?", "agent-cto")
			a.Subject = came
			return m.takes(a)
		}
		in := about(email.WhoOutsider)
		turn := m.turnOf(in)
		m.checkSays(email.WordSend, time.Second)
		if got := statusOf(t, m.send(turn, "It is on its way.")); got != "on_its_way" {
			t.Fatalf("premise: the answer is %q", got)
		}
		body, err := m.Body(t.Context(), m.ours()[0].ID)
		m.must(err)
		read, err := mail.ReadMessage(bytes.NewReader(body.Bytes))
		m.must(err)
		if leaves, err := new(mime.WordDecoder).DecodeHeader(read.Header.Get("Subject")); err != nil || leaves != "Re: "+came {
			t.Errorf("the answer has the subject %q (%v), want the one that came", leaves, err)
		}
		about(email.WhoSite)
		code, _ := m.signsUp(m.working(), "tool.example.com")
		if code.Email == nil || code.Email.Subject != shown {
			t.Errorf("the email of a site is shown as %+v, want the subject %q", code.Email, shown)
		}
		for tool, turn := range map[string]*turnctx.Turn{builtin.ListEmailsTool: m.askedBy("founder", "What came in?"), builtin.ReadEmailTool: turn} {
			res := m.call(turn, tool, map[string]any{}) // the newest of the conversation is the answer
			if res.Failed || !strings.Contains(res.Output, `"`+shown+`"`) || strings.Contains(res.Output, "【") {
				t.Errorf("%s shows %+v, want the subject %q", tool, res, shown)
			}
		}
	})
}
