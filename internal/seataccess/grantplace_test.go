package seataccess_test

import (
	"bytes"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A SENTENCE SENDS PEOPLE TO THE PAGE THAT IS THERE: the dashboard's own words for it,
// which its navigation is held to, are the engine's.
func TestTheEngineNamesTheIntegrationsPageAsTheDashboardDoes(t *testing.T) {
	t.Parallel()
	got, err := clientsource.Scalar(clientsource.Tree(t), "INTEGRATIONS_PAGE")
	if err != nil {
		t.Fatal(err)
	}
	if got != seataccess.IntegrationsPage {
		t.Errorf("the dashboard calls the page %q, the engine %q", got, seataccess.IntegrationsPage)
	}
}

// thePage is the page by any path a sentence might give it.
var thePage = regexp.MustCompile(`\b(Settings|Company)(,| ›| >) Integrations\b`)

// ONE FILE NAMES THE PAGE. A sentence with a path of its own goes on sending people to
// where the page was once it moves, and no test of that sentence would know.
func TestEverySentenceTakesTheIntegrationsPageFromOnePlace(t *testing.T) {
	t.Parallel()
	const home = "internal/seataccess/grantplace.go"
	root, atHome := sourcetree.Root(t), false
	for _, tree := range []string{"internal", "cmd"} {
		err := sourcetree.Walk(filepath.Join(root, tree), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(src, []byte("Integrations")) {
				return err
			}
			named, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			files := token.NewFileSet()
			var read scanner.Scanner
			read.Init(files.AddFile(path, -1, len(src)), src, nil, 0)
			for pos, tok, text := read.Scan(); tok != token.EOF; pos, tok, text = read.Scan() {
				switch {
				case tok != token.STRING || !thePage.MatchString(text):
				case filepath.ToSlash(named) == home:
					atHome = true
				default:
					t.Errorf("%s:%d names the page itself: take it from %s", named, files.Position(pos).Line, home)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if !atHome {
		t.Errorf("%s names no page, so this looks for the wrong words", home)
	}
}

// EVERY LANE'S GRANT IS NAMED ON THE CARD THE DASHBOARD DRAWS FOR ITS
// INTEGRATION: an agent told to ask for access there, or a person told where to
// set it, finds a card of that name with an Agents tab.
func TestEveryLanesGrantIsPlacedOnItsIntegrationsCard(t *testing.T) {
	t.Parallel()
	card := map[seataccess.Lane]string{seataccess.LaneSSH: "SSH"}
	for _, lane := range seataccess.Lanes() {
		name, ok := card[lane]
		if !ok {
			t.Errorf("lane %s has no integration card named here; add the card's title", lane)
			continue
		}
		if got, want := seataccess.GrantPlace(lane), "Company › Integrations › "+name+" › Agents"; got != want {
			t.Errorf("GrantPlace(%s) = %q, want %q", lane, got, want)
		}
	}
}
