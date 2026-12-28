package catalog_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/tools/toolschema/toolschematest"
)

// one is a tool a turn is offered beside the catalogue, as the lists are.
func one(tool func() catalog.Tool) func() []catalog.Tool {
	return func() []catalog.Tool { return []catalog.Tool{tool()} }
}

// offered are the package's own constructors of what a turn may be offered,
// each by its name.
var offered = map[string]func() []catalog.Tool{
	"Tools": catalog.Tools, "BrowserTools": catalog.BrowserTools, "TabBrowserTools": catalog.TabBrowserTools,
	"OpenTool": one(catalog.OpenTool), "UseTabTool": one(catalog.UseTabTool),
	"MoveTool": one(catalog.MoveTool), "AdjustTool": one(catalog.AdjustTool),
	"ReopenTool": one(catalog.ReopenTool), "RecallTool": one(catalog.RecallTool),
	"FetchWebPageTool": one(catalog.FetchWebPageTool), "SearchWebTool": one(catalog.SearchWebTool),
	"BriefTool": one(catalog.BriefTool),
}

// ASK CREWLET'S TOOLS SAY THEMSELVES IN A FEW WORDS, whichever turn is offered
// them, as the built-in ones do (ADR-3412): each is in every round of the turn.
//
// Mutation: put a paragraph in a tool or an argument, and this names it.
func TestEveryAssistantToolsOwnWordsAreShort(t *testing.T) {
	t.Parallel()
	docs, read, change := generic(t, admin)
	tools := append(shippedDocs.Tools(), docs, read, change)
	for _, list := range offered {
		tools = append(tools, list()...)
	}
	for _, tool := range tools {
		if over := toolschematest.Wordy(tool.Description, tool.Parameters); len(over) > 0 {
			t.Errorf("%s: %s", tool.Name, strings.Join(over, "; "))
		}
	}
}

// EVERY TOOL THE PACKAGE HANDS A TURN IS IN THAT SWEEP: a constructor it
// misses is one whose text grows with nobody looking. Mutation: leave one out
// of [offered], and this names it.
func TestEveryToolConstructorIsSwept(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && handsOverTools(fn) {
				found = append(found, fn.Name.Name)
			}
		}
	}
	slices.Sort(found)
	if want := slices.Sorted(maps.Keys(offered)); !slices.Equal(found, want) {
		t.Errorf("the package hands over tools by %v, and the sweep reads %v", found, want)
	}
}

// handsOverTools reports a function another package may call for a tool or a
// list of them, with nothing to give it.
func handsOverTools(fn *ast.FuncDecl) bool {
	if fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Params.NumFields() != 0 ||
		fn.Type.Results.NumFields() != 1 {
		return false
	}
	result := fn.Type.Results.List[0].Type
	if list, ok := result.(*ast.ArrayType); ok {
		result = list.Elt
	}
	name, ok := result.(*ast.Ident)
	return ok && name.Name == "Tool"
}
