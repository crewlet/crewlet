package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// questionCompany is a company whose Ask Crewlet answers on main, from a box, with an entry
// beside it that runs on the engine's own machine.
const questionCompany = `name: Acme
assistant: {model: main}
providers:
  sandbox:
    local: {image: img}
    default_run_in: container
  llm:
    main: {harness: claude-code, model: sonnet}
    aside: {harness: claude-code, model: sonnet, run_in: direct}
`

// standInRun is an entry's runs, which keep what each was told and answer with by, or err.
type standInRun struct {
	by   string
	err  error
	told []string
}

func (s *standInRun) Model() string { return "sonnet" }

func (s *standInRun) Complete(_ context.Context, req llm.Request) (*llm.Completion, error) {
	s.told = append(s.told, req.Messages[0].Content)
	if s.err != nil {
		return nil, s.err
	}
	return &llm.Completion{Content: s.by}, nil
}

// tellingBox is a turn's box that says of each run whether it has one, or why not.
func tellingBox() *assistant.Box {
	telling := func(req llm.Request, words string) llm.Request {
		req.Messages = []llm.Message{{Role: llm.RoleSystem, Content: words}}
		return req
	}
	return &assistant.Box{Within: func(req llm.Request) llm.Request { return telling(req, "in its box") },
		Without: func(req llm.Request, why string) llm.Request { return telling(req, "without one: "+why) }}
}

// unusedTools are the tools of a run that calls none.
type unusedTools struct{}

func (unusedTools) Serve(context.Context, llm.ServeOptions) (llm.Served, error) {
	return llm.Served{Command: "crewlet", Release: func() bool { return false }}, nil
}
func (unusedTools) Observe(llm.Turn)       {}
func (unusedTools) Spent(llm.Usage) string { return "" }
func (unusedTools) Done() <-chan struct{}  { return nil }
func (unusedTools) Halted() bool           { return false }
func (unusedTools) Pending() []llm.Message { return nil }

// questionRig is a node that is asked a question on the entry main: here is that entry's run
// on this machine, and there the one in a box.
type questionRig struct {
	*questionRun
	cell        *sandbox.Local
	here, there *standInRun
}

func newQuestionRig(t *testing.T, cell *sandbox.Local) *questionRig {
	t.Helper()
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{DefaultPlacement: sandbox.Container,
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Container: cell},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")}})
	if err != nil {
		t.Fatal(err)
	}
	boot := &config.Bootstrap{}
	r := &questionRig{cell: cell, here: &standInRun{by: "here"}, there: &standInRun{by: "there"}}
	r.questionRun = &questionRun{e: &Engine{boot: boot, profile: boot.Profile("")}, key: "main", plain: r.here, box: tellingBox(),
		c:     &Company{Config: parseCompany(t, questionCompany), catalogue: manager, questionBoxes: &questionBoxes{}},
		boxed: func(llm.Provider, harness.Box) (llm.Provider, error) { return r.there, nil }}
	return r
}

// asked is who answered a question, and what its model was told of a box.
func (r *questionRig) asked(t *testing.T) (by, told string) {
	t.Helper()
	comp, err := r.Complete(t.Context(), llm.Request{Tools: unusedTools{}})
	if err != nil {
		t.Fatal(err)
	}
	of := map[string]*standInRun{"here": r.here, "there": r.there}[comp.Content]
	return comp.Content, of.told[len(of.told)-1]
}

