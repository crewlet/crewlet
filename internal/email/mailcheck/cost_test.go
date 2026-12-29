package mailcheck_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
)

// A QUESTION TAKES TIME BY THE LENGTH OF ITS TEXTS and no faster. A stranger chooses what an
// agent repeats, and half a megabyte of any of these would hold a processor for minutes if one
// sign were looked at for each other one.
func TestAQuestionTakesTimeByTheLengthOfItsTexts(t *testing.T) {
	t.Parallel()
	for name, part := range map[string]string{
		"numbers in one line": "7;8;", "a list that reads as one number": "1,", "words": "a ", "hosts": "a.com,", "remarks and tags": "⟦a:<a ",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			long := strings.Repeat(part, 512<<10/len(part))
			l := written(t, email.WhoOutsider, long)
			l.Theirs = long
			if shown := bare(shownEmail(t, l)); shown != bare(plain(long)) {
				t.Errorf("of %d bytes %d are shown", len(long), len(shown))
			}
			c := arrived(t, email.WhoOutsider)
			c.Copy, c.Earlier = long, long
			mailcheck.QuestionIn(token, c, true, long[:300]+"b")
		})
	}
}
