package try_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/module/try"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// deskProgram is the desk whose program lists and closes tickets, plans how one moves, and
// looks up what an event leaves out.
func deskProgram() string {
	return strings.NewReplacer("auth:\n", "program: {protocol: 1}\nauth:\n",
		"      about: ticket.id\n", "      about: ticket.id\n      fetch: {by: program}\n      facts: {Plan: fetched.plan}\n",
		"{account: ticket.assignee.id, ", "{account: fetched.assignee, ").Replace(desk) + `  list:
    about: List the tickets.
    by: program
    writes: false
  close:
    about: Close a ticket.
    args: {id: {about: Which}}
    from: answer
    by: program
    writes: true
  move:
    about: Move a ticket.
    args: {id: {about: Which}}
    from: answer
    by: program
    asks: {for: public}
`
}

// asked is the question as a test's program reads it.
type asked struct {
	Do      string
	Company map[string]any
	Agent   struct {
		Handle   string
		Settings map[string]any
		Level    string
	}
	Args map[string]any
}

// plays is a program: it answers a question, and sends by send, which gives what came back.
type plays func(q asked, send func(r protocol.Request) (int, string, error)) (string, error)

func (p plays) Run(ctx context.Context, _ host.Program, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	var q asked
	if err := json.Unmarshal(question, &q); err != nil {
		return nil, err
	}
	said, err := p(q, func(r protocol.Request) (int, string, error) {
		answer, err := calls.Send(ctx, r)
		if err != nil {
			return 0, "", err
		}
		body, err := io.ReadAll(answer.Body)
		return answer.Status, string(body), err
	})
	return json.RawMessage(said), err
}

func (plays) Prepare(context.Context, host.Program) error { return nil }

// afterwards looks at a run's context once the program said all it had to.
type afterwards struct {
	ask.Runner
	look func(ctx context.Context)
}

func (a afterwards) Run(ctx context.Context, p host.Program, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	defer func() { a.look(ctx) }()
	return a.Runner.Run(ctx, p, question, calls)
}

const v1 = "https://eu.desk.example.com/v1"

func get(address string) protocol.Request {
	return protocol.Request{Method: "GET", URL: v1 + address, As: "agent"}
}

func post(address, body string) protocol.Request {
	return protocol.Request{Method: "POST", URL: v1 + address, As: "agent", Body: []protocol.Piece{{Text: body}}}
}

// with is a program and what was recorded for it, as NAME, first line, answer.
func with(p plays, answers ...[3]string) *try.Program {
	out := &try.Program{Program: host.Program{Module: "acme_desk", Protocol: protocol.Version}, Runner: p}
	for _, a := range answers {
		out.Answers = append(out.Answers, try.Answer{Name: a[0], Raw: []byte(strings.Replace(a[1], "/v1", v1, 1) + "\n" + a[2])})
	}
	return out
}

func ran(t *testing.T, c try.Call) (string, error) {
	t.Helper()
	c.Set = append(c.Set, "company.region=eu", "company.team=billing")
	var out strings.Builder
	err := c.Show(t.Context(), &out, read(t, deskProgram()))
	return out.String(), err
}

func runs(t *testing.T, c try.Call) string {
	t.Helper()
	shown, err := ran(t, c)
	if err != nil {
		t.Fatalf("%v\n%s", err, shown)
	}
	return shown
}

