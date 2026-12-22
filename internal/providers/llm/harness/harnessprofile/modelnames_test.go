package harnessprofile

import (
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

// aModel is a vendor's model: a family's name that is nothing else, or a name
// with its version.
var aModel = regexp.MustCompile(`(?i)opus|sonnet|haiku|fable|` +
	`\b(claude|codex|deepseek|gemini|glm|gpt|grok|hermes|kimi|llama|minimax|mistral|muse|o|qwen)(-[a-z]+)*-?[0-9]`)

// NO PROFILE NAMES A MODEL (the package doc says why): a value that does is a
// list that is wrong from the vendor's next release. A comment may name the
// model a fact was measured on.
//
// Mutation: list an alias, one model's levels, limit or variable again: red.
func TestNoProfileNamesAModel(t *testing.T) {
	t.Parallel()
	var table yaml.Node
	if err := yaml.Unmarshal(profilesYAML, &table); err != nil {
		t.Fatal(err)
	}
	read := 0
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode {
			read++
			if named := aModel.FindString(n.Value); named != "" {
				t.Errorf("profiles.yaml:%d names a model, %q in %q: ask the harness for it, or read the name the "+
					"vendor wrote", n.Line, named, n.Value)
			}
		}
		for _, inner := range n.Content {
			walk(inner)
		}
	}
	walk(&table)
	if read == 0 {
		t.Fatal("no value of profiles.yaml was read")
	}
}
