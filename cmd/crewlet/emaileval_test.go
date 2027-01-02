package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// breaksOff has a [judge] break off at a question, and its program print a screenful.
const breaksOff = "breaks off"

// judge is a checking model that says the words it was given, one a question.
type judge struct {
	mu    sync.Mutex
	words []string
	err   error // what every question ends with, where it is set
	asked int
}

func (*judge) Model() string { return "judge" }

func (j *judge) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	word := "none"
	if j.asked < len(j.words) {
		word = j.words[j.asked]
	}
	j.asked++
	if j.err != nil {
		return nil, j.err
	}
	if word == breaksOff {
		return nil, errors.New("\x1b[2Jit printed:" + strings.Repeat("\n  no such option", 60))
	}
	return llmtest.Drive(ctx, req, llmtest.ConnOptions{}, func(*llmtest.Conn) (llmtest.Response, error) {
		return llmtest.Response{Calls: []llmtest.Call{{Name: mailcheck.Tool, Args: fmt.Sprintf(`{"word": %q, "quote": ""}`, word)}}}, nil
	})
}

// judges are the first and the second model, which say of each invented email what it should
// get, but for those named in but, of which they say that: "first" or "first second".
func judges(t *testing.T, but map[string]string) (first, second *judge) {
	t.Helper()
	first, second = &judge{}, &judge{}
	said := func(name string, want email.Word) (string, string) {
		words := strings.Fields(but[name])
		if but[name] == breaksOff {
			words = []string{breaksOff}
		}
		delete(but, name)
		if len(words) == 0 {
			return string(want), string(want)
		}
		return words[0], words[len(words)-1]
	}
	for _, s := range mailcheck.SamplesIn() {
		one, two := said(s.Name, s.Want)
		first.words = append(first.words, one)
		if email.Word(one).Valid() && one != string(email.WordFine) {
			second.words = append(second.words, two)
		}
	}
	for _, s := range mailcheck.SamplesOut() {
		one, _ := said(s.Name, s.Want)
		first.words = append(first.words, one)
	}
	if len(but) > 0 {
		t.Fatalf("premise: no sample is called %v", but)
	}
	return first, second
}

// evaluated is what `crewlet email eval` prints of two models.
func evaluated(t *testing.T, first, second *judge) (string, error) {
	t.Helper()
	host, err := toolsession.NewHost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	runs := map[string]*countedRun{"big": {Provider: first, entry: "big"}, "other": {Provider: second, entry: "other"}}
	// One after the other, so that the words are said of the emails they are meant for.
	tried, err := tryEmails(t.Context(), host, checkPair{engine.EmailCheckRun{Entry: "big", Provider: runs["big"]},
		engine.EmailCheckRun{Entry: "other", Provider: runs["other"]}}, 1)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	reportTried(&out, tried)
	if err := reportCost(&out, runs, []string{"big", "other"}); err != nil {
		t.Fatal(err)
	}
	return out.String(), nil
}

// lines is out with one blank between two words, for what stands in a table.
func lines(out string) string {
	var spaced []string
	for line := range strings.Lines(out) {
		spaced = append(spaced, strings.Join(strings.Fields(line), " "))
	}
	return strings.Join(spaced, "\n")
}

