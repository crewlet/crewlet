package scenario

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Handles is every handle a fixture may use: one per generic role, and owner.
var Handles = []string{"owner", "pm", "designer", "app", "backend", "qa", "sre"}

// Statuses is every item status a timeline may name.
var Statuses = []string{"todo", "in_progress", "in_review", "done", "cancelled"}

// Choices are the options a decision step offers, by id, and ChoiceLabels
// their words.
var (
	Choices      = []string{"take", "hold"}
	ChoiceLabels = map[string]string{"take": "Take it.", "hold": "Hold it."}
)

// PhraseClass is the kind of words a comment carries.
type PhraseClass string

// The classes of words a comment may carry.
const (
	SayAck         PhraseClass = "ack"
	SayStatusNote  PhraseClass = "status_note"
	SayRequest     PhraseClass = "request"
	SayQuestion    PhraseClass = "question"
	SayAnswer      PhraseClass = "answer"
	SaySubstantive PhraseClass = "substantive"
)

// PhraseClasses is every [PhraseClass].
var PhraseClasses = []PhraseClass{SayAck, SayStatusNote, SayRequest, SayQuestion, SayAnswer, SaySubstantive}

// Valid reports whether c is a declared class.
func (c PhraseClass) Valid() bool { return slices.Contains(PhraseClasses, c) }

var phrases = map[PhraseClass][]string{
	SayAck:         {"Noted.", "Understood, nothing further.", "Thanks, no reply needed."},
	SayStatusNote:  {"Still waiting.", "No change since the last check."},
	SayRequest:     {"I need a decision on this."},
	SayQuestion:    {"Which option should we take?"},
	SayAnswer:      {"Take the first option."},
	SaySubstantive: {"Pushed the change.", "Review done.", "Ready for review."},
}

// Phrase renders the n-th words of a class, cycling through its list.
func Phrase(c PhraseClass, n int) string {
	list := phrases[c]
	return list[n%len(list)]
}

var (
	itemKey   = regexp.MustCompile(`^W-[1-9][0-9]*$`)
	changeKey = regexp.MustCompile(`^change-[1-9][0-9]*$`)
	numbered  = regexp.MustCompile(`_[0-9]+$`)
)

// Violation is one string a fixture may not carry, at its JSON path.
type Violation struct {
	File, Path, Value string
}

func (v Violation) String() string { return fmt.Sprintf("%s %s: %q", v.File, v.Path, v.Value) }

// Vocabulary decides whether a fixture may hold value at path; key says the
// value is an object key rather than a string value.
type Vocabulary func(path []string, value string, key bool) bool

// timelineKeys is every object key a timeline file has.
var timelineKeys = []string{"name", "pattern", "seats", "steps", "handle", "kind", "at",
	"actor", "verb", "item", "say", "mentions", "ask", "asks", "answers", "assignee", "status",
	"watcher", "expect", "woken", "recommend", "choose", "on"}

// TimelineVocabulary admits a timeline's own words and nothing else. A name is
// a pattern, optionally numbered, so a file name carries no words either.
func TimelineVocabulary(at []string, value string, key bool) bool {
	if key {
		return slices.Contains(timelineKeys, value)
	}
	if len(at) == 1 && at[0] == "name" {
		return Pattern(numbered.ReplaceAllString(value, "")).Valid()
	}
	return slices.Contains(Handles, value) || itemKey.MatchString(value) ||
		changeKey.MatchString(value) || slices.Contains(Statuses, value) ||
		PhraseClass(value).Valid() || Verb(value).Valid() ||
		SeatKind(value).Valid() || Pattern(value).Valid() || slices.Contains(Choices, value)
}

// documentWords is every string a company document fixture may hold besides
// handles, a cron line and a placeholder id; a new word is added here, in review.
var documentWords = []string{"Example", "Owner", "Team", "team", "PM", "Designer", "App",
	"Backend", "QA", "SRE", "human", "agent", "default", "small", "claude-code", "opus",
	"haiku", "standup", "health-check", "release-window", "post-release",
	"Write the stand-up note.", "Check the service.", "Look for a release to ship.",
	"Check the last release."}

var cronLine = regexp.MustCompile(`^[0-9*/,-]+( [0-9*/,-]+){4}$`)

// placeholderID reports a person's made-up account at an app: acc- and a handle.
func placeholderID(value string) bool {
	handle, ok := strings.CutPrefix(value, "acc-")
	return ok && slices.Contains(Handles, handle)
}

// DocumentVocabulary admits a company document fixture's own words: a key the
// schema names (schemaKeys) or one from the closed list, and values from the
// closed list, the handles, a cron line or a placeholder id.
func DocumentVocabulary(schemaKeys []string) Vocabulary {
	return func(_ []string, value string, key bool) bool {
		if key {
			return slices.Contains(schemaKeys, value) || slices.Contains(documentWords, value)
		}
		return slices.Contains(documentWords, value) || slices.Contains(Handles, value) ||
			cronLine.MatchString(value) || placeholderID(value)
	}
}

// CheckTree walks every .json, .yaml and .yml file under fsys and reports each
// string the vocabulary refuses. An unreadable or undecodable file is an error.
func CheckTree(fsys fs.FS, vocab Vocabulary) ([]Violation, error) {
	var out []Violation
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		ext := path.Ext(name)
		if err != nil || d.IsDir() || !slices.Contains([]string{".json", ".yaml", ".yml"}, ext) {
			return err
		}
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		var doc any
		if ext == ".json" {
			err = json.Unmarshal(raw, &doc)
		} else {
			err = yaml.Unmarshal(raw, &doc)
			if commented(raw) {
				out = append(out, Violation{File: name, Path: "#", Value: "a YAML comment"})
			}
		}
		if err != nil {
			return fmt.Errorf("scenario: decode %s: %w", name, err)
		}
		walk(doc, nil, func(at []string, value string, key bool) {
			if !vocab(at, value, key) {
				out = append(out, Violation{File: name, Path: "/" + strings.Join(at, "/"), Value: value})
			}
		})
		return nil
	})
	return out, err
}

func walk(v any, at []string, visit func([]string, string, bool)) {
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			visit(at, k, true)
			walk(child, append(slices.Clip(at), k), visit)
		}
	case []any:
		for i, child := range v {
			walk(child, append(slices.Clip(at), strconv.Itoa(i)), visit)
		}
	case string:
		visit(at, v, false)
	}
}

// commented reports a YAML document that carries a comment, which holds prose
// no vocabulary can check; a fixture says what it is in its test instead.
func commented(raw []byte) bool {
	var node yaml.Node
	if yaml.Unmarshal(raw, &node) != nil {
		return false
	}
	var walk func(*yaml.Node) bool
	walk = func(n *yaml.Node) bool {
		if n.HeadComment != "" || n.LineComment != "" || n.FootComment != "" {
			return true
		}
		return slices.ContainsFunc(n.Content, walk)
	}
	return walk(&node)
}
