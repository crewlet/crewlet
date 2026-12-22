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
	"github.com/crewlet/crewlet/internal/agent/structured"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/toolsession"
	"github.com/crewlet/crewlet/internal/words"
)

// A busy seat's small questions go to its role's `triage` chain as one closed
// decision each (waketriage.go, intake.go): the model is handed one message,
// holds one tool and reads nothing else, and the tool's enum is all it can
// answer. Its reason reaches a log line alone.

// decisionRounds bounds one decision's model requests: the decision, and one
// more after the engine refused an invalid one. A model that twice ignores a
// closed enum of a few values will not take a third telling.
const decisionRounds = 2

// decisionTimeout bounds one decision: a harness's cold start and one short
// completion are seconds, so ninety leaves room for a slow vendor and still
// ends inside the router's two-minute backstop ([routeBackstop]).
const decisionTimeout = 90 * time.Second

// maxDecisionReasonRunes bounds the reason given with a decision, which only a
// log line carries: a sentence.
const maxDecisionReasonRunes = 300

// errUndecided is a decision whose model submitted none.
var errUndecided = errors.New("engine: the model submitted no decision")

// decisionDeps is what one decision runs on.
type decisionDeps struct {
	provider llm.Provider
	key      string
	host     *toolsession.Host
	fence    func() error
	now      func() time.Time
}

// closedDecision is one question: the seat it is asked for, the tool its answer
// is submitted by, what that tool's description says, the answers it takes in
// the order it offers them, and the two messages the model is handed.
type closedDecision[D ~string] struct {
	seat, tool, says string
	answers          []D
	system, user     string
}

// decide asks q on d and answers what was submitted, with its reason, within
// [decisionRounds] and [decisionTimeout]. A model that submits nothing is an
// error, never a default.
func decide[D ~string](ctx context.Context, d decisionDeps, q closedDecision[D]) (D, string, error) {
	ctx, cancel := context.WithTimeout(ctx, decisionTimeout)
	defer cancel()
	surf := &decisionSurface[D]{closedDecision: q}
	_, err := toolloop.Run(ctx, toolloop.Config{
		Provider: d.provider, ProviderKey: d.key, Surface: surf, Host: d.host,
		ServerTitle: q.seat, MaxRounds: decisionRounds, OwnPrompt: true,
		Messages: []llm.Message{{Role: llm.RoleSystem, Content: q.system},
			{Role: llm.RoleUser, Content: q.user}},
		TerminateAfter: []string{q.tool}, Fence: d.fence, Now: d.now,
	})
	if err != nil {
		return "", "", err
	}
	return surf.result()
}

// decisionSurface takes the decision and offers nothing to read.
type decisionSurface[D ~string] struct {
	closedDecision[D]
	mu       sync.Mutex
	decision D
	reason   string
}

func (s *decisionSurface[D]) ToolDefs() []llm.ToolDef {
	return []llm.ToolDef{{Name: s.tool, Description: s.says,
		Parameters: map[string]any{"type": "object", "additionalProperties": false,
			"required": []string{"decision", "reason"},
			"properties": map[string]any{
				"decision": map[string]any{"type": "string", "enum": s.names()},
				"reason":   map[string]any{"type": "string", "maxLength": maxDecisionReasonRunes},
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
func (*decisionSurface[D]) Phase() string                        { return string(phase.Triage) }

func (s *decisionSurface[D]) Admit(name string, _ map[string]any) toolloop.Admitted {
	return func(_ context.Context, call llm.ToolCall) (toolloop.ToolResult, error) {
		var got struct {
			Decision D      `json:"decision"`
			Reason   string `json:"reason"`
		}
		err := structured.Remarshal(call.Arguments, &got)
		if name != s.tool || err != nil || !slices.Contains(s.answers, got.Decision) {
			return toolloop.ToolResult{Failed: true, Cause: mcp.RefusalInvalid,
				Output: "call " + s.tool + " with {\"decision\": one of " + words.Or(s.answers) +
					", \"reason\": \"one sentence\"}"}, nil
		}
		reason := strings.TrimSpace(got.Reason)
		if runes := []rune(reason); len(runes) > maxDecisionReasonRunes {
			reason = string(runes[:maxDecisionReasonRunes])
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.decision, s.reason = got.Decision, reason
		return toolloop.ToolResult{Output: "received"}, nil
	}
}

func (s *decisionSurface[D]) result() (D, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.decision == "" {
		return "", "", errUndecided
	}
	return s.decision, s.reason, nil
}

// decisionDepsFor is what a decision of handle's runs on: its role's `triage`
// chain ([phase.Triage]), each member recorded in the auxiliary ledger as use;
// this process's tool host; the seat's lease fence. A turn's own is charged
// through the seat's meter, asked before each call.
func (e *Engine) decisionDepsFor(ctx context.Context, handle string, use auxspend.Use) (decisionDeps, error) {
	company := e.Company()
	if company == nil || company.Org == nil || company.Models == nil || e.sessions == nil {
		return decisionDeps{}, errors.New("engine: this node runs no company with models and a tool host")
	}
	role := company.Org.Role(handle)
	if role == nil {
		return decisionDeps{}, fmt.Errorf("engine: the chart holds no seat %q", handle)
	}
	walk, err := company.Models.Walk(role, phase.Triage)
	if err != nil {
		return decisionDeps{}, err
	}
	members := walk.Members
	seam, _ := e.seamFor(company)
	// THE SEAT'S METER ON THE WRAPPER ALONE: the loop is handed no Budget, or
	// every call would be charged twice.
	if use.Stage == types.AuxStageTurn {
		if m := e.meterFor(company, handle); m != nil {
			m.observe(ctx)
			use.Budget = m
		}
	}
	if members, err = seam.recordedMembers(role, members, use); err != nil {
		return decisionDeps{}, err
	}
	provider, err := chain.New(members, chain.Options{Fleet: walk.Picks,
		Begin: func(key string) func() { return company.Models.Begin(role, phase.Triage, key) }})
	if err != nil {
		return decisionDeps{}, err
	}
	return decisionDeps{provider: provider, key: members[0].Key, host: e.sessions, fence: e.seatFence(handle),
		now: e.now}, nil
}
