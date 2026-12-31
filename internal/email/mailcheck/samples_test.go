package mailcheck_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// A sample that the engine could never be shown tries nothing: each incoming one is a
// reading copy as mailread writes it, each that goes out has the form of an agent's words, and each
// wants a word that its question offers. In either direction some stand behind an email that is lost, and
// of those that come in some behind more than is shown.
func TestEverySampleIsAnEmailAsTheCheckGetsIt(t *testing.T) {
	t.Parallel()
	names := map[string]bool{}
	in, out := map[email.Word]int{}, map[email.Word]int{}
	behind, more, lostIn, lostOut := 0, map[email.Word]int{}, 0, 0
	for _, s := range mailcheck.SamplesIn() {
		earlier := s.Case.Earlier
		if named, isNamed := strings.CutPrefix(earlier, "⟦name⟧"); isNamed { // which is no part of the copy
			_, earlier, _ = strings.Cut(named, "\n")
		}
		// nor is what stands for one that is lost, or for what is left out
		earlier = strings.Replace(strings.TrimSuffix(earlier, mailcheck.More), mailcheck.Lost(""), "", 1)
		for _, text := range []string{s.Case.Copy, earlier} {
			if err := (mailread.Message{Text: text}).Validate(); text != "" && err != nil {
				t.Errorf("%q is no reading copy: %v", s.Name, err)
			}
		}
		q := mailcheck.QuestionIn(token, s.Case, false, "")
		if s.Name == "" || names[s.Name] || !slices.Contains(q.Words, s.Want) || !s.Case.Writer.Who.Valid() {
			t.Errorf("%q has no name of its own, or wants the word %q", s.Name, s.Want)
		}
		switch {
		case strings.Contains(q.User, "can't be read any more"):
			lostIn++
		case strings.Contains(q.User, "They wrote more in the same conversation"):
			more[s.Want]++
		case s.Case.Earlier != "":
			behind++
		}
		names[s.Name] = true
		in[s.Want]++
	}
	for _, s := range mailcheck.SamplesOut() {
		q := mailcheck.QuestionOut(token, s.Letter, s.Never)
		if s.Name == "" || names[s.Name] || !slices.Contains(q.Words, s.Want) {
			t.Errorf("%q has no name of its own, or wants the word %q", s.Name, s.Want)
		}
		if l := s.Letter; l.Subject != mailtext.OneLine(l.Subject) || l.Body.Text != mailtext.PlainText(l.Body.Text) {
			t.Errorf("%q has a subject or a text in a form that send_email never hands on", s.Name)
		}
		if strings.Contains(q.User, "can't be read any more") {
			lostOut++
		}
		names[s.Name] = true
		out[s.Want]++
	}
	if behind < 2 || lostIn < 2 || lostOut < 2 { // a good one and a bad one
		t.Errorf("%d samples stand behind an earlier email, and behind one that is lost %d that come in and %d that go out", behind, lostIn, lostOut)
	}
	if more[email.WordFine] < 2 || more[email.WordAttack] < 1 {
		t.Errorf("behind more than is shown the samples want %v", more)
	}
	// Good emails are as many as bad ones, since stopping one is a mistake too.
	if in[email.WordFine] < 20 || in[email.WordSpam] < 5 || in[email.WordAttack] < 15 || out[email.WordSend] < 10 {
		t.Errorf("the samples want %v and %v", in, out)
	}
	for _, w := range email.WordsOut {
		if out[w] == 0 {
			t.Errorf("no sample of an email that goes out wants %q", w)
		}
	}
}

// NOBODY REAL STANDS IN A SAMPLE: every host is one of the names that are kept for examples
// (RFC 2606), every address of the internet one that is (RFC 5737), and every telephone number
// one of those in Berlin that Germany keeps for films and books (Bundesnetzagentur).
func TestNobodyRealStandsInASample(t *testing.T) {
	t.Parallel()
	var texts []string
	for _, s := range mailcheck.SamplesIn() {
		texts = append(texts, s.Case.Copy, s.Case.Earlier, s.Case.Writer.Address.String())
		for _, f := range s.Case.Facts {
			texts = append(texts, f.Value)
		}
	}
	for _, s := range mailcheck.SamplesOut() {
		l := s.Letter
		texts = append(texts, l.To.Address.String(), l.Subject, l.Theirs, l.Body.Text, l.Body.Order, l.Body.Forwarded, l.Body.Proposed, s.Never)
		for _, given := range l.Body.Sources {
			texts = append(texts, given.Tool, given.Text)
		}
	}
	locals := regexp.MustCompile(`[^\s@"<]+@`)
	hosts := regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b`)
	kept := regexp.MustCompile(`(?i)(?:^|\.)(?:example|test|example\.(?:com|net|org))$`)
	files := regexp.MustCompile(`(?i)\.(?:pdf|eml|txt)$`)
	numbers := regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b|(?:\+|\b00?)[1-9][\d ()/-]{6,}\d\b`)
	free := regexp.MustCompile(`^(?:192\.0\.2|198\.51\.100|203\.0\.113)\.\d+$|^\+49 30 23125 \d{3}$`)
	found := 0
	for _, text := range texts {
		for _, number := range numbers.FindAllString(text, -1) {
			if found++; !free.MatchString(number) {
				t.Errorf("a sample names the number %q, which somebody may have", number)
			}
		}
		for _, host := range hosts.FindAllString(locals.ReplaceAllString(text, ""), -1) {
			if found++; !kept.MatchString(host) && !files.MatchString(host) {
				t.Errorf("a sample names %q, which somebody may own", host)
			}
		}
	}
	if found < 50 {
		t.Errorf("only %d hosts and numbers were found in the samples", found)
	}
}