// A QUESTION IS ANSWERED FROM A BOX WHERE THERE IS ONE FOR IT, and else as it always was, its
// model told why it has no shell. Nothing about boxes ever refuses a question.
//
// Mutation: answer in a box whatever the entry's own cell, and a question runs a shell where
// the operator put an agent's on the engine's machine; hand on what refuses a box, and the
// question fails.
func TestAQuestionIsAnsweredWithABoxOrWithout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		with   func(r *questionRig)
		by, to string
	}{
		"in its box": {func(*questionRig) {}, "there", "in its box"},
		"its entry runs on the engine's machine": {func(r *questionRig) { r.key = "aside" }, "here",
			"without one: its box is a container or a pod, and providers.llm.aside runs on the engine's own machine"},
		"this node makes no agent's box": {func(r *questionRig) {
			boot := &config.Bootstrap{}
			boot.Node.Roles = []string{"data", "ingress"}
			r.e.profile = boot.Profile("")
		}, "here", "without one: this server makes no boxes: its agents' run on others"},
		"the company's boxes are stand-ins": {func(r *questionRig) { r.c = &Company{Config: r.c.Config} }, "here",
			"without one: this server makes no boxes"},
		"its harness has none": {func(r *questionRig) {
			r.boxed = func(llm.Provider, harness.Box) (llm.Provider, error) { return nil, errors.New("its harness has none") }
		}, "here", "without one: its harness has none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newQuestionRig(t, &sandbox.Local{})
			tc.with(r)
			if by, told := r.asked(t); by != tc.by || !strings.HasPrefix(told, tc.to) {
				t.Errorf("it was answered %s, told %q, want %s, told %q", by, told, tc.by, tc.to)
			}
			if len(r.here.told)+len(r.there.told) != 1 {
				t.Errorf("one question took %d runs here and %d in a box", len(r.here.told), len(r.there.told))
			}
		})
	}
	if _, err := entryInBox(&standInRun{}, harness.Box{}); err == nil {
		t.Error("an entry that no harness runs has a box")
	}
}

// A BOX THAT COULD NOT BE MADE COSTS ONE QUESTION A LITTLE TIME AND THE NEXT ONES NONE: the
// question is answered without it, and for a minute no other tries. One for which there was
// only no memory says nothing of the next.
//
// Mutation: try with every question, and a runtime that hangs holds each of them up; rest for
// want of memory too, and a question goes without a box that there is room for.
func TestABoxThatCouldNotBeMadeIsNotTriedByEveryQuestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newQuestionRig(t, &sandbox.Local{})
		for range 3 {
			r.there.err = &harness.NoBoxError{Cause: errNoQuestionRoom}
			if by, told := r.asked(t); by != "here" || told != "without one: this server has no memory free for one right now" {
				t.Errorf("with no memory for a box it was answered %s, told %q", by, told)
			}
			r.there.err = nil
			if by, _ := r.asked(t); by != "there" {
				t.Errorf("with memory again it was answered %s", by)
			}
		}
		tried := len(r.there.told)
		r.there.err = &harness.NoBoxError{Cause: errors.New("the runtime said sk-ant-api03-" + strings.Repeat("x", 40))}
		for range 3 {
			by, told := r.asked(t)
			if why := "without one: the last one could not be made: the runtime said "; by != "here" || !strings.HasPrefix(told, why) ||
				strings.Contains(told, "xxxx") {
				t.Errorf("without a box it was answered %s, told %q", by, told)
			}
		}
		if n := len(r.there.told) - tried; n != 1 {
			t.Errorf("three questions tried %d boxes, want 1", n)
		}
		if why := r.c.questionBoxes.resting("another"); why != "" {
			t.Errorf("another entry goes without for it: %s", why)
		}
		time.Sleep(questionBoxRest + time.Second)
		r.there.err = nil
		if by, _ := r.asked(t); by != "there" {
			t.Errorf("a minute later it was answered %s", by)
		}

	})
}

