// Package wiretest is a model provider's HTTP API for a case that starts a REAL
// harness: one server speaking each API the harnesses ask their model over, its
// model a function of the request. No vendor is asked and no key is needed, so
// a case can hold a harness's own binary to what this build reads of it.
//
// ONE SHAPE WHATEVER THE API ([Request], [Reply]), so a case scripts its model
// once for every harness. A call is made of the tools the request itself offers
// ([Tool.Run]), never of a list kept here: a release that renames its shell's
// arguments is asked by the new name, and only one with no shell at all fails
// the case.
//
// It answers what the harnesses ask beside their model too: the list of models,
// a count of tokens. Anything else is refused and named ([Server.Refused]), so a
// release asking for something new says so.
package wiretest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// API is one of the APIs a harness asks its model over.
type API string

const (
	// Messages is Anthropic's Messages.
	Messages API = "messages"
	// Responses is OpenAI's Responses.
	Responses API = "responses"
	// Completions is chat completions, which most other providers serve.
	Completions API = "completions"
	// Gemini is Google's generateContent.
	Gemini API = "gemini"
)

// Request is one model request as its API's body stated it.
type Request struct {
	API   API
	Model string
	// System is its system prompt, wherever its API carries one.
	System string
	// Prompts, Answers and Results are what the person's side said, what the
	// model answered in words, and what its calls brought back, "" too, each in order.
	Prompts, Answers, Results []string
	// Failed is how many of Results are marked an error, as only Messages marks one.
	Failed int
	// worked is how many of Results came before each of Prompts.
	worked []int
	// Tools is what the request offers.
	Tools []Tool
	// Body is the request as sent.
	Body []byte
}

// Prompted reports whether the person's side of the conversation says words.
func (r Request) Prompted(words string) bool { return says(r.Prompts, words) }

// Answered reports whether the model said words earlier in the conversation.
func (r Request) Answered(words string) bool { return says(r.Answers, words) }

// Brought reports whether a call's result says words.
func (r Request) Brought(words string) bool { return says(r.Results, words) }

// Since is how many of its Results came after the first prompt that says words: one whose
// conversation goes on from another's holds that one's before it. All, where none says them.
func (r Request) Since(words string) int {
	for i, text := range r.Prompts {
		if strings.Contains(text, words) {
			return len(r.Results) - r.worked[i]
		}
	}
	return len(r.Results)
}

// Holds reports whether the request holds words anywhere, wherever its harness
// put them: words JSON writes as they are.
func (r Request) Holds(words string) bool { return bytes.Contains(r.Body, []byte(words)) }

func says(texts []string, words string) bool {
	return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, words) })
}

// ServerTool is a call of the MCP server's tool name with args, as the request
// offers it: a tool of its own, whose name ends in name since a harness writes
// the server's before it, or the one tool that calls any server's; false for
// neither.
func (r Request) ServerTool(server, name string, args map[string]any) (Call, bool) {
	if i := slices.IndexFunc(r.Tools, func(t Tool) bool { return strings.HasSuffix(t.Name, name) }); i >= 0 {
		return r.Tools[i].Call(args), true
	}
	i := slices.IndexFunc(r.Tools, func(t Tool) bool { return plain(t.Name) == "callmcptool" })
	if i < 0 {
		return Call{}, false
	}
	return r.Tools[i].with(func(argument string) (any, bool) {
		switch argument {
		case "server", "servername":
			return server, true
		case "tool", "toolname":
			return name, true
		case "arguments", "args":
			return args, true
		}
		return nil, false
	}), true
}

// Shell is the request's tool that runs a command, false where it offers none.
func (r Request) Shell() (Tool, bool) {
	for _, name := range shells {
		if i := slices.IndexFunc(r.Tools, func(t Tool) bool { return strings.EqualFold(t.Name, name) }); i >= 0 {
			return r.Tools[i], true
		}
	}
	return Tool{}, false
}

// shells is what the harnesses name the tool that runs a command, the likelier
// first where one offers two.
var shells = []string{"exec_command", "bash", "shell", "run_shell_command", "terminal", "run_command", "shell_command"}

