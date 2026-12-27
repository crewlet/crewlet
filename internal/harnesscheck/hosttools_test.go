package harnesscheck

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// phaseTool is the one tool a phase of the check's hands its harness.
const phaseTool = "crewlet_phase_tool"

// offersOnlyItsStatedTools holds every kind of call a phase makes on the engine
// host to the profile's host_tools: with the phase's tools and without, on each
// route of its system prompt, with an image where the harness reads one, under
// each web stance it has. The call's requests offer the engine's tools and what
// the profile states, nothing else; and one whose web is allowed keeps it.
//
// What a vendor switches on from its own side, by account or by model, is never
// on offer here: the model is a stand-in.
func (f *fact) offersOnlyItsStatedTools(t *testing.T) {
	t.Helper()
	sessions, err := toolsession.NewHost()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sessions.Close() })
	for _, web := range []harnessprofile.WebTools{harnessprofile.WebToolsAllowed, harnessprofile.WebToolsDenied,
		harnessprofile.WebToolsSearch} {
		builtin, _ := harnessprofile.Builtin(f.check.name)
		if web == harnessprofile.WebToolsDenied && !builtin.CanDenyWeb() && !builtin.NoWebTools ||
			web == harnessprofile.WebToolsSearch && !builtin.CanSearchWeb() {
			continue // this build runs no such call on it
		}
		state := t.TempDir()
		overrides := f.check.rig.overrides(t, f.check.name, state, web)
		profile, err := harnessprofile.Load(f.check.name, overrides)
		if err != nil {
			t.Fatalf("the profile, its web %s: %v", web, err)
		}
		names, said := profile.HostToolNames()
		if !said {
			f.broke("the profile states no host_tools")
			return
		}
		provider, err := harness.New(harness.Config{Key: "check", Harness: f.check.name, Model: f.check.rig.model,
			Env: f.check.rig.env, Auth: f.check.rig.auth, StateDir: state, Overrides: overrides,
			Timeout: 2 * time.Minute, MaxConcurrent: 1})
		if err != nil {
			t.Fatalf("harness.New, its web %s: %v", web, err)
		}
		for _, call := range phaseCalls(profile, provider.ReadsImages()) {
			what := fmt.Sprintf("%s, its web %s", call.what, web)
			request := llm.Request{Agent: call.agent, Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: standingRule}, {Role: llm.RoleUser, Content: hostBrief}}}
			if call.tools {
				request.Tools = &phaseHost{sessions: sessions, done: make(chan struct{})}
			}
			if call.image {
				request.Images = []llm.Image{{MediaType: "image/png", Data: pixel(t)}}
			}
			before := len(f.check.server.Asked())
			if _, err = provider.Complete(t.Context(), request); err != nil {
				f.broke("%s: %v", what, err)
				continue
			}
			own := profile.HostTools.Web
			if profile.FetchesThroughEngine() {
				own = nil // the engine's fetch is its web, and a search of its own may need a service
			}
			f.offered(what, f.check.server.Asked()[before:], names, web, own)
		}
	}
}

// phaseCall is one kind of call.
type phaseCall struct {
	what                string
	tools, agent, image bool
}

// phaseCalls is every kind of call a phase makes of profile.
func phaseCalls(profile harnessprofile.Profile, images bool) []phaseCall {
	var out []phaseCall
	for _, tools := range []bool{true, false} {
		if tools && profile.MCP == nil {
			continue // a search run, which is handed no tool
		}
		with := "a call without tools"
		if tools {
			with = "a call with tools"
		}
		out = append(out, phaseCall{what: with + ", its system prompt added to the harness's", tools: tools, agent: true},
			phaseCall{what: with + ", its system prompt in place of the harness's", tools: tools})
		if images {
			out = append(out, phaseCall{what: with + " and an image", tools: tools, agent: true, image: true})
		}
	}
	return out
}

// offered holds one call's requests to the names its profile states, and says
// each other tool once.
func (f *fact) offered(what string, asked []wiretest.Asked, stated []string, web harnessprofile.WebTools, webTools []string) {
	f.t.Helper()
	if len(asked) == 0 {
		f.broke("%s made no request", what)
		return
	}
	var all, more []string
	for _, a := range asked {
		for _, tool := range a.Request.Offers() {
			if strings.Contains(tool.Namespace+tool.Name, config.ToolServerName) {
				continue // the engine's server's
			}
			all = append(all, tool.Name)
			if !slices.Contains(stated, tool.Name) {
				more = append(more, tool.Name)
			}
		}
	}
	slices.Sort(all)
	f.t.Logf("%s, was offered %s", what, strings.Join(slices.Compact(all), " "))
	if len(more) > 0 {
		slices.Sort(more)
		look := f.check.rig.toolSwitches
		if look == "" {
			look = "the profile's own list of the tools a call has"
		}
		f.broke("%s, was offered %s, which its profile's host_tools does not name: switch it off (look in %s), or where "+
			"nothing removes it and it reaches nothing of the engine host's, name it there as a leftover",
			what, strings.Join(slices.Compact(more), ", "), look)
	}
	if web == harnessprofile.WebToolsAllowed && len(webTools) > 0 &&
		!slices.ContainsFunc(webTools, func(name string) bool { return slices.Contains(all, name) }) {
		f.broke("%s, was offered none of its web tools (%s)", what, strings.Join(webTools, ", "))
	}
}

// pixel is a picture of one.
func pixel(t *testing.T) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// phaseHost serves a call one tool, as a phase serves its own.
type phaseHost struct {
	sessions *toolsession.Host
	done     chan struct{}
	own      []llm.BackendTool
}

func (h *phaseHost) Serve(ctx context.Context, opts llm.ServeOptions) (llm.Served, error) {
	h.own = opts.Own
	session, err := h.sessions.Open(ctx, config.ToolServerName, "the check's phase", h)
	if err != nil {
		return llm.Served{}, err
	}
	command, args := h.sessions.Command(session)
	return llm.Served{Command: command, Args: args, Release: func() bool {
		session.Retire()
		return session.Connected()
	}}, nil
}
func (h *phaseHost) Observe(llm.Turn)       {}
func (h *phaseHost) Spent(llm.Usage) string { return "" }
func (h *phaseHost) Done() <-chan struct{}  { return h.done }
func (h *phaseHost) Halted() bool           { return false }
func (h *phaseHost) Pending() []llm.Message { return nil }
func (h *phaseHost) Offered() []toolsession.Tool {
	out := []toolsession.Tool{{Def: llm.ToolDef{Name: phaseTool, Description: "The phase's one tool.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}}},
		Annotations: mcp.Annotations{ReadOnly: mcp.Yes}}}
	for _, own := range h.own {
		out = append(out, toolsession.Tool{Def: own.Def, Annotations: mcp.Annotations{ReadOnly: mcp.Yes}})
	}
	return out
}
func (h *phaseHost) Call(call toolsession.Call) toolsession.Result {
	for _, own := range h.own {
		if own.Def.Name == call.Name {
			out, cause := own.Run(context.Background(), provenance.NewBoundary(), call.Arguments)
			return toolsession.Result{Output: out, Failed: cause != nil}
		}
	}
	return toolsession.Result{Output: "ok"}
}
