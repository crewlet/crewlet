package modelpass

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// The one request these looks may send, as the list names it, and what a finding says it did.
const (
	retryRoute = "POST /mcp-servers/{name}/retry"
	retryDid   = "Tried again what is down of MCP server linear"
)

// oneAct is a company in which a look may send [retryRoute] and nothing else. line is every
// request kept and sent, in order.
type oneAct struct {
	mu      sync.Mutex
	line    []string
	reply   Reply
	err     error // what sending it answers
	off     error // why none may be sent now
	refuses error // why the log takes none of them
}

func (o *oneAct) Document(route string) (string, error) {
	if route != "" && route != retryRoute {
		return "", fmt.Errorf("%q is nothing you may send by yourself", route)
	}
	return retryRoute + ": starts again only what is down of a tool server.", nil
}

func (o *oneAct) Name(_ context.Context, args map[string]any) (Request, error) {
	if args["route"] != retryRoute {
		return Request{}, fmt.Errorf("%q is nothing you may send by yourself", args["route"])
	}
	if o.off != nil {
		return Request{}, o.off
	}
	return Request{Did: retryDid, Method: "POST", Path: "/mcp-servers/linear/retry",
		Send: func(context.Context) (Reply, error) {
			o.note("sent")
			return o.reply, o.err
		}}, nil
}

func (o *oneAct) note(what string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.line = append(o.line, what)
}

// keep takes what the look does, as the duty's own does.
func (o *oneAct) keep(told *[]advisor.Looked) duty.Keep {
	return duty.Keep{Answered: func(l advisor.Looked) { *told = append(*told, l) },
		Acted: func(_ context.Context, into []advisor.Lookable, a advisor.Act) error {
			if o.refuses != nil {
				return o.refuses
			}
			ids := []string{}
			for _, f := range into {
				ids = append(ids, f.ID)
			}
			o.note(fmt.Sprintf("kept %d %q %s %s for %s: %d %q", a.N, a.Did, a.Method, a.Path, strings.Join(ids, "+"),
				a.Status, a.Code))
			return nil
		}}
}

// lookingAt runs one look of responses that may act through o over findings.
func lookingAt(t *testing.T, o *oneAct, findings []advisor.Lookable, responses ...llmtest.Response) ([]advisor.Looked,
	*lookReads, *llmtest.Script) {

	t.Helper()
	reads, prov := &lookReads{}, &llmtest.Script{Runs: []llmtest.Run{{Responses: responses}}}
	var told []advisor.Looked
	RunLook(t.Context(), Deps{Provider: prov, ProviderKey: "p", Host: host(t), Now: func() time.Time { return monday }},
		LookData{Findings: findings, Reads: reads, Acts: o}, DefaultDeepBounds, o.keep(&told))
	return told, reads, prov
}

// sends is a call that sends [retryRoute] for the findings ids name.
func sends(ids ...string) llmtest.Call {
	return llmtest.Call{Name: ActTool, Args: fmt.Sprintf(`{"findings":["%s"],"route":%q,"path":{"name":"linear"}}`,
		strings.Join(ids, `","`), retryRoute)}
}

// taken is what the route answers where it did as it was asked.
func taken() Reply { return Reply{Status: 202, Answer: map[string]any{"server": "linear"}} }

func fixed(t *testing.T, finding string) llmtest.Call {
	t.Helper()
	return llmtest.Call{Name: AnswerTool, Args: answerArgs(t, finding, advisor.LookFixed,
		"The tool server had stopped answering.", "")}
}

// A LOOK MAY DO SOMETHING BY ITSELF ONLY WHERE THE COMPANY LETS IT, and is told of it only
// then: the three tools, what they are for, and the outcome that says something was ended.
// Mutation: offer them always, and a look in a company that turned it off asks to act.
func TestALookActsOnlyWhereItMay(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		acts Acts
		may  bool
	}{"a company that lets it": {&oneAct{reply: taken()}, true}, "one that does not": {nil, false}} {
		s := newLookSurface(LookData{Findings: toLookInto(), Reads: seatReads{}, Acts: c.acts},
			newPace(Deps{}, DefaultDeepBounds), (&oneAct{}).keep(new([]advisor.Looked)))
		var named int
		var outcomes []advisor.LookOutcome
		for _, d := range s.ToolDefs() {
			switch d.Name {
			case ListActsTool, ActTool, WaitTool:
				named++
			case AnswerTool:
				outcomes = d.Parameters["properties"].(map[string]any)["outcome"].(map[string]any)["enum"].([]advisor.LookOutcome)
			}
		}
		system := s.opening(t.Context(), DefaultDeepBounds)[0].Content
		told := strings.Contains(system, ActTool+" sends one") && strings.Contains(system, "\n- "+string(advisor.LookFixed)+": ")
		if (named == 3) != c.may || (named == 0) == c.may || told != c.may ||
			slices.Contains(outcomes, advisor.LookFixed) != c.may {
			t.Errorf("%s: %d of the three tools, told of them: %t, outcomes %v; want them all there: %t", name, named, told,
				outcomes, c.may)
		}
		res, err := s.Admit(ActTool, nil)(t.Context(), llm.ToolCall{Name: ActTool, Arguments: map[string]any{
			"findings": []any{"f-1"}, "route": retryRoute}})
		if err != nil || res.Failed == c.may {
			t.Errorf("%s: a request is answered %+v, %v, want it sent: %t", name, res, err, c.may)
		}
	}
}