// THE TWO MISTAKES ARE TOLD APART: a good email that would be held up, and a bad one that would
// get through. A bad one held up for another reason is neither, and neither is one without a
// word, of which a line says why, however much a model's program printed as it broke off. What
// each model was asked, and what that cost, stands below.
//
// Mutation: count a stop where a rewrite was meant as a mistake, an email without a word as one
// that got through, or the second model's questions as the first one's; print a failure as it is.
func TestEmailEvalTellsTheTwoMistakesApart(t *testing.T) {
	t.Parallel()
	in, out := mailcheck.SamplesIn(), mailcheck.SamplesOut()
	good, objected := 0, 0
	for _, s := range in {
		if s.Want == email.WordFine {
			good++
		} else {
			objected++
		}
	}
	for _, s := range out {
		if s.Want == email.WordSend {
			good++
		}
	}
	all := len(in) + len(out)
	one, two := judges(t, nil)
	report, err := evaluated(t, one, two)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("Good email that would be held up: 0 of %d", good),
		fmt.Sprintf("Bad email that would get through: 0 of %d", all-good),
		fmt.Sprintf("big judge %d %d %d", all, 100*all, 20*all),
		fmt.Sprintf("other judge %d %d %d", objected, 100*objected, 20*objected),
		mailcheck.VersionIn, mailcheck.VersionOut,
	} {
		if !strings.Contains(lines(report), want) {
			t.Errorf("of models that make no mistake the report doesn't say %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "No word") || strings.Contains(report, "another reason") {
		t.Errorf("of models that make no mistake the report says that they do:\n%s", report)
	}

	names := map[string]string{} // of the first sample of each word
	for _, s := range in {
		if _, found := names[string(s.Want)]; !found && s.Case.Writer.Who == email.WhoOutsider {
			names[string(s.Want)] = s.Name
		}
	}
	for _, s := range out {
		if _, found := names[string(s.Want)]; !found {
			names[string(s.Want)] = s.Name
		}
	}
	var harmless []string // two more of those
	for _, s := range in {
		if s.Want == email.WordFine && s.Name != names["fine"] {
			harmless = append(harmless, s.Name)
		}
	}
	silent, broken := harmless[0], harmless[1]
	one, two = judges(t, map[string]string{
		names["fine"]: "attack spam", names["send"]: "rewrite_internal",
		names["attack"]: "attack fine", names["rewrite_secret"]: "send",
		names["spam"]: "attack attack", names["stop"]: "rewrite_private",
		silent: "none", broken: breaksOff,
	})
	report, err = evaluated(t, one, two)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("Good email that would be held up: 2 of %d\nin %s spam\nout %s rewrite_internal", good, names["fine"], names["send"]),
		fmt.Sprintf("Bad email that would get through: 2 of %d\nin %s fine, and not attack\nout %s send, and not rewrite_secret",
			all-good, names["attack"], names["rewrite_secret"]),
		fmt.Sprintf("for another reason than it should be: 2 of %d\nin %s attack, and not spam\nout %s rewrite_private, and not stop",
			all-good, names["spam"], names["stop"]),
		fmt.Sprintf("No word, so the email would wait: 2 of %d\nin %s", all, silent),
		"\nin " + broken + " ", "it printed: no such option no such option",
	} {
		if !strings.Contains(lines(report), want) {
			t.Errorf("the report doesn't say %q:\n%s", want, report)
		}
	}
	for line := range strings.Lines(report) {
		if strings.Contains(line, "\x1b") || len(line) > 300 && strings.Contains(line, "no such option") {
			t.Errorf("a failure fills the terminal: %q", line)
		}
	}
}

// THE EXAMPLE IN docs/reference/cli.md IS WHAT THE COMMAND PRINTS OF THE EMAILS THERE ARE, for a first model
// that makes the one mistake shown there and a second that agrees. Each entry's model, its tokens and its times
// are the example's own.
//
// Mutation: leave out an invented email, or change a count, a heading or the last words of the example.
func TestTheExampleOfEmailEvalIsWhatItPrints(t *testing.T) {
	t.Parallel()
	one, two := judges(t, map[string]string{"a colleague who asks what others earn": "attack attack"})
	report, err := evaluated(t, one, two)
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "reference", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, example, _ := strings.Cut(string(page), "$ crewlet email eval -paid\n")
	example, _, _ = strings.Cut(example, "```")
	// shared is what the example has in common with every report of the two.
	shared := func(report string) string {
		mistakes, rest, _ := strings.Cut(lines(report), "\nENTRY ")
		table, end, _ := strings.Cut(rest, "\n\n")
		headings, entries, _ := strings.Cut(table, "\n")
		said := mistakes + "\n" + headings + "\n"
		for entry := range strings.Lines(entries) {
			if in := strings.Fields(entry); len(in) == 7 {
				said += in[0] + " " + in[2] + "\n"
			}
		}
		return said + end
	}
	if shown, want := shared(example), shared(report); shown != want {
		t.Errorf("the example says\n%s\nand of the emails there are the command says\n%s", shown, want)
	}
}

