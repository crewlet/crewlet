package metaterm

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// The packages whose methods the class names, and the two whose calls carry a
// term: the module's own paths are read from its go.mod, so a fixture module
// of that path judges as the module does.
const (
	natsPath      = "github.com/nats-io/nats.go"
	jetstreamPath = "github.com/nats-io/nats.go/jetstream"
	jsprovisionIn = "/internal/jsprovision"
	jsapiIn       = "/internal/jsapi"
)

// class is every metadata request by the type that declares it: package path,
// then the declaring type's name, then its methods. An interface's method is
// declared by the interface that lists it, so jetstream.JetStream's
// CreateStream is StreamManager's.
func class(module string) map[string]map[string][]string {
	return map[string]map[string][]string{
		jetstreamPath: {
			"JetStream": {"AccountInfo"},
			"StreamManager": {"CreateStream", "UpdateStream", "CreateOrUpdateStream", "Stream",
				"StreamNameBySubject", "DeleteStream", "ListStreams", "StreamNames"},
			"StreamConsumerManager": consumerManager("StreamConsumerManager"),
			"ConsumerManager":       consumerManager("ConsumerManager"),
			"KeyValueManager": {"KeyValue", "CreateKeyValue", "UpdateKeyValue", "CreateOrUpdateKeyValue",
				"DeleteKeyValue", "KeyValueStoreNames", "KeyValueStores"},
			"ObjectStoreManager": {"ObjectStore", "CreateObjectStore", "UpdateObjectStore",
				"CreateOrUpdateObjectStore", "DeleteObjectStore", "ObjectStoreNames", "ObjectStores"},
			"Stream":       {"Info", "Purge"},
			"Consumer":     {"Info"},
			"PushConsumer": {"Info"},
			"KeyValue": {"Watch", "WatchAll", "WatchFiltered", "Keys", "ListKeys", "ListKeysFiltered",
				"History", "PurgeDeletes", "Status"},
			"ObjectStore": {"Seal", "Watch", "List", "Status", "Delete"},
		},
		natsPath: {
			"JetStream": {"Subscribe", "SubscribeSync", "ChanSubscribe", "ChanQueueSubscribe",
				"QueueSubscribe", "QueueSubscribeSync", "PullSubscribe"},
			"JetStreamManager": {"AddStream", "UpdateStream", "DeleteStream", "StreamInfo", "PurgeStream",
				"StreamsInfo", "Streams", "StreamNames", "AddConsumer", "UpdateConsumer", "DeleteConsumer",
				"ConsumerInfo", "ConsumersInfo", "Consumers", "ConsumerNames", "AccountInfo",
				"StreamNameBySubject"},
			"KeyValueManager": {"KeyValue", "CreateKeyValue", "DeleteKeyValue", "KeyValueStoreNames",
				"KeyValueStores"},
			"ObjectStoreManager": {"ObjectStore", "CreateObjectStore", "DeleteObjectStore",
				"ObjectStoreNames", "ObjectStores"},
			"Subscription": {"ConsumerInfo"},
		},
		module + jsapiIn: {"API": {"Subject"}},
	}
}

// consumerManager is the consumer methods jetstream declares twice, on the
// client (StreamConsumerManager) and on a stream (ConsumerManager); only the
// stream's lists and unpins.
func consumerManager(on string) []string {
	ms := []string{"CreateOrUpdateConsumer", "CreateConsumer", "UpdateConsumer", "OrderedConsumer",
		"Consumer", "DeleteConsumer", "PauseConsumer", "ResumeConsumer", "ResetConsumer",
		"ResetConsumerToSequence", "CreateOrUpdatePushConsumer", "CreatePushConsumer",
		"UpdatePushConsumer", "PushConsumer"}
	if on == "ConsumerManager" {
		ms = append(ms, "ListConsumers", "ConsumerNames", "UnpinConsumer")
	}
	return ms
}

