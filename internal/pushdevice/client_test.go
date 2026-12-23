package pushdevice

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD KNOWS EVERY REASON A BROWSER IS OFF, read off the constants
// themselves: each asks something else of the page, and one it has no name for
// leaves a switch that turned itself off without a word.
//
// Mutation: add an [Off] here alone.
func TestTheDashboardKnowsEveryReasonABrowserIsOff(t *testing.T) {
	t.Parallel()
	source, err := parser.ParseFile(token.NewFileSet(), "devices.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var engine []string
	ast.Inspect(source, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if named, ok := spec.Type.(*ast.Ident); !ok || named.Name != "Off" {
			return true
		}
		for _, value := range spec.Values {
			said, err := strconv.Unquote(value.(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			engine = append(engine, said)
		}
		return true
	})
	if len(engine) < 4 {
		t.Fatalf("read %v off devices.go, so this compares less than there is", engine)
	}
	page, err := clientsource.Union(clientsource.Tree(t), "PushOff")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(engine)
	slices.Sort(page)
	if !slices.Equal(engine, page) {
		t.Errorf("the dashboard knows %v and the engine answers %v", page, engine)
	}
}
