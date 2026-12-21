package tools_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/tools"
)

// askingTool is a tool whose description and answer name another tool, other,
// only to a reader offered it, as the engine's own do.
type askingTool struct {
	*fakeTool
	other string

	mu sync.Mutex
	// offered is the offer the last call carried.
	offered []string
}

func (a *askingTool) Description() string { return a.DescriptionAmong(nil) }

func (a *askingTool) DescriptionAmong(offered []string) string {
	if slices.Contains(offered, a.other) {
		return "Ask with " + a.other + "."
	}
	return "Ask in a message."
}

func (a *askingTool) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	a.mu.Lock()
	a.offered = tools.Offered(ctx)
	a.mu.Unlock()
	if tools.Offers(ctx, a.other) {
		return tools.Result{Output: "Ask with " + a.other + "."}, nil
	}
	return tools.Result{Output: "Ask in a message."}, nil
}

// lastOffered is the offer the last call carried.
func (a *askingTool) lastOffered() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.offered
}

// wrapped is a tool behind a [tools.Wrapper], as a registry's own wrappers hold
// one: it describes itself only as the tool it wraps does.
type wrapped struct{ tools.Callable }

func (w wrapped) Unwrap() tools.Callable { return w.Callable }

// offerHolder is a [tools.Holder] that records the offer each held call
// carried.
type offerHolder struct{ offered [][]string }

func (h *offerHolder) Hold(ctx context.Context, _ *turnctx.Turn, _ tools.HeldCall) (tools.Result, bool) {
	h.offered = append(h.offered, tools.Offered(ctx))
	return tools.Result{Output: "held for a person"}, true
}

// A DESCRIPTION NAMES ANOTHER TOOL ONLY TO A READER OFFERED IT: a surface
// renders each description among its own active names, through every wrapper
// around the tool, so the phase offered the other tool reads its name and one
// that is not reads none; a reader listed fewer than the surface offers, as a
// bridge lists its run, reads each among what it is listed; and a reader that
// says nothing reads the tool's plain description, the one for a reader
// offered nothing.
//
// Mutation: render a tool's Description on the surface, or stop at a wrapper,
// or render a listed reader's among the surface's names, and the reader
// without the other tool is told of it.
func TestADescriptionNamesAnotherToolOnlyToAReaderOfferedIt(t *testing.T) {
	t.Parallel()
	asking := &askingTool{fakeTool: tool("ask"), other: "comment"}
	reg := tools.NewRegistry()
	mustRegister(t, reg, wrapped{asking}, tools.OriginBuiltin)
	mustRegister(t, reg, tool("comment"), tools.OriginBuiltin)
	described := func(active ...string) string {
		for _, def := range tools.NewSurface("execute", reg.Snapshot(), active).ToolDefs() {
			if def.Name == "ask" {
				return def.Description
			}
		}
		t.Fatalf("a surface offering %v does not list ask", active)
		return ""
	}
	for _, c := range []struct {
		active []string
		want   string
	}{
		{[]string{"ask", "comment"}, "Ask with comment."},
		{[]string{"ask"}, "Ask in a message."},
	} {
		if got := described(c.active...); got != c.want {
			t.Errorf("a phase offered %v reads %q, want %q", c.active, got, c.want)
		}
	}
	surface := tools.NewSurface("execute", reg.Snapshot(), []string{"ask", "comment"})
	for _, c := range []struct {
		lists func(llm.ToolDef) bool
		names []string
		ask   string
	}{
		{func(def llm.ToolDef) bool { return def.Name != "comment" }, []string{"ask"}, "Ask in a message."},
		{nil, []string{"ask", "comment"}, "Ask with comment."},
	} {
		var names []string
		ask := ""
		for _, def := range surface.ToolDefsListed(c.lists) {
			names = append(names, def.Name)
			if def.Name == "ask" {
				ask = def.Description
			}
		}
		if !slices.Equal(names, c.names) || ask != c.ask {
			t.Errorf("a reader listed %v reads ask as %q, want %v and %q", names, ask, c.names, c.ask)
		}
	}
	if got := tools.DescriptionAmong(wrapped{asking}, nil); got != "Ask in a message." {
		t.Errorf("a reader offered nothing reads %q", got)
	}
	plain := &fakeTool{name: "plain", desc: "Read a page."}
	if got := tools.DescriptionAmong(wrapped{plain}, []string{"comment"}); got != "Read a page." {
		t.Errorf("a tool that names no other reads %q, want its own description", got)
	}
}