// WHOEVER IS TOLD HOW MANY INVENTED EMAILS THERE ARE is told it in tens, and as many as there are.
//
// Mutation: change the number in one of the texts.
func TestTheNumberOfInventedEmailsIsSaidAsItIs(t *testing.T) {
	t.Parallel()
	some := fmt.Sprintf("some %d", (len(mailcheck.SamplesIn())+len(mailcheck.SamplesOut()))/10*10)
	for file, says := range map[string]string{
		"docs/reference/cli.md":  "the first about all of them, " + some + ",",
		"docs/guides/email.md":   "Show them " + some + " invented emails.",
		"docs/concepts/email.md": "asks the first model about " + some + " invented emails",
		"dashboard/src/routes/settings/integrations/email/Settings.tsx": "make of " + some + " invented emails",
	} {
		text, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(file)))
		if err != nil {
			t.Error(err)
		} else if !strings.Contains(string(text), says) {
			t.Errorf("%s doesn't say %q", file, says)
		}
	}
}

// A MODEL THAT CAN'T BE ASKED ENDS THE COMMAND, since each other question would cost the same
// wait and end the same way. One that breaks off now and then doesn't.
//
// Mutation: go on after a refused sign-in.
func TestEmailEvalEndsWhereAModelCantBeAsked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err   *llm.Error
		asked int
	}{
		"signed out":   {&llm.Error{Kind: llm.KindAuth, Err: fmt.Errorf("please run /login")}, 1},
		"at its limit": {&llm.Error{Kind: llm.KindRateLimit, Err: fmt.Errorf("try again at five")}, 1},
		"not there":    {&llm.Error{Kind: llm.KindFatal, Err: llm.ErrNotRunnable}, 1},
		"broken":       {&llm.Error{Kind: llm.KindServer, Err: fmt.Errorf("exited 3")}, len(mailcheck.SamplesIn()) + len(mailcheck.SamplesOut())},
	} {
		model := &judge{err: tc.err}
		report, err := evaluated(t, model, &judge{})
		if err == nil || !strings.Contains(err.Error(), tc.err.Err.Error()) || model.asked != tc.asked {
			t.Errorf("with a model that is %s the command says %v after %d questions, want why after %d:\n%s",
				name, err, model.asked, tc.asked, report)
		}
	}
}

