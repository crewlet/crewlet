package reference

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/crewlet/crewlet/internal/enginedocs"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// maxPageBytes is the largest generated text the docs site's build takes.
const maxPageBytes = 1 << 20

// EVERY GENERATED PAGE IS ONE THE SITE'S BUILD TAKES: text within the package
// doc's rules, no marker of its own, and each heading once across the generated
// and the committed parts, since a repeated one renumbers the anchors after it.
//
// Mutation: put `<name>` outside backticks in a catalogue entry, or title a
// generated section as the committed page titles one, and this goes red.
func TestEveryGeneratedPageIsOneTheSiteTakes(t *testing.T) {
	t.Parallel()
	pages := Pages()
	if len(pages) == 0 {
		t.Fatal("no page is registered, so this gate is asserting nothing")
	}
	for _, page := range pages {
		generated, err := Render(page)
		if err != nil {
			t.Fatal(err)
		}
		if err := plain(generated); err != nil {
			t.Errorf("%s: the docs site's build refuses what it renders: %v", page, err)
		}
		if _, marked, err := Find(generated); marked || err != nil {
			t.Errorf("%s renders a reference marker of its own (%v)", page, err)
		}
		body, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "reference", page+".md"))
		if err != nil {
			t.Fatalf("%s has no committed page: %v", page, err)
		}
		seen := map[string]string{}
		for _, anchor := range headings(string(body)) {
			seen[anchor] = "the committed page"
		}
		for _, anchor := range headings(generated) {
			if where := seen[anchor]; where != "" {
				t.Errorf("%s's generated heading #%s is already in %s", page, anchor, where)
			}
			seen[anchor] = "the generated part"
		}
	}
}

// THE CHECK REFUSES WHAT THE SITE REFUSES, and takes what a page is made of:
// without the refusals here, a clean catalogue would prove nothing about it.
func TestPlainRefusesWhatTheSiteRefuses(t *testing.T) {
	t.Parallel()
	const row = "| a | b |\n|---|---|\n"
	for _, tc := range []struct{ name, text, says string }{
		{"nothing", " \n", "empty"},
		{"a byte order mark", "\ufeff\n", "empty"},
		{"too much", strings.Repeat("a", maxPageBytes+1), "over"},
		{"not UTF-8", "a\xffb", "UTF-8"},
		{"a carriage return", "a\r\nb", "control character"},
		{"a byte order mark before text", "\ufeff\n[b]: data:c\n", "control character"},
		{"a tag", row + "| x | <name> |\n", "line 3 holds raw HTML"},
		{"a tag with attributes", "See <a node> here.", "raw HTML"},
		{"a closing tag", "a </b> c", "raw HTML"},
		{"a comment", "a <!-- b --> c", "raw HTML"},
		{"a comment block", "a\n\n<!-- b -->\n", "line 3 holds raw HTML"},
		{"a declaration", "a <!DOCTYPE html> c", "raw HTML"},
		{"an HTML block", "<div>\nx\n</div>\n", "raw HTML"},
		{"an autolink", "See <https://example.com>.", "autolink"},
		{"a mail autolink", "See <a@example.com>.", "autolink"},
		{"an image", "![a](b.png)", "image"},
		{"an image by reference", "![a][b]\n\n[b]: c.png\n", "image"},
		{"a container directive", "a\n:::note\nb\n:::\n", `the directive ":::note"`},
		{"a leaf directive", "::name\n", `the directive "::name"`},
		{"a directive in a list", "- ::name\n", "directive"},
		{"a directive over an underline", "::name\n---\n", "directive"},
		{"a directive under a table", row + "| x | y |\n::name\n", `line 4 is the directive "::name"`},
		{"a diagram", "```mermaid\ngraph\n```\n", "mermaid"},
		{"another language", "~~~go\nx\n~~~\n", "go"},
		{"an open fence", "```\nx\n", "never closes"},
		{"a fence closed with an info string", "```\nx\n``` text\n", "never closes"},
		{"a script link", "[a](javascript:b)", "links to"},
		{"an encoded scheme", "[a](java&#115;cript:b)", "links to"},
		{"a scheme by reference", "[a]\n\n[a]: data:b\n", "links to"},
		{"a scheme nothing links to", "a\n\n[b]: data:b\n", "links to"},
		{"a link to another host", "[a](//example.com)", "links to"},
		{"a link a browser reads as one", `[a](\\\\example.com)`, "links to"},
		{"a footnote", "a[^1]\n\n[^1]: <b>\n", "footnote"},
		{"a footnote of words", "a[^1]\n\n[^1]: two <b> words\n", "footnote"},
		{"a cell too many", row + "| x | y | <z> |\n", "more cells"},
	} {
		if err := plain(tc.text); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: plain = %v, want an error saying %q", tc.name, err, tc.says)
		}
	}
	for _, tc := range []struct{ name, text string }{
		{"a table", row + "| `<name>` | 1 < 2, a `\\|` and \\| |\n"},
		{"links", "[a](b.md#c) [d](https://example.com/e:f) [g](mailto:h@example.com) [i](#j) [k](l?m=n:o)"},
		{"blocks", "## A\n\n- b\n- c\n\n```\n<d>\n```\n\n```text\n::e\n```\n\n    ![f](g)\n"},
		{"colons inside a line", "Runs `ghcr.io/crewlet/crewlet:main`, or crewlet:main and a::b."},
		{"a bare address", "See https://example.com/a."},
	} {
		if err := plain(tc.text); err != nil {
			t.Errorf("%s: plain refuses it: %v", tc.name, err)
		}
	}
}

