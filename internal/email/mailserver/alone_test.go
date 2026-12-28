package mailserver

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE ENGINE OPENS NO EMAIL ITSELF, AND LISTENS TO NO MAIL SERVER (ADR-3915). What reads an
// email, its header lines alone too, and what talks with another server is called by the
// processes of this package, behind their walls, and nowhere else in the module. Whoever reads
// an email that Crewlet wrote itself belongs on the list, and so does whoever logs in at the
// company's relay, since no such process may have the password.
func TestNobodyElseOpensAnEmail(t *testing.T) {
	opens := map[string][]string{"internal/email/mailproof": {"Check"}, "internal/email/mailread": {"Read"}, "internal/email/mailtext": {"ReadHeader", "SplitHeader"},
		"internal/email/smtptalk": {"Server", "Deliver", "Greet", "LogIn"}}
	want := []string{
		"internal/email/mailout/relay.go calls smtptalk.LogIn",      // at the server that the company's own settings name, up to the login
		"internal/email/mailout/sign.go calls mailtext.SplitHeader", // of an email that Crewlet has composed
		"internal/email/mailproof/mailproof.go calls mailtext.ReadHeader", "internal/email/mailproof/mailproof.go calls mailtext.SplitHeader",
		"internal/email/mailread/mime.go calls mailtext.ReadHeader",
		"internal/email/mailread/notice.go calls mailtext.ReadHeader", // for [mailread.Read] alone, of the lines in a notice
		"internal/email/mailready/proof.go calls mailproof.Check",     // of an email that Crewlet has written
		"internal/email/mailserver/deliver.go calls smtptalk.Deliver", "internal/email/mailserver/deliver.go calls smtptalk.Greet",
		"internal/email/mailserver/proof.go calls mailproof.Check", "internal/email/mailserver/proof.go calls mailtext.ReadHeader",
		"internal/email/mailserver/reading.go calls mailread.Read",
		"internal/email/mailserver/talk.go calls smtptalk.Server",
	}

	root := sourcetree.Root(t)
	calls := map[string]bool{}
	err := sourcetree.Walk(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return err
		}
		text, err := os.ReadFile(file)
		if err != nil || !bytes.Contains(text, []byte("internal/email/")) {
			return err
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file, text, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		as := map[string][]string{} // what opens an email, by what this file calls its package
		for _, i := range tree.Imports {
			of, err := strconv.Unquote(i.Path.Value)
			if err != nil {
				return err
			}
			does, is := opens[strings.TrimPrefix(of, "github.com/crewlet/crewlet/")]
			switch {
			case !is:
			case i.Name != nil:
				as[i.Name.Name] = does
			default:
				as[path.Base(of)] = does
			}
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			if s, is := n.(*ast.SelectorExpr); is {
				if of, is := s.X.(*ast.Ident); is && slices.Contains(as[of.Name], s.Sel.Name) {
					in, err := filepath.Rel(root, file)
					if err != nil {
						t.Error(err)
					}
					calls[filepath.ToSlash(in)+" calls "+of.Name+"."+s.Sel.Name] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(calls)); !slices.Equal(got, want) {
		t.Errorf("emails are opened where\n%s\nand should be where\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
