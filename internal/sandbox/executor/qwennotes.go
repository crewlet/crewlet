package executor

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// QWEN CODE'S STRUCTURED RECALL WAITS FOR EVERY NOTE'S METADATA, AND ITS DREAM
// WAITS WITH IT. With the recall on, a run whose notes include one without the
// full front matter goes on with the older recall and rewrites up to ten notes a
// scope as its turn ends, and until the project's are all rewritten no dream of
// theirs starts (`migration_pending`, read in 0.28.4's and 0.31.0's bundles). So
// a launch judges the seat's notes as Qwen Code does ([qwenNotesWaiting]), before
// it hands a dream the seat's earlier sessions ([QwenCode.sessionSearch]).
//
// NOTHING SAYS A REWRITE IS UNDER WAY, no lifecycle and no line of the chat file
// (measured), and one the run's end cuts starts anew the next time: a model
// slower than the end would never get one done. So the helper is handed the
// notes that wait and watches the files (qwen_helper.mjs, rewriting).

// qwenTeamNotes and qwenLocalNotes are where team memory and local memory keep
// their notes, under the box's home, in a workspace no repository holds, and
// qwenLocalMeta and qwenLocalBaseline the dream's state while local memory is on
// (measured on 0.28.4 and 0.31.0, testdata/qwen/<release>/memory/places.json).
const (
	qwenTeamNotes     = sandbox.WorkspaceSubdir + "/.qwen/team-memory"
	qwenLocalNotes    = sandbox.WorkspaceSubdir + "/.qwen/memory"
	qwenLocalMeta     = sandbox.WorkspaceSubdir + "/.qwen/meta.json"
	qwenLocalBaseline = sandbox.WorkspaceSubdir + "/.qwen/dream-baseline.json"
)

// qwenProjectNotes and qwenUserNotes are where the run's own memory directory
// holds the project's notes and the user's in the seat's stored set.
const (
	qwenProjectNotes = qwenProjects + "/" + memoryKeyToken + "/memory"
	qwenUserNotes    = qwenMemoryDir + "/memories"
)

// qwenVariableOn reports whether env turns name, one of Qwen Code's memory
// variables, on: "1" is the one value it reads as on.
func qwenVariableOn(env map[string]string, name string) bool { return env[name] == "1" }

// qwenWaiting is the seat's notes structured recall waits for, by their stored
// paths: the project's, which its dream waits for too, and the user's.
type qwenWaiting struct {
	Project []string `json:"project,omitempty"`
	User    []string `json:"user,omitempty"`
}

// qwenNotesWaiting is the notes of memory a run with env is to rewrite: with
// structured recall on, each of the project's and the user's that lacks the
// metadata. The project's are among them the ones local memory left, which count
// while it is off, where with it on they alone do. Each is read as a box whose home
// is at home is given it: a list naming [executorkeep.BoxHome] is no YAML.
func qwenNotesWaiting(memory *sandbox.HarnessMemory, env map[string]string, home string) qwenWaiting {
	if memory == nil || !qwenVariableOn(env, "QWEN_CODE_MEMORY_STRUCTURED_RECALL") {
		return qwenWaiting{}
	}
	project := []string{qwenLocalNotes}
	if !qwenVariableOn(env, "QWEN_CODE_MEMORY_LOCAL") {
		project = append(project, qwenProjectNotes)
	}
	in := func(roots ...string) (waiting []string) {
		for _, f := range memory.Files {
			if slices.ContainsFunc(roots, func(root string) bool {
				rel, ok := strings.CutPrefix(f.Path, root+"/")
				top, _, _ := strings.Cut(rel, "/")
				return ok && strings.HasSuffix(rel, ".md") && path.Base(rel) != "MEMORY.md" &&
					!strings.EqualFold(top, "pinned") && !strings.EqualFold(top, "archive") &&
					qwenRewrites(executorkeep.WithHome(f.Content, home))
			}) {
				waiting = append(waiting, f.Path)
			}
		}
		return waiting
	}
	return qwenWaiting{Project: in(project...), User: in(qwenUserNotes)}
}

// qwenNoteForms is how a note's front matter is told: matter is one that is
// closed, opened one never closed, or closed at once, and noText a plain scalar
// YAML's core schema reads as null, a boolean or a number. yaml.v3's own types
// are not asked: it reads a date and a grouped number as no text either.
type qwenNoteForms struct{ matter, opened, noText *regexp.Regexp }

var qwenNotes = sync.OnceValue(func() qwenNoteForms {
	return qwenNoteForms{
		matter: regexp.MustCompile(`(?s)^---\n(.*?)\n---`),
		opened: regexp.MustCompile(`^[\s\x{FEFF}]*---[^\S\r\n]*(?:\r|\n|$)`),
		noText: regexp.MustCompile(`^(?:~|null|Null|NULL|true|True|TRUE|false|False|FALSE|[-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+|` +
			`[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))?$`),
	}
})