// A PROGRAM IS TOLD WHAT A NODE TELLS IT, that a secret is there and never a text for one,
// and what it asks the app is shown beside the file that answered.
func TestAProgramsCallIsAnsweredFromTheRecording(t *testing.T) {
	t.Parallel()
	shown := runs(t, try.Call{Tool: "list", Program: with(func(q asked, send func(protocol.Request) (int, string, error)) (string, error) {
		_, first, err := send(get("/tickets?team=billing&since=2026-12-29"))
		_, second, err2 := send(get("/tickets?since=2026-12-29&team=billing"))
		_, third, err3 := send(get("/tickets?since=2026-12-30&team=billing"))
		said, _ := json.Marshal(map[string]any{"output": fmt.Sprint(q.Do, " ", q.Agent.Level, " ", q.Agent.Settings["token"], " ",
			q.Company["signing_secret"], " ", q.Company["team"], " ", first, second, third)})
		return string(said), errors.Join(err, err2, err3)
	},
		[3]string{"2.txt", "GET /v1/tickets?since=*&team=billing", "HTTP/2 200\n\n[2]"},
		[3]string{"1.txt", "GET /v1/tickets?since=2026-*-29&team=billing", "[1]"},
		[3]string{"other.txt", "GET /v1/tickets?since=*", "[3]"},
		[3]string{"0.txt", "GET /v1/tickets?since=2026-*-31&team=billing", "[0]"},
	)})
	has(t, shown, "acme_desk_list\n", "Asks first: nobody", "The program asks the app:\n  GET "+v1+"/tickets?team=billing&since=2026-12-29\n"+
		"    as agent, answered with 200 by 1.txt\n", "by 2.txt", "tool read true true billing [1][2][2]", "The agent reads:\n",
		"Not shown: whether Acme Desk answers like this today",
		"2.txt answered several requests, by its first line, GET "+v1+"/tickets?since=*&team=billing:\n"+
			"  GET "+v1+"/tickets?since=2026-12-29&team=billing\n  GET "+v1+"/tickets?since=2026-12-30&team=billing\n",
		"No request asked for 0.txt and other.txt\n")
	if strings.Contains(shown, "1.txt answered several") {
		t.Errorf("a file that answered one request twice is named:\n%s", shown)
	}
}

// A REQUEST NOBODY RECORDED ENDS THE RUN AND IS NAMED, whatever the program makes of it.
func TestARequestWithoutARecordedAnswerIsNamed(t *testing.T) {
	t.Parallel()
	program, ended := with(func(_ asked, send func(protocol.Request) (int, string, error)) (string, error) {
		if _, _, err := send(get("/me?x=1")); err == nil {
			t.Error("the program was told an answer that nobody recorded")
		}
		return `{"output": "all is well"}`, nil
	}, [3]string{"me.txt", "GET /v1/me", "{}"}), false
	program.Runner = afterwards{program.Runner, func(ctx context.Context) { ended = ctx.Err() != nil }}
	shown, err := ran(t, try.Call{Tool: "list", Program: program})
	if err == nil || shown != "" {
		t.Fatalf("it came to %v and shows:\n%s", err, shown)
	}
	if !ended {
		t.Error("the program runs on after it")
	}
	has(t, err.Error(), "no recorded answer", "\n  GET "+v1+"/me?x=1\n", "The files there are for:\n  GET "+v1+"/me")
}

// THE ENGINE'S OWN JUDGEMENT STANDS over a recorded answer as over the app's: a tool that
// only looks changes nothing, and a host that the file doesn't list is asked nothing.
func TestARecordingLetsAProgramDoNoMore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		r    protocol.Request
		says string
	}{
		"a write of a tool that only looks": {post("/tickets", "{}"), "only looks"},
		"a host of nobody's":                {protocol.Request{Method: "GET", URL: "https://example.org/v1/me", As: "agent"}, "hosts don't list it"},
		"an auth of nobody's":               {protocol.Request{Method: "GET", URL: v1 + "/me", As: "root"}, "may go out as"},
	} {
		var no error
		shown := runs(t, try.Call{Tool: "list", Program: with(func(_ asked, send func(protocol.Request) (int, string, error)) (string, error) {
			_, _, no = send(tc.r)
			return `{"refused": {"said": "It can't be done."}}`, nil
		}, [3]string{"a.txt", tc.r.Method + " " + tc.r.URL, "{}"})})
		if refusal, ok := errors.AsType[protocol.Refusal](no); !ok || !strings.Contains(string(refusal), tc.says) {
			t.Errorf("%s: the program is told %v, want %q", name, no, tc.says)
		}
		has(t, shown, "The program asks the app nothing", "The agent reads, as a call that wasn't done:", "It can't be done.")
	}
	runs(t, try.Call{Tool: "close", Args: map[string]any{"id": "t-81"}, Program: with(func(q asked, send func(protocol.Request) (int, string, error)) (string, error) {
		status, _, err := send(post("/tickets/"+q.Args["id"].(string), "{}"))
		if status != 409 || err != nil {
			t.Errorf("a tool that writes: %d, %v, want the recorded no", status, err)
		}
		return `{"output": "it was closed already"}`, nil
	}, [3]string{"a.txt", "POST /v1/tickets/t-81", "HTTP/2 409\n\n{}"})})
}

