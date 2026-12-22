package executor

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// QWEN CODE'S STRUCTURED RECALL WAITS FOR EVERY NOTE'S METADATA, AND ITS DREAM
// WAITS WITH IT. With the recall on, a run whose notes include one without the
// full front matter goes on with the older recall and rewrites up to ten notes a
// scope as its turn ends, and until the project's are all rewritten no dream of
// theirs starts (`migration_pending`, read in 0.28.4's and 0.31.0's bundles). So
// a launch judges the seat's notes as Qwen Code does, before it hands a dream
// the seat's earlier sessions ([QwenCode.sessionSearch]).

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

// qwenProjectNotes is where the run's own memory directory holds the project's
// notes in the seat's stored set.
const qwenProjectNotes = qwenProjects + "/" + memoryKeyToken + "/memory"

// qwenVariableOn reports whether env turns name, one of Qwen Code's memory
// variables, on: "1" is the one value it reads as on.
func qwenVariableOn(env map[string]string, name string) bool { return env[name] == "1" }

// qwenDreamWaits reports whether the project's dream waits in a run with env for
// a note of memory to be rewritten: structured recall is on and one of the
// project's notes lacks the metadata, among them the ones local memory left,
// which count while it is off, where with it on they alone do.
func qwenDreamWaits(memory *sandbox.HarnessMemory, env map[string]string) bool {
	if !qwenVariableOn(env, "QWEN_CODE_MEMORY_STRUCTURED_RECALL") {
		return false
	}
	roots := []string{qwenLocalNotes}
	if !qwenVariableOn(env, "QWEN_CODE_MEMORY_LOCAL") {
		roots = append(roots, qwenProjectNotes)
	}
	return slices.ContainsFunc(memory.Files, func(f sandbox.HarnessMemoryFile) bool {
		return slices.ContainsFunc(roots, func(root string) bool {
			rel, ok := strings.CutPrefix(f.Path, root+"/")
			top, _, _ := strings.Cut(rel, "/")
			return ok && strings.HasSuffix(rel, ".md") && path.Base(rel) != "MEMORY.md" &&
				!strings.EqualFold(top, "pinned") && !strings.EqualFold(top, "archive") && qwenRewrites(f.Content)
		})
	})
}

var (
	qwenFrontMatter = regexp.MustCompile(`(?s)^---\n(.*?)\n---`)
	// qwenOpened is front matter opened and never closed, or closed at once.
	qwenOpened = regexp.MustCompile(`^[\s\x{FEFF}]*---[^\S\r\n]*(?:\r|\n|$)`)
	// qwenNoText is a plain scalar YAML's core schema reads as null, a boolean or
	// a number, where yaml.v3 also reads a date and a grouped number as none.
	qwenNoText = regexp.MustCompile(`^(?:~|null|Null|NULL|true|True|TRUE|false|False|FALSE|[-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+|` +
		`[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))?$`)
)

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
	front := qwenFrontMatter.FindStringSubmatch(content)
	if front == nil {
		return !qwenOpened.MatchString(content)
	}
	var doc yaml.Node
	var held map[string]any
	if yaml.Unmarshal([]byte(front[1]), &doc) != nil || len(doc.Content) != 1 ||
		doc.Content[0].Kind != yaml.MappingNode || doc.Decode(&held) != nil {
		return false
	}
	fields := map[string]*yaml.Node{}
	for i := 0; i+1 < len(doc.Content[0].Content); i += 2 {
		fields[doc.Content[0].Content[i].Value] = doc.Content[0].Content[i+1]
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
			return ""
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
	if n.Value == "" {
		return n.LineComment, n.LineComment != ""
	}
	if qwenNoText.MatchString(n.Value) {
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
