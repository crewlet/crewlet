package module

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

const (
	reference = "docs/reference/module-format.md"
	guide     = "docs/guides/writing-an-integration.md"
)

// TestTheReferenceHasEveryKey holds the page for authors to the reader, both ways: each key
// that a file may have stands in it, and each that a table of it has is one the reader knows.
// Mutations: a key added to the reader alone; one left in the page after it went.
func TestTheReferenceHasEveryKey(t *testing.T) {
	t.Parallel()
	page := docsPage(t, reference)
	read := keysRead(t)
	if len(read) < 150 {
		t.Fatalf("only %d keys were found in the reader, so this looks at the wrong thing", len(read))
	}
	for _, key := range read {
		if !strings.Contains(page, "`"+key+"`") {
			t.Errorf("%s doesn't have the key %q", reference, key)
		}
	}
	tables := 0
	for table := range strings.SplitSeq(page, "\n\n") {
		if !strings.HasPrefix(table, "| Key |") {
			continue
		}
		tables++
		for _, row := range strings.Split(table, "\n")[2:] {
			for _, key := range backticked().FindAllStringSubmatch(strings.Split(row, "|")[1], -1) {
				if !slices.Contains(read, key[1]) {
					t.Errorf("%s has the key %q, which no part of a file has", reference, key[1])
				}
			}
		}
	}
	if tables < 30 {
		t.Errorf("only %d tables of keys were found", tables)
	}
}

// TestTheReferenceHasEveryWord holds the page to each closed set of words that a key takes.
func TestTheReferenceHasEveryWord(t *testing.T) {
	t.Parallel()
	page := docsPage(t, reference)
	for what, words := range map[string][]string{
		"categories":        texts(Categories),
		"kinds of setting":  texts(SettingKinds),
		"units":             texts([]Units{UnitsProject, UnitsSpace}),
		"languages":         texts(Languages),
		"what is made":      texts(Makes),
		"changes":           Changes,
		"verbs":             Verbs,
		"methods":           methods,
		"algorithms":        texts(Algorithms),
		"hashes":            texts(Hashes),
		"kinds of proof":    texts(ProofKinds),
		"addresses":         texts(Addresses),
		"states":            texts(SettledStates),
		"kinds of argument": texts(ArgKinds),
		"reasons to ask":    texts(Asks),
		"capabilities":      texts(atlas.Capabilities),
		"names to own":      texts(ownable),
		"signs of a client": {SignInHeader, SignInForm},
		"who does it":       texts(Bys),
		"company uses":      texts(CompanyUses),
	} {
		for _, word := range words {
			if !strings.Contains(page, "`"+word+"`") {
				t.Errorf("%s doesn't have %q, one of the %s", reference, word, what)
			}
		}
	}
}

// TestTheGuidesExamplesAreModules holds each file that the guide calls a whole module to the
// reader, and to what the guide says of it.
func TestTheGuidesExamplesAreModules(t *testing.T) {
	t.Parallel()
	found := map[string]*Definition{}
	for _, rest := range strings.Split(docsPage(t, guide), "```yaml\n")[1:] {
		if file, _, _ := strings.Cut(rest, "```"); strings.HasPrefix(file, "format: ") {
			d := mustParse(t, []byte(file))
			found[d.Name] = d
		}
	}
	first, desk := found["acme_translate"], found["acme_desk"]
	if len(found) != 2 || first == nil || desk == nil {
		t.Fatalf("the guide has the modules %v", slices.Collect(maps.Keys(found)))
	}
	if translate, _ := first.Tool("translate"); translate.Request.Method != "POST" || translate.Request.Writes || translate.Request.As != "company" {
		t.Errorf("the first example has the tool %+v", translate)
	}
	refund, _ := desk.Tool("refund")
	if desk.Webhook == nil || len(desk.Tools) != 2 || refund.Asks == nil || !refund.Asks.Final {
		t.Errorf("the second example has the webhook %+v and the tools %+v", desk.Webhook, desk.Tools)
	}
}

func docsPage(t *testing.T, name string) string {
	t.Helper()
	page, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(page))
}

func backticked() *regexp.Regexp { return regexp.MustCompile("`([^`]+)`") }

func texts[E ~string](set []E) []string {
	var out []string
	for _, v := range set {
		out = append(out, string(v))
	}
	return out
}

// keysRead is every key that the package's code reads, from its source: those of each [keys]
// that is written out, those added to one by name, and the methods of a request.
func keysRead(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := slices.Clone(methods)
	add := func(e ast.Expr) {
		if text, ok := e.(*ast.BasicLit); ok && text.Kind == token.STRING {
			key, err := strconv.Unquote(text.Value)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, key)
		}
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				if of, ok := n.Type.(*ast.Ident); ok && of.Name == "keys" {
					for _, e := range n.Elts {
						add(e.(*ast.KeyValueExpr).Key)
					}
				}
			case *ast.AssignStmt:
				to, ok := n.Lhs[0].(*ast.IndexExpr)
				if !ok {
					break
				}
				if of, ok := to.X.(*ast.Ident); ok && of.Name == "known" {
					add(to.Index)
				}
			}
			return true
		})
	}
	slices.Sort(out)
	return slices.Compact(out)
}