// A PROGRAM THAT FAILS IS AN AUTHOR'S TO MEND, so it is no answer that an agent reads, and
// what it wrote is shown.
func TestAFailedProgramIsAnErrorWithItsOwnWords(t *testing.T) {
	t.Parallel()
	for want, p := range map[string]plays{
		"goroutine 1": func(asked, func(protocol.Request) (int, string, error)) (string, error) {
			return "", &host.RunError{Module: "acme_desk", Reason: host.Broke, Why: "it ended with 2", Said: "panic: no team\ngoroutine 1"}
		},
		"not in the shape": func(asked, func(protocol.Request) (int, string, error)) (string, error) { return `{"outptu": 1}`, nil },
	} {
		if shown, err := ran(t, try.Call{Tool: "list", Program: with(p)}); err == nil || !strings.Contains(err.Error(), want) || shown != "" {
			t.Errorf("it came to %v, want %q, and shows %q", err, want, shown)
		}
	}
}

// WHAT A PROGRAM PLANS IS SHOWN AS AN ADMINISTRATOR READS IT, and what comes of it once each
// of its requests has a recorded answer.
func TestAPlanIsShownAndThenMade(t *testing.T) {
	t.Parallel()
	of := plays(func(_ asked, send func(protocol.Request) (int, string, error)) (string, error) {
		_, was, err := send(get("/tickets/t-81"))
		if strings.Contains(was, "closed") {
			return `{"refused": {"said": "It is closed."}}`, err
		}
		return `{"class": "public", "to": "move ticket t-81", "changes": [{"fields": [{"name": "desk", "before": "a", "after": "b"}]}],
			"writes": [{"method": "POST", "url": "` + v1 + `/tickets/t-81/move", "as": "agent", "body": ["{\"desk\":\"b\"}"],
				"answer": {"desk": "desk"}}]}`, err
	})
	look, move := [3]string{"look.txt", "GET /v1/tickets/t-81", "{}"}, [3]string{"move.txt", "POST /v1/tickets/t-81/move", `{"desk": "b-9", "note": "for us"}`}
	c := try.Call{Tool: "move", Args: map[string]any{"id": "t-81"}, Program: with(of, look)}
	shown := runs(t, c)
	has(t, shown, `Asks first: an administrator, each time: "May agent move ticket t-81`, "GET "+v1+"/tickets/t-81\n",
		"Then it sends:\n  POST "+v1+"/tickets/t-81/move\n    as agent\n", `{"desk":"b"}`,
		"Not shown: what the agent reads, since no recorded answer", "\n  POST "+v1+"/tickets/t-81/move\n")

	c.Program = with(of, look, move)
	shown = runs(t, c)
	if has(t, shown, "The agent reads:\n", "b-9"); strings.Contains(shown, "for us") || strings.Contains(shown, "no recorded answer") {
		t.Errorf("it shows more than the plan names, or misses an answer:\n%s", shown)
	}

	// A call that somebody allowed is planned again, against the whole recording from its start.
	then := [3]string{"look2.txt", look[1], `{"state": "closed"}`}
	c.Program = with(of, look, then, move)
	has(t, runs(t, c), "The agent reads:\n", "b-9")

	look[2] = `{"state": "closed"}`
	c.Program = with(of, look, move)
	has(t, runs(t, c), "nobody, since the program refuses this call", "The agent reads, as a call that wasn't done:", "It is closed.")
}