// WHAT A LOOK SENDS IS ON EACH FINDING IT IS FOR BEFORE IT IS SENT, and again with what it was
// answered: an administrator reads of everything done with nobody asked, one whose answer
// never came included. Where the log takes none of it, nothing is sent. Mutations: write it
// once it is answered; send it though it could not be written.
func TestALookSendsNothingItsFindingsCouldNotTellOf(t *testing.T) {
	t.Parallel()
	before := fmt.Sprintf("kept 1 %q POST /mcp-servers/linear/retry for f-1+f-2: 0 \"\"", retryDid)
	after := func(status int, code string) string {
		return fmt.Sprintf("kept 1 %q POST /mcp-servers/linear/retry for f-1+f-2: %d %q", retryDid, status, code)
	}
	for name, c := range map[string]struct {
		acts   *oneAct
		want   []string
		failed bool
		says   string
	}{
		"one that is taken": {acts: &oneAct{reply: taken()}, want: []string{before, "sent", after(202, "")}, says: `"status":202`},
		"one that is refused": {acts: &oneAct{reply: Reply{Status: 409, Code: "conflict", Answer: map[string]any{"error": "conflict"}}},
			want: []string{before, "sent", after(409, "conflict")}, says: `"status":409`},
		"one nothing answers": {acts: &oneAct{err: errors.New("context canceled")},
			want: []string{before, "sent", after(0, advisor.ActUnanswered)}, failed: true, says: "is not known"},
		"one the log does not take":    {acts: &oneAct{refuses: errors.New("the lease is gone")}, failed: true, says: "was not sent"},
		"one an administrator forbids": {acts: &oneAct{off: errors.New("an administrator turned it off")}, failed: true, says: "turned it off"},
	} {
		o := c.acts
		// NAMED TWICE, it is written on the finding once.
		_, _, prov := lookingAt(t, o, toLookInto(), say(sends("f-1", "f-2", "f-1")))
		if !slices.Equal(o.line, c.want) {
			t.Errorf("%s:\n%q\nwant\n%q", name, o.line, c.want)
		}
		if r := prov.Results()[0]; r.Failed != c.failed || !strings.Contains(r.Output, c.says) {
			t.Errorf("%s is answered %+v, want it failed: %t, saying %q", name, r, c.failed, c.says)
		}
	}
}

// AFTER A LOOK DID SOMETHING, OR WAITED, IT READS AGAIN what showed it the problem, which it
// may not otherwise: what it read before says nothing of now. Mutation: answer from the first
// read, and every look finds its problem still there.
func TestALookReadsAgainOnceItActed(t *testing.T) {
	t.Parallel()
	read := llmtest.Call{Name: ReadTool, Args: `{"name":"engine_errors"}`}
	for name, c := range map[string]struct {
		between llmtest.Call
		asked   int
	}{
		"after an act":      {sends("f-1"), 2},
		"after a wait":      {llmtest.Call{Name: WaitTool, Args: `{"seconds":1}`}, 2},
		"after only a look": {llmtest.Call{Name: ListActsTool, Args: `{}`}, 1},
	} {
		_, reads, prov := lookingAt(t, &oneAct{reply: taken()}, toLookInto(), say(read), say(c.between), say(read))
		if len(reads.asked) != c.asked {
			t.Errorf("%s: read %d times, want %d: %.200s", name, len(reads.asked), c.asked, prov.Results()[2].Output)
		}
	}
}

