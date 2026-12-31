package statelog_test

import (
	"bytes"
	"go/ast"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/sourcetree/decltype"
)

// TestOnlyStreamCreatedAtReadsAStreamsCreationInstant fails when a non-test
// file under internal/ or cmd/ reads the BROKER'S creation instant, but in a
// function of [allowedReads], rather than statelog.StreamCreatedAt (ADR-0083):
// such a reader passes every test but a restore-shaped one. It flags an uncalled X.Created whose X
// internal/sourcetree/decltype types as holding that field from one of
// [streamInstantRoots], directly or promoted. A selector it cannot type, or
// whose field it cannot find, FAILS: an absence gate that skipped what it
// could not read certifies nothing; spell the type or teach decltype the
// shape. Not seen: packages outside this module and NATS (none declares a
// stream's information), reflection, encodings, an interface's dynamic type.
func TestOnlyStreamCreatedAtReadsAStreamsCreationInstant(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	found := streamInstantReads(t, root, natsDirs(t, root))

	if found.candidates == 0 || found.selectors == 0 {
		t.Fatalf("judged %d file(s) and %d Created selector(s) — this guard is "+
			"certifying nothing. Check the module root and the internal/ and cmd/ walks",
			found.candidates, found.selectors)
	}
	// An ABSENCE guard passes identically when its matcher goes inert; each
	// allowed reader is KNOWN to read the field, so it must be seen.
	for _, reader := range slices.Sorted(maps.Keys(allowedReads)) {
		if n := found.allowed[reader]; n != 1 {
			t.Errorf("found %d read(s) of a stream's creation instant in %s, which is allowed "+
				"one. With none, either the walk has gone inert — and every verdict here is "+
				"worthless — or that function stopped reading it or moved: name it where it "+
				"is now, or take it out of allowedReads", n, reader)
		}
	}
	for _, h := range found.hits {
		t.Errorf("%s:%d in %s reads %s.Created — a stream's creation instant as the "+
			"broker reports it, which a snapshot restore moves.\n\tRead the stream's "+
			"identity with statelog.StreamCreatedAt, which reads the instant the stream's "+
			"creator stamped and falls back to this one only for a stream carrying none "+
			"(ADR-0083). internal/shortcopy's copiesIn reads it to know whether a stream's "+
			"COPIES are other ones, and internal/jsapi's madeAt and ProofOf to know which "+
			"stream a sequence is of: exceptions for those questions, not for their packages", h.file, h.line, h.fn, h.owner)
	}
	for _, u := range found.untyped {
		t.Errorf("%s:%d in %s selects Created on %s, whose type this walk cannot "+
			"establish, so it cannot say whether that is a stream's creation instant.\n\t"+
			"Spell the value's type where it is declared, or teach this guard the shape",
			u.file, u.line, u.fn, u.owner)
	}
	t.Logf("judged %d file(s) holding Created: %d selector(s), allowed %v; read %d "+
		"package(s) on demand", found.candidates, found.selectors, found.allowed, found.packages)
}

