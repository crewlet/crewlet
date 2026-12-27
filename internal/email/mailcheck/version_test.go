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
		"VersionIn": {mailcheck.VersionIn, everyQuestionIn(t)},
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
		c.New, c.Postmaster = true, true
		c.Facts = []email.Fact{{Name: "a server without a name"}, {Name: "a hidden text", Value: "Is"}}
		asked = append(asked, mailcheck.QuestionIn(token, c, true, "Is the lamp in stock?"))
	}
	return asked
}
