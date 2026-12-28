package confluence

import (
	"html"
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/knowledge"
)

// The skill-page wire format.
//
// A skill page leads with a code block holding the YAML frontmatter, then the
// markdown body. Confluence writes a code block TWO ways and both must decode:
//
//  1. `<ac:structured-macro ac:name="code">` with an `<ac:plain-text-body>`
//     CDATA section, from the editor.
//  2. A plain `<pre><code>` block, from an importer or an API writer.
//
// A decoder that knew one would silently miss every page authored the other
// way, indistinguishable from an ordinary page: seats run without that
// guidance.

// The two shapes of a code block, each compiled at first use: a hook the
// engine's binary runs for every push reads no page, and a pattern compiled
// at init is paid for there (cmd/crewlet's TestTheHookPaysLittleForTheEnginesInit).
var (
	// codeMacro matches Confluence's own code block, CDATA and all.
	codeMacro = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(
			`(?is)\A\s*<ac:structured-macro[^>]*ac:name="code".*?` +
				`<ac:plain-text-body>\s*(?:<!\[CDATA\[)?(.*?)(?:\]\]>)?\s*</ac:plain-text-body>.*?` +
				`</ac:structured-macro>`)
	})

	// preCode matches a plain XHTML code block, tolerant of attributes.
	preCode = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(
			`(?is)\A\s*<pre\b[^>]*>\s*(?:<code\b[^>]*>)?(.*?)(?:</code>)?\s*</pre>`)
	})
)

// splitEnd is how `]]>` stands in a CDATA section, which it would end: over two of them.
const splitEnd = "]]]]><![CDATA[>"

// DecodeSkillPage turns a page's storage format into the authored skill
// text: the frontmatter, then the flattened body.
//
// The SAME SHAPE the skill parser reads from a file, so a page and a file
// cannot diverge in what they mean.
//
// Empty when the page carries no leading code block, which is how an
// ORDINARY page in the same space is recognised — a space home page or an
// operator's notes is not a broken skill, and reporting it as one would fill
// the log with findings nobody can act on.
func DecodeSkillPage(storage string) string {
	frontmatter, rest := leadingCode(storage)
	if frontmatter == "" {
		return ""
	}
	// FENCED, because that is what "the same shape the skill parser reads
	// from a file" means: the parser splits on a leading `---` block, so
	// text without the delimiters is not a skill at all — it is an
	// ordinary page — and every skill page in the space would be admitted
	// as prose with nothing reporting it. The other backend's decode has
	// always fenced; this one did not, and the tool-skill catalogue of a
	// Confluence-backed company was empty because of it.
	return "---\n" + frontmatter + "\n---\n" + Flatten(rest)
}

// leadingCode splits a page into its leading code block and what follows.
func leadingCode(storage string) (string, string) {
	for _, pattern := range []*regexp.Regexp{codeMacro(), preCode()} {
		if loc := pattern.FindStringSubmatchIndex(storage); loc != nil {
			block := strings.ReplaceAll(storage[loc[2]:loc[3]], splitEnd, "]]>")
			block = strings.TrimSpace(html.UnescapeString(block))
			if block == "" {
				continue
			}
			return block, storage[loc[1]:]
		}
	}
	return "", storage
}

// StorageOf renders a page's Markdown as storage format.
//
// A TOOL SKILL'S HEAD goes into the macro form, whether it stands in a code
// block or bare: that is what the editor produces, so a page saved by a person
// comes back the same, and [DecodeSkillPage] reads it back. What follows it is
// rendered as any page's text is.
func StorageOf(markdown string) (string, error) {
	authored := skills.FromMarkdown(markdown)
	if !skills.IsSkill(authored) {
		return knowledge.RenderMarkdown(markdown)
	}
	parts := knowledge.FrontmatterPattern.FindStringSubmatch(authored)
	body, err := knowledge.RenderMarkdown(parts[2])
	if err != nil {
		return "", err
	}
	return `<ac:structured-macro ac:name="code">` +
		`<ac:parameter ac:name="language">yaml</ac:parameter>` +
		`<ac:plain-text-body><![CDATA[` + strings.ReplaceAll(strings.TrimSpace(parts[1]), "]]>", splitEnd) +
		`]]></ac:plain-text-body></ac:structured-macro>` + body, nil
}
