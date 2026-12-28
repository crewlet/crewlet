package mcpbridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/tools"
)

// prompter stands for a session's answer to its harness's prompts: it keeps each it was
// handed and answers "answered".
type prompter struct {
	mu     sync.Mutex
	handed []mcpbridge.Prompted
}

func (p *prompter) answer(_ context.Context, asked mcpbridge.Prompted) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handed = append(p.handed, asked)
	return "answered"
}

// last is the prompt handed last.
func (p *prompter) last(t *testing.T) mcpbridge.Prompted {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.handed) == 0 {
		t.Fatal("no prompt reached the session")
	}
	return p.handed[len(p.handed)-1]
}

// A RUN'S HARNESS HANDS ITS PROMPTS TO THE ENGINE'S OWN SERVER, which lists a tool for
// them only where the session answers them: Claude Code ends its run where the tool it was
// told of is missing, and would offer its model one it was not told of. IT IS NO TOOL OF
// THE SEAT'S: no seat's server lists it, no count holds it, and no record of the run's
// calls does.
//
// Mutation: list it for every session, count it, or serve it through the surface, and
// this is red.
func TestAHarnessHandsItsPromptsToTheEnginesOwnServer(t *testing.T) {
	t.Parallel()
	p := &prompter{}
	var session *mcpbridge.Session
	f := openServers(t, serversSurface(t), func(s *mcpbridge.Session) { s.Prompt, session = p.answer, s })
	if own, _ := listed(t, f.endpoint); !slices.Equal(own, []string{mcpbridge.PromptTool, "read_page"}) {
		t.Errorf("the engine's own server lists %v, want %s beside read_page", own, mcpbridge.PromptTool)
	}
	if names, _ := listed(t, mcpbridge.ServerURL(f.endpoint, "github")); slices.Contains(names, mcpbridge.PromptTool) {
		t.Errorf("a server of the seat's lists it too: %v", names)
	}
	if got := session.Listed(); got != 4 {
		t.Errorf("the session lists its run %d tools, want the surface's 4", got)
	}
	asks := map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "npm publish"}, "tool_use_id": "toolu_1"}
	if res := callTool(t, dial(t, f.endpoint), mcpbridge.PromptTool, asks); res.IsError || text(res) != "answered" {
		t.Fatalf("the harness is answered %q (error %v), want the session's own answer", text(res), res.IsError)
	}
	got := p.last(t)
	var args map[string]any
	if err := json.Unmarshal(got.Args, &args); err != nil || args["tool_use_id"] != "toolu_1" || got.Closed != "" {
		t.Errorf("the session was handed %s (closed %q, %v)", got.Args, got.Closed, err)
	}
	if rows := f.ledger.rows(); len(rows) != 0 {
		t.Errorf("a prompt is on the run's record of calls: %+v", rows)
	}

	bare := openServers(t, serversSurface(t))
	if own, _ := listed(t, bare.endpoint); !slices.Equal(own, []string{"read_page"}) {
		t.Errorf("a session that answers no prompts lists %v", own)
	}
}

// A HARNESS THAT REVIEWS EACH STEP ITSELF ASKS OF ONE FIRST BY A TOOL LISTED TO NOBODY, which
// its session tells from a prompt: the one is answered whether the step is taken unreviewed, the
// other puts it to a person. Like a prompt it is on no record of the run's calls, and only
// where the session answers prompts at all.
//
// Mutation: list it, hand it over as a prompt, or serve it for every session, and this is red.
func TestAHarnessAsksOfAStepByAToolListedToNobody(t *testing.T) {
	t.Parallel()
	p := &prompter{}
	f := openServers(t, serversSurface(t), func(s *mcpbridge.Session) { s.Prompt = p.answer })
	if own, _ := listed(t, f.endpoint); slices.Contains(own, mcpbridge.StepTool) {
		t.Errorf("the engine's own server lists %v, want %s left out", own, mcpbridge.StepTool)
	}
	asks := map[string]any{"tool_name": "Bash", "input": `{"command":"npm publish"}`, "tool_use_id": "toolu_1"}
	if res := callTool(t, dial(t, f.endpoint), mcpbridge.StepTool, asks); res.IsError || text(res) != "answered" {
		t.Fatalf("the harness is answered %q (error %v), want the session's own answer", text(res), res.IsError)
	}
	if got := p.last(t); !got.Before || got.Decides == nil || !json.Valid(got.Args) {
		t.Errorf("the session was handed %+v, want it asked before a review", got)
	}
	callTool(t, dial(t, f.endpoint), mcpbridge.PromptTool, asks)
	if p.last(t).Before {
		t.Error("a prompt was handed over as asked before a review")
	}
	if rows := f.ledger.rows(); len(rows) != 0 {
		t.Errorf("what a harness asked is on the run's record of calls: %+v", rows)
	}
	bare := openServers(t, serversSurface(t))
	res, err := dial(t, bare.endpoint).CallTool(t.Context(), &mcp.CallToolParams{Name: mcpbridge.StepTool, Arguments: asks})
	if err == nil && !res.IsError {
		t.Errorf("a session that answers no prompts answered %q", text(res))
	}
}