// A RUN THAT BEGAN IN ITS BOX IS THE ANSWER, whatever became of it: a second one would do
// again what the first may have done, and for a question that was stopped nobody waits.
//
// Mutation: make up for any failure with a run on this machine.
func TestARunThatBeganInItsBoxIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		stop bool
	}{
		"it failed":             {err: &llm.Error{Kind: llm.KindRateLimit, Err: errors.New("too many requests")}},
		"the question ended":    {err: &harness.NoBoxError{Cause: context.Canceled}, stop: true},
		"its box was then lost": {err: errors.New("its box was lost")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newQuestionRig(t, &sandbox.Local{})
			r.there.err = tc.err
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if tc.stop {
				stop()
			}
			if _, err := r.Complete(ctx, llm.Request{}); !errors.Is(err, tc.err) || len(r.here.told) != 0 {
				t.Errorf("it ended with %v, and %d runs were made here", err, len(r.here.told))
			}
			if why := r.c.questionBoxes.resting("main"); why != "" {
				t.Errorf("the next question goes without a box: %s", why)
			}
		})
	}
}

// scriptedRuntime is a container cell whose runtime does what each script says for its verb.
// In a script, $NOTES is a directory of its own, which notes is.
func scriptedRuntime(t *testing.T, scripts map[string]string) (cell *sandbox.Local, notes string) {
	t.Helper()
	notes = t.TempDir()
	var cases strings.Builder
	for verb, script := range scripts {
		cases.WriteString(verb + ")\n" + script + "\n;;\n")
	}
	bin := t.TempDir()
	if err := programtest.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nNOTES='"+notes+"'\n"+
		`echo "$@" >> "$NOTES/calls"`+"\ncase $1 in\n"+cases.String()+"esac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cell, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Container, Image: "img", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return cell, notes
}

// callsOf are the calls of a runtime's verb so far.
func callsOf(t *testing.T, notes, verb string) (calls []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(notes, "calls"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		if strings.HasPrefix(line, verb+" ") {
			calls = append(calls, strings.TrimSpace(line))
		}
	}
	return calls
}

// holdsOncePulled is a runtime that holds its image once it has pulled it.
var holdsOncePulled = map[string]string{
	"image": `if [ -e "$NOTES/held" ]; then echo '"sha256:1"'; else echo 'Error: No such image: img' >&2; exit 1; fi`,
	"pull":  `touch "$NOTES/held"`,
}

// A BOX'S IMAGE IS FETCHED AHEAD OF ITS QUESTIONS, by a node that answers them from one and
// by no other, and a question never waits for it: it is answered without a box until the
// image is there, and from then on with one.
//
// Mutation: leave the fetch to the first question, and there is none ahead; rest until a
// minute is over though the image has come, and a question goes without a box for nothing.
func TestABoxsImageIsFetchedAheadOfItsQuestions(t *testing.T) {
	cell, notes := scriptedRuntime(t, holdsOncePulled)
	r := newQuestionRig(t, cell)
	r.e.prepareQuestionBoxes(&Company{Config: parseCompany(t, boxCompanyDoc("container", "")), catalogue: r.c.catalogue, questionBoxes: &questionBoxes{}})
	apart := &Engine{boot: r.e.boot}
	apart.boot.Node.Roles = []string{"data", "seats"}
	apart.profile = apart.boot.Profile("")
	apart.prepareQuestionBoxes(r.c)
	r.e.preparing.Wait()
	apart.preparing.Wait()
	if calls := callsOf(t, notes, "image"); len(calls) != 0 {
		t.Fatalf("a company without Ask Crewlet, or a node that takes no questions, asked its runtime for %q", calls)
	}
	r.e.prepareQuestionBoxes(r.c)
	r.e.prepareQuestionBoxes(r.c)
	r.e.preparing.Wait()
	if pulls := callsOf(t, notes, "pull"); !slices.Equal(pulls, []string{"pull img"}) {
		t.Errorf("the image was fetched by %q, want one pull", pulls)
	}

	// The image is gone again, as a question finds.
	if err := os.Remove(filepath.Join(notes, "held")); err != nil {
		t.Fatal(err)
	}
	const coming = "the image that it is made from is being fetched to this server"
	if why := r.e.noQuestionBox(t.Context(), r.c.questionBoxes, cell, "main", sandbox.Because(sandbox.WhyProviderUnavailable, sandbox.ErrImageAbsent)); why != coming {
		t.Errorf("a question is answered without a box for: %s", why)
	}
	r.e.preparing.Wait()
	if pulls := callsOf(t, notes, "pull"); len(pulls) != 2 {
		t.Errorf("the image was fetched by %q, want a second pull", pulls)
	}
	if why := r.c.questionBoxes.resting("main"); why != "" {
		t.Errorf("with the image there again, a question goes without a box: %s", why)
	}
}

