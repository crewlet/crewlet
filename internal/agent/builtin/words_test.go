package builtin_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/tools/toolschema/toolschematest"
)

// A BUILTIN'S OWN WORDS STAY SHORT, on every surface that serves it: each is in
// every request its reader makes, so a sentence nobody needs is paid for on
// every call the tool takes no part in (package tools, "What a tool's own
// words say").
//
// Mutation: put a paragraph in a tool or an argument, and this names it.
func TestEveryBuiltinsOwnWordsAreShort(t *testing.T) {
	t.Parallel()
	for where, tool := range everyTool(t) {
		if over := toolschematest.Wordy(tool.description, tool.schema); len(over) > 0 {
			t.Errorf("%s: %s", where, strings.Join(over, "; "))
		}
	}
}

// EVERY `asks` READS AS ONE TEXT: that an agent must give it, then whom true and
// false each wake. Each surface words its own ends of a shared sentence, so ends
// written for another join garble what a model reads.
//
// Mutation: begin a surface's words with a capital, or end them with a full
// stop, and this quotes the text.
func TestEverySurfacesAsksReadsAsOneText(t *testing.T) {
	t.Parallel()
	reads := regexp.MustCompile(`^Required of an agent: [^.]+\. true[ ,][^.]*wakes [^.]+\. false, [^.]*wakes [^.]+\.$`)
	var read int
	for where, tool := range everyTool(t) {
		properties, _ := tool.schema["properties"].(map[string]any)
		asks, ok := properties["asks"].(map[string]any)
		if !ok {
			continue
		}
		read++
		if said, _ := asks["description"].(string); !reads.MatchString(said) {
			t.Errorf("%s: `asks` reads %q", where, said)
		}
	}
	if read == 0 {
		t.Fatal("no tool takes `asks`")
	}
}