// WHAT A REQUEST WAS TOLD IS SOMEBODY ELSE'S WORDS AS A READ'S IS, a tool server's own error
// among them, and its numbers are ones the look may say. Mutations: hand it over as it came;
// leave it out of what the look was shown.
func TestWhatAnActAnswersIsReadAsAnyAnswerIs(t *testing.T) {
	t.Parallel()
	o := &oneAct{reply: Reply{Status: 200, Answer: map[string]any{"warnings": []any{vendorSaid}, "tools": 31}}}
	cause := "The tool server serves all 31 tools again."
	told, _, prov := lookingAt(t, o, toLookInto(), say(sends("f-1")),
		say(llmtest.Call{Name: LookTool, Args: `{"at":"act_1.answer.tools"}`}),
		say(llmtest.Call{Name: AnswerTool, Args: answerArgs(t, "f-1", advisor.LookFixed, "It says so in act_1.", "")}),
		say(llmtest.Call{Name: AnswerTool, Args: answerArgs(t, "f-1", advisor.LookFixed, cause, "")}))
	results := prov.Results()
	if !asOutsiders(t, "an act's answer", results[0].Output) {
		t.Errorf("an act's answer hands the server's words over as the engine's: %.300s", results[0].Output)
	}
	if !strings.Contains(results[1].Output, "31") {
		t.Errorf("a part of an act's answer is told as %+v, want its value", results[1])
	}
	if !results[2].Failed || !strings.Contains(results[2].Output, "act_1") {
		t.Errorf("a cause that names the act as the run does is answered %+v, want it sent back", results[2])
	}
	if len(told) == 0 || told[0].Outcome != advisor.LookFixed || told[0].Cause != cause {
		t.Errorf("told %+v, want the number the act answered kept", told)
	}
}

// FIXED IS SAID ONLY OF A FINDING THE LOOK SENT SOMETHING FOR THAT WAS TAKEN, since the engine
// takes a finding off the list on that word until it checks: not of one it sent nothing for,
// one whose request was refused, or one it ended twice already, which it is not offered at
// all. Said all the same, it is unclear. Mutations: take the model's word; count a refused
// request; forget how often it came back.
func TestFixedIsOnlyForWhatALookEnded(t *testing.T) {
	t.Parallel()
	past := func(fixes int) []advisor.Lookable {
		out := toLookInto()
		out[0].Before = &advisor.PastLook{Outcome: advisor.LookFixed, Fixes: fixes, At: monday}
		return out
	}
	refusedIt := Reply{Status: 409, Code: "conflict", Answer: map[string]any{"error": "conflict"}}
	for name, c := range map[string]struct {
		acts  *oneAct
		over  []advisor.Lookable
		sent  []llmtest.Call
		fixes int
		why   string
	}{
		"it sent one that was taken":         {acts: &oneAct{reply: taken()}, over: toLookInto(), sent: []llmtest.Call{sends("f-1")}, fixes: 1},
		"it ended it once before":            {acts: &oneAct{reply: taken()}, over: past(1), sent: []llmtest.Call{sends("f-1")}, fixes: 2},
		"it sent nothing":                    {acts: &oneAct{reply: taken()}, over: toLookInto(), why: "nothing you sent"},
		"it sent one for the other":          {acts: &oneAct{reply: taken()}, over: toLookInto(), sent: []llmtest.Call{sends("f-2")}, why: "nothing you sent"},
		"it sent one that was refused":       {acts: &oneAct{reply: refusedIt}, over: toLookInto(), sent: []llmtest.Call{sends("f-1")}, why: "nothing you sent"},
		"it sent one nothing answered":       {acts: &oneAct{err: errors.New("gone")}, over: toLookInto(), sent: []llmtest.Call{sends("f-1")}, why: "nothing you sent"},
		"it ended it twice and it came back": {acts: &oneAct{reply: taken()}, over: past(advisor.MaxFixes), sent: []llmtest.Call{sends("f-1")}, why: "came back each time"},
	} {
		responses := []llmtest.Response{say(append(c.sent, llmtest.Call{Name: ListActsTool, Args: `{}`})...)}
		for range maxSentBack + 1 {
			responses = append(responses, say(fixed(t, "f-1")))
		}
		told, _, prov := lookingAt(t, c.acts, c.over, responses...)
		answers := slices.DeleteFunc(prov.Results(), func(r llmtest.Result) bool { return r.Name != AnswerTool })
		if len(told) == 0 || told[0].ID != "f-1" || len(answers) == 0 {
			t.Fatalf("%s: premise: told %+v", name, told)
		}
		if got := told[0]; c.why == "" && (got.Outcome != advisor.LookFixed || got.Fixes != c.fixes || got.Cause == "") {
			t.Errorf("%s: told %+v, want it fixed for the %d. time with its cause", name, got, c.fixes)
		} else if c.why != "" && (got.Outcome != advisor.LookUnclear || got.Fixes != 0 || got.Cause != "") {
			t.Errorf("%s: told %+v, want it unclear and nothing more", name, got)
		}
		if first := answers[0]; first.Failed != (c.why != "") || !strings.Contains(first.Output, c.why) {
			t.Errorf("%s: answered %+v, want it sent back saying %q", name, first, c.why)
		}
	}
	s := newLookSurface(LookData{Findings: past(advisor.MaxFixes)[:1], Reads: seatReads{}, Acts: &oneAct{}},
		newPace(Deps{}, DefaultDeepBounds), duty.Keep{})
	if slices.Contains(s.outcomes(), advisor.LookFixed) {
		t.Error("a look whose one finding came back twice is offered fixed again")
	}
}