// AN IMAGE THAT CANNOT BE FETCHED IS ASKED FOR AGAIN, a minute later and not by each
// question, whichever entry answers it; and a node that is going down fetches nothing.
//
// Mutation: forget the fetch as it fails, and the reason with it.
func TestAnImageThatCannotBeFetchedIsAskedForAgain(t *testing.T) {
	cell, notes := scriptedRuntime(t, map[string]string{"image": holdsOncePulled["image"],
		"pull": "echo 'manifest unknown' >&2; exit 1"})
	r := newQuestionRig(t, cell)
	r.e.prepareQuestionBoxes(r.c)
	r.e.preparing.Wait()
	const missing = "the image that it is made from could not be fetched to this server"
	for _, key := range []string{"main", "another"} {
		if why := r.c.questionBoxes.resting(key); why != missing {
			t.Errorf("entry %s goes without a box for: %q", key, why)
		}
	}
	if by, told := r.asked(t); by != "here" || told != "without one: "+missing {
		t.Errorf("a question is answered %s, told %q", by, told)
	}
	if !r.c.questionBoxes.fetch() {
		t.Error("the image is not asked for again")
	}
	r.c.questionBoxes.fetched(nil)
	r.e.teardownSignal()
	r.e.beginTeardown(errors.New("it is going down"))
	r.e.prepareQuestionBoxes(r.c)
	r.e.preparing.Wait()
	if pulls := callsOf(t, notes, "pull"); len(pulls) != 1 {
		t.Errorf("the image was asked for %d times, want 1", len(pulls))
	}
}

// THE FIRST QUESTION'S BOX HAS THE MEMORY THAT THE NODE KEEPS FOR ONE, whatever its agents
// take, and a second at once what the agents leave. Where there is none it is told so at
// once: a question waits for no agent's run.
//
// Mutation: ask the agents' budget first, and a full node has no box for anybody; hold the
// kept memory past the run, and the next question has none.
func TestAQuestionsBoxHasTheMemoryKeptForOne(t *testing.T) {
	t.Parallel()
	if _, ok := (&Engine{}).roomForQuestion(); !ok {
		t.Error("a node that cannot read its memory makes no box")
	}
	budget := sandbox.NewBoxBudget(sandbox.BoxRoom{Memory: nodebudget.AssistantBox, CPU: 8000}, nil)
	rig, _ := besideRigCapped(t, 2, func(_ *routerRig, opts *sandbox.CoordinatorOptions) { opts.BoxBudget = budget })
	e := rig.e
	e.boxMemory.Store(&boxMemory{assistant: nodebudget.AssistantBox})
	first, ok := e.roomForQuestion()
	if !ok || budget.Held().Memory != 0 {
		t.Fatalf("the first question's box: %v, with %d of the agents' memory", ok, budget.Held().Memory)
	}
	second, ok := e.roomForQuestion()
	if !ok || budget.Held().Memory != nodebudget.AssistantBox {
		t.Fatalf("the second's: %v, with %d of the agents' memory", ok, budget.Held().Memory)
	}
	if _, ok := e.roomForQuestion(); ok {
		t.Error("a third has a box where there is no memory for one")
	}
	first()
	if again, ok := e.roomForQuestion(); !ok {
		t.Error("the memory that is kept is not free again once its box is gone")
	} else {
		again()
	}
	second()
	if held := budget.Held().Memory; held != 0 {
		t.Errorf("with every box gone %d of the agents' memory is held", held)
	}

	none := &Engine{}
	none.boxMemory.Store(&boxMemory{})
	if _, ok := none.roomForQuestion(); ok {
		t.Error("a node that keeps no memory for a box, and has no budget to take it from, makes one")
	}
}

