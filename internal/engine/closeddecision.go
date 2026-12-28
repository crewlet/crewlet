package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/toolsession"
	"github.com/crewlet/crewlet/internal/words"
)

// A CLOSED DECISION is one small question to a model: it is handed one message, holds
// one tool and reads nothing else, and the tool's enum is all it can answer. A busy seat's
// go to its role's `intake` chain (intake.go), and a check of an email to one of the
// company's two checking models (emailchecks.go).

// decisionRounds bounds one decision's model requests: the decision, and one
// more after the engine refused an invalid one. A model that twice ignores a
// closed enum of a few values will not take a third telling.
const decisionRounds = 2

// decisionTimeout bounds one decision: a harness's cold start and one short
// completion are seconds, so ninety leaves room for a slow vendor and still
// ends inside the router's two-minute backstop ([routeBackstop]).
const decisionTimeout = 90 * time.Second

// errUndecided is a decision whose model submitted none.
var errUndecided = errors.New("engine: the model submitted no decision")

// decisionDeps is what one decision runs on. budget is what its requests are charged
// through, nil where the provider charges them itself.
type decisionDeps struct {
	provider llm.Provider
	key      string
	host     *toolsession.Host
	budget   toolloop.BudgetMeter
	fence    func() error
	now      func() time.Time
}

// decisionForm is the tool a decision is submitted by: its name, what its description says,
// and its two arguments. The first takes the answer, and the second words of the model's
// own beside it, said to be hint and cut to most characters.
type decisionForm struct {
	tool, says, answer, words, hint string
	most                            int
}

// closedDecision is one question: whom it is asked for and in which phase, as traces and
// the harness's own log name them, the form its answer comes in, the answers it takes in
// the order it offers them, the two messages the model is handed, and the token their
// fences carry.
type closedDecision[D ~string] struct {
	title, phase string
	decisionForm
	answers      []D
	system, user string
	boundary     provenance.Boundary
}

// decided is what a model submitted, the words beside it, and which model of which entry
// that was, known also where it submitted nothing.
type decided[D ~string] struct {
	answer       D
	words        string
	entry, model string
}

// decide asks q on d and answers what was submitted, within [decisionRounds] and
// [decisionTimeout]. A model that submits nothing is an error, never a default.
func decide[D ~string](ctx context.Context, d decisionDeps, q closedDecision[D]) (decided[D], error) {
	ctx, cancel := context.WithTimeout(ctx, decisionTimeout)
	defer cancel()
	surf := &decisionSurface[D]{closedDecision: q}
	run, err := toolloop.Run(ctx, toolloop.Config{
		Provider: d.provider, ProviderKey: d.key, Surface: surf, Host: d.host,
		ServerTitle: q.title, MaxRounds: decisionRounds, OwnPrompt: true,
		Boundary: q.boundary, Budget: d.budget,
		Messages: []llm.Message{{Role: llm.RoleSystem, Content: q.system},
			{Role: llm.RoleUser, Content: q.user}},
		TerminateAfter: []string{q.tool}, Fence: d.fence, Now: d.now,
	})
	if err != nil {
		return decided[D]{}, err
	}
	surf.mu.Lock()
	defer surf.mu.Unlock()
	got := surf.got
	got.entry, got.model = run.ProviderKey, run.Model
	if got.answer == "" {
		return got, errUndecided
	}
	return got, nil
}

// decisionSurface takes the decision and offers nothing to read.
type decisionSurface[D ~string] struct {
	closedDecision[D]
	mu  sync.Mutex
	got decided[D]
}

func (s *decisionSurface[D]) ToolDefs() []llm.ToolDef {
	return []llm.ToolDef{{Name: s.tool, Description: s.says,
		Parameters: map[string]any{"type": "object", "additionalProperties": false,
			"required": []string{s.answer, s.words},
			"properties": map[string]any{
				s.answer: map[string]any{"type": "string", "enum": s.names()},
				s.words:  map[string]any{"type": "string", "maxLength": s.most},
			}}}}
}

// names is the answers as the tool's enum lists them.
func (s *decisionSurface[D]) names() []string {
	out := make([]string, 0, len(s.answers))
	for _, a := range s.answers {
		out = append(out, string(a))
	}
	return out
}

func (*decisionSurface[D]) AnnotationsOf(string) mcp.Annotations { return mcp.Annotations{} }
func (s *decisionSurface[D]) Phase() string                      { return s.phase }

func (s *decisionSurface[D]) Admit(name string, _ map[string]any) toolloop.Admitted {
	return func(_ context.Context, call llm.ToolCall) (toolloop.ToolResult, error) {
		answer, _ := call.Arguments[s.answer].(string)
		beside, isText := call.Arguments[s.words].(string)
		if name != s.tool || !slices.Contains(s.answers, D(answer)) || !isText && call.Arguments[s.words] != nil {
			return toolloop.ToolResult{Failed: true, Cause: mcp.RefusalInvalid,
				Output: fmt.Sprintf("call %s with {%q: one of %s, %q: %q}", s.tool, s.answer, words.Or(s.answers),
					s.words, s.hint)}, nil
		}
		beside = strings.TrimSpace(beside)
		if runes := []rune(beside); len(runes) > s.most {
			beside = string(runes[:s.most])
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.got = decided[D]{answer: D(answer), words: beside}
		return toolloop.ToolResult{Output: "received"}, nil
	}
}

// decisionDepsFor is what a decision of handle's runs on: its role's `intake`
// chain ([phase.Intake]), each member recorded in the auxiliary ledger as use;
// this process's tool host; the seat's lease fence.
func (e *Engine) decisionDepsFor(handle string, use auxspend.Use) (decisionDeps, error) {
	company := e.Company()
	if company == nil || company.Org == nil || company.Models == nil || e.sessions == nil {
		return decisionDeps{}, errors.New("engine: this node runs no company with models and a tool host")
	}
	role := company.Org.Role(handle)
	if role == nil {
		return decisionDeps{}, fmt.Errorf("engine: the chart holds no seat %q", handle)
	}
	walk, err := company.Models.Walk(role, phase.Intake)
	if err != nil {
		return decisionDeps{}, err
	}
	members := walk.Members
	seam, _ := e.seamFor(company)
	if members, err = seam.recordedMembers(role, members, use); err != nil {
		return decisionDeps{}, err
	}
	provider, err := chain.New(members, chain.Options{Fleet: walk.Picks,
		Begin: func(key string) func() { return company.Models.Begin(role, phase.Intake, key) }})
	if err != nil {
		return decisionDeps{}, err
	}
	return decisionDeps{provider: provider, key: members[0].Key, host: e.sessions, fence: e.seatFence(handle),
		now: e.now}, nil
}