// Fetch is a call of the request's tool that reads a web page, of the one at
// address, false where it offers none.
func (r Request) Fetch(address string) (Call, bool) {
	i := slices.IndexFunc(r.Tools, func(t Tool) bool { return slices.Contains(fetches, plain(t.Name)) })
	if i < 0 {
		return Call{}, false
	}
	return r.Tools[i].with(func(argument string) (any, bool) {
		switch argument {
		case "url":
			return address, true
		case "urls":
			return []any{address}, true
		case "prompt", "question", "objective":
			return "What does the page say?", true
		case "format":
			return "text", true
		}
		return nil, false
	}), true
}

// fetches is what the harnesses name the tool that reads a web page.
var fetches = []string{"webfetch", "fetchurl", "webextract"}

// Tool is one tool a request offers.
type Tool struct {
	// Name is the tool's own, and Namespace the group it is offered in, where
	// its API has groups.
	Name, Namespace string
	// Schema is the JSON schema of its arguments.
	Schema Schema
	// Through is the tool whose code calls this one, for a harness that hands
	// its model one tool that runs JavaScript and every other inside it, as
	// Codex does most of its own models.
	Through string
}

// Schema is what a call's arguments are built from.
type Schema struct {
	Properties map[string]Property `json:"properties"`
	Required   []string            `json:"required"`
}

// Property is one argument a tool takes.
type Property struct {
	Type any      `json:"type"`
	Enum []any    `json:"enum"`
	Of   []Schema `json:"anyOf"`
}

// Whole is t under its whole name, its group's before its own: how a model names
// an MCP server's tool over an API whose calls state no group (Meta's).
func (t Tool) Whole() Tool {
	if t.Namespace != "" {
		t.Name, t.Namespace = t.Namespace+"__"+t.Name, ""
	}
	return t
}

// Run is a call of t to run command, under the argument that takes one.
func (t Tool) Run(command string) Call {
	return t.with(func(argument string) (any, bool) {
		switch argument {
		case "command", "cmd", "commandline":
			return command, true
		}
		return nil, false
	})
}

// Leave is a call of t, a shell, that leaves command running beside its caller, to be
// told of its end where t takes that too: by whatever argument t has for it, and by an
// `&` where it has none, the output closed, which the call would else wait for.
func (t Tool) Leave(command string) Call {
	left := map[string]any{} // by the argument's plain name
	for name, property := range t.Schema.Properties {
		switch argument := plain(name); argument {
		case "background", "runinbackground", "isbackground":
			left[argument] = true
		case "waitmsbeforeasync", "yieldtimems", "blockuntilms":
			left[argument] = 500
		case "mode":
			if slices.Contains(property.Enum, any("async")) {
				left[argument] = "async"
			}
		}
	}
	if len(left) == 0 {
		command = "{ " + command + "; } < /dev/null > /dev/null 2>&1 &"
	}
	left["command"], left["cmd"], left["commandline"] = command, command, command
	left["notifyoncomplete"], left["description"] = true, "left running"
	return t.with(func(argument string) (any, bool) {
		value, ok := left[argument]
		return value, ok
	})
}

// with is a call of t with the value given has for each argument, by the
// argument's plain name, and each other one t requires at its type's plainest.
func (t Tool) with(given func(argument string) (any, bool)) Call {
	args := map[string]any{}
	for name, property := range t.Schema.Properties {
		if value, ok := given(plain(name)); ok {
			args[name] = property.taking(value)
		} else if slices.Contains(t.Schema.Required, name) {
			args[name] = property.plainest()
		}
	}
	return t.Call(args)
}