// ASK CREWLET'S BOX NEVER KEEPS A NODE FROM STARTING: where the memory holds none beside
// what the node cannot do without, it keeps none, says so, and is no larger than it was.
// A node that makes no box keeps none either, whatever its memory.
//
// Mutations: keep the line where it does not fit, and the node does not start; keep it on
// a node that takes no questions.
func TestAskCrewletsBoxNeverKeepsANodeFromStarting(t *testing.T) {
	t.Parallel()
	cfg := parseCompany(t, questionCompany)
	node := func(mib int, roles ...string) (*Engine, *config.Bootstrap) {
		boot := &config.Bootstrap{}
		boot.Node.Roles = roles
		return &Engine{boot: boot, profile: boot.Profile(""), cores: 2, gitMemory: func() (nodememory.Memory, error) {
			return nodememory.Memory{Bytes: int64(mib) << 20}, nil
		}}, boot
	}
	starts := func(e *Engine, mib int) bool {
		return e.floorsOn(e.boot, e.budgetNode(e.boot), nodememory.Memory{Bytes: int64(mib) << 20}, false) == nil
	}
	least := sort.Search(64<<10, func(mib int) bool {
		e, _ := node(mib)
		e.companyWork.Store(&companyWork{runs: cfg.HostRuns()})
		return starts(e, mib)
	})
	for name, tc := range map[string]struct {
		mib   int
		roles []string
		keeps bool
	}{
		"the least that its agents' runs need": {mib: least},
		"a box more":                           {mib: least + int(nodebudget.AssistantBox>>20), keeps: true},
		"a node that takes no questions":       {mib: least + 8<<10, roles: []string{"data", "seats"}},
	} {
		e, boot := node(tc.mib, tc.roles...)
		e.holdCompanyWork(boot, cfg)
		if keeps := e.budgetNode(boot).Assistant; !starts(e, tc.mib) || keeps != tc.keeps {
			t.Errorf("%s, %d MiB: it keeps the box's line: %v, and starts: %v", name, tc.mib, keeps, starts(e, tc.mib))
		}
	}
}

// A NODE SAYS ONCE THAT IT KEEPS NO MEMORY FOR ASK CREWLET'S BOX: with the first revision
// that answers from one, after its lines were sized without, and not with every one since.
//
// Mutation: say it with each revision, or of a node that keeps it.
func TestANodeSaysOnceThatNoMemoryIsKeptForQuestions(t *testing.T) {
	logs := captureLogs(t)
	cfg := parseCompany(t, questionCompany)
	e := &Engine{profile: (&config.Bootstrap{}).Profile("")}
	for _, tc := range []struct {
		work companyWork
		said int
	}{{companyWork{assistant: true}, 0}, {companyWork{}, 1}, {companyWork{}, 1}} {
		e.companyWork.Store(&tc.work)
		e.linesUnreserved(t.Context(), cfg, 8<<30)
		said := 0
		for _, line := range logs.records(t) {
			if line["msg"] == "node_assistant_memory_unreserved" {
				said++
			}
		}
		if said != tc.said {
			t.Errorf("on a node that keeps it: %v, it was said %d times, want %d", tc.work.assistant, said, tc.said)
		}
		if tc.said > 0 {
			e.epoch.current.Store(&Company{Config: cfg})
		}
	}
}