// qwenNoteTypes and qwenNoteCategories are the values a note's `type` and
// `category` may hold.
var (
	qwenNoteTypes      = []string{"user", "feedback", "project", "reference"}
	qwenNoteCategories = []string{"basic_information", "hobbies", "communication_preference", "behavior_habit",
		"project_introduction", "tech_stack", "build_configuration", "dependency_configuration", "ide_configuration",
		"scm_configuration", "environment_configuration", "code_standard", "practice_standard", "testing_standard",
		"comment_standard", "tool_experience", "mcp_experience", "common_pitfall", "important_decision", "task_summary"}
)

// qwenRewrites reports whether Qwen Code rewrites a note of this content for
// its structured recall: one whose front matter is missing or lacks a field,
// never one whose front matter does not read, which it passes over
// (validateStructuredAutoMemoryDocument, held to both releases' own verdicts by
// testdata/qwen/<release>/memory/notes.json).
func qwenRewrites(content string) bool {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	front := qwenNotes().matter.FindStringSubmatch(content)
	if front == nil {
		return !qwenNotes().opened.MatchString(content)
	}
	var doc yaml.Node
	var held map[string]any
	if yaml.Unmarshal([]byte(front[1]), &doc) != nil || len(doc.Content) != 1 ||
		doc.Content[0].Kind != yaml.MappingNode || doc.Decode(&held) != nil {
		return false
	}
	fields := map[string]*yaml.Node{}
	// The comment after a field with no value, which Qwen Code takes for the
	// value (`name: #12 owner`): yaml.v3 hangs it on the key.
	noted := map[string]string{}
	for i := 0; i+1 < len(doc.Content[0].Content); i += 2 {
		key, value := doc.Content[0].Content[i], doc.Content[0].Content[i+1]
		fields[key.Value], noted[key.Value] = value, cmp.Or(value.LineComment, key.LineComment)
	}
	said := func(name string) string {
		n := fields[name]
		if n == nil || n.Kind != yaml.ScalarNode {
			return ""
		}
		if text, ok := qwenNoteText(n); ok {
			return strings.TrimSpace(text)
		}
		if n.Tag == "!!null" {
			return noted[name]
		}
		return n.Value
	}
	// A comment after one of Qwen Code's own words is none of it.
	holds := func(name string, words []string) bool {
		n := fields[name]
		return n != nil && n.Kind == yaml.ScalarNode && slices.Contains(words, strings.TrimSpace(n.Value))
	}
	return said("name") == "" || said("description") == "" ||
		!holds("type", qwenNoteTypes) || !holds("category", qwenNoteCategories) ||
		!qwenDistinct(fields["keywords"], 2, 6, false) || !qwenDistinct(fields["usage_scenarios"], 1, 3, true)
}

// qwenNoteText is n's text where YAML's core schema reads it as text, a comment
// after a plain one a part of it, as Qwen Code takes an unquoted `#` for the
// person's own words (rescueUnquotedHashFields).
func qwenNoteText(n *yaml.Node) (string, bool) {
	if n.Kind != yaml.ScalarNode {
		return "", false
	}
	if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return n.Value, true
	}
	if qwenNotes().noText.MatchString(n.Value) {
		return "", false
	}
	return strings.TrimSpace(n.Value + " " + n.LineComment), true
}

// qwenFieldMax is how many UTF-16 units of a keyword or a usage scenario Qwen
// Code keeps: a longer keyword is none, a longer scenario is cut.
const qwenFieldMax = 64

// qwenDistinct reports whether n lists between least and most texts, each with
// something in it and unlike the others as Qwen Code compares them, a longer one
// cut or refused.
func qwenDistinct(n *yaml.Node, least, most int, cut bool) bool {
	if n == nil || n.Kind != yaml.SequenceNode || len(n.Content) < least || len(n.Content) > most {
		return false
	}
	seen := map[string]bool{}
	for _, item := range n.Content {
		text, ok := qwenNoteText(item)
		units := utf16.Encode([]rune(qwenPlain(text)))
		if !ok || len(units) == 0 || len(units) > qwenFieldMax && !cut {
			return false
		}
		key := strings.ToLower(string(utf16.Decode(units[:min(len(units), qwenFieldMax)])))
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

// qwenPlain is text as Qwen Code compares it: compatibility forms folded,
// control characters and runs of white space one space, format characters gone
// (sanitizeAutoMemoryPromptField).
func qwenPlain(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cc, r):
			return ' '
		case unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, norm.NFKC.String(text))
	return strings.Join(strings.Fields(text), " ")
}