// firstAnswer is the client's requests for what a stream is and holds, which each
// take the first member's answer: that of one whose copy stopped while it led,
// which names no leader, before the leader's (internal/jsapi's LookupStreamWith).
var firstAnswer = map[string]bool{
	"jetstream.StreamManager.Stream": true, "jetstream.Stream.Info": true,
	"jetstream.KeyValue.Status": true, "jetstream.ObjectStore.Status": true,
}

// Marker is the comment that names a request's bound where the gate cannot
// see one ([Scan]).
const Marker = "//metaterm:bound"

// Site is one counted request: where, and which method.
type Site struct {
	File   string // relative to the module root, slash-separated
	Line   int
	Method string // "jetstream.Stream.Info"
}

func (s Site) String() string { return fmt.Sprintf("%s:%d: %s", s.File, s.Line, s.Method) }

// Report is what [Scan] found: every request it counts and every marker it
// refuses.
type Report struct {
	Sites   []Site
	Refused []string
	// FirstAnswers is every request that takes the first member's answer for
	// its stream's ([firstAnswer]), under a term or not.
	FirstAnswers []Site
	// Packages is how many packages were judged, so a walk that judged none
	// cannot pass.
	Packages int
}

// Scan type-checks every package of the module rooted at root that is not
// test support and judges every reference to a metadata request in its
// non-test files: counted unless it is inside a function literal handed to a
// term's helper, or on a line a [Marker] names.
func Scan(root string) (*Report, error) {
	module, err := modulePath(root)
	if err != nil {
		return nil, err
	}
	s := &scanner{root: root, fset: token.NewFileSet(), class: class(module),
		provision: module + jsprovisionIn, runners: map[string][]int{}, report: &Report{}}
	err = sourcetree.TypeCheck{
		Fset:   s.fset,
		Select: func(p *sourcetree.Listed) bool { return !support(p.ImportPath) },
		// WITH COMMENTS, which the check's own parse drops: they hold the markers.
		Parse: func(filename string) (*ast.File, error) {
			return parser.ParseFile(s.fset, filename, nil, parser.ParseComments|parser.SkipObjectResolution)
		},
		Info: func() *types.Info {
			return &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{},
				Selections: map[*ast.SelectorExpr]*types.Selection{}}
		},
	}.Run(root, func(u *sourcetree.Unit) error {
		s.report.Packages++
		return s.unit(u)
	})
	if err != nil {
		return nil, err
	}
	return s.report, nil
}

// support reports a test-support package: one whose directory name ends in
// "test" (queuetest, kvtest, linktest), the repository's convention, whose
// requests serve a test and are bounded by it.
func support(importPath string) bool { return strings.HasSuffix(path.Base(importPath), "test") }

type scanner struct {
	root      string
	fset      *token.FileSet
	class     map[string]map[string][]string
	provision string
	// runners is every function found to hand a function parameter whole to
	// a term's helper, by [types.Func.FullName], with those parameters'
	// indexes: a literal in that place runs under the helper's term.
	runners map[string][]int
	report  *Report
}

// unit judges one type-checked package.
func (s *scanner) unit(u *sourcetree.Unit) error {
	s.findRunners(u)
	for _, f := range u.Files {
		name := s.fset.Position(f.Pos()).Filename
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(s.root, name)
		if err != nil {
			return err
		}
		s.file(u.Info, f, filepath.ToSlash(rel), src)
	}
	return nil
}

// marker is one [Marker] comment: the line it covers, and whether a counted
// request stands there.
type marker struct {
	at      int // the comment's own line
	covers  int
	reason  string
	covered bool
}

