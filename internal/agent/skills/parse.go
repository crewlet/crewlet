package skills

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/words"
)

// The authoring format: YAML frontmatter, then a markdown body.
//
// The same file shape everything else in the ecosystem uses, so a skill is
// something an operator writes in their editor, commits, and publishes — and
// something they can read back off the page the engine is serving.

// frontmatterPattern splits a leading `---` block from the body.
var frontmatterPattern = regexp.MustCompile(`(?s)\A---\s*\n(.*?\n)---\s*\n?(.*)\z`)

// frontmatter is the declared half of a skill.
//
// Decoded STRICTLY: an unknown key is a typo, and a typo in `requred:` is a
// skill that silently stops being enforced. The knowledge base is edited by
// people, so the typo is the likely case rather than the exotic one.
type frontmatter struct {
	Key      string   `yaml:"key"`
	Title    string   `yaml:"title"`
	Summary  string   `yaml:"summary"`
	Phases   []string `yaml:"phases"`
	Trigger  Trigger  `yaml:"trigger"`
	Required *bool    `yaml:"required"`
}

// Source identifies where a skill was read from, for provenance.
//
// The PAGE and its version are the registry's identity for a skill; the
// backend, the container and the page's own title are what a record of the
// skill being USED names it by, because a page id is only an address inside
// one backend and a reader needs a label for it.
type Source struct {
	PageID  string
	Version string

	Backend   string
	Container string
	Title     string
}

// Parse reads a skill from its authored text.
//
// The REQUIRED flag is a pointer in the frontmatter and resolved here, so
// [RequiredByDefault] is the single source of the default: a file that omits
// the key and a skill constructed directly cannot disagree about what
// omitting it means.
func Parse(text string, from Source) (Skill, error) {
	match := frontmatterPattern.FindStringSubmatch(text)
	if match == nil {
		return Skill{}, fmt.Errorf("skills: missing or malformed YAML frontmatter")
	}

	var fm frontmatter
	decoder := yaml.NewDecoder(strings.NewReader(match[1]))
	decoder.KnownFields(true)
	if err := decoder.Decode(&fm); err != nil {
		return Skill{}, fmt.Errorf("skills: invalid frontmatter: %w", err)
	}

	phases, err := parsePhases(fm.Phases)
	if err != nil {
		return Skill{}, err
	}
	required := RequiredByDefault
	if fm.Required != nil {
		required = *fm.Required
	}
	skill := Skill{
		Key:               strings.TrimSpace(fm.Key),
		Title:             strings.TrimSpace(fm.Title),
		Summary:           strings.TrimSpace(fm.Summary),
		Body:              strings.TrimSpace(match[2]),
		Trigger:           fm.Trigger,
		Phases:            phases,
		Required:          required,
		SourcePageID:      from.PageID,
		SourcePageVersion: from.Version,
		SourceBackend:     from.Backend,
		SourceContainer:   from.Container,
		SourceTitle:       from.Title,
	}
	if err := skill.Validate(); err != nil {
		return Skill{}, err
	}
	return skill, nil
}

// removedSubagentPhase is the phase of the engine's own sub-agents, which the
// harness's replaced: refused by name, since a page that declares it was
// written right and "unknown phase" would read as a misspelling.
const removedSubagentPhase prompts.Phase = "subagent"

// parsePhases turns the declared phase names into the prompt package's own.
//
// A NAME NOBODY RECOGNISES IS AN ERROR rather than a skip: `phases:
// [executed]` would otherwise produce a skill offered in no phase, which
// looks from every angle like a skill nobody wrote.
func parsePhases(names []string) ([]prompts.Phase, error) {
	known := []prompts.Phase{
		prompts.PhaseExecute, prompts.PhaseReview,
	}
	var out []prompts.Phase
	for _, name := range names {
		phase := prompts.Phase(strings.ToLower(strings.TrimSpace(name)))
		if phase == removedSubagentPhase {
			return nil, fmt.Errorf("skills: the phase %q was removed: remove it from phases, because the "+
				"harness's own sub-agents replace it, and they read what their %s run is handed",
				removedSubagentPhase, prompts.PhaseExecute)
		}
		if !slices.Contains(known, phase) {
			return nil, fmt.Errorf("skills: unknown phase %q (want one of %s)",
				name, words.Or(known))
		}
		if !slices.Contains(out, phase) {
			out = append(out, phase)
		}
	}
	return out, nil
}

// FromMarkdown is the authored text of a page that a wiki hands over as Markdown: it
// begins with the frontmatter, or with a code block that holds it, since a wiki
// makes a line of its own out of a `---`. Any other page comes back as it is, and is
// an ordinary one ([IsSkill]).
func FromMarkdown(page string) string {
	page = strings.TrimLeft(strings.ReplaceAll(page, "\r\n", "\n"), "\n \t\ufeff")
	opens, rest, _ := strings.Cut(page, "\n")
	fence := opens[:len(opens)-len(strings.TrimLeft(opens, opens[:min(1, len(opens))]))]
	if len(fence) < 3 || fence[0] != '`' && fence[0] != '~' {
		return page
	}
	var head strings.Builder
	for line := range strings.Lines(rest) {
		rest = rest[len(line):]
		// CLOSED BY AS LONG A FENCE as opened it, as Markdown has it.
		if end := strings.TrimSpace(line); len(end) >= len(fence) && strings.Trim(end, fence[:1]) == "" {
			block := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(head.String()), "---"), "---"))
			return "---\n" + block + "\n---\n" + rest
		}
		head.WriteString(line)
	}
	return page
}

// IsSkill reports whether text is a skill page at all.
//
// Half the ADMISSION TEST every reader shares (see [AdmitPage]): a container holds
// ordinary pages beside its skills, and a page with no frontmatter — or with
// frontmatter that names no trigger — is one of those rather than a broken
// skill. Distinguishing them is what keeps a project's home page from
// producing a decode failure on every walk.
func IsSkill(text string) bool {
	match := frontmatterPattern.FindStringSubmatch(text)
	if match == nil {
		return false
	}
	var probe struct {
		Trigger *Trigger `yaml:"trigger"`
	}
	if err := yaml.Unmarshal([]byte(match[1]), &probe); err != nil {
		return false
	}
	return probe.Trigger != nil
}