// A BOX TAKES NO MORE THAN WAS HELD FOR IT, for as long as it is there: its memory is the
// line that the node keeps, and the files in it count to that.
//
// Mutation: hold the memory for the start alone, and an agent may be let into it.
func TestAQuestionsBoxTakesWhatWasHeldForIt(t *testing.T) {
	cell, notes := scriptedRuntime(t, map[string]string{"image": "echo null", "run": "cat; exit 3"})
	e := &Engine{}
	e.boxMemory.Store(&boxMemory{assistant: nodebudget.AssistantBox})
	held := false
	during := writerFunc(func(p []byte) (int, error) {
		held = e.questionOnLine.Load()
		return len(p), nil
	})
	err := e.startQuestionBox(cell, []string{"/home/crewlet"})(t.Context(), []string{"sh"}, strings.NewReader("a question"), during, io.Discard)
	if err == nil || !held || e.questionOnLine.Load() {
		t.Errorf("it ended with %v; its memory was held during: %v, and after: %v", err, held, e.questionOnLine.Load())
	}
	runs := callsOf(t, notes, "run")
	if len(runs) != 1 || !strings.Contains(runs[0], "--memory 536870912 ") || !strings.Contains(runs[0], "/home/crewlet:") ||
		strings.Count(runs[0], ",size=67108864") != 2 {
		t.Errorf("the runtime was called with %q", runs)
	}
	e.questionOnLine.Store(true)
	if err := e.startQuestionBox(cell, nil)(t.Context(), []string{"sh"}, strings.NewReader(""), io.Discard, io.Discard); !errors.Is(err, errNoQuestionRoom) {
		t.Errorf("with no memory for it, it ended with %v", err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// WHAT KEEPS A REAL ENTRY'S BOX FROM BEING MADE REACHES WHOEVER DECIDES ON IT: through the
// harness and the box's own end, that the image is not there yet is still told from a
// runtime that failed.
//
// Mutation: put the reason in words on the way, and the image is never asked for.
func TestAnAbsentImageIsKnownThroughTheHarness(t *testing.T) {
	cell, notes := scriptedRuntime(t, holdsOncePulled)
	r := newQuestionRig(t, cell)
	c, err := NewCompany(parseCompany(t, strings.Replace(questionCompany, "main: {", "main: {state_dir: "+t.TempDir()+"/main, ", 1)))
	if err != nil {
		t.Fatal(err)
	}
	r.boxed = func(_ llm.Provider, box harness.Box) (llm.Provider, error) { return entryInBox(c.Helpers["main"], box) }
	r.box.Files = harness.BoxFiles{Dir: "/work", Bytes: 1 << 20, Laid: func() []byte { return nil },
		Left: func([]byte, string) { t.Error("a box that never was left files") }}
	if by, told := r.asked(t); by != "here" || told != "without one: the image that it is made from is being fetched to this server" {
		t.Errorf("it was answered %s, told %q", by, told)
	}
	r.e.preparing.Wait()
	if pulls := callsOf(t, notes, "pull"); len(pulls) != 1 {
		t.Errorf("the image was asked for by %q", pulls)
	}
}

// ONLY A TURN'S OWN RUNS ARE TOLD OF A BOX: a conversation's title is a line of text.
//
// Mutation: wrap every call, or none.
func TestOnlyATurnThatBringsABoxIsToldOfOne(t *testing.T) {
	t.Parallel()
	e, _ := midnightEngine(t, &capturedEvents{})
	for name, box := range map[string]*assistant.Box{"": nil, "without one: this company sets up no boxes": tellingBox()} {
		heard := &standInRun{}
		e.Company().Helpers["helper"] = heard
		provider, _, err := AssistantModels(e).Model(t.Context(), iam.Principal{Seat: "ada"},
			auxspend.Use{Stage: types.AuxStageOperator, Purpose: types.AuxAssistantTurn, TurnID: "t-1"}, box)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.Complete(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleSystem}}}); err != nil {
			t.Fatal(err)
		}
		if len(heard.told) != 1 || !strings.HasPrefix(heard.told[0], name) || (heard.told[0] == "") != (box == nil) {
			t.Errorf("with a box %v its model was told %q, want %q", box != nil, heard.told, name)
		}
	}
}