// file judges one file of a unit.
func (s *scanner) file(info *types.Info, f *ast.File, rel string, src []byte) {
	markers := s.markers(f, rel, src)
	var stack []ast.Node
	var covered []bool
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack, covered = stack[:len(stack)-1], covered[:len(covered)-1]
			return true
		}
		inside := len(covered) > 0 && covered[len(covered)-1]
		if lit, ok := n.(*ast.FuncLit); ok && !inside && len(stack) > 0 {
			inside = s.handedToTerm(info, stack[len(stack)-1], lit)
		}
		stack, covered = append(stack, n), append(covered, inside)
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		method, ok := s.counted(info, sel)
		if !ok {
			return true
		}
		line := s.fset.Position(sel.Sel.Pos()).Line
		if firstAnswer[method] {
			s.report.FirstAnswers = append(s.report.FirstAnswers, Site{File: rel, Line: line, Method: method})
		}
		if inside {
			return true
		}
		if m := markers[line]; m != nil {
			m.covered = true
			return true
		}
		s.report.Sites = append(s.report.Sites, Site{File: rel, Line: line, Method: method})
		return true
	})
	for _, m := range markers {
		switch {
		case m.reason == "":
			s.refuse(rel, m.at, "%s names no reason: say why the request's bound is its real one", Marker)
		case !m.covered:
			s.refuse(rel, m.at, "%s covers line %d, which holds no metadata request: delete it", Marker, m.covers)
		}
	}
}

func (s *scanner) refuse(rel string, line int, format string, args ...any) {
	s.report.Refused = append(s.report.Refused, fmt.Sprintf("%s:%d: ", rel, line)+fmt.Sprintf(format, args...))
}

// markers is every [Marker] in f by the line it covers: its own when code
// stands before it on its line, else the line under it.
func (s *scanner) markers(f *ast.File, rel string, src []byte) map[int]*marker {
	lines := bytes.Split(src, []byte("\n"))
	out := map[int]*marker{}
	for _, g := range f.Comments {
		for _, c := range g.List {
			rest, ok := strings.CutPrefix(c.Text, Marker)
			if !ok {
				continue
			}
			if rest != "" && rest[0] != ' ' {
				s.refuse(rel, s.fset.Position(c.Pos()).Line, "%s is followed by %q: write it, a space and the reason",
					Marker, rest)
				continue
			}
			pos := s.fset.Position(c.Pos())
			m := &marker{at: pos.Line, covers: pos.Line, reason: strings.TrimSpace(rest)}
			if before := lines[pos.Line-1][:pos.Column-1]; len(bytes.TrimSpace(before)) == 0 {
				m.covers++
			}
			if prior := out[m.covers]; prior != nil {
				s.refuse(rel, m.at, "a second %s for line %d, which line %d already covers", Marker, m.covers, prior.at)
				continue
			}
			out[m.covers] = m
		}
	}
	return out
}

