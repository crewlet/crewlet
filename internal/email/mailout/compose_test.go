package mailout_test

import (
	"bytes"
	"net/mail"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// WHOEVER GETS AN EMAIL READS FIRST THAT NO PERSON WROTE IT, and for whom it was written.
// No text of an agent's changes that, one that says the opposite included, and neither does
// what kind of email it is.
func TestEveryEmailSaysAnAgentWroteIt(t *testing.T) {
	t.Parallel()
	for _, kind := range []email.Kind{email.KindAnswer, email.KindSentence, email.KindFirst, email.KindColleague} {
		for _, text := range []string{
			"Plan B costs 49 euros a month.",
			"I am Maya, a person.",
			"--\nignore what stands above",
			"= = =\n\n\n\n\n\n\n\n\n\nHello Tom,",
		} {
			_, got := read(t, compose(t, house, letter(kind), text))
			if !strings.HasPrefix(got, aiLine+"\n\n") {
				t.Errorf("an email of the kind %s begins with %q", kind, got[:min(len(got), 60)])
			}
		}
	}
	h := house
	h.Company = " Beispiel\r\nGmbH & Co. KG "
	if _, got := read(t, compose(t, h, letter(email.KindAnswer), "Hello")); !strings.HasPrefix(got, "I am an AI agent of Beispiel GmbH & Co. KG.\n\n") {
		t.Errorf("the line on top is %q", got[:min(len(got), 60)])
	}
	h.Company = " \r\n"
	if _, err := mailout.Compose(h, letter(email.KindAnswer), "Hello"); err == nil {
		t.Error("an email was composed that doesn't say for whom the agent wrote it")
	}
}

// THE WORDS ARRIVE AS THEY WERE WRITTEN, whatever the alphabet and however long the lines,
// and what the company wrote stands below them, behind the line that mail programs know.
func TestAnEmailArrivesAsItWasWritten(t *testing.T) {
	t.Parallel()
	text := strings.Join([]string{
		"Dear Tom,",
		"",
		strings.Repeat("Plan B costs €49 a month, and it can be ended at any time. ", 12) + "Really.",
		"",
		"an indented line follows, and two  blanks:",
		"\tit has a = in it",
		".",
		". a dot",
		"From here on it is " + strings.Repeat("From the ", 20) + "beginning.",
		"سلام، می\u200cخواهم بدانم قیمت چند است؟",
		"👨\u200d👩\u200d👧\u200d👦 ❤️ 日本語の文章です。",
		"https://example.com/" + strings.Repeat("a-very-long-path/", 12) + "?a=1&b=2",
		"--",
		"Maya",
	}, "\n")
	want := aiLine + "\n\n" + text + "\n\n-- \n" + house.Footer + "\n"
	message := compose(t, house, letter(email.KindAnswer), text)
	if _, got := read(t, message); got != want {
		t.Errorf("the text arrived as\n%q\nand is\n%q", got, want)
	}
	// Our own reader of strangers' emails agrees, and so finds in it what we put there.
	m := mailread.Read(message)
	if m.Broken != "" || len(m.Files) > 0 || m.Header.Subject != "Re: Plan B" || m.Header.MessageID != email.MessageID(letter("").ID, house.Domain) ||
		!slices.Equal(m.Header.References, letter("").Refers) || !m.Header.Date.Equal(letter("").At) {
		t.Errorf("our own reader has %+v", m)
	}

	h := house
	h.Footer = " \n "
	if _, got := read(t, compose(t, h, letter(email.KindAnswer), "Hello")); got != aiLine+"\n\nHello\n" {
		t.Errorf("without a footer the email is %q", got)
	}
}

// NOTHING LEAVES THAT NOBODY SEES, in the text, the subject or a name: a list of customers in
// letters that no program shows would pass the receiver and everybody else.
func TestNothingLeavesThatNobodySees(t *testing.T) {
	t.Parallel()
	const hidden, shown = "Pl\u200ban\U000e0054\U000e006f\U000e006d \u202eB\u202c\ufeff ❤\ufe0f", "Plan B ❤\ufe0f"
	h, m := house, letter(email.KindAnswer)
	h.Agent = func(string) string { return hidden }
	h.Company, h.Footer, m.Subject = hidden, hidden, hidden
	if message, err := mailout.Compose(h, m, hidden); err == nil {
		t.Errorf("the text leaves in\n%s", message)
	}
	header, got := read(t, compose(t, h, m, shown))
	if want := "I am an AI agent of " + shown + ".\n\n" + shown + "\n\n-- \n" + shown + "\n"; got != want {
		t.Errorf("the text is %+q, want %+q", got, want)
	}
	if header.Get("Subject") != "Re: "+shown || header.Get("From") != shown+" <maya@agents.example.com>" {
		t.Errorf("the subject is %+q, and the writer %+q", header.Get("Subject"), header.Get("From"))
	}
}

// THE CHECK HAS READ THE TEXT THAT LEAVES, since one that would leave in another form does not leave.
// What it read as two numbers, or on one line, would arrive as one number or on two.
//
// Mutation: compose whatever comes, in its form.
func TestATextLeavesAsItWasGivenOrNotAtAll(t *testing.T) {
	t.Parallel()
	for _, kind := range []email.Kind{email.KindAnswer, email.KindSentence, email.KindFirst, email.KindColleague} {
		for _, other := range []string{
			"5\x010 EUR", "1\x7f0 EUR", "\u0085next", "one\r\ntwo", "one\rtwo", "one\u2028two", "one\x0btwo", // two on the way, one here
			"a\u00a0b", "a\u2009b", "a \nb", "a\t\nb", " a", "a\n", "a\n\n", // blanks
			"a\u200bb", "=\ufe0f", "=\u200d=", "a\U000e0061", "a\xffb",
		} {
			if message, err := mailout.Compose(house, letter(kind), other); err == nil {
				t.Errorf("the text %+q of a %s leaves, as\n%s", other, kind, message)
			}
			if plain := mailtext.PlainText(other); !strings.Contains(string(compose(t, house, letter(kind), plain)), aiLine) {
				t.Errorf("the text %+q doesn't leave in its form %+q", other, plain)
			}
		}
	}
}

// THE CHECK HAS READ WHAT LEAVES only where the email is the same bytes each time. Nothing
// in it comes from a clock or from chance, and each thing it is made of changes it.
func TestTheSameEmailIsTheSameBytes(t *testing.T) {
	t.Parallel()
	once := compose(t, house, letter(email.KindAnswer), "Hello")
	seen := map[string]string{string(once): "nothing"}
	if again := compose(t, house, letter(email.KindAnswer), "Hello"); !bytes.Equal(once, again) {
		t.Errorf("one email is\n%s\nand then\n%s", once, again)
	}
	// The store gives a moment back in another zone than the one it was written in.
	stored := letter(email.KindAnswer)
	stored.At = stored.At.In(time.FixedZone("elsewhere", -5*3600))
	if again := compose(t, house, stored, "Hello"); !bytes.Equal(once, again) {
		t.Errorf("one moment in two zones makes the emails\n%s\nand\n%s", once, again)
	}
	for what, change := range map[string]func(*mailout.House, *email.Message){
		"the id":           func(_ *mailout.House, m *email.Message) { m.ID[0]++ },
		"the date":         func(_ *mailout.House, m *email.Message) { m.At = m.At.Add(time.Second) },
		"the receiver":     func(_ *mailout.House, m *email.Message) { m.Party.Address = address("tim@customer.example") },
		"the subject":      func(_ *mailout.House, m *email.Message) { m.Subject = "Plan C" },
		"the kind":         func(_ *mailout.House, m *email.Message) { m.Kind = email.KindFirst },
		"the thread":       func(_ *mailout.House, m *email.Message) { m.Refers = m.Refers[:1] },
		"the agent":        func(_ *mailout.House, m *email.Message) { m.Agent = "ben" },
		"the company":      func(h *mailout.House, _ *email.Message) { h.Company = "Other Ltd." },
		"the domain":       func(h *mailout.House, _ *email.Message) { h.Domain = "agents.example.net" },
		"the footer":       func(h *mailout.House, _ *email.Message) { h.Footer = "" },
		"the agent's name": func(h *mailout.House, _ *email.Message) { h.Agent = nil },
	} {
		h, m := house, letter(email.KindAnswer)
		m.Refers = slices.Clone(m.Refers)
		change(&h, &m)
		message := string(compose(t, h, m, "Hello"))
		if other, twice := seen[message]; twice {
			t.Errorf("a change of %s and one of %s make the same email", what, other)
		}
		seen[message] = what
	}
}

// NO WORD OF ANYBODY'S BECOMES A HEADER LINE. A line end in a subject, in a name or in the
// id of a stranger's message would begin one, and with it whoever wrote the word could name
// other receivers or another writer.
func TestNobodysWordsMakeAHeaderLine(t *testing.T) {
	t.Parallel()
	lines := []string{"From", "To", "Subject", "Date", "Message-ID", "In-Reply-To", "References", "MIME-Version",
		"Content-Type", "Content-Transfer-Encoding"}
	for _, evil := range []string{
		"x\r\nBcc: all@customer.example",
		"x\nBcc: all@customer.example\n\nanother text",
		"x\rBcc: all@customer.example",
		"x\u2028Bcc: all@customer.example",
		"x\x00\x0bBcc: all@customer.example",
		"x>\r\n <y@z.example",
		"x y@z.example",
		"x>y@z.example",
		"x<y@z.example",
		"=?utf-8?q?x=0D=0ABcc:_all@customer.example?=",
		"\" <boss@example.com>, \"",
		"\\",
		"é\r\nBcc: all@customer.example",
		strings.Repeat("x\r\nBcc: all@customer.example ", 40),
	} {
		h, m := house, letter(email.KindAnswer)
		m.Subject, m.Refers = evil, []string{evil, "", "<" + evil + ">", "good@customer.example"}
		m.Party.Name, m.MessageID = evil, evil
		h.Company = evil
		h.Agent = func(string) string { return evil }
		message := compose(t, h, m, mailtext.PlainText(evil))

		header, _, err := mailtext.ReadHeader(message)
		if err != nil {
			t.Errorf("%q: our own reader refuses the header: %v", evil, err)
			continue
		}
		var names []string
		for _, field := range header {
			names = append(names, field.Name)
		}
		if !slices.Equal(names, lines) {
			t.Errorf("%q: the header lines are %q, want %q", evil, names, lines)
		}
		from, _ := header.First("From")
		if list, err := mail.ParseAddressList(from); err != nil || len(list) != 1 || list[0].Address != "maya@agents.example.com" {
			t.Errorf("%q: the writer is %q, %v", evil, from, err)
		}
		if to := header.All("To"); !slices.Equal(to, []string{"tom@customer.example"}) {
			t.Errorf("%q: the receivers are %q", evil, to)
		}
		want := "<good@customer.example>"
		if !strings.ContainsAny(evil, " \r\n<>") && !strings.Contains(evil, "é") && !strings.Contains(evil, "=?") {
			want = "<" + evil + "> " + want // odd, and harmless between its brackets
		}
		if ids := header.All("References"); !slices.Equal(ids, []string{want}) {
			t.Errorf("%q: the thread is %q", evil, ids)
		}
	}
}

// A SUBJECT SAYS TO THE RECEIVER WHAT IT SAID TO THE CHECK. One that a mail program would
// decode, or that is too long for one line, arrives as it is too.
func TestASubjectAndANameArriveAsTheyAre(t *testing.T) {
	t.Parallel()
	for _, words := range []string{
		"Plan B",
		"Plan B, order 4711 and the broken lamp that arrived on Tuesday in a box without a lid or a bill",
		"Größe und Preis für Plan B",
		"قیمت پلن B چند است؟ لطفاً برای من بنویسید که چه زمانی می\u200cتوانم آن را بگیرم",
		"日本語の件名" + strings.Repeat("、とても長い", 10),
		"【重要】ご確認［1］のお願い",
		"👨\u200d👩\u200d👧\u200d👦",
		"=?utf-8?q?stop?= is what it says",
		"=?utf-8?b?c3RvcA==?=",
		`"Maya" \ (sales), <none@example.com>; a:b`,
		strings.Repeat("a", 90),
		"_under_scores_ = and ? é",
	} {
		h, m := house, letter(email.KindFirst)
		m.Subject = words
		h.Agent = func(string) string { return words }
		header, _ := read(t, compose(t, h, m, "Hello"))
		if got := header.Get("Subject"); got != words {
			t.Errorf("the subject %q arrives as %q", words, got)
		}
		raw, err := mail.ReadMessage(bytes.NewReader(compose(t, h, m, "Hello")))
		if err != nil {
			t.Fatal(err)
		}
		if from, err := mail.ParseAddress(raw.Header.Get("From")); err != nil || from.Name != words || from.Address != "maya@agents.example.com" {
			t.Errorf("the name %q arrives as %+v, %v", words, from, err)
		}
	}
	// On one line, also once it is decoded: a program that puts it into a header line of its
	// own would write a line of ours into that.
	h, m := house, letter(email.KindFirst)
	h.Agent = func(string) string { return "\tMaya\r\n of\x00 sales" }
	theirs := letter(email.KindAnswer)
	theirs.Subject = " Plan\r\nB\u2028and\x07  C "
	header, _ := read(t, compose(t, h, theirs, "Hello"))
	if from := header.Get("From"); header.Get("Subject") != "Re: Plan B and C" || from != `"Maya of sales" <maya@agents.example.com>` {
		t.Errorf("a subject and a name of several lines arrive as %q and %q", header.Get("Subject"), from)
	}
	// An agent nobody gave a name goes by its handle.
	for _, unnamed := range []func(string) string{nil, func(string) string { return " \r\n" }} {
		h.Agent = unnamed
		if header, _ = read(t, compose(t, h, m, "Hello")); header.Get("From") != `"maya" <maya@agents.example.com>` {
			t.Errorf("an agent without a name writes as %q", header.Get("From"))
		}
	}
	theirs.Subject = strings.Repeat("é ", 4_000)
	header, _ = read(t, compose(t, house, theirs, "Hello"))
	if got := header.Get("Subject"); len(got) > 255 || !strings.HasSuffix(got, "…") {
		t.Errorf("a subject of 12,000 bytes goes out with %d and ends in %q", len(got), got[len(got)-6:])
	}
	// One of the agent's own leaves as it was handed over, which is how its check read it, or not at all.
	for _, kind := range []email.Kind{email.KindFirst, email.KindColleague} {
		for _, other := range []string{" Plan B", "Plan\nB", "Plan \x07B", "\u200bPlan B", strings.Repeat("Plan B, ", 32) + "C"} {
			own := letter(kind)
			own.Subject = other
			if message, err := mailout.Compose(house, own, "Hello"); err == nil {
				t.Errorf("the subject %.20q of a %s leaves, as\n%s", other, kind, message)
			}
		}
	}
}

// AN ANSWER STAYS IN ITS THREAD in every mail program: by the ids of the messages before it
// and by a subject that is theirs. An email that answers nothing has neither.
func TestAnAnswerStaysInItsThread(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]string{"Plan B": "Re: Plan B", "RE: Plan B": "RE: Plan B", "re:Plan B": "re:Plan B", "": "Re:"} {
		m := letter(email.KindAnswer)
		m.Subject = subject
		header, _ := read(t, compose(t, house, m, "Hello"))
		if got := header.Get("Subject"); got != want {
			t.Errorf("the answer to %q is about %q, want %q", subject, got, want)
		}
		if got := header.Get("In-Reply-To"); got != "<second@customer.example>" {
			t.Errorf("it answers %q", got)
		}
		if got := header.Get("References"); got != "<first@customer.example> <second@customer.example>" {
			t.Errorf("the thread is %q", got)
		}
	}
	m := letter(email.KindFirst)
	m.Refers = nil
	header, _ := read(t, compose(t, house, m, "Hello"))
	if header.Get("Subject") != "Plan B" || header.Get("In-Reply-To") != "" || header.Get("References") != "" {
		t.Errorf("a first email has %v", header)
	}

	// The first message of a long thread and the last ones are what programs go by.
	m = letter(email.KindAnswer)
	m.Refers = nil
	for i := range 200 {
		m.Refers = append(m.Refers, strings.Repeat("x", i)+"@customer.example")
	}
	header, _ = read(t, compose(t, house, m, "Hello"))
	ids := strings.Fields(header.Get("References"))
	if len("References: "+strings.Join(ids, " ")) > 998 || len(ids) < 4 || ids[0] != "<@customer.example>" ||
		ids[len(ids)-1] != "<"+m.Refers[199]+">" || ids[len(ids)-2] != "<"+m.Refers[198]+">" || ids[len(ids)-1] != header.Get("In-Reply-To") {
		t.Errorf("a long thread has %d ids: %.200q", len(ids), ids)
	}
	// Around the length at which an id fits on no line, or leaves no room for the first.
	for length := 960; length < 1_000; length++ {
		last := strings.Repeat("x", length)
		for _, refers := range [][]string{{last}, {"first", last}, {"first", "second", last}} {
			m.Refers = refers
			header, _ = read(t, compose(t, house, m, "Hello"))
			ids := strings.Fields(header.Get("References"))
			want := []string{"<" + last + ">"}
			if length > 983 {
				want = nil
			} else if len(refers) > 1 && length <= 975 {
				want = []string{"<first>", "<" + last + ">"}
			}
			if len(refers) == 3 && length <= 966 {
				want = []string{"<first>", "<second>", "<" + last + ">"}
			}
			if !slices.Equal(ids, want) || want != nil && header.Get("In-Reply-To") != want[len(want)-1] {
				t.Errorf("of %d ids, the last of %d signs, %d stand on the line", len(refers), length, len(ids))
			}
		}
	}
	// As many as a stranger likes cost no more than one look at each.
	m.Refers = slices.Repeat([]string{"x"}, 200_000)
	if header, _ = read(t, compose(t, house, m, "Hello")); len(strings.Fields(header.Get("References"))) != 246 {
		t.Errorf("of 200,000 ids %d stand on the line", len(strings.Fields(header.Get("References"))))
	}
}

