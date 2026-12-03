package standintest

import (
	"crypto/rand"
	"encoding/hex"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// THE SCRIPTED MODEL'S WIRE: what a harness posts for one model request and
// what it is answered. The stand-in posts it from its box, and internal/e2e's
// scripted harness from the engine host, so one script answers both.

// The channels a [ModelRequest] names its system prompt arrived on.
const (
	ChannelReplace = "replace"
	ChannelAppend  = "append"
)

// ClaudeCodeToolUseMeta is the `_meta` key Claude Code hands an MCP server its
// own id for a call under, which the claude-code profile's requests block
// reads as its call_id_meta.
const ClaudeCodeToolUseMeta = "claudecode/toolUseId"

// UnnamedModel is the model the record names when the harness was handed none:
// Claude Code then runs its own default and names that, which is never the
// model the entry chose, so a run whose `--model` went missing reads as served
// by some other model, never as the entry's.
const UnnamedModel = "the-cli-default-model"

// ModelRequest is what the scripted harness posts for one model request: the
// system prompt it was handed on its own channel and which channel that was,
// the transcript it read on stdin, the seat's tools it offers its model, and
// the run so far.
type ModelRequest struct {
	System string `json:"system"`
	// Channel is [ChannelReplace] or [ChannelAppend], or empty where the
	// call carried no system prompt.
	Channel string `json:"channel,omitempty"`
	Prompt  string `json:"prompt"`

	// Tools are the crewlet server's tools, by the server's own names, as
	// the harness last listed them. Empty on a call with no server, a text
	// function, and on a run whose server offered nothing.
	Tools []string `json:"tools,omitempty"`

	// Skills are the skills of its own the harness lists to its model, each
	// as `<name> — <description>`, the way Claude Code lists a skill: an
	// executor's, read off the plugins its run was started with
	// ([codingSkills]). Empty on every other call.
	Skills []string `json:"skills,omitempty"`

	// Run is what this harness run did before this request: each response the
	// model gave and what its calls answered, in order, the conversation a
	// real harness sends its model, past the transcript it was started with.
	Run []Exchange `json:"run,omitempty"`
}

// Exchange is one response of a run and what its calls answered.
type Exchange struct {
	Reply   ModelReply   `json:"reply"`
	Results []CallResult `json:"results,omitempty"`

	// Notes are what an executor's hooks handed its model after this
	// response, a person's notes, after its calls' results or as it was
	// finishing ([codingHooks]). A harness on the engine host is handed none:
	// the engine's own loop puts a note in its conversation.
	Notes []string `json:"notes,omitempty"`
}

// ModelReply is the model's answer to one request: its prose, the calls it
// asks for, and what it cost.
type ModelReply struct {
	Text  string      `json:"text,omitempty"`
	Calls []ModelCall `json:"calls,omitempty"`
	Usage ReplyUsage  `json:"usage"`
}

// ModelCall is one call a response asks for, by the server's name for the
// tool.
type ModelCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

// CallResult is what one call answered, as the harness hands it its model.
type CallResult struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	Failed  bool   `json:"failed,omitempty"`
}

// ReplyUsage is the usage one scripted response reports, as Anthropic's usage
// counts it: Input the uncached part of the prompt, the cache figures beside
// it.
type ReplyUsage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}

// The usage each scripted response reports. NAMED rather than inlined in a
// reply, because a case that reasons about a budget has to know what each
// request costs, and a figure restated in a comment beside a literal goes stale
// the first time the literal moves, the budget case's own comment said 150
// and 130 long after the fixture began reporting cache tokens.
var (
	ToolUseUsage   = ReplyUsage{Input: 120, Output: 30, CacheRead: 80, CacheWrite: 15}
	TextReplyUsage = ReplyUsage{Input: 90, Output: 40, CacheRead: 60, CacheWrite: 25}
)

// Tokens is what the engine charges for one such response: the harness backend
// counts the prompt whole, both cache figures folded into its input, and the
// output beside it, so every one of them is counted (the profile's usage
// arithmetic, harnessprofile.UsagePaths.PromptTokens).
func (u ReplyUsage) Tokens() int { return u.Prompt() + u.Output }

// Prompt is the whole prompt one such response read.
func (u ReplyUsage) Prompt() int { return u.Input + u.CacheRead + u.CacheWrite }

// Plus is u and v counted together, as a run's rounds add up.
func (u ReplyUsage) Plus(v ReplyUsage) ReplyUsage {
	return ReplyUsage{Input: u.Input + v.Input, Output: u.Output + v.Output,
		CacheRead: u.CacheRead + v.CacheRead, CacheWrite: u.CacheWrite + v.CacheWrite}
}

// ClaudeUsage is u as Claude Code's result event states a run's counts.
func (u ReplyUsage) ClaudeUsage() map[string]int {
	return map[string]int{
		"input_tokens": u.Input, "output_tokens": u.Output,
		"cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheWrite,
	}
}

// ClaudeID is an id in the shape Claude Code's record carries: its prefix and
// a random tail, unique across every run of a phase, the host keys a request
// by its id, and a phase's later runs must never name an earlier run's.
func ClaudeID(prefix string) string {
	var raw [12]byte
	// crypto/rand.Read never fails on the platforms this builds for.
	_, _ = rand.Read(raw[:])
	return prefix + hex.EncodeToString(raw[:])
}

// CallText is a tool result's text, its text parts joined.
func CallText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// OrEmptyArgs is args, or an empty object where a call named none: a tool's
// input is an object always.
func OrEmptyArgs(args map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	return args
}