// plain is the first thing in a generated text the docs site's build refuses,
// under the rules the package doc states, or nil.
func plain(generated string) error {
	switch {
	case blank(generated):
		return errors.New("it is empty")
	case len(generated) > maxPageBytes:
		return fmt.Errorf("it is %d bytes, over the %d the site takes", len(generated), maxPageBytes)
	case !utf8.ValidString(generated):
		return errors.New("it is not UTF-8")
	}
	if at := strings.IndexFunc(generated, func(r rune) bool {
		return r != '\t' && r != '\n' && (r < ' ' || r == 0x7f || r == '\ufeff')
	}); at >= 0 {
		r, _ := utf8.DecodeRuneInString(generated[at:])
		return fmt.Errorf("line %d holds the control character %q", lineAt(generated, at), r)
	}
	fence := ""
	for line := range strings.SplitSeq(generated, "\n") {
		fence = fenceAfter(fence, line)
	}
	if fence != "" {
		return fmt.Errorf("it opens a %q fence it never closes", fence)
	}
	source := []byte(generated)
	return ast.Walk(markdown().Parse(text.NewReader(source)),
		func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
			}
			if says := refused(node, source); says != "" {
				return ast.WalkStop, fmt.Errorf("line %d %s", nodeLine(node, generated), says)
			}
			return ast.WalkContinue, nil
		})
}

// refused is what node holds that a generated text may not, or "".
func refused(node ast.Node, source []byte) string {
	switch node := node.(type) {
	case *ast.RawHTML, *ast.HTMLBlock:
		return "holds raw HTML: put a literal `<…>` in backticks"
	case *ast.AutoLink:
		return fmt.Sprintf("holds the autolink <%s>: put it in backticks, or link words to it",
			node.Label(source))
	case *ast.Image:
		return "holds an image"
	case *ast.FencedCodeBlock:
		if language := node.Language(source); len(language) > 0 && string(language) != "text" {
			return fmt.Sprintf("opens a %q code block: name no language, or text", language)
		}
	case *ast.Link:
		return refusedTarget(node.Destination)
	case *ast.LinkReferenceDefinition:
		if strings.HasPrefix(string(node.Label), "^") {
			return "defines a footnote, which this check reads as a link"
		}
		return refusedTarget(node.Destination)
	case *ast.Paragraph, *ast.TextBlock, *ast.Heading: // a heading by its underline
		for _, line := range node.Lines().Sliced(0, node.Lines().Len()) {
			switch said := string(line.Value(source)); {
			case opensDirective(said):
				return fmt.Sprintf("holds the directive %q", strings.TrimSpace(said))
			case opensFootnote(said):
				return "defines a footnote, which this check reads as prose"
			}
		}
	case *extast.TableRow:
		return refusedRow(node, source)
	}
	return ""
}

var schemeRE = regexp.MustCompile(`^[^/?#:]*:`)

// refusedTarget is why a link's destination is refused, or "". What precedes the
// colon is compared whole, so a scheme a browser would tidy up is none of these.
func refusedTarget(destination []byte) string {
	to := string(util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(destination))))
	scheme := strings.ToLower(schemeRE.FindString(to))
	elsewhere := len(to) > 1 && strings.Trim(to[:2], `/\`) == ""
	if elsewhere || scheme != "" && scheme != "http:" && scheme != "https:" && scheme != "mailto:" {
		return fmt.Sprintf("links to %q: a link is relative, http, https or mailto", to)
	}
	return ""
}

// refusedRow is why a table's row is refused, or "". A row takes in a directive's
// line, and its cells past the header's are dropped here where the site may keep
// them, so what they hold would be judged by nobody.
func refusedRow(row *extast.TableRow, source []byte) string {
	line, _, _ := strings.Cut(string(source[row.Pos():]), "\n")
	if opensDirective(line) {
		return fmt.Sprintf("is the directive %q", strings.TrimSpace(line))
	}
	last := row.LastChild().Lines()
	if last.Len() == 0 {
		return ""
	}
	after := string(source[last.At(0).Stop : row.Pos()+len(line)])
	if rest := strings.TrimPrefix(strings.TrimSpace(after), "|"); rest != "" {
		return fmt.Sprintf("has more cells than its header: %q; write a literal | as \\|", rest)
	}
	return ""
}

// nodeLine is the line node starts on, or its nearest ancestor whose place the
// parser recorded.
func nodeLine(node ast.Node, source string) int {
	for ; node != nil; node = node.Parent() {
		if node.Pos() >= 0 {
			return lineAt(source, node.Pos())
		}
	}
	return 1
}

// lineAt is the line the byte at is on, counted from 1.
func lineAt(source string, at int) int { return strings.Count(source[:at], "\n") + 1 }

// headings is the anchor of every heading of a page.
func headings(page string) []string {
	source := []byte(page)
	var out []string
	_ = ast.Walk(markdown().Parse(text.NewReader(source)),
		func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if heading, ok := node.(*ast.Heading); ok && entering {
				out = append(out, enginedocs.Anchor(string(heading.Lines().Value(source))))
			}
			return ast.WalkContinue, nil
		})
	return out
}