// THE WALK, ON A TREE WHOSE VERDICT IS KNOWN: every shape a reader of a
// stream's creation instant takes must be reported; a consumer's instant, a
// field of this module's own and a call must not be; a read the walk cannot
// type must be reported as one; and a test file and testdata never read.
func TestTheStreamInstantWalkJudgesAKnownTree(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, body := range streamInstantFixture {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found := streamInstantReads(t, root, natsDirs(t, sourcetree.Root(t)))

	verdicts := func(rs []streamInstantRead) map[string]int {
		out := map[string]int{}
		for _, r := range rs {
			out[path.Dir(r.file)+"."+r.fn+": "+r.owner]++
		}
		return out
	}
	for kind, pair := range map[string][2]map[string]int{
		"read":    {verdicts(found.hits), countOf(streamInstantFixtureHits)},
		"untyped": {verdicts(found.untyped), countOf(streamInstantFixtureUntyped)},
	} {
		got, want := pair[0], pair[1]
		for _, v := range slices.Sorted(maps.Keys(mergeKeys(got, want))) {
			switch d := want[v] - got[v]; {
			case d > 0:
				t.Errorf("missed the %s %s (%d time(s))", kind, v, d)
			case d < 0:
				t.Errorf("reported the %s %s (%d time(s) too many)", kind, v, -d)
			}
		}
	}
	for reader := range allowedReads {
		if found.allowed[reader] != 1 {
			t.Errorf("recognised %d read(s) in %s, want its 1", found.allowed[reader], reader)
		}
	}
}

// TestEveryCreatedFieldOfTheNATSPackagesIsClassified holds [streamInstantRoots]
// to the NATS packages the module builds against and to internal/jsapi, in both directions: every
// exported type there that declares a Created field is either a stream's
// information or named in [notStreamInstants] with what its instant is, and
// every type either list names still declares one. So a dependency bump that
// adds a kind the gate above would never flag fails here until classified.
func TestEveryCreatedFieldOfTheNATSPackagesIsClassified(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	w := decltype.New(root, identityModule, natsDirs(t, root))
	declared := map[decltype.TypeName]bool{}
	for _, p := range []string{jetstreamPath, natsPath, serverPath, settingsPath} {
		pkg := w.Load(p)
		if pkg == nil {
			t.Fatalf("could not read %s", p)
		}
		for _, name := range pkg.TypeNames() {
			if !ast.IsExported(name) {
				continue
			}
			st, ok := pkg.TypeSpec(name).Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, f := range st.Fields.List {
				if slices.ContainsFunc(f.Names, func(n *ast.Ident) bool { return n.Name == "Created" }) {
					declared[decltype.TypeName{Package: p, Name: name}] = true
				}
			}
		}
	}
	for _, err := range w.Errors() {
		t.Error(err)
	}
	for tn := range declared {
		if !streamInstantRoots[tn] && notStreamInstants[tn] == "" {
			t.Errorf("%s declares a Created field and is in neither streamInstantRoots nor "+
				"notStreamInstants: if it is a stream's information its instant is the "+
				"broker's, and a read of it bypasses the stream's identity — classify it",
				tn)
		}
	}
	for tn := range streamInstantRoots {
		if !declared[tn] {
			t.Errorf("streamInstantRoots names %s, which no longer declares a Created field — "+
				"the gate flags nothing through it", tn)
		}
	}
	for tn := range notStreamInstants {
		if !declared[tn] {
			t.Errorf("notStreamInstants names %s, which no longer declares a Created field", tn)
		}
	}
}

const (
	identityModule = "github.com/crewlet/crewlet"
	jetstreamPath  = "github.com/nats-io/nats.go/jetstream"
	natsPath       = "github.com/nats-io/nats.go"
	serverPath     = "github.com/nats-io/nats-server/v2/server"
	settingsPath   = identityModule + "/internal/jsapi"
)

// allowedReads are the functions allowed to read the field, as "file: function",
// and what each asks of it.
var allowedReads = map[string]string{
	"internal/statelog/identity.go: StreamCreatedAt":    "the reading every other consumer of a stream's identity goes through",
	"internal/queue/jetstream/feed.go: feed.streamBorn": "nothing: it hands it to StreamCreatedAt",
	"internal/jsapi/listing.go: madeAt":                 "which of the streams that had one name counts its messages so",
	"internal/jsapi/proven.go: ProofOf":                 "the same, of the stream that is written to",
	"internal/shortcopy/shortcopy.go: copiesIn":         "whether a stream's COPIES are other ones, which a restore makes them",
}

// streamInstantRoots are the types whose Created field is a stream's creation
// instant as the broker reports it: the client's two views of a stream's
// information, the server's own, the server's monitoring detail of a stream,
// the server's file store's record of one, and what internal/jsapi reads one is set to.
var streamInstantRoots = map[decltype.TypeName]bool{
	{Package: jetstreamPath, Name: "StreamInfo"}:  true,
	{Package: natsPath, Name: "StreamInfo"}:       true,
	{Package: serverPath, Name: "StreamInfo"}:     true,
	{Package: serverPath, Name: "StreamDetail"}:   true,
	{Package: serverPath, Name: "FileStreamInfo"}: true,
	{Package: settingsPath, Name: "Settings"}:     true,
}

// notStreamInstants are the other exported types of those packages that
// declare a Created field, and what their instant is.
var notStreamInstants = map[decltype.TypeName]string{
	{Package: jetstreamPath, Name: "ConsumerInfo"}:       "a consumer's creation instant",
	{Package: jetstreamPath, Name: "DesiredClusterInfo"}: "when a placement change was recorded",
	{Package: natsPath, Name: "ConsumerInfo"}:            "a consumer's creation instant",
	{Package: natsPath, Name: "DesiredClusterInfo"}:      "when a placement change was recorded",
	{Package: serverPath, Name: "ConsumerInfo"}:          "a consumer's creation instant",
	{Package: serverPath, Name: "DesiredClusterInfo"}:    "when a placement change was recorded",
	{Package: serverPath, Name: "FileConsumerInfo"}:      "the file store's record of a consumer's creation",
}

// natsDirs locates the NATS packages the module builds against, in the module
// cache: `go list` names each one's directory without building anything.
func natsDirs(t *testing.T, root string) map[string]string {
	t.Helper()
	dirs, err := decltype.Locate(t.Context(), root, jetstreamPath, natsPath, serverPath)
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// streamInstantWalk is what one walk of a tree found.
type streamInstantWalk struct {
	// candidates is every file judged, and selectors every Created selector
	// in them that is not a call.
	candidates, selectors int
	// allowed counts the reads in each of [allowedReads], recognised.
	allowed map[string]int
	// packages is every package whose declarations were read.
	packages int
	hits     []streamInstantRead
	untyped  []streamInstantRead
}

// streamInstantRead is one selector the walk reports.
type streamInstantRead struct {
	file  string // relative to the root
	line  int
	fn    string // the declaration it sits in
	owner string // the type whose field it reads, or the expression it could not type
}

// streamInstantReads walks root's internal/ and cmd/ trees and judges every
// Created selector in their non-test files.
func streamInstantReads(t *testing.T, root string, dirs map[string]string) streamInstantWalk {
	t.Helper()
	w := decltype.New(root, identityModule, dirs)
	out := streamInstantWalk{allowed: map[string]int{}}
	for _, sub := range []string{"internal", "cmd"} {
		start := filepath.Join(root, sub)
		if _, err := os.Stat(start); err != nil {
			continue
		}
		err := sourcetree.Walk(start, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				// testdata is not compiled.
				if d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			// THE PREFILTER IS SOUND: a selector spells its field's name, and
			// an identifier has no escapes.
			if !spellsIdentifier(src, "Created") {
				return nil
			}
			out.candidates++
			judgeStreamInstants(w, p, &out)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", sub, err)
		}
	}
	for _, err := range w.Errors() {
		t.Error(err)
	}
	out.packages = w.Read()
	return out
}

// judgeStreamInstants judges every Created selector of the file at path.
func judgeStreamInstants(w *decltype.World, path string, out *streamInstantWalk) {
	f := w.FileAt(path)
	if f == nil {
		// Why is among w.Errors(), which the walk reports.
		return
	}
	called := map[*ast.SelectorExpr]bool{}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if s, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
				called[s] = true
			}
		}
		return true
	})
	for _, decl := range f.AST.Decls {
		label := declLabel(decl)
		ast.Inspect(decl, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Created" || called[sel] {
				return true
			}
			if _, isPkg := w.PackageNamed(sel.X, f); isPkg {
				return true
			}
			out.selectors++
			read := streamInstantRead{file: f.Rel, line: w.FileSet().Position(sel.Pos()).Line, fn: label}
			field := w.Select(w.TypeOf(sel.X, f), "Created")
			switch field.Kind {
			case decltype.Field:
				if !streamInstantRoots[field.Owner] {
					// A consumer's instant, or a field of this module's own.
					return true
				}
				read.owner = field.Owner.String()
				if reader := f.Rel + ": " + label; allowedReads[reader] != "" {
					out.allowed[reader]++
				} else {
					out.hits = append(out.hits, read)
				}
			case decltype.Method, decltype.Beyond:
				// A method value, or a member of a type of a package the walk
				// does not read — none of which declares a stream's
				// information.
			default:
				// Undetermined, Absent, or a value only a package the walk does
				// not read can type: it cannot say what this reads.
				read.owner = exprString(sel.X)
				out.untyped = append(out.untyped, read)
			}
			return true
		})
	}
}

