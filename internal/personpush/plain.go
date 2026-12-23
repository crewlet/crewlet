package personpush

import (
	"strings"
	"sync"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/crewlet/crewlet/internal/textcut"
)

// maxSourceBytes is how much of a text is read for a notification's words:
// eight times what one shows, so what its markup drops never leaves it short.
const maxSourceBytes = 4 << 10

// markdown is the grammar every body and comment is written in. Built at first
// use, so a program that tells nobody pays nothing for it at start.
var markdown = sync.OnceValue(func() parser.Parser {
	return goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()
})

// plain is a Markdown text as one line of the words it renders to, the rule the
// dashboard's own `plainText` draws one by: a link is its label, an image its
// alt text, code and HTML are what was written, a task item keeps its box, and a
// callout's mark says nothing.
func plain(source string) string {
	doc, src := parse(source)
	return wordsOf(doc, src)
}

// opening is the first of a Markdown text's blocks that says anything, as
// [plain] says it: the line a question opens with.
func opening(source string) string {
	doc, src := parse(source)
	for block := doc.FirstChild(); block != nil; block = block.NextSibling() {
		if said := wordsOf(block, src); said != "" {
			return said
		}
	}
	return ""
}

func parse(source string) (ast.Node, []byte) {
	src := []byte(textcut.Bytes(source, maxSourceBytes))
	return markdown().Parse(text.NewReader(src)), src
}

// wordsOf is what n's words render to, every run of space one.
func wordsOf(n ast.Node, src []byte) string {
	var out strings.Builder
	marked := 0 // where the last callout's mark ends in src
	// The walk's own error is the callback's, which returns none.
	_ = ast.Walk(n, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if n.Type() != ast.TypeInline {
				out.WriteByte(' ')
			}
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Blockquote:
			marked = max(marked, calloutMark(n, src))
		case *ast.Text:
			if n.Segment.Stop <= marked {
				return ast.WalkContinue, nil
			}
			// CODE IS SAID AS WRITTEN; anywhere else a backslash stands for
			// the mark it takes the meaning from.
			if n.Parent().Kind() == ast.KindCodeSpan {
				out.Write(n.Value(src))
			} else {
				out.Write(util.UnescapePunctuations(n.Value(src)))
			}
			if n.SoftLineBreak() || n.HardLineBreak() {
				out.WriteByte(' ')
			}
		case *ast.String:
			out.Write(n.Value)
		case *ast.AutoLink:
			out.Write(n.Label(src))
		case *ast.RawHTML:
			for i := range n.Segments.Len() {
				segment := n.Segments.At(i)
				out.Write(segment.Value(src))
			}
		case *ast.HTMLBlock:
			writeLines(&out, n.Lines(), src)
			if n.HasClosure() {
				out.Write(n.ClosureLine.Value(src))
			}
		case *ast.CodeBlock, *ast.FencedCodeBlock:
			writeLines(&out, n.Lines(), src)
		case *extast.TaskCheckBox:
			if n.IsChecked {
				out.WriteString("[x] ")
			} else {
				out.WriteString("[ ] ")
			}
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(out.String()), " ")
}

func writeLines(out *strings.Builder, lines *text.Segments, src []byte) {
	for i := range lines.Len() {
		line := lines.At(i)
		out.Write(line.Value(src))
	}
}

// calloutMark is where the line that makes quote a callout (`[!NOTE]` alone on
// its first line) ends in src, 0 for a plain quote.
func calloutMark(quote *ast.Blockquote, src []byte) int {
	first, ok := quote.FirstChild().(*ast.Paragraph)
	if !ok || first.Lines().Len() == 0 {
		return 0
	}
	line := first.Lines().At(0)
	mark := strings.ToUpper(strings.TrimSpace(string(line.Value(src))))
	switch mark {
	case "[!NOTE]", "[!TIP]", "[!IMPORTANT]", "[!WARNING]", "[!CAUTION]":
		return line.Stop
	}
	return 0
}
