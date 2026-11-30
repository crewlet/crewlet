package evals

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Phrase is text a says or shows entry looks for, ignoring case: one string,
// or a list of alternatives any one of which passes. A list is for the same
// claim worded another way by a live model, never for a weaker claim.
type Phrase []string

// UnmarshalYAML reads a string or a list of strings.
func (p *Phrase) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		*p = Phrase{n.Value}
		return nil
	case yaml.SequenceNode:
		var alternatives []string
		if err := n.Decode(&alternatives); err != nil {
			return err
		}
		*p = alternatives
		return nil
	}
	return fmt.Errorf("line %d: a phrase is a string, or a list of strings any one of which passes", n.Line)
}

// in reports whether any alternative is in text, which the caller lowercased.
func (p Phrase) in(text string) bool {
	for _, s := range p {
		if strings.Contains(text, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

// String is the phrase as a failure names it: quoted, alternatives joined by
// "or".
func (p Phrase) String() string {
	quoted := make([]string, len(p))
	for i, s := range p {
		quoted[i] = strconv.Quote(s)
	}
	return strings.Join(quoted, " or ")
}