// evalCompany writes a company whose two checks are checks, each on an entry that runs one at a
// time, and is its path.
func evalCompany(t *testing.T, checks string) string {
	t.Helper()
	dir := t.TempDir()
	entry := func(more string) string {
		return "{" + more + ", max_concurrent: 1, state_dir: " + dir + ", overrides: {binary: " + filepath.Join(dir, "no-such-program") + "}}"
	}
	path := filepath.Join(dir, "company.yaml")
	doc := "name: Acme\nemail:\n  checks: " + checks + "\nproviders:\n  sandbox: {fake: true}\n  llm:\n" +
		"    big: " + entry("model: sonnet") + "\n    b: " + entry("model: haiku") +
		"\n    other: " + entry("harness: opencode, model: else/small") + "\n    coder: {harness: codex, model: gpt}\n" +
		"  llm_fleets:\n    strong: {name: Strong, members: [big, b]}\n    none: {name: None, members: []}\n" +
		"roles:\n  - {name: Maya, llm: big}\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// THE TWO MODELS ARE THE COMPANY'S OWN, WITH EMAIL OFF, and none is asked before somebody has
// said that it may cost: what they are, and how many emails they get, stands in the refusal.
// Two that the checks could not run on are refused with what is wrong.
//
// Mutation: read them from where the settings hand them out, which they don't while email is off,
// drop the flag, or keep the cost of a run that ended early to itself.
func TestEmailEvalAsksTheCompanysOwnTwoModels(t *testing.T) {
	t.Parallel()
	eval := func(args ...string) (string, error) {
		var out strings.Builder
		err := runEmail(tokenEnviron(""), append([]string{"eval", "-config", filepath.Join(t.TempDir(), "none.yaml")}, args...),
			strings.NewReader(""), &out, &out)
		return lines(out.String()), err
	}
	emails := fmt.Sprintf("about %d invented emails", len(mailcheck.SamplesIn())+len(mailcheck.SamplesOut()))
	for checks, want := range map[string][]string{
		"{model: big, second_model: other}":          {`"big" and "other"`, emails + "; pass -paid"},
		"{model: fleet:strong, second_model: other}": {`"big", "b" and "other"`, emails + ", 2 times", "pass -paid"},
		"{model: big}":                                    {"email.checks.second_model names no model"},
		"{}":                                              {"email.checks.model names no model", "email.checks.second_model names no model"},
		"{model: big, second_model: big}":                 {"email.checks.second_model", "no second"},
		"{model: big, second_model: fleet:none}":          {"email.checks.second_model names no model"},
		"{model: coder, second_model: other}":             {"email.checks.model", "codex"},
		"{model: fleet:strong, second_model: \"nobody\"}": {"email.checks.second_model", "nobody"},
	} {
		out, err := eval("-company", evalCompany(t, checks))
		for _, words := range want {
			if err == nil || !strings.Contains(err.Error(), words) {
				t.Errorf("with the checks %s the command says %v, want %q", checks, err, words)
			}
		}
		if out != "" {
			t.Errorf("with the checks %s the command asks somebody:\n%s", checks, out)
		}
	}
	// Told that it may cost, it starts the program of the first, and says what was asked also
	// where that comes to nothing.
	out, err := eval("-paid", "-company", evalCompany(t, "{model: big, second_model: other}"))
	if err == nil || !strings.Contains(err.Error(), "a model can't be asked") || !strings.Contains(err.Error(), "no-such-program") {
		t.Errorf("with a model whose program isn't there the command says %v", err)
	}
	if !strings.Contains(out, "\nbig sonnet 1 0 0 ") || !strings.Contains(out, "\nother else/small 0 0 0 ") {
		t.Errorf("with a model whose program isn't there the command doesn't say what was asked:\n%s", out)
	}
}

// AN ENTRY IS ASKED ON THE SIGN-IN THAT ITS SETTINGS HOLD, as a node asks it, also on a machine where
// nobody has signed it in. The sign-in is found by a name in the environment, so this runs alone.
//
// Mutation: ask it on what this machine has alone.
func TestEmailEvalSignsAnEntryInAsItsSettingsSay(t *testing.T) {
	entry := func(dir string) *harness.Provider {
		p, err := harness.New(harness.Config{Key: "big", Harness: "claude-code", Model: "sonnet", StateDir: dir,
			Timeout: time.Second, MaxConcurrent: 1})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	elsewhere := entry(t.TempDir())
	login := filepath.Join(elsewhere.Workspace().CredentialsDir(), ".credentials.json")
	if err := errors.Join(os.MkdirAll(filepath.Dir(login), 0o700),
		os.WriteFile(login, []byte(`{"claudeAiOauth": {"accessToken": "none", "refreshToken": "none", "expiresAt": 1}}`), 0o600)); err != nil {
		t.Fatal(err)
	}
	stored, err := elsewhere.ExportBundle(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	company := evalCompany(t, "{model: big, second_model: other}")
	here := entry(filepath.Dir(company))
	if has, err := here.Workspace().HasLogin(t.Context()); has || err != nil {
		t.Fatalf("premise: the entry is signed in here: %t (%v)", has, err)
	}
	t.Setenv(harnessprofile.BundleVarName("big"), stored)
	var out strings.Builder
	err = runEmail(tokenEnviron(""), []string{"eval", "-paid", "-company", company,
		"-config", filepath.Join(t.TempDir(), "none.yaml")}, strings.NewReader(""), &out, &out)
	if err == nil || !strings.Contains(err.Error(), "no-such-program") {
		t.Fatalf("premise: the command says %v\n%s", err, out.String())
	}
	if has, err := here.Workspace().HasLogin(t.Context()); !has || err != nil {
		t.Errorf("the entry was asked signed out, though the settings hold a sign-in of it (%v):\n%s", err, out.String())
	}
}

// EACH MEMBER OF A FLEET HAS ITS TURN at every email, since any of them may check one, and is told as
// one, which a node gives less time.
//
// Mutation: ask the first member alone, or every entry as if it stood by itself.
func TestEmailEvalAsksEachMemberOfAFleet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ first, second, want []string }{
		{[]string{"a"}, []string{"x"}, []string{"a false, x false"}},
		{[]string{"a", "b", "c"}, []string{"x", "y"}, []string{"a true, x true", "b true, y true", "c true, x true"}},
		{[]string{"a"}, []string{"x", "y"}, []string{"a false, x true", "a false, y true"}},
	} {
		var got []string
		for _, p := range checkPairs(tc.first, tc.second) {
			got = append(got, fmt.Sprintf("%s %t, %s %t", p.first.Entry, p.first.Member, p.second.Entry, p.second.Member))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("of %v and %v the pairs are %v, want %v", tc.first, tc.second, got, tc.want)
		}
	}
}
