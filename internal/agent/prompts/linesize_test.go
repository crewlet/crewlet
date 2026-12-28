package prompts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// lineBound is the most characters of its own words a line the engine writes a
// model may hold, what a tool's description may (ADR-3412).
const lineBound = 400

// speakers are the packages whose every string a model may read. Elsewhere a file
// is read where it is named prompt*.go or builds a notification's prompt.
var speakers = []string{"internal/accessreview", "internal/advisor/modelpass", "internal/agent/prefetch",
	"internal/agent/prompts", "internal/agent/runner", "internal/agent/turn", "internal/capability",
	"internal/emailwake", "internal/events/types", "internal/harnessprompt", "internal/notify"}

// wakePrompt is a notification source's prompt being built ([notify.Prompt]).
var wakePrompt = regexp.MustCompile(`\) Build\(\w* ?(notify\.)?Inbound, \w* ?(notify\.)?Parties\) string`)

// EVERY LINE THE ENGINE WRITES A MODEL IS SHORT: in a standing prompt, a brief, a
// notification or a correction, no line holds more than lineBound characters of the
// engine's own, whatever values stand between them. A rule that needs more is two,
// or argues for itself. How many lines a prompt has is its own budget's
// (budget_test.go, internal/assistant).
//
// Mutation, red: say callContract's opening twice, or the atlas's task, whose file
// is read only for the prompt it builds.
func TestEveryLineTheEngineWritesAModelIsShort(t *testing.T) {
	t.Parallel()
	root, read := sourcetree.Root(t), map[string]int{}
	if err := sourcetree.Walk(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		if !slices.Contains(speakers, dir) && !strings.HasPrefix(d.Name(), "prompt") && !wakePrompt.Match(source) {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ownWords(file, func(at token.Pos, text string) {
			for line := range strings.SplitSeq(text, "\n") {
				read[dir]++
				if n := utf8.RuneCountInString(line); n > lineBound {
					t.Errorf("%s: one line holds %d characters of the engine's own, and may hold %d:\n%s",
						fset.Position(at), n, lineBound, line)
				}
			}
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range append(slices.Clone(speakers), "internal/assistant", "internal/atlaswake", "internal/gitlab") {
		if read[dir] == 0 {
			t.Errorf("no string of %s was read", dir)
		}
	}
}

// ownWords calls said with the words of each string expression under n: a sum is
// one, the values between its literals left out, and what a call in it is handed
// is an expression of its own.
func ownWords(n ast.Node, said func(at token.Pos, text string)) {
	ast.Inspect(n, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		var text strings.Builder
		var values []ast.Expr
		if !literals(e, &text, &values) {
			return true
		}
		said(e.Pos(), text.String())
		for _, v := range values {
			ownWords(v, said)
		}
		return false
	})
}

// literals writes e's own words to text and its other operands to values, or
// answers false for an expression that is neither a string literal nor a sum.
func literals(e ast.Expr, text *strings.Builder, values *[]ast.Expr) bool {
	switch e := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		if e.Kind != token.STRING || err != nil {
			return false
		}
		text.WriteString(s)
		return true
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return false
		}
		for _, side := range []ast.Expr{e.X, e.Y} {
			if !literals(side, text, values) {
				*values = append(*values, side)
			}
		}
		return true
	case *ast.ParenExpr:
		return literals(e.X, text, values)
	}
	return false
}