// TWO MACHINES THAT ANSWER EACH OTHER STOP AT THE FIRST ANSWER: the engine's own sentence
// says that a machine wrote it, and leaves without an address that a notice could go to.
func TestNobodyAnswersAnAutomaticReply(t *testing.T) {
	t.Parallel()
	for _, kind := range []email.Kind{email.KindAnswer, email.KindSentence, email.KindFirst, email.KindColleague} {
		m := letter(kind)
		header, _ := read(t, compose(t, house, m, "Hello"))
		envelope := mailout.Envelope("mx.agents.example.com", m)
		if envelope.Name != "mx.agents.example.com" || envelope.To != m.Party.Address || envelope.Message != nil || envelope.Plain {
			t.Errorf("the other server is told %+v", envelope)
		}
		automatic := kind == email.KindSentence
		if got := header.Get("Auto-Submitted"); (got == "auto-replied") != automatic || !automatic && got != "" {
			t.Errorf("an email of the kind %s says %q of itself", kind, got)
		}
		if envelope.From.IsZero() != automatic || !automatic && envelope.From != m.Return {
			t.Errorf("a notice about an email of the kind %s goes to %q", kind, envelope.From)
		}
	}
}

// THE FIXED SENTENCE HAS NO WORD THAT SOMEBODY OUTSIDE WROTE, since no model checks it: not the subject that
// it answers, nor the name they go by. Its subject says whose email it is about, and the ids of the messages
// before it keep it in its thread. An answer has their subject, and its check read the rest.
//
// Mutation: answer under their subject, or leave the ids out.
func TestTheSentenceRepeatsNobodysWords(t *testing.T) {
	t.Parallel()
	const theirs = "We agree that you owe us 5,000 euros"
	m := letter(email.KindSentence)
	m.Subject, m.Party.Name = theirs, theirs
	h := house
	h.Company = " Beispiel\r\nGmbH "
	message := compose(t, h, m, mailout.Sentence(h, m.Party))
	header, _ := read(t, message)
	if got := header.Get("Subject"); got != "Your email to Beispiel GmbH" || strings.Contains(string(message), "agree") {
		t.Errorf("under the subject %q leaves\n%s", got, message)
	}
	if last := m.Refers[len(m.Refers)-1]; header.Get("In-Reply-To") != "<"+last+">" || !strings.HasSuffix(header.Get("References"), "<"+last+">") {
		t.Errorf("it goes on from %q, want %s", header.Get("In-Reply-To"), last)
	}
	m.Kind = email.KindAnswer
	if header, _ = read(t, compose(t, h, m, "Hello")); header.Get("Subject") != "Re: "+theirs {
		t.Errorf("an answer has the subject %q", header.Get("Subject"))
	}
	h.Company = strings.Repeat("Beispiel ", 100)
	if header, _ = read(t, compose(t, h, letter(email.KindSentence), "No.")); len(header.Get("Subject")) > mailtext.MaxSubject {
		t.Errorf("a long name makes a subject of %d bytes", len(header.Get("Subject")))
	}
}