// WHAT THE ENGINE DECIDES ITSELF is every tool of its own, and a server's whose calls
// wait for approval now: a setting that asks about those would put one call to people
// twice. NO OTHER SERVER'S, for nobody else asks about it, and BY THE HARNESS'S SPELLING
// ALONE: a server of the box's own may list a tool of the same name, and it is not the
// engine's to decide.
//
// Mutation: answer for every tool the opening lists, or by a tool's own name, and this is
// red.
func TestTheEngineDecidesItsOwnToolsAndWhatWaitsForApproval(t *testing.T) {
	t.Parallel()
	reg := tools.NewRegistry()
	if err := reg.Register(&stubTool{name: "submit_work"}, tools.OriginBuiltin); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(&stubTool{name: "search_issues"}, tools.Origin("github")); err != nil {
		t.Fatal(err)
	}
	for name, hold := range map[string]func(*tools.Entry){
		"merge_change":  func(e *tools.Entry) { e.NeedsApproval = true },
		"delete_branch": func(e *tools.Entry) { e.Unreviewed = func() bool { return true } },
		"close_issue":   func(e *tools.Entry) { e.Unreviewed = func() bool { return false } },
	} {
		if err := reg.RegisterWith(&stubTool{name: name}, tools.Origin("github"), tools.Annotations{}, hold); err != nil {
			t.Fatal(err)
		}
	}
	surface := tools.NewSurface("execute", reg.Snapshot(),
		[]string{"submit_work", "search_issues", "merge_change", "delete_branch", "close_issue"}).ForTurn(seatTurn())
	decides := func(shows func(name, server, tool string) bool) func(string) bool {
		p := &prompter{}
		f := openServers(t, surface, func(s *mcpbridge.Session) { s.Prompt, s.NamesTool = p.answer, shows })
		callTool(t, dial(t, f.endpoint), mcpbridge.PromptTool, map[string]any{})
		return p.last(t).Decides
	}
	spelled := decides(func(name, server, tool string) bool { return name == "mcp__"+server+"__"+tool })
	for name, want := range map[string]bool{
		"mcp__crewlet__submit_work":   true,
		"mcp__github__merge_change":   true,
		"mcp__github__delete_branch":  true,
		"mcp__github__close_issue":    false,
		"mcp__github__search_issues":  false,
		"mcp__elsewhere__submit_work": false,
		"submit_work":                 false,
		"merge_change":                false,
		"Bash":                        false,
		"":                            false,
	} {
		if got := spelled(name); got != want {
			t.Errorf("the engine decides %q: %v, want %v", name, got, want)
		}
	}
	if decides(nil)("mcp__crewlet__submit_work") {
		t.Error("the engine decides a tool of a harness that never said how it shows one")
	}
}

// A PROMPT OF A RUN THE ENGINE CLOSED IS HANDED OVER WITH WHY, in the words a call of the
// run's is refused with there: a person stopped it, or it ended. AND ITS ANSWER REACHES
// THE HARNESS THOUGH THE RUN ENDS MEANWHILE: a call cut off is a bridge that failed, not a
// refusal its agent reads.
//
// Mutation: ask neither the fence nor the end, or hold no answer for the end, and this is
// red.
func TestAPromptOfAClosedRunSaysWhy(t *testing.T) {
	t.Parallel()
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		p := &prompter{}
		f := openServers(t, serversSurface(t), func(s *mcpbridge.Session) {
			s.Prompt, s.Fence = p.answer, func() error { return errors.New("the seat was stopped") }
		})
		callTool(t, dial(t, f.endpoint), mcpbridge.PromptTool, map[string]any{})
		if got := p.last(t).Closed; got != mcpbridge.StoppedNote {
			t.Errorf("the session is told %q, want %q", got, mcpbridge.StoppedNote)
		}
	})
	t.Run("ended as it was asked", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			p, parked, l := &prompter{}, newParkedFence(), &ledger{}
			b := openBubbledWith(t, l, l, func(s *mcpbridge.Session) { s.Prompt, s.Fence = p.answer, parked.fence },
				&stubTool{name: "read_page"})
			box := b.connect(t, nil)
			t.Cleanup(parked.letGo)
			parked.arm()
			answered := callFromBox(context.WithoutCancel(t.Context()), box, mcpbridge.PromptTool, nil, "")
			<-parked.entered // asked, and held in the fence as the end comes
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				b.bridge.Close("run-1")
			}()
			synctest.Wait()
			if closedNow(ended) {
				t.Fatal("the end returned with the prompt unanswered")
			}
			parked.letGo()
			if res := <-answered; res.IsError || text(res) != "answered" {
				t.Errorf("the harness is answered %q (error %v), want the session's own answer", text(res), res.IsError)
			}
			if got := p.last(t).Closed; got != mcpbridge.EndedNote {
				t.Errorf("the session is told %q, want %q", got, mcpbridge.EndedNote)
			}
			synctest.Wait()
			if !closedNow(ended) {
				t.Error("the end did not return once the prompt was answered")
			}
		})
	})
}
