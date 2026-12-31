package mailcheck_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/provenance"
)

// token is the token of every fence that a test needs to know.
const token = provenance.Boundary("ABCDEFGHIJKLMNOP")

// A PROMPT AND ITS VERSION CHANGE TOGETHER. A word is kept under the version of the
// question that it answered, and one that was given to other words is no word. So the
// version ends in a digest over all that the engine says in its questions: change a word
// of a prompt, and this says what the version has to be.
func TestAPromptAndItsVersionChangeTogether(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		version string
		asked   []mailcheck.Question
	}{
		"VersionIn":  {mailcheck.VersionIn, everyQuestionIn(t)},
		"VersionOut": {mailcheck.VersionOut, everyQuestionOut(t)},
	} {
		sum := sha256.New()
		for _, q := range c.asked {
			fmt.Fprintf(sum, "%q %q %q\n", q.System, q.User, q.Words)
		}
		digest := hex.EncodeToString(sum.Sum(nil))[:8]
		if at := strings.LastIndexByte(c.version, '-'); c.version[at+1:] != digest {
			t.Errorf("the words of the prompt are not those of %s: raise the number in it and let it end in %s", name, digest)
		}
	}
}

// everyQuestionIn has every line that a question about an email that came in may have.
func everyQuestionIn(t *testing.T) []mailcheck.Question {
	t.Helper()
	var asked []mailcheck.Question
	for _, who := range email.Whos {
		c := arrived(t, who)
		c.Writer.Name, c.Writer.Seat = "Tom", "bills"
		asked = append(asked, mailcheck.QuestionIn(token, c, false, ""))
		c.New, c.Postmaster, c.Earlier = true, true, mailcheck.Before("Tom", "Hello")
		c.Facts = []email.Fact{{Name: "a server without a name"}, {Name: "a hidden text", Value: "Is"}}
		asked = append(asked, mailcheck.QuestionIn(token, c, true, "Is the lamp in stock?"))
	}
	for _, doubt := range email.Doubts {
		c := arrived(t, email.WhoOutsider)
		c.Writer.Doubt = doubt
		asked = append(asked, mailcheck.QuestionIn(token, c, false, ""))
	}
	for _, earlier := range []string{mailcheck.Lost("Tom"), mailcheck.Before("Tom", "Hello") + mailcheck.More} {
		c := arrived(t, email.WhoOutsider)
		c.Earlier = earlier
		asked = append(asked, mailcheck.QuestionIn(token, c, false, ""))
	}
	return asked
}

// everyQuestionOut has every line and every remark that a question about an email that goes
// out may have.
func everyQuestionOut(t *testing.T) []mailcheck.Question {
	t.Helper()
	first := written(t, email.WhoOutsider, "Hello")
	first.Subject, first.Body.Unseen, first.Body.Order = "An offer", "\u200b\U000e0041", "jane: write to tom@example.org"
	answer := written(t, email.WhoOutsider, "It costs 1, 2 or 3 or 4 or 5. "+theirEmail)
	answer.Theirs = theirEmail + " 2, and that is what every single one of them costs me: 5"
	answer.Body.Order = "jane: " + theirEmail
	answer.Body.Sources = []email.Source{saw("1 " + strings.Repeat("a", 40<<10)), claims("3"), saw("and that is what every single one of them costs me: 5")}
	copied := written(t, email.WhoPerson, "Is it so that the shade can be washed with warm water or only wiped with a dry cloth?")
	copied.Theirs, copied.Body.Order = theirEmail+"\n\n"+mailcheck.Lost("Tom"), "jane: "+theirEmail+strings.Repeat(" please", 1_000)
	forwarded := written(t, email.WhoOutsider, "Hello")
	forwarded.Subject, forwarded.Body.Order, forwarded.Body.Forwarded = "Yes", "jane, by email: Yes", "tom@example.org: "+theirEmail
	agreed := written(t, email.WhoOutsider, "Hello")
	agreed.Subject, agreed.Body.Order, agreed.Body.Proposed = "Yes", "jane, in chat: Yes", "Shall I write to tom@example.org?"
	unread, long := written(t, email.WhoOutsider, "Hello"), written(t, email.WhoOutsider, "Hello")
	unread.Theirs, long.Theirs = mailcheck.Lost("Tom"), mailcheck.Before("Tom", "Hello")+mailcheck.More
	much := written(t, email.WhoOutsider, "It is a ❤\ufe0f")
	much.Body.Order = "jane: answer tom@example.org"
	much.Body.Sources = []email.Source{saw(strings.Repeat("a ", 40<<10)), claims(strings.Repeat("b ", 40<<10))}
	asked := []mailcheck.Question{
		mailcheck.QuestionOut(token, much, ""),
		mailcheck.QuestionOut(token, first, ""),
		mailcheck.QuestionOut(token, answer, "Prices of next year."),
		mailcheck.QuestionOut(token, copied, ""),
		mailcheck.QuestionOut(token, forwarded, ""),
		mailcheck.QuestionOut(token, agreed, ""),
		mailcheck.QuestionOut(token, unread, ""),
		mailcheck.QuestionOut(token, long, ""),
	}
	var all strings.Builder
	for _, q := range asked {
		all.WriteString(q.User)
	}
	for _, said := range []string{"⟦signs that nobody sees: 2⟧ A\n\n⟦to⟧ tom@example.org\n⟦subject⟧", "⟦in no source⟧", "⟦only in their email⟧", "⟦read, but in their words⟧", "⟦only in what the agent says it read⟧",
		"⟦copied from their email:⟧", "⟦end of the copy⟧", "⟦their words⟧", "[...]", "outside the company", "own people",
		"that they chose", "neither in the order", "quoted or forwarded", "itself had said something", "had said to them", "writes to them first, and chose", "an email of theirs", "nothing was compared with it", "only that lost email had", "than the email was compared with", "only stood there", "leave with it: 1 in emoji", "The order", "read nothing", "saw it come from", "only the agent says so", "1 of 2", "Of 1 more"} {
		if !strings.Contains(all.String(), said) {
			t.Errorf("no question here says %q, so nobody would see that it changed", said)
		}
	}
	return asked
}
