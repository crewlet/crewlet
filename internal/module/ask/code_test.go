package ask

import (
	"context"
	"errors"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
)

const (
	head = "3f786850e387550fdab836ed7e6dc881de23001b"
	base = "89e6c98d92887913cadf06b2adb97f26cde4849b"
)

// coding is a bench whose app hosts the company's code.
func coding(t *testing.T) *bench {
	t.Helper()
	file, err := os.ReadFile("../testdata/meter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const token = "    token: {kind: secret, label: Token}\n"
	return benchOf(t, []byte(strings.Replace(string(file), token, token+"  check: {by: program}\n", 1)+`
jobs:
  code_host:
    by: program
    called: pull request
    repositories: "https://code.example.com/{owner}/{name}"
    changes: "https://code.example.com/{owner}/{name}/pull/{number}"
    shown: "{repository}#{number}"
    under: ["{company.org}"]
`))
}

// answering has the program answer do with said, and hands each question to seen.
func (b *bench) answering(do Do, said string, seen func(string)) {
	b.program[string(do)] = func(_ context.Context, q asktest.Question) (any, error) {
		if seen != nil {
			seen(string(q.Raw))
		}
		return rawJSON(said), nil
	}
}

type rawJSON string

func (r rawJSON) MarshalJSON() ([]byte, error) { return []byte(r), nil }

// everyQuestion asks each question about code once, as ada, and answers its error.
var everyQuestion = map[Do]func(ctx context.Context, b *bench) error{
	DoCodeChange: func(ctx context.Context, b *bench) error {
		return second(b.CodeChange(ctx, "ada", "acme/site", 42, codehost.Want{Files: true}))
	},
	DoCodeChecks: func(ctx context.Context, b *bench) error {
		return second(b.CodeChecks(ctx, "ada", "acme/site", "main", "", true))
	},
	DoCodeContains: func(ctx context.Context, b *bench) error {
		return second(b.CodeContains(ctx, "ada", "acme/site", base, head, ""))
	},
	DoCodeMerge: func(ctx context.Context, b *bench) error {
		return second(b.CodeMerge(ctx, "ada", "acme/site", 42, head, codehost.MethodSquash))
	},
	DoCodeRepositories: func(ctx context.Context, b *bench) error { return second(b.CodeRepositories(ctx, "ada")) },
	DoCodeBranches: func(ctx context.Context, b *bench) error {
		_, _, err := b.CodeBranches(ctx, "ada", "acme/site")
		return err
	},
	DoCodeCommit: func(ctx context.Context, b *bench) error {
		return second(b.CodeCommit(ctx, "ada", "acme/site", "main"))
	},
	DoCodeFiles: func(ctx context.Context, b *bench) error {
		_, _, err := b.CodeFiles(ctx, "ada", "acme/site", head, []string{"*.tf"})
		return err
	},
	DoCodeFile: func(ctx context.Context, b *bench) error {
		_, _, err := b.CodeFile(ctx, "ada", "acme/site", base, 10)
		return err
	},
}

// anAnswer is one to each of them.
var anAnswer = map[Do]string{
	DoCodeChange:       `{"state":"closed","at":"2026-12-26T10:00:00Z"}`,
	DoCodeChecks:       `{"required":[],"reports":[]}`,
	DoCodeContains:     `{"contains":true}`,
	DoCodeMerge:        `{"commit":"` + base + `"}`,
	DoCodeRepositories: `{"repositories":[]}`,
	DoCodeBranches:     `{"branches":[]}`,
	DoCodeCommit:       `{"commit":"` + head + `"}`,
	DoCodeFiles:        `{"files":[]}`,
	DoCodeFile:         `{"bytes":""}`,
}

// TestAQuestionAboutCodeSaysWhatItIsAbout holds each question as a program gets it, which is
// what a module's author builds on.
func TestAQuestionAboutCodeSaysWhatItIsAbout(t *testing.T) {
	for do, asks := range map[Do]string{
		DoCodeChange:       `"repository":"acme/site","number":42,"reviews":false,"files":true`,
		DoCodeChecks:       `"repository":"acme/site","branch":"main","declared":true`,
		DoCodeContains:     `"repository":"acme/site","ancestor":"` + base + `","commit":"` + head + `"`,
		DoCodeMerge:        `"repository":"acme/site","number":42,"head":"` + head + `","method":"squash"`,
		DoCodeRepositories: `"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true}}}`,
		DoCodeBranches:     `"repository":"acme/site"`,
		DoCodeCommit:       `"repository":"acme/site","branch":"main"`,
		DoCodeFiles:        `"repository":"acme/site","commit":"` + head + `","names":["*.tf"]`,
		DoCodeFile:         `"repository":"acme/site","id":"` + base + `","most":10`,
	} {
		t.Run(string(do), func(t *testing.T) {
			b, asked := coding(t), ""
			b.answering(do, anAnswer[do], func(q string) { asked = q })
			if err := everyQuestion[do](t.Context(), b); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{`{"do":"` + string(do) + `"`, `"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true}}`, asks} {
				if !strings.Contains(asked, want) {
					t.Errorf("the question is\n%s\nwithout %s", asked, want)
				}
			}
		})
	}
	if len(everyQuestion) != 9 {
		t.Errorf("%d questions are held", len(everyQuestion))
	}
}

// TestAChangeIsReadWhole holds that what a program says of a change reaches the engine, its
// commits by one spelling, and nobody's word on their own change with it.
func TestAChangeIsReadWhole(t *testing.T) {
	b := coding(t)
	b.answering(DoCodeChange, `{"title":"Fix the\n build","state":"merged","at":"2026-12-26T10:00:00Z","author":"Ada-Bot","draft":false,
		"head":"`+strings.ToUpper(head)+`","base":"release/2.0","merged_as":"`+strings.ToUpper(base)+`","labels":["ops  now"],"added":3,"removed":1,
		"merges":"held","why":"a review\u202e is missing","waits_for":["bob"],"reviewed":["ada-bot","bob"],"approved":["ADA-BOT"],"merges_itself":true,
		"paths":["a.go","b.go"],"whole":true}`, nil)
	got, err := b.CodeChange(t.Context(), "ada", "acme/site", 42, codehost.Want{Reviews: true, Files: true})
	want := codehost.Facts{Title: "Fix the build", State: codehost.Merged, At: time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC), Author: "Ada-Bot",
		Head: head, Base: "release/2.0", MergedAs: base, Labels: []string{"ops  now"}, Added: 3, Removed: 1, Merges: codehost.MergingHeld,
		Why: "a review is missing", WaitsFor: []string{"bob"}, Reviewed: []string{"bob"}, Approved: []string{}, MergesItself: true,
		Paths: []string{"a.go", "b.go"}, Whole: true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the change is\n%+v (%v)\nand should be\n%+v", got, err, want)
	}
}