// A CALL CARRIES ITS CALLER'S OFFER, on both paths a surface takes to a tool:
// the tool's own run and a hold for a person's approval. The offer is the
// surface's active names, copied, within the list a bridge puts on the call of
// what it lists its run ([tools.WithListed]), so an answer names another tool
// only where its caller is offered it; a call made without a surface carries
// none.
//
// Mutation: drop the offer from Surface.execute, put it on the run alone, or
// ignore the list the call carries, and the answer to the phase offered the
// other tool names none, the hold is told nothing, or a run listed fewer tools
// is told of one it lacks.
func TestACallCarriesItsCallersOffer(t *testing.T) {
	t.Parallel()
	asking := &askingTool{fakeTool: tool("ask"), other: "comment"}
	reg := tools.NewRegistry()
	mustRegister(t, reg, asking, tools.OriginBuiltin)
	mustRegister(t, reg, tool("comment"), tools.OriginBuiltin)
	if err := reg.RegisterWith(tool("close_issue"), tools.Origin("tracker"), tools.Annotations{},
		func(e *tools.Entry) { e.NeedsApproval = true }); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		active []string
		want   string
	}{
		{[]string{"ask", "comment", "close_issue"}, "Ask with comment."},
		{[]string{"ask", "close_issue"}, "Ask in a message."},
	} {
		holder := &offerHolder{}
		surface := tools.NewSurface("execute", reg.Snapshot(), c.active).WithHolder(holder)
		res, err := surface.Execute(t.Context(), llm.ToolCall{Name: "ask", Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Output != c.want || !slices.Equal(asking.lastOffered(), c.active) {
			t.Errorf("a phase offered %v was answered %q, carrying %v; want %q", c.active, res.Output,
				asking.lastOffered(), c.want)
		}
		if _, err := surface.Execute(t.Context(), llm.ToolCall{Name: "close_issue",
			Arguments: map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		if len(holder.offered) != 1 || !slices.Equal(holder.offered[0], c.active) {
			t.Errorf("a phase offered %v held a call carrying %v", c.active, holder.offered)
		}
	}
	listed := tools.WithListed(t.Context(), []string{"ask", "close_issue"})
	surface := tools.NewSurface("execute", reg.Snapshot(), []string{"ask", "comment", "close_issue"})
	res, err := surface.Execute(listed, llm.ToolCall{Name: "ask", Arguments: map[string]any{}})
	if err != nil || res.Output != "Ask in a message." || !slices.Equal(asking.lastOffered(), []string{"ask", "close_issue"}) {
		t.Errorf("a call listed fewer tools than its surface offers was answered %q (%v), carrying %v", res.Output,
			err, asking.lastOffered())
	}
	names := []string{"comment"}
	ctx := tools.WithOffered(t.Context(), names)
	names[0] = "ask"
	if !tools.Offers(ctx, "comment") || tools.Offers(ctx, "ask") {
		t.Errorf("an offer changed with the slice it was made from: %v", tools.Offered(ctx))
	}
	if tools.Offered(t.Context()) != nil || tools.Offers(t.Context(), "comment") {
		t.Error("a call made without a surface carries an offer")
	}
}

// callingTool is a tool whose call makes a call of ask on another surface with
// the context it was called with, as a seat woken inline by another seat's
// call on the queue's in-memory twin is (internal/queue/memory: a publisher's
// values ride along to the handler).
type callingTool struct {
	*fakeTool
	theirs *tools.Surface
	answer string
}

func (c *callingTool) Call(ctx context.Context, _ map[string]any) (tools.Result, error) {
	res, err := c.theirs.Execute(ctx, llm.ToolCall{Name: "ask", Arguments: map[string]any{}})
	c.answer = res.Output
	return tools.Result{Output: "sent"}, err
}

// AN OFFER IS ONE CALL'S: a call another surface makes from within a call is
// offered that surface's tools, whatever the outer call's caller is offered,
// and a bridge's list narrows the call it is put on and none made from within
// it, so a colleague woken inline by a seat's call is told of the tools it
// holds.
//
// Mutation: narrow an offer already on the call to the surface's, or leave the
// bridge's list on the call a surface hands its tool, and the woken colleague
// is told to ask in a message though it holds the comment tool.
func TestAnOfferIsOneCalls(t *testing.T) {
	t.Parallel()
	asking := &askingTool{fakeTool: tool("ask"), other: "comment"}
	theirs := tools.NewRegistry()
	mustRegister(t, theirs, asking, tools.OriginBuiltin)
	mustRegister(t, theirs, tool("comment"), tools.OriginBuiltin)
	calling := &callingTool{fakeTool: tool("call_meet"),
		theirs: tools.NewSurface("execute", theirs.Snapshot(), []string{"ask", "comment"})}
	mine := tools.NewRegistry()
	mustRegister(t, mine, calling, tools.OriginBuiltin)
	mustRegister(t, mine, tool("lookup_colleague"), tools.OriginBuiltin)
	surface := tools.NewSurface("execute", mine.Snapshot(), []string{"call_meet", "lookup_colleague"})
	for name, ctx := range map[string]context.Context{
		"a seat's call":                        t.Context(),
		"a call its bridge lists call_meet in": tools.WithListed(t.Context(), []string{"call_meet"}),
		"a call carrying an earlier offer":     tools.WithOffered(t.Context(), []string{"call_meet"}),
	} {
		if _, err := surface.Execute(ctx, llm.ToolCall{Name: "call_meet", Arguments: map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		if calling.answer != "Ask with comment." || !slices.Equal(asking.lastOffered(), []string{"ask", "comment"}) {
			t.Errorf("%s woke a colleague answered %q, carrying %v; want its own surface's offer", name,
				calling.answer, asking.lastOffered())
		}
	}
}