// spellsIdentifier reports whether src holds name as a whole identifier —
// delimited by bytes no identifier continues with — so a file that only says
// CreatedAt or CreatedBy is never parsed.
func spellsIdentifier(src []byte, name string) bool {
	continues := func(b byte) bool {
		return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
	}
	for i := 0; ; {
		at := bytes.Index(src[i:], []byte(name))
		if at < 0 {
			return false
		}
		start, end := i+at, i+at+len(name)
		if (start == 0 || !continues(src[start-1])) && (end == len(src) || !continues(src[end])) {
			return true
		}
		i = end
	}
}

// declLabel is how a report names the declaration a selector sits in.
func declLabel(decl ast.Decl) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv != nil && len(d.Recv.List) > 0 {
			return decltype.BaseName(d.Recv.List[0].Type) + "." + d.Name.Name
		}
		return d.Name.Name
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.ValueSpec:
				if len(s.Names) > 0 {
					return s.Names[0].Name
				}
			case *ast.TypeSpec:
				return s.Name.Name
			}
		}
	}
	return "?"
}

// exprString renders a short expression for a report.
func exprString(e ast.Expr) string {
	var b strings.Builder
	var walk func(ast.Expr)
	walk = func(e ast.Expr) {
		switch x := e.(type) {
		case *ast.Ident:
			b.WriteString(x.Name)
		case *ast.SelectorExpr:
			walk(x.X)
			b.WriteString("." + x.Sel.Name)
		case *ast.CallExpr:
			walk(x.Fun)
			b.WriteString("(…)")
		case *ast.IndexExpr:
			walk(x.X)
			b.WriteString("[…]")
		case *ast.ParenExpr:
			walk(x.X)
		case *ast.StarExpr:
			b.WriteString("*")
			walk(x.X)
		default:
			b.WriteString("…")
		}
	}
	walk(e)
	return b.String()
}

func countOf(vs []string) map[string]int {
	out := map[string]int{}
	for _, v := range vs {
		out[v]++
	}
	return out
}

func mergeKeys(a, b map[string]int) map[string]int {
	out := maps.Clone(a)
	for k := range b {
		out[k] = 0
	}
	return out
}