// plain is a name with its case and its underscores gone, which is where one
// harness's spelling of it differs from another's.
func plain(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", "")) }

// Call is a call of t with args.
func (t Tool) Call(args map[string]any) Call { return Call{Tool: t, Args: args} }

// kind is the type p states, the first of several.
func (p Property) kind() string {
	kind, _ := p.Type.(string)
	if kinds, ok := p.Type.([]any); ok && len(kinds) > 0 {
		kind, _ = kinds[0].(string)
	}
	return strings.ToLower(kind)
}

// taking is value as p takes it: an object where p takes only a string is its
// JSON.
func (p Property) taking(value any) any {
	if args, ok := value.(map[string]any); ok && p.kind() == "string" {
		return Call{Args: args}.arguments()
	}
	return value
}

// plainest is a value p takes: the first it lists, else its type's zero.
func (p Property) plainest() any {
	if len(p.Enum) > 0 {
		return p.Enum[0]
	}
	switch p.kind() {
	case "boolean":
		return false
	case "integer", "number":
		return 1
	case "array":
		return []any{}
	case "object":
		return map[string]any{}
	}
	return "x"
}

// Call is one tool call the model asks.
type Call struct {
	Tool Tool
	Args map[string]any
}

// Reply is what the model answers: calls, or words where it makes none.
type Reply struct {
	Text  string
	Calls []Call
	// In and Out are the tokens the reply says the request took and it wrote.
	In, Out int
	// Refused, where it states a status, is what the provider answers instead.
	Refused Refusal
	// Broken is a reply that begins and whose connection then drops, before it
	// says what it took: its provider may have billed it, and no client can tell.
	Broken bool
	// Cut is a reply that ends at its length limit, as its API says it.
	Cut bool
	// Late is how long the provider takes over the reply, and Until holds it back before
	// that until it returns, handed its client's context: none is given where its client
	// goes first ([Asked.Gone]). Other requests are answered meanwhile.
	Late  time.Duration
	Until func(context.Context)
}

// Refusal is a provider refusing a request: the status, and the body as sent.
// It says too that asking again is no use, which most vendors' clients heed.
type Refusal struct {
	Status int
	Body   string
}

// Asked is one model request with the reply it was given.
type Asked struct {
	Request Request
	Reply   Reply
	// Gone says its client went before a late reply was given.
	Gone bool
}

// Server is a stand-in serving until its case ends.
type Server struct {
	// URL is the server's, with no path: each API is at the path its vendor
	// serves it at, under any prefix.
	URL string

	model string
	reply func(Request) Reply

	mu      sync.Mutex
	asked   []Asked
	refused []string
	calls   int
}

// Serve starts a stand-in that lists the one model model, which a harness may
// look its own up in, and answers a request for any with reply, called for one
// request at a time in the order they came.
func Serve(t testing.TB, model string, reply func(Request) Reply) *Server {
	t.Helper()
	s := &Server{model: model, reply: reply}
	served := httptest.NewServer(s)
	t.Cleanup(served.Close)
	s.URL = served.URL
	return s
}

// Asked is every model request answered so far.
func (s *Server) Asked() []Asked {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// Refused is each request the server has no answer for, its method and path.
func (s *Server) Refused() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.refused)
}

// answer is the model's reply to r, kept beside it, once its time is over; false where
// its client, whose request ctx is, went first.
func (s *Server) answer(ctx context.Context, r Request) (Reply, bool) {
	s.mu.Lock()
	reply, n := s.reply(r), len(s.asked)
	s.asked = append(s.asked, Asked{Request: r, Reply: reply})
	s.mu.Unlock()
	if reply.Late == 0 && reply.Until == nil {
		return reply, true
	}
	if reply.Until != nil {
		reply.Until(ctx)
	}
	late := time.NewTimer(reply.Late) //fixedwait:simulated a provider slow over its reply
	defer late.Stop()
	select {
	case <-late.C:
	case <-ctx.Done():
	}
	if ctx.Err() == nil {
		return reply, true
	}
	s.mu.Lock()
	s.asked[n].Gone = true
	s.mu.Unlock()
	return reply, false
}

// refuse answers a request the server knows nothing of. One for a WebSocket is
// told the server speaks HTTP alone: Codex asks its own provider for one first,
// and answered 404 it asks six times more, for 7 s, before it falls back.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		w.WriteHeader(http.StatusUpgradeRequired)
		return
	}
	s.mu.Lock()
	s.refused = append(s.refused, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	writeJSON(w, http.StatusNotFound, object{"error": object{"type": "not_found_error",
		"message": "the stand-in serves no " + r.URL.Path}})
}

// nextCall numbers a call, so every id in a conversation is its own.
func (s *Server) nextCall() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.calls
}

// object is a JSON object as a reply writes it.
type object = map[string]any

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
