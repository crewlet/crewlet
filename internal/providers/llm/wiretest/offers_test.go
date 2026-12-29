package wiretest

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// NOTHING A REQUEST OFFERS GOES UNNAMED, whatever its API: a provider's own tool,
// which has a type and no name, a group's members, the tools beside the
// conversation, and those another tool's code calls.
//
// Mutation: leave out a nameless entry, the additional_tools item or the tools
// inside another, and its case goes red.
func TestOffersNamesEveryToolARequestStates(t *testing.T) {
	t.Parallel()
	for what, c := range map[string]struct {
		body   string
		inside []Tool
		want   []string
	}{
		"messages": {body: `{"tools":[{"name":"Read","input_schema":{}},{"type":"web_search_20250305","name":"web_search"}]}`,
			want: []string{"Read", "web_search"}},
		"completions": {body: `{"tools":[{"type":"function","function":{"name":"bash"}}]}`, want: []string{"bash"}},
		"responses": {body: `{"input":"hello","tools":[{"type":"web_search"},{"type":"namespace","name":"mcp__crewlet",` +
			`"tools":[{"type":"function","name":"read"}]}]}`, want: []string{"mcp__crewlet/read", "web_search"}},
		"beside the conversation": {body: `{"input":[{"type":"message","role":"user","content":"hello"},{"type":"additional_tools",` +
			`"tools":[{"type":"custom","name":"exec"}]}]}`, inside: []Tool{{Name: "web__run", Through: "exec"}, {Name: "exec"}},
			want: []string{"exec", "exec>web__run"}},
		"gemini": {body: `{"tools":[{"functionDeclarations":[{"name":"read_file"}],"googleSearch":{}},{"codeExecution":{}}]}`,
			want: []string{"codeExecution", "googleSearch", "read_file"}},
		"none": {body: `{}`},
	} {
		var got []string
		for _, tool := range (Request{Body: []byte(c.body), Tools: c.inside}).Offers() {
			name := tool.Name
			if tool.Namespace != "" {
				name = tool.Namespace + "/" + name
			}
			if tool.Through != "" {
				name = tool.Through + ">" + name
			}
			got = append(got, name)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: offers %q, want %q", what, got, c.want)
		}
	}
}

// A PAGE IS FETCHED BY THE TOOL EACH HARNESS NAMES, under the argument that tool
// takes the address in, and a request that offers none is told apart.
func TestFetchCallsTheToolThatReadsAPage(t *testing.T) {
	t.Parallel()
	const page = "https://example.com/"
	for name, argument := range map[string]string{"WebFetch": "url", "web_fetch": "url", "FetchURL": "url", "web_extract": "urls"} {
		call, ok := Request{Tools: []Tool{{Name: "web_search"}, {Name: name,
			Schema: Schema{Properties: map[string]Property{argument: {Type: "string"}}}}}}.Fetch(page)
		if !ok || call.Tool.Name != name || !strings.Contains(fmt.Sprint(call.Args[argument]), page) {
			t.Errorf("%s was called %t with %v", name, ok, call.Args)
		}
	}
	if _, ok := (Request{Tools: []Tool{{Name: "web_search"}}}).Fetch(page); ok {
		t.Error("a search was called for a fetch")
	}
}

// A COMMAND IS LEFT RUNNING AS EACH HARNESS'S SHELL TAKES IT, never by an argument the
// shell does not state, which some refuse the whole call for: and one whose shell has no
// such argument is left by the command itself.
//
// Mutations, each red: ask for the background whether or not the shell states it; leave
// out the `&`; take any `mode` for one that has a call go on by itself; leave a shell's
// own bound on how long its call blocks unread.
func TestLeaveAsksForTheBackgroundAsTheShellTakesIt(t *testing.T) {
	t.Parallel()
	text, flag, number := Property{Type: "string"}, Property{Type: "boolean"}, Property{Type: "integer"}
	modes := func(names ...any) Property { return Property{Type: "string", Enum: names} }
	for name, c := range map[string]struct {
		takes    map[string]Property
		required []string
		want     map[string]any
	}{
		"a flag, and to be told of the end": {
			takes: map[string]Property{"command": text, "background": flag, "notify_on_complete": flag, "workdir": text},
			want:  map[string]any{"command": "serve", "background": true, "notify_on_complete": true}},
		"a flag the call needs words for": {
			takes: map[string]Property{"command": text, "run_in_background": flag, "description": text},
			want:  map[string]any{"command": "serve", "run_in_background": true, "description": "left running"}},
		"a flag every call states": {
			takes: map[string]Property{"command": text, "is_background": flag}, required: []string{"command", "is_background"},
			want: map[string]any{"command": "serve", "is_background": true}},
		"a mode": {
			takes: map[string]Property{"command": text, "mode": modes("sync", "async"), "initial_wait": number},
			want:  map[string]any{"command": "serve", "mode": "async"}},
		"how long the call waits": {
			takes: map[string]Property{"CommandLine": text, "WaitMsBeforeAsync": number, "Cwd": text}, required: []string{"CommandLine"},
			want: map[string]any{"CommandLine": "serve", "WaitMsBeforeAsync": 500}},
		"how soon the call gives way": {
			takes: map[string]Property{"cmd": text, "yield_time_ms": number},
			want:  map[string]any{"cmd": "serve", "yield_time_ms": 500}},
		"how long the call blocks": {
			takes: map[string]Property{"command": text, "description": text, "block_until_ms": number}, required: []string{"command"},
			want: map[string]any{"command": "serve", "description": "left running", "block_until_ms": 500}},
		"nothing": {
			takes: map[string]Property{"command": text, "timeout": number, "mode": modes("raw", "plain")},
			want:  map[string]any{"command": "{ serve; } < /dev/null > /dev/null 2>&1 &"}},
	} {
		shell := Tool{Name: "bash", Schema: Schema{Properties: c.takes, Required: c.required}}
		if got := shell.Leave("serve").Args; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: called with %v, want %v", name, got, c.want)
		}
	}
}
