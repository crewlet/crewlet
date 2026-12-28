package wiretest

import (
	"fmt"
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