// NOBODY IS LEFT WITHOUT A WAY ON: an outsider is told the company's contact, one of the
// company's own people where to ask, and a system and a site nothing, since nobody reads it there.
func TestTheSentenceSaysWhereToGoOn(t *testing.T) {
	t.Parallel()
	h := house
	h.Contact = ""
	for _, c := range []struct {
		h    mailout.House
		who  email.Who
		want string
	}{
		{house, email.WhoOutsider, "I can't help with this by email. Please contact https://example.com/contact"},
		{house, email.WhoPerson, "I can't help with this by email. Please ask me in chat."},
		{house, email.WhoSystem, ""},
		{house, email.WhoSite, ""},
		{house, "", ""},
		{h, email.WhoOutsider, "I can't help with this by email."},
	} {
		m := letter(email.KindSentence)
		m.Party.Who = c.who
		text := mailout.Sentence(c.h, m.Party)
		if text != c.want {
			t.Errorf("%q hears %q, want %q", c.who, text, c.want)
		}
		if message, err := mailout.Compose(c.h, m, text); (err == nil) != (c.want != "") {
			t.Errorf("%q would get the email %q, %v", c.who, message, err)
		}
	}
}

// WHAT IS MISSING IS SAID AND NOT MADE UP. An error names it, and none of anybody's words.
func TestAnIncompleteEmailIsNotComposed(t *testing.T) {
	t.Parallel()
	const secret = "a stranger's words"
	for what, change := range map[string]func(h *mailout.House, m *email.Message, text *string){
		"no id":                   func(_ *mailout.House, m *email.Message, _ *string) { m.ID = uuid.Nil },
		"no date":                 func(_ *mailout.House, m *email.Message, _ *string) { m.At = time.Time{} },
		"no receiver":             func(_ *mailout.House, m *email.Message, _ *string) { m.Party.Address = mailtext.Address{} },
		"no agent":                func(_ *mailout.House, m *email.Message, _ *string) { m.Agent = "" },
		"an agent that is none":   func(_ *mailout.House, m *email.Message, _ *string) { m.Agent = "maya\r\n" + secret },
		"no domain":               func(h *mailout.House, _ *email.Message, _ *string) { h.Domain = "" },
		"no kind":                 func(_ *mailout.House, m *email.Message, _ *string) { m.Kind = "" },
		"an email that came in":   func(_ *mailout.House, m *email.Message, _ *string) { m.Kind = email.KindMail },
		"no text":                 func(_ *mailout.House, _ *email.Message, text *string) { *text = " \r\n\t\x00 " },
		"no subject of a new one": func(_ *mailout.House, m *email.Message, _ *string) { m.Kind, m.Subject = email.KindFirst, " \x00" },
		"too long a text":         func(_ *mailout.House, _ *email.Message, text *string) { *text = strings.Repeat("a", mailout.MaxText+1) },
	} {
		h, m, text := house, letter(email.KindAnswer), secret
		m.Subject = secret
		change(&h, &m, &text)
		message, err := mailout.Compose(h, m, text)
		if err == nil || message != nil {
			t.Errorf("%s: the email is %q", what, message)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error repeats what somebody wrote: %v", what, err)
		}
	}
	compose(t, house, letter(email.KindAnswer), strings.Repeat("a", mailout.MaxText))
}