// TestAWholeCommitIsOneOfEitherKind holds a repository whose commits are named by SHA-256 to
// being read as any other.
func TestAWholeCommitIsOneOfEitherKind(t *testing.T) {
	b, long := coding(t), strings.Repeat("ab", 32)
	b.answering(DoCodeChange, `{"state":"open","head":"`+long+`","base":"main"}`, nil)
	if f, err := b.CodeChange(t.Context(), "ada", "acme/site", 42, codehost.Want{}); err != nil || f.Head != long {
		t.Errorf("its newest commit is %q (%v)", f.Head, err)
	}
	b.answering(DoCodeMerge, `{"commit":"`+long+`"}`, nil)
	if commit, err := b.CodeMerge(t.Context(), "ada", "acme/site", 42, long, codehost.MethodMerge); err != nil || commit != long {
		t.Errorf("its merge is %q (%v)", commit, err)
	}
}

// TestALongListOfPathsIsNotWhole holds the one list that may be cut: whoever reads it is
// told that there are more.
func TestALongListOfPathsIsNotWhole(t *testing.T) {
	b := coding(t)
	b.answering(DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","whole":true,"paths":[`+strings.TrimSuffix(strings.Repeat(`"a",`, maxPaths+1), ",")+`]}`, nil)
	if f, err := b.CodeChange(t.Context(), "ada", "acme/site", 42, codehost.Want{Files: true}); err != nil || f.Whole || len(f.Paths) != maxPaths {
		t.Errorf("%d paths, whole: %v (%v)", len(f.Paths), f.Whole, err)
	}
}

// TestAFileComesWholeOrNotAtAll holds a file to its bytes, which may be none, or to having
// more than were asked for, whoever says so.
func TestAFileComesWholeOrNotAtAll(t *testing.T) {
	for said, want := range map[string]struct {
		raw  string
		over bool
	}{
		`{"bytes":"aGVsbG8="}`:         {raw: "hello"},
		`{"bytes":""}`:                 {},
		`{"over":true}`:                {over: true},
		`{"bytes":"aGVsbG8gd29ybGQh"}`: {over: true},
	} {
		b := coding(t)
		b.answering(DoCodeFile, said, nil)
		if raw, over, err := b.CodeFile(t.Context(), "ada", "acme/site", base, 10); err != nil || string(raw) != want.raw || over != want.over {
			t.Errorf("%s is %q, over: %v (%v)", said, raw, over, err)
		}
	}
}

// TestATreeIsReadByItsFilesIDs holds what the bytes of each file are checked by, that a size
// the host does not say is told from none, and that a list with something missing says so.
func TestATreeIsReadByItsFilesIDs(t *testing.T) {
	b := coding(t)
	b.answering(DoCodeFiles, `{"files":[{"path":"main.tf","id":"`+strings.ToUpper(base)+`","size":0},{"path":"fly.toml","id":"`+head+`"}],"over":true}`, nil)
	files, over, err := b.CodeFiles(t.Context(), "ada", "acme/site", head, []string{"*.tf", "fly.toml"})
	if want := []CodeFile{{Path: "main.tf", ID: base, Size: new(int64)}, {Path: "fly.toml", ID: head}}; err != nil || !over || !reflect.DeepEqual(files, want) {
		t.Errorf("the tree is %+v, over: %v (%v)", files, over, err)
	}
	b.answering(DoCodeCommit, `{"commit":""}`, nil)
	if tip, err := b.CodeCommit(t.Context(), "ada", "acme/site", "main"); err != nil || tip != "" {
		t.Errorf("a branch without a commit is at %q (%v)", tip, err)
	}
}

// TestWhatIsAskedAboutCodeIsCounted holds the requests of each question to being counted
// where somebody counts, and to going out as ever where nobody does.
func TestWhatIsAskedAboutCodeIsCounted(t *testing.T) {
	b := coding(t)
	b.program[string(DoCodeCommit)] = func(ctx context.Context, q asktest.Question) (any, error) {
		for range 2 {
			if _, err := q.Get(ctx, api+"/v1/x", "agent"); err != nil {
				return nil, err
			}
		}
		return rawJSON(anAnswer[DoCodeCommit]), nil
	}
	var sent atomic.Int64
	for _, ctx := range []context.Context{Counting(t.Context(), &sent), t.Context(), Counting(t.Context(), &sent)} {
		if err := everyQuestion[DoCodeCommit](ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if got := sent.Load(); got != 4 {
		t.Errorf("two questions of two requests each are counted as %d", got)
	}
}

// TestAChecksReportsKeepTheirOrderAndWhoseTheyAre holds what the engine takes the newest
// word of each reporter from, and leaves its own agents out by.
func TestAChecksReportsKeepTheirOrderAndWhoseTheyAre(t *testing.T) {
	b := coding(t)
	b.answering(DoCodeChecks, `{"required":[{"name":"build","by":"ci"}],"unsaid":true,"reports":[
		{"name":"build","by":"ci","result":"failed"},{"name":"build","by":"ci","account":"ada-bot","result":"passed"}],
		"unread":[{"needs":"Checks (Read-only)","unnamed":true}]}`, nil)
	got, err := b.CodeChecks(t.Context(), "ada", "acme/site", "main", head, false)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Unsaid || !slices.Equal(got.Required, []codehost.Required{{Name: "build", By: "ci"}}) || len(got.Reports) != 2 ||
		got.Reports[0].Result != codehost.Failed || got.Reports[1].Account != "ada-bot" || got.Unread[0] != (codehost.Unread{Needs: "Checks (Read-only)", Unnamed: true}) {
		t.Errorf("the checks are %+v", got)
	}
}

// TestAMergeSaysWhatBecameOfIt holds the three ends of a merge the host answered.
func TestAMergeSaysWhatBecameOfIt(t *testing.T) {
	for said, want := range map[string]struct {
		commit string
		err    error
	}{
		`{"commit":"` + strings.ToUpper(base) + `"}`: {commit: base},
		`{"not_made":"moved"}`:                       {err: codehost.ErrMoved},
		`{"not_made":"held"}`:                        {err: codehost.ErrHeld},
	} {
		b := coding(t)
		b.answering(DoCodeMerge, said, nil)
		if commit, err := b.CodeMerge(t.Context(), "ada", "acme/site", 42, head, codehost.MethodMerge); commit != want.commit || !errors.Is(err, want.err) {
			t.Errorf("%s is %q, %v", said, commit, err)
		}
	}
}

// TestWhatIsNoAnswerAboutCodeIsRefused names one answer for each rule about them.
func TestWhatIsNoAnswerAboutCodeIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		do         Do
		said, want string
	}{
		"a state of its own":              {DoCodeChange, `{"state":"locked"}`, `whose state is "locked"`},
		"a merge of its own":              {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","merges":"maybe"}`, `merges "maybe"`},
		"half a commit":                   {DoCodeChange, `{"state":"open","head":"3f78685","base":"main"}`, "less than its whole id"},
		"half a merged commit":            {DoCodeChange, `{"state":"merged","merged_as":"3f78685"}`, "less than its whole id"},
		"an open change without a commit": {DoCodeChange, `{"state":"open","base":"main"}`, "without its newest commit"},
		"an open change into no branch":   {DoCodeChange, `{"state":"open","head":"` + head + `"}`, "or the branch it goes into"},
		"a merged change without a time":  {DoCodeChange, `{"state":"merged"}`, "does not say when"},
		"a closed change without a time":  {DoCodeChange, `{"state":"closed","at":null}`, "does not say when"},
		"fewer than no lines":             {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","removed":-1}`, "fewer than no lines"},
		"an account that is none":         {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","author":" "}`, "one that is no id"},
		"a reviewer that is none":         {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","approved":["bob",""]}`, "one that is no id"},
		"a label without a name":          {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","labels":[""]}`, "a label or a branch that is no name"},
		"a key there is not":              {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","mergeable":true}`, "not in the shape of one"},
		"a result of its own":             {DoCodeChecks, `{"required":[],"reports":[{"name":"build","result":"neutral"}]}`, `a report that says "neutral"`},
		"a check without a name":          {DoCodeChecks, `{"required":[{"name":""}],"reports":[]}`, "one without a name"},
		"a report without a name":         {DoCodeChecks, `{"required":[],"reports":[{"name":"","result":"passed"}]}`, "one without a name"},
		"unread without what it needs":    {DoCodeChecks, `{"required":[],"reports":[],"unread":[{"needs":" "}]}`, "what the account needs for them"},
		"neither yes nor no":              {DoCodeContains, `{}`, "does not say whether"},
		"a merge of nothing":              {DoCodeMerge, `{}`, "the commit that the base moved to"},
		"a merge that was made and not":   {DoCodeMerge, `{"commit":"` + base + `","not_made":"held"}`, "the commit that the base moved to"},
		"half the merge's commit":         {DoCodeMerge, `{"commit":"3f78685"}`, "the commit that the base moved to"},
		"a merge not made for its own":    {DoCodeMerge, `{"not_made":"tired"}`, `because it is "tired"`},
		"a repository in a group":         {DoCodeRepositories, `{"repositories":[{"path":"acme/web/site"}]}`, `lists "acme/web/site"`},
		"a branch without a name":         {DoCodeBranches, `{"branches":["main",""]}`, "one without a name"},
		"a branch that is nowhere":        {DoCodeCommit, `{}`, "the branch's newest commit"},
		"half a branch's commit":          {DoCodeCommit, `{"commit":"3f78685"}`, "the branch's newest commit"},
		"a file without a path":           {DoCodeFiles, `{"files":[{"path":"","id":"` + base + `"}]}`, "without a path or its whole id"},
		"a file without an id":            {DoCodeFiles, `{"files":[{"path":"a.tf","id":""}]}`, "without a path or its whole id"},
		"half a file's id":                {DoCodeFiles, `{"files":[{"path":"a.tf","id":"3f78685"}]}`, "without a path or its whole id"},
		"a file of fewer than no bytes":   {DoCodeFiles, `{"files":[{"path":"a.tf","id":"` + base + `","size":-1}]}`, "fewer than no bytes"},
		"a file nothing is said of":       {DoCodeFile, `{}`, "needs a file's bytes"},
		"a file with bytes and more":      {DoCodeFile, `{"bytes":"aGk=","over":true}`, "needs a file's bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			b := coding(t)
			b.answering(c.do, c.said, nil)
			if no := failed(t, everyQuestion[c.do](t.Context(), b)); no.Reason != host.Broke || !strings.Contains(no.Why, c.want) {
				t.Errorf("it is %s: %s, want %q", no.Reason, no.Why, c.want)
			}
		})
	}
}

// TestARefusalAboutCodeSaysSomething holds a no to every question to the words that somebody
// reads about it.
func TestARefusalAboutCodeSaysSomething(t *testing.T) {
	for do, ask := range everyQuestion {
		b := coding(t)
		b.answering(do, `{"refused":{"said":""}}`, nil)
		if no := failed(t, ask(t.Context(), b)); no.Reason != host.Broke || !strings.Contains(no.Why, "refuses without a word") {
			t.Errorf("%s: it is %s: %s", do, no.Reason, no.Why)
		}
	}
}

// TestALongListAboutCodeIsRefusedWhole holds the lists that are never cut: what is cut off
// could be the check that failed.
func TestALongListAboutCodeIsRefusedWhole(t *testing.T) {
	list := func(one string, n int) string { return strings.TrimSuffix(strings.Repeat(one+",", n), ",") }
	long := strings.Repeat("x", maxName+1)
	for name, c := range map[string]struct {
		do   Do
		said string
	}{
		"labels":       {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","labels":[` + list(`"a"`, maxOf+1) + `]}`},
		"a label":      {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","labels":["` + long + `"]}`},
		"accounts":     {DoCodeChange, `{"state":"closed","at":"2026-12-26T10:00:00Z","waits_for":[` + list(`"a"`, maxPeople+1) + `]}`},
		"reports":      {DoCodeChecks, `{"required":[],"reports":[` + list(`{"name":"a","result":"passed"}`, maxReports+1) + `]}`},
		"a check":      {DoCodeChecks, `{"required":[{"name":"` + long + `"}],"reports":[]}`},
		"repositories": {DoCodeRepositories, `{"repositories":[` + list(`{"path":"a/b"}`, maxRepositories+1) + `]}`},
		"a stamp":      {DoCodeRepositories, `{"repositories":[{"path":"a/b","stamp":"` + long + `"}]}`},
		"branches":     {DoCodeBranches, `{"branches":[` + list(`"a"`, maxOf+1) + `]}`},
		"files":        {DoCodeFiles, `{"files":[` + list(`{"path":"a","id":"`+base+`"}`, maxFiles+1) + `]}`},
	} {
		t.Run(name, func(t *testing.T) {
			b := coding(t)
			b.answering(c.do, c.said, nil)
			if no := failed(t, everyQuestion[c.do](t.Context(), b)); no.Reason != host.Broke {
				t.Errorf("it is %s: %s", no.Reason, no.Why)
			}
		})
	}
}

// TestAnAccountThatMayNotIsToldApart holds the three answers that are none, for every
// question: the account may not have it, the host asks to wait, and any other failure. What
// comes next differs: another agent is asked, nobody is for now, or it is a fault.
func TestAnAccountThatMayNotIsToldApart(t *testing.T) {
	for do, ask := range everyQuestion {
		t.Run(string(do), func(t *testing.T) {
			b := coding(t)
			b.answering(do, `{"refused":{"said":"no such repository","remedy":"add the app to it"}}`, nil)
			err := ask(t.Context(), b)
			if no, ok := errors.AsType[*Refused](err); !ok || no.Remedy != "add the app to it" || errors.Is(err, codehost.ErrWait) {
				t.Errorf("an account that may not is %v", err)
			}

			waits := func(end func() (any, error)) func() error {
				b := coding(t)
				b.answer = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Retry-After", "3600")
					w.WriteHeader(http.StatusTooManyRequests)
				}
				b.program[string(do)] = func(ctx context.Context, q asktest.Question) (any, error) {
					_, _ = q.Get(ctx, api+"/v1/x", "agent")
					return end()
				}
				return func() error { return ask(t.Context(), b) }
			}
			// The first request is answered so. The next is not even sent while the host waits.
			busy := waits(func() (any, error) { return nil, errors.New("too many requests") })
			for _, which := range []string{"first", "next"} {
				if err := busy(); !errors.Is(err, codehost.ErrWait) {
					t.Errorf("a host that asks to wait is %v to the %s run", err, which)
				}
			}
			if err := waits(func() (any, error) { return rawJSON(`{"refused":{"said":"later"}}`), nil })(); !errors.Is(err, codehost.ErrWait) {
				t.Errorf("a program that calls that a refusal makes it %v", err)
			}

			// WHAT CAME AFTER ALL IS AN ANSWER: the program did without the page it was told to wait for.
			if err := waits(func() (any, error) { return rawJSON(anAnswer[do]), nil })(); err != nil {
				t.Errorf("an answer is told as %v", err)
			}

			b.program[string(do)] = func(context.Context, asktest.Question) (any, error) { return nil, errors.New("a bug") }
			if err := ask(t.Context(), b); errors.Is(err, codehost.ErrWait) || failed(t, err).Reason != host.Failed {
				t.Errorf("any other failure is %v", err)
			}
		})
	}
}

// TestAMergeGoesOutAsTheAgent holds that a merge is made with the agent's own account, and
// that nothing else about code changes anything.
func TestAMergeGoesOutAsTheAgent(t *testing.T) {
	for _, c := range []struct {
		do   Do
		as   string
		goes bool
	}{{DoCodeMerge, "agent", true}, {DoCodeMerge, "company", false}, {DoCodeChange, "agent", false}, {DoCodeChecks, "agent", false}} {
		b := coding(t)
		b.program[string(c.do)] = func(ctx context.Context, q asktest.Question) (any, error) {
			_, err := q.Post(ctx, api+"/v1/merge", c.as, map[string]any{}, nil)
			return rawJSON(`{"refused":{"said":"no"}}`), err
		}
		err := everyQuestion[c.do](t.Context(), b)
		if _, answered := errors.AsType[*Refused](err); answered != c.goes || (b.requests() != "") != c.goes {
			t.Errorf("%s as %s: the vendor got %q and it came to %v", c.do, c.as, b.requests(), err)
		}
	}
}

// TestAMergeNobodySawTheEndOfSaysSo holds a merge that was sent and has no answer to being
// one that may have been made.
func TestAMergeNobodySawTheEndOfSaysSo(t *testing.T) {
	b := coding(t)
	b.program[string(DoCodeMerge)] = func(ctx context.Context, q asktest.Question) (any, error) {
		_, _ = q.Post(ctx, api+"/v1/merge", "agent", map[string]any{}, nil)
		return nil, errors.New("it crashed")
	}
	_, err := b.CodeMerge(t.Context(), "ada", "acme/site", 42, head, codehost.MethodMerge)
	if _, unfinished := errors.AsType[*Unfinished](err); !unfinished {
		t.Errorf("it is %v", err)
	}
}
