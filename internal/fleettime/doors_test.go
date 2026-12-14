package fleettime_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

const (
	decodeMarker   = "//fleettime:decode"
	calendarMarker = "//fleettime:calendar"
)

// markedDoors is every door a caller reaches only inside a function whose doc
// carries the door's marker (package doc, "The doors"), by the door's name.
var markedDoors = map[string]string{
	"StoredDeadline": decodeMarker, "StoredLapse": decodeMarker,
	"StoredStarted": decodeMarker, "StoredHappened": decodeMarker,
	"CalendarAt": calendarMarker, "CalendarDeadline": calendarMarker,
}

// A MARKED DOOR IS FOUND BY ITS MARKER: a stamp rebuilt from an encoding and a
// calendar window's cut and end cross the type boundary only where a grep for
// the marker lands, so none is minted where nobody would look. The doors are
// matched by name, a call or a method value alike; this package, which
// declares them, is not judged. A walk that finds no marked use of a marker
// has gone inert, and fails.
func TestEveryMarkedDoorIsReachedOnlyUnderItsMarker(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	own := filepath.Join(root, "internal", "fleettime")
	fset := token.NewFileSet()
	reached := map[string]int{}
	err := sourcetree.Walk(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "testdata" || p == own):
			return fs.SkipDir
		case d.IsDir(), !strings.HasSuffix(p, ".go"), strings.HasSuffix(p, "_test.go"):
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, use := range doorUses(f) {
			if use.marked {
				reached[markedDoors[use.door]]++
				continue
			}
			at := fset.Position(use.pos)
			rel, _ := filepath.Rel(root, at.Filename)
			t.Errorf("%s:%d: %s is reached outside a function carrying %s; mark the "+
				"function that crosses this door, or cross it where one already does "+
				"(internal/fleettime, \"The doors\")", rel, at.Line, use.door, markedDoors[use.door])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for _, marker := range []string{decodeMarker, calendarMarker} {
		if reached[marker] == 0 {
			t.Errorf("no door was reached under %s: this gate has gone inert", marker)
		}
	}
}

// The gate's own cases: what it refuses and what it lets through.
func TestTheDoorGateRefusesAnUnmarkedCaller(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		// refused is the doors reported unmarked, in order.
		refused []string
	}{
		{"control: a cut and an end under the calendar marker", `
// cut is a window's cut and end.
//
//fleettime:calendar
func cut(c fleettime.Clock, end time.Time) (time.Time, fleettime.Deadline) {
	return c.CalendarAt(), fleettime.CalendarDeadline(end)
}`, nil},
		{"a cut in an unmarked function", `
func cut(c fleettime.Clock) time.Time { return c.CalendarAt() }`, []string{"CalendarAt"}},
		{"an end in an unmarked function", `
func end(t time.Time) fleettime.Deadline { return fleettime.CalendarDeadline(t) }`,
			[]string{"CalendarDeadline"}},
		{"a calendar door under the decode marker", `
//fleettime:decode
func cut(c fleettime.Clock) time.Time { return c.CalendarAt() }`, []string{"CalendarAt"}},
		{"a cut taken as a method value, unmarked", `
func cut(c fleettime.Clock) func() time.Time { return c.CalendarAt }`, []string{"CalendarAt"}},
		{"a cut at package level", `
var at = fleettime.New(nil, nil).CalendarAt()`, []string{"CalendarAt"}},
		{"control: a decoded deadline under the decode marker", `
//fleettime:decode
func decode(t time.Time) fleettime.Deadline { return fleettime.StoredDeadline(t) }`, nil},
		{"a decoded deadline in an unmarked function", `
func decode(t time.Time) fleettime.Deadline { return fleettime.StoredDeadline(t) }`,
			[]string{"StoredDeadline"}},
	} {
		src := "package snippet\n\nimport (\n\t\"time\"\n\n\t\"github.com/crewlet/crewlet/internal/fleettime\"\n)\n" + tc.src
		f, err := parser.ParseFile(token.NewFileSet(), "snippet.go", src, parser.ParseComments)
		if err != nil {
			t.Fatalf("%s: parse: %v", tc.name, err)
		}
		var refused []string
		for _, use := range doorUses(f) {
			if !use.marked {
				refused = append(refused, use.door)
			}
		}
		if !slices.Equal(refused, tc.refused) {
			t.Errorf("%s: refused %q, want %q", tc.name, refused, tc.refused)
		}
	}
}

// doorUse is one selector naming a marked door, and whether the function it
// is written in (a closure counting as the function around it) carries the
// door's marker.
type doorUse struct {
	door   string
	pos    token.Pos
	marked bool
}

// doorUses is every marked door f names, in source order.
func doorUses(f *ast.File) []doorUse {
	var uses []doorUse
	for _, decl := range f.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		ast.Inspect(decl, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if marker, ok := markedDoors[sel.Sel.Name]; ok {
				uses = append(uses, doorUse{door: sel.Sel.Name, pos: sel.Sel.Pos(),
					marked: fn != nil && carries(fn.Doc, marker)})
			}
			return true
		})
	}
	return uses
}

// carries reports whether doc holds marker as a line of its own.
func carries(doc *ast.CommentGroup, marker string) bool {
	if doc == nil {
		return false
	}
	return slices.ContainsFunc(doc.List, func(c *ast.Comment) bool { return c.Text == marker })
}