// WHAT AN EVENT LEAVES OUT IS LOOKED UP before anybody is woken, and one that the app won't
// tell goes by what the delivery says.
func TestAnEventsRestIsLookedUp(t *testing.T) {
	t.Parallel()
	r := try.Delivery{Raw: []byte(given), Accounts: []string{"ada=u-81"}, Set: []string{"company.region=eu"},
		Program: with(func(q asked, send func(protocol.Request) (int, string, error)) (string, error) {
			if status, _, err := send(protocol.Request{Method: "GET", URL: v1 + "/plan", As: "nobody"}); err != nil || status != 200 {
				return `{"refused": {"said": "Nobody may know."}}`, err
			}
			return `{"fetched": {"plan": "gold", "assignee": "u-81"}}`, nil
		}, [3]string{"plan.txt", "GET /v1/plan", "{}"})}
	has(t, delivered(t, deskProgram(), r), "answered with 200 by plan.txt", "since account u-81 is at fetched.assignee\n", "gold", "The program isn't told company.team, ")

	r.Program.Answers[0].Raw = []byte("GET " + v1 + "/plan\nHTTP/2 403\n\n")
	shown := delivered(t, deskProgram(), r)
	if has(t, shown, "It refuses, so the event goes by what the delivery says: Nobody may know.", "Doesn't wake ada"); strings.Contains(shown, "gold") {
		t.Errorf("it shows what nobody told:\n%s", shown)
	}
	if err := (try.Delivery{Raw: []byte(given), Program: r.Program}).Show(t.Context(), io.Discard, read(t, desk)); err == nil {
		t.Error("answers for an event that looks nothing up are taken")
	}
}

// A FILE THAT IS NO ANSWER IS NAMED, and so is a call that takes none.
func TestAWrongAnswersFolderSaysWhatToWrite(t *testing.T) {
	t.Parallel()
	never := plays(func(asked, func(protocol.Request) (int, string, error)) (string, error) {
		return "", errors.New("it ran")
	})
	for want, c := range map[string]try.Call{
		"a.txt: its first line is no request":       {Tool: "list", Program: with(never, [3]string{"a.txt", "HTTP/2 200", "{}"})},
		"a.txt: its first line has no whole":        {Tool: "list", Program: with(never, [3]string{"a.txt", "GET /me", "{}"})},
		"a.txt: under its first line: its line 2":   {Tool: "list", Program: with(never, [3]string{"a.txt", "GET /v1/me", "HTTP/2 200\n{}"})},
		"give the app's answer with -answer FILE":   {Tool: "find_ticket", Program: with(never)},
		"give their answers with -answers DIR, not": {Tool: "list", Program: with(never), Answer: []byte("{}")},
		"build the program":                         {Tool: "list"},
	} {
		if _, err := ran(t, c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("it came to %v, want %q", err, want)
		}
	}
}

// NO NODE ANSWERS FROM A RECORDING: only the command reaches this package, and only this package
// what judges a request without signing or sending it.
func TestOnlyTheCommandAnswersFromARecording(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	of := map[*regexp.Regexp]string{
		regexp.MustCompile(`"github\.com/crewlet/crewlet/internal/module/try"`): "cmd/crewlet/",
		regexp.MustCompile(`\.(Send|Pass|Make)Recorded\b`):                      "internal/module/try/",
	}
	seen := map[string]bool{}
	err := sourcetree.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		at, err := filepath.Rel(root, path)
		for uses, by := range of {
			if !uses.Match(body) {
				continue
			}
			if seen[by] = true; !strings.HasPrefix(filepath.ToSlash(at), by) {
				t.Errorf("%s has %s, which is for %s alone", at, uses, by)
			}
		}
		return err
	})
	if err != nil || len(seen) != len(of) {
		t.Errorf("it looked for %d uses and found %v: %v", len(of), seen, err)
	}
}
