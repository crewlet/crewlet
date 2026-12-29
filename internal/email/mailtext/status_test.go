package mailtext_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

func TestAStatusCodeIsReadOneWay(t *testing.T) {
	for text, want := range map[string][2]string{
		"5.1.1 No such user":      {"5.1.1", "No such user"},
		"5.1.10":                  {"5.1.10", ""},
		"4.2.2 (over quota)":      {"4.2.2", "(over quota)"},
		"5.7.509 Access denied":   {"5.7.509", "Access denied"},
		"5.1.1.1 No":              {"", "5.1.1.1 No"},
		"5.1 No":                  {"", "5.1 No"},
		"5.1.1000 No":             {"", "5.1.1000 No"},
		"55.1.1 No":               {"", "55.1.1 No"},
		"5.1.x No":                {"", "5.1.x No"},
		"5..1 No":                 {"", "5..1 No"},
		" 5.1.1 No":               {"", " 5.1.1 No"},
		"5.1.1: No":               {"", "5.1.1: No"},
		"No such user here 5.1.1": {"", "No such user here 5.1.1"},
		"":                        {"", ""},
	} {
		if code, rest := mailtext.CutStatus(text); code != want[0] || rest != want[1] {
			t.Errorf("%q is read as the code %q and the text %q, want %q", text, code, rest, want)
		}
	}
}

// NO AGENT WRITES FIRST ANY MORE TO AN ADDRESS THAT IS SAID NOT TO EXIST, so only a code says so that
// means nothing else, and that is one for good.
func TestWhatAStatusCodeSaysOfAnEmailThatDidNotArrive(t *testing.T) {
	for want, codes := range map[mailtext.Failure][]string{
		mailtext.NoSuchAddress: {"5.1.1", "5.1.2", "5.1.3", "5.1.6", "5.1.10"},
		mailtext.InboxFull:     {"5.2.2", "4.2.2"},
		mailtext.RefusedAsSpam: {"5.7.1", "5.7.0", "5.7.26", "5.7.509"},
		mailtext.Unsaid: {"", "5.0.0", "5.1.0", "5.1.7", "5.1.8", "4.1.1", "5.1.11", "5.2.0", "5.2.1", "5.2.3", "5.3.1", "5.4.1", "5.4.4",
			"4.4.1", "4.4.7", "4.7.1", "4.7.5", "2.1.1", "2.0.0", "5.70.1", "15.7.1", "none"},
	} {
		if !want.Valid() {
			t.Errorf("%q is not one of the list", want)
		}
		for _, code := range codes {
			if got := mailtext.FailureOf(code); got != want {
				t.Errorf("%q is taken for %q, want %q", code, got, want)
			}
		}
	}
	if mailtext.Failure("550 no such user").Valid() || mailtext.Failure("").Valid() {
		t.Error("a mail server's words, or none, are taken for one of the list")
	}
}