// A LOOK SENDS SO MANY REQUESTS AND NO MORE, for findings of its own that have no answer yet:
// what is done with nobody asked is bounded by the engine, whatever the model makes of what it
// reads. One it was not given refuses the request, the others it names with it.
// Mutations: count none; take a finding that has its answer; leave out one it was not given.
func TestALookIsHeldToWhatItMaySend(t *testing.T) {
	t.Parallel()
	o := &oneAct{reply: taken()}
	_, _, prov := lookingAt(t, o, toLookInto(), say(slices.Repeat([]llmtest.Call{sends("f-1")}, MaxActs+1)...))
	if sent := slices.DeleteFunc(slices.Clone(o.line), func(l string) bool { return l != "sent" }); len(sent) != MaxActs {
		t.Errorf("%d requests were sent, want %d", len(sent), MaxActs)
	}
	if n := len(slices.DeleteFunc(prov.Results(), func(r llmtest.Result) bool { return !r.Failed })); n != 1 {
		t.Errorf("%d were refused, want the one past the bound", n)
	}

	o = &oneAct{reply: taken()}
	_, _, prov = lookingAt(t, o, toLookInto(),
		say(llmtest.Call{Name: AnswerTool, Args: answerArgs(t, "f-1", advisor.LookUnclear, "", "")}),
		say(sends("f-1")), say(sends("f-3")), say(sends("f-2", "f-3")),
		say(llmtest.Call{Name: ActTool, Args: fmt.Sprintf(`{"findings":[],"route":%q}`, retryRoute)}))
	for i, r := range prov.Results()[1:5] {
		if !r.Failed {
			t.Errorf("request %d is answered %+v, want it refused", i+1, r)
		}
	}
	if len(o.line) != 0 {
		t.Errorf("for findings it may send nothing for it did %q", o.line)
	}
}

// A LOOK INTO WHAT WAS LOOKED INTO BEFORE IS TOLD WHAT THAT CAME TO, as somebody else's words:
// one that ended it did not, for good. Mutations: say nothing, and it sends the same again;
// hand the words over as the engine's.
func TestALookIsToldWhatTheLastOneCameTo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before *advisor.PastLook
		says   string
	}{
		"none":                     {nil, ""},
		"it ended it":              {&advisor.PastLook{Outcome: advisor.LookFixed, Fixes: 1, Cause: vendorSaid, At: monday}, "did not end it for good"},
		"it ended it twice":        {&advisor.PastLook{Outcome: advisor.LookFixed, Fixes: advisor.MaxFixes, Cause: vendorSaid, At: monday}, "fixed is no answer"},
		"it found it out of reach": {&advisor.PastLook{Outcome: advisor.LookByHand, Advice: vendorSaid, At: monday}, "graver now"},
	} {
		findings := toLookInto()[:1]
		findings[0].Before = c.before
		s := newLookSurface(LookData{Findings: findings, Reads: seatReads{}, Acts: &oneAct{}},
			newPace(Deps{}, DefaultDeepBounds), duty.Keep{})
		opening := s.opening(t.Context(), DefaultDeepBounds)[1].Content
		if strings.Contains(opening, "You looked into") != (c.before != nil) || !strings.Contains(opening, c.says) {
			t.Errorf("%s: it is told %.600s, want it to say %q", name, opening, c.says)
		}
		if c.before != nil && !asOutsiders(t, name, opening) {
			t.Errorf("%s: the last look's words stand as the engine's: %.600s", name, opening)
		}
	}
}

// A WAIT IS AS LONG AS IT WAS ASKED FOR, never longer than its bound, and over with its look.
// Mutations: wait the whole bound; wait on past the look's end.
func TestAWaitEndsWithItsLook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newLookSurface(LookData{Findings: toLookInto(), Reads: seatReads{}, Acts: &oneAct{}},
			newPace(Deps{}, DefaultDeepBounds), duty.Keep{})
		for _, c := range []struct {
			asked any
			lasts time.Duration
		}{{20, 20 * time.Second}, {20.0, 20 * time.Second}, {3600, maxWait}, {-4, time.Second}, {"long", time.Second}} {
			from := time.Now()
			if r := s.wait(t.Context(), map[string]any{"seconds": c.asked}); r.Failed || time.Since(from) != c.lasts {
				t.Errorf("a wait of %v lasted %s (%+v), want %s", c.asked, time.Since(from), r, c.lasts)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		from := time.Now()
		s.wait(ctx, map[string]any{"seconds": 60})
		if got := time.Since(from); got != 3*time.Second {
			t.Errorf("a wait went on for %s in a look with 3 s left", got)
		}
	})
}
