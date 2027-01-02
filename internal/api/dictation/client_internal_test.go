package dictation

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/speech"
)

// THE DASHBOARD READS DICTATION IN THE ENGINE'S WORDS: why the viewer says it is
// unavailable, every language a pack recognises, and the list of files. Read from
// dashboard/src/contract/dictation.ts and held both ways, so a language added to
// a pin is one the chooser has a name for.
func TestTheDashboardReadsDictationInTheEnginesWords(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	languages := speech.Pinned.Codes()
	slices.Sort(languages)
	for union, engine := range map[string][]string{
		"DictationReason": constants(t, filepath.Join("..", "..", "speech"), func(s *ast.ValueSpec, _ string) bool {
			id, ok := s.Type.(*ast.Ident)
			return ok && id.Name == "Reason"
		}),
		"DictationLanguage": languages,
	} {
		client, err := clientsource.Union(tree, union)
		if err != nil {
			t.Fatalf("%s: %v", union, err)
		}
		slices.Sort(client)
		if !slices.Equal(client, engine) {
			t.Errorf("the dashboard's %s is %v and the engine has %v", union, client, engine)
		}
	}
	if path, err := clientsource.Scalar(tree, "DICTATION_LANGUAGES_PATH"); err != nil || path != PathLanguages {
		t.Errorf("the dashboard asks for the languages at %q (%v), and the engine answers at %q", path, err, PathLanguages)
	}
	for name, view := range map[string]any{
		"DictationFile": fileView{}, "DictationPack": packView{}, "DictationOffer": languagesView{},
	} {
		members, err := clientsource.Interface(tree, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var client []string
		for _, m := range members {
			client = append(client, m.Name)
		}
		var engine []string
		for _, f := range reflect.VisibleFields(reflect.TypeOf(view)) {
			if !f.Anonymous {
				engine = append(engine, f.Tag.Get("json"))
			}
		}
		slices.Sort(client)
		slices.Sort(engine)
		if !slices.Equal(client, engine) {
			t.Errorf("the dashboard's %s holds %v and the engine sends %v", name, client, engine)
		}
	}
}

// constants answers the sorted string values of the package's declared
// constants that keep says to.
func constants(t *testing.T, dir string, keep func(*ast.ValueSpec, string) bool) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	var out []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if i >= len(vs.Values) || !keep(vs, id.Name) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					value, _ := strconv.Unquote(lit.Value)
					out = append(out, value)
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s declares no constant to hold the dashboard to", dir)
	}
	slices.Sort(out)
	return out
}