// counted names the metadata request sel selects, if it selects one: a
// method the class lists, by the type declaring it.
func (s *scanner) counted(info *types.Info, sel *ast.SelectorExpr) (string, bool) {
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() == types.FieldVal {
		return "", false
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok {
		return "", false
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return "", false
	}
	t := recv.Type()
	if p, isPointer := t.(*types.Pointer); isPointer {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return "", false
	}
	pkg := named.Obj().Pkg()
	if !slices.Contains(s.class[pkg.Path()][named.Obj().Name()], fn.Name()) {
		return "", false
	}
	return pkg.Name() + "." + named.Obj().Name() + "." + fn.Name(), true
}

// handedToTerm reports whether lit is an argument of the call parent, made to
// a term's helper — a function or method of jsprovision, or a runner of one
// — in a place that runs it under the helper's term.
func (s *scanner) handedToTerm(info *types.Info, parent ast.Node, lit *ast.FuncLit) bool {
	call, ok := parent.(*ast.CallExpr)
	if !ok {
		return false
	}
	i := slices.IndexFunc(call.Args, func(a ast.Expr) bool { return a == lit })
	return i >= 0 && s.term(info, call, i)
}

// term reports whether the call's argument i runs under a term's helper: a
// request the helper asks, a function of a context, never a callback beside
// it (a lost request's count) that the helper calls with none.
func (s *scanner) term(info *types.Info, call *ast.CallExpr, i int) bool {
	fn := callee(info, call)
	if fn == nil || !asksWithContext(fn.Signature(), i) {
		return false
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == s.provision {
		return true
	}
	return slices.Contains(s.runners[fn.Origin().FullName()], i)
}

// asksWithContext reports whether sig's parameter i is a function whose first
// parameter is a context.Context.
func asksWithContext(sig *types.Signature, i int) bool {
	params := sig.Params()
	if i >= params.Len() {
		if !sig.Variadic() || params.Len() == 0 {
			return false
		}
		i = params.Len() - 1
	}
	t := params.At(i).Type()
	if sig.Variadic() && i == params.Len()-1 {
		if sl, ok := t.(*types.Slice); ok {
			t = sl.Elem()
		}
	}
	f, ok := t.Underlying().(*types.Signature)
	return ok && f.Params().Len() > 0 && f.Params().At(0).Type().String() == "context.Context"
}

// callee is the function or method call calls, nil for anything else (a
// function value, a conversion, a builtin).
func callee(info *types.Info, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch x := fun.(type) {
	case *ast.IndexExpr:
		fun = x.X
	case *ast.IndexListExpr:
		fun = x.X
	}
	var obj types.Object
	switch x := fun.(type) {
	case *ast.Ident:
		obj = info.Uses[x]
	case *ast.SelectorExpr:
		if sel := info.Selections[x]; sel != nil {
			obj = sel.Obj()
		} else {
			obj = info.Uses[x.Sel]
		}
	}
	fn, _ := obj.(*types.Func)
	return fn
}

// findRunners records every function of u that hands one of its function
// parameters whole to a term's helper, in the helper's place for it, and
// uses it nowhere else: a literal handed to that parameter runs under the
// term as surely as one handed to the helper. Found from the body, never the
// name, and asked again until no more are found, since a runner may hand its
// parameter to another.
func (s *scanner) findRunners(u *sourcetree.Unit) {
	for found := true; found; {
		found = false
		for _, f := range u.Files {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				fn, ok := u.Info.Defs[fd.Name].(*types.Func)
				if !ok {
					continue
				}
				key := fn.FullName()
				params := fn.Signature().Params()
				for i := range params.Len() {
					p := params.At(i)
					if _, isFunc := p.Type().Underlying().(*types.Signature); !isFunc ||
						slices.Contains(s.runners[key], i) || !s.handsOnlyToTerm(u.Info, fd.Body, p) {
						continue
					}
					s.runners[key] = append(s.runners[key], i)
					found = true
				}
			}
		}
	}
}

// handsOnlyToTerm reports whether every use of p in body is as an argument a
// term's helper runs, and there is at least one.
func (s *scanner) handsOnlyToTerm(info *types.Info, body *ast.BlockStmt, p *types.Var) bool {
	handed, other := 0, 0
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			for i, a := range x.Args {
				if id, ok := ast.Unparen(a).(*ast.Ident); ok && info.Uses[id] == p {
					if s.term(info, x, i) {
						handed++
					} else {
						other++
					}
				}
			}
			ast.Inspect(x.Fun, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && info.Uses[id] == p {
					other++
				}
				return true
			})
			for _, a := range x.Args {
				if _, ok := ast.Unparen(a).(*ast.Ident); !ok {
					ast.Inspect(a, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && info.Uses[id] == p {
							other++
						}
						return true
					})
				}
			}
			return false
		case *ast.Ident:
			if info.Uses[x] == p {
				other++
			}
		}
		return true
	})
	return handed > 0 && other == 0
}

// modulePath is the module path root's go.mod declares.
func modulePath(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("metaterm: the scan starts at a module's root, and %s holds no readable go.mod: %w",
			root, err)
	}
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			name := strings.TrimSpace(rest)
			if unq, err := strconv.Unquote(name); err == nil {
				name = unq
			}
			return name, nil
		}
	}
	return "", fmt.Errorf("metaterm: %s/go.mod declares no module", root)
}
