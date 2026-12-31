package wordsgate

import (
	"bytes"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/words"
)

// A SENTENCE SENDS PEOPLE TO THE PAGE THAT IS THERE: the dashboard's own words for it,
// which its navigation is held to, are the engine's.
func TestTheEngineNamesTheDashboardsPagesAsItDoes(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	for _, page := range []struct{ name, engine string }{
		{"INTEGRATIONS_PAGE", words.IntegrationsPage},
		{"MODELS_PAGE", words.ModelsPage},
	} {
		got, err := clientsource.Scalar(tree, page.name)
		if err != nil {
			t.Fatal(err)
		}
		if got != page.engine {
			t.Errorf("the dashboard's %s is %q, the engine calls it %q", page.name, got, page.engine)
		}
	}
}

// aPage is either page by any path a sentence might give it.
var aPage = regexp.MustCompile(`\b(Settings|Company)(,| ›| >) (Integrations|Models)\b`)

// ONE FILE NAMES THE PAGES. A sentence with a path of its own goes on sending people to
// where a page was once it moves, and no test of that sentence would know.
func TestEverySentenceTakesAPageFromOnePlace(t *testing.T) {
	t.Parallel()
	const home = "internal/words/pages.go"
	root, atHome := sourcetree.Root(t), 0
	for _, tree := range []string{"internal", "cmd"} {
		err := sourcetree.Walk(filepath.Join(root, tree), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(src, []byte("Integrations")) && !bytes.Contains(src, []byte("Models")) {
				return err
			}
			named, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			found := pagesNamed(src)
			if filepath.ToSlash(named) == home {
				atHome = len(found)
				return nil
			}
			for _, at := range found {
				t.Errorf("%s:%s: take the page from %s", named, at, home)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if atHome != 2 {
		t.Errorf("%s names %d pages this knows, want 2: it looks for the wrong words", home, atHome)
	}
}

// pagesNamed is each sentence of src that names a page itself, as its line and the name.
// A SENTENCE IS EVERY LITERAL JOINED TO IT: one wrapped inside the name has it in neither
// half.
func pagesNamed(src []byte) []string {
	files := token.NewFileSet()
	file := files.AddFile("", -1, len(src))
	var read scanner.Scanner
	read.Init(file, src, nil, 0)
	var found []string
	said, line := "", 0
	for {
		pos, tok, text := read.Scan()
		switch tok {
		case token.STRING:
			if said == "" {
				line = files.Position(pos).Line
			}
			if part, err := strconv.Unquote(text); err == nil {
				said += part
			}
			continue
		case token.ADD:
			continue
		}
		for _, name := range aPage.FindAllString(said, -1) {
			found = append(found, fmt.Sprintf("%d names %q itself", line, name))
		}
		if said = ""; tok == token.EOF {
			return found
		}
	}
}

// A NAME WRAPPED OVER TWO LITERALS IS READ, and one taken from the constant is not taken
// for a name of the sentence's own.
func TestAWrappedSentenceIsReadWhole(t *testing.T) {
	t.Parallel()
	for src, want := range map[string][]string{
		"package p\nvar a = \"under Settings › \" +\n\t\"Integrations): then\"\n":   {`2 names "Settings › Integrations" itself`},
		"package p\nvar a = \"Settings, Models, then\"\n":                           {`2 names "Settings, Models" itself`},
		"package p\nvar a = \"under \" + words.ModelsPage + \" › the entry\"\n":     nil,
		"package p\n// Settings › Models\nvar a, b = \"Settings › \", \"Models\"\n": nil,
	} {
		if got := pagesNamed([]byte(src)); !slices.Equal(got, want) {
			t.Errorf("%q: found %q, want %q", src, got, want)
		}
	}
}
