package loggate

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// WHAT A HOSTED OPERATOR COLLECTS IS info AND ABOVE, and none of it may carry a
// company's content: a message, a page or a file, a prompt, a model's or a
// tool's output, a secret or a token. Debug may, for a person diagnosing their
// own node. Every request's lines name its client and its id one way
// (logging.RemoteKey, logging.RequestIDKey), so a collector can mask the one
// and join on the other. These gates read every non-test file of the tree.
//
// THE LISTS ARE A FLOOR, as every grep gate's is: they catch content logged
// under the names it is written under, and a field the tree uses for words.

// contentKeys are attribute names for words somebody wrote or a model said.
// `answer` and `said` are not here: the tree uses both for a vendor's reply, a
// status code and an engine enum.
var contentKeys = []string{
	"arguments", "body", "content", "contents", "diff", "excerpt", "output", "patch",
	"prompt", "prompts", "reply", "response", "snippet", "stderr", "stdout",
	"summary", "text", "transcript",
}

// contentFields are struct fields holding content or a credential, flagged
// when a collected line's value ends in one (`msg.Body`, not `msg.Body.Len`).
// `words` is what a model said beside a closed decision (internal/engine).
var contentFields = []string{
	"AccessToken", "APIKey", "AdminToken", "Body", "BotToken", "ClientSecret", "Content",
	"Contents", "Excerpt", "Password", "PrivateKey", "Prompt", "Prompts", "RefreshToken",
	"Reply", "Secret", "SigningSecret", "Snippet", "Stderr", "Stdout", "Summary", "Text",
	"Token", "Transcript", "WebhookSecret", "words",
}

// recordKeys are what a record writes itself, once.
var recordKeys = []string{slog.TimeKey, slog.LevelKey, slog.MessageKey}

// exempt are the findings a reviewer has read and kept, each with why. An
// entry that matches nothing fails, so a fixed line leaves the list.
var exempt = []struct{ file, key, why string }{
	{"internal/sandbox/local_home.go", "path",
		"cut.Secret is the path of the credential file a cached home left, never its value"},
}

// TestNoCollectedLineCarriesCompanyContent: no info, warn or error line carries
// content under a content name or out of a content field.
//
// Mutation: log `"body", m.Body` at info anywhere in the tree, and this fails.
func TestNoCollectedLineCarriesCompanyContent(t *testing.T) {
	t.Parallel()
	for src, want := range map[string][]string{
		`package p; func f() { log.Info("chat_posted", "room", r, "body", m.Body) }`: {"content field", "content key"},
		`package p; func f() { log.WarnContext(ctx, "x", "detail", reply.Text) }`:    {"content field"},
		`package p; func f() { log.Log(ctx, slog.LevelError, "x", slog.String("prompt", p)) }`: {
			"content key"},
		`package p; func f() { l := log.With("token", c.Token); _ = l }`:             {"content field"},
		`package p; func f() { log.Error("x", slog.Group("g", "output", out)) }`:     {"content key"},
		`package p; func f() { log.Info("x", "content", string(file.Contents)) }`:    {"content field", "content key"},
		`package p; func f() { log.Info("x", "reason", got.words) }`:                 {"content field"},
		`package p; func f() { log.Debug("x", "body", m.Body, "prompt", p) }`:        nil,
		`package p; func f() { log.DebugContext(ctx, "x", "response", text) }`:       nil,
		`package p; func f() { log.Log(ctx, slog.LevelDebug, "x", "text", t) }`:      nil,
		`package p; func f() { log.Info("x", "body_bytes", len(m.Body)) }`:           nil,
		`package p; func f() { log.Info("x", "answer_held", run.Answer.Held) }`:      nil,
		`package p; func f() { log.Info("x", "tokens", m.Body.Tokens, "id", m.ID) }`: nil,
	} {
		if got := kinds(findingsIn(t, src)); !slices.Equal(got, want) {
			t.Errorf("control: %s\n\tfound %v, want %v", src, got, want)
		}
	}
	checkTree(t, "content key", "content field")
}

// TestARequestsLinesNameItsClientAndIDOneWay: the client's address is written
// through logging.Remote and nothing else, the request id only by the context
// a request's handler logs through, and every line a handler writes goes
// through its request's context, which is what puts `request_id` on it.
//
// Mutation: log `"source", sourceOf(r)` or `"remote", g.Client(r)`, or a plain
// log.Warn in an http handler, and this fails.
func TestARequestsLinesNameItsClientAndIDOneWay(t *testing.T) {
	t.Parallel()
	for src, want := range map[string][]string{
		`package p; func f(r *http.Request) { log.Warn("x", "remote", g.Client(r)) }`:                     {"fixed name"},
		`package p; func f() { log.Info("x", "request_id", id) }`:                                         {"fixed name"},
		`package p; func f(r *http.Request) { log.Warn("x", "source", sourceOf(r)) }`:                     {"client address"},
		`package p; func f(r *http.Request) { log.Info("x", "peer", r.RemoteAddr) }`:                      {"client address"},
		`package p; func f(r *http.Request) { log.Info("x", "ip", auth.ClientOf(r)) }`:                    {"client address"},
		`package p; func f(r *http.Request) { log.Debug("x", logging.Remote(g.Client(r))) }`:              nil,
		`package p; func f(w http.ResponseWriter, r *http.Request) { log.Warn("x") }`:                     {"request context"},
		`package p; func f(w http.ResponseWriter, r *http.Request) { log.WarnContext(r.Context(), "x") }`: nil,
		`package p; func f(w http.ResponseWriter, r *http.Request) {
			go func() { log.Info("x") }() }`: {"request context"},
		`package p; func f(r *http.Request) { log.Info("x") }`: nil,
	} {
		if got := kinds(findingsIn(t, src)); !slices.Equal(got, want) {
			t.Errorf("control: %s\n\tfound %v, want %v", src, got, want)
		}
	}
	checkTree(t, "fixed name", "client address", "request context")
}

// TestNoAttributeTakesARecordsOwnKey: a record writes its time, its level and its
// event once, and a reader of the JSON takes a second key of the same name for the
// first: how full a node was became the level of the line that said so.
//
// Mutation: log `"level", m.Level` anywhere in the tree, and this fails.
func TestNoAttributeTakesARecordsOwnKey(t *testing.T) {
	t.Parallel()
	for src, want := range map[string][]string{
		`package p; func f() { log.Info("x", "seat", s, "level", m.Level) }`:     {"record key"},
		`package p; func f() { log.DebugContext(ctx, "x", "msg", line) }`:        {"record key"},
		`package p; func f() { log.Warn("x", slog.Time("time", at)) }`:           {"record key"},
		`package p; func f() { log.Info("x", "to_level", m.Level, "times", n) }`: nil,
	} {
		if got := kinds(findingsIn(t, src)); !slices.Equal(got, want) {
			t.Errorf("control: %s\n\tfound %v, want %v", src, got, want)
		}
	}
	checkTree(t, "record key")
}

// finding is one line a gate refuses.
type finding struct {
	pos, kind, key, what string
}

func kinds(fs []finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.kind)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func findingsIn(t *testing.T, src string) []finding {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "control.go", src, 0)
	if err != nil {
		t.Fatalf("control %q: %v", src, err)
	}
	return check(fset, f)
}

// checkTree runs the gates over every non-test file under internal/ and cmd/
// and fails on each finding of the named kinds an exemption does not keep.
func checkTree(t *testing.T, want ...string) {
	t.Helper()
	root := sourcetree.Root(t)
	files, used := 0, map[int]bool{}
	for _, dir := range []string{"internal", "cmd"} {
		err := sourcetree.Walk(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return fs.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			files++
			rel, _ := filepath.Rel(root, path)
			for _, hit := range check(fset, f) {
				if !slices.Contains(want, hit.kind) {
					continue
				}
				if i := slices.IndexFunc(exempt, func(e struct{ file, key, why string }) bool {
					return e.file == filepath.ToSlash(rel) && e.key == hit.key
				}); i >= 0 {
					used[i] = true
					continue
				}
				t.Errorf("%s: %s (%s)", hit.pos, hit.what, hit.kind)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 1000 {
		t.Fatalf("read %d files, so the gate certifies nothing", files)
	}
	if slices.Contains(want, "content field") {
		for i, e := range exempt {
			if !used[i] {
				t.Errorf("exempt names %s's %q, which no line logs any more: drop it", e.file, e.key)
			}
		}
	}
}

// collected maps a log method to where its attributes start and whether its
// level is one a hosted operator collects; Log and LogAttrs read the level.
var methods = map[string]struct {
	msg       int
	collected bool
}{
	"Debug": {0, false}, "Info": {0, true}, "Warn": {0, true}, "Error": {0, true},
	"DebugContext": {1, false}, "InfoContext": {1, true}, "WarnContext": {1, true},
	"ErrorContext": {1, true}, "Log": {2, true}, "LogAttrs": {2, true}, "With": {-1, true},
}

// check is every finding in one file.
func check(fset *token.FileSet, f *ast.File) []finding {
	var out []finding
	report := func(n ast.Node, kind, key, what string) {
		out = append(out, finding{pos: fset.Position(n.Pos()).String(), kind: kind, key: key, what: what})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		attrs, collected, ok := logCall(call)
		if !ok {
			return true
		}
		pairs(attrs, func(key string, value ast.Expr) {
			switch {
			case key == "remote" || key == "request_id":
				report(value, "fixed name", key, fmt.Sprintf("%q is written by logging.Remote or "+
					"the request's context alone", key))
			case slices.Contains(recordKeys, key):
				report(value, "record key", key, fmt.Sprintf("%q is written by the record itself: "+
					"give the attribute a name of its own", key))
			case clientAddress(value):
				report(value, "client address", key, fmt.Sprintf("a client's address is logged "+
					"as logging.Remote, not as %q", key))
			}
			if !collected {
				return
			}
			if slices.Contains(contentKeys, strings.ToLower(key)) {
				report(value, "content key", key, fmt.Sprintf("%q carries content at a collected "+
					"level: log its size, or log it at debug", key))
			}
			if field := contentField(value); field != "" {
				report(value, "content field", key, fmt.Sprintf("%q carries .%s at a collected "+
					"level: log its size, or log it at debug", key, field))
			}
		})
		return true
	})
	handlers(f, func(call *ast.CallExpr) {
		report(call, "request context", "", "a handler logs through its request's context, "+
			"which carries request_id: use the method's Context form")
	})
	return out
}

// logCall is a call's attributes and whether its level is collected, false
// for a call that is not a log line (its message is not a string literal).
func logCall(call *ast.CallExpr) ([]ast.Expr, bool, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false, false
	}
	m, ok := methods[sel.Sel.Name]
	if !ok {
		return nil, false, false
	}
	if m.msg < 0 {
		return call.Args, true, true
	}
	if len(call.Args) <= m.msg {
		return nil, false, false
	}
	if lit, ok := call.Args[m.msg].(*ast.BasicLit); !ok || lit.Kind != token.STRING {
		return nil, false, false
	}
	collected := m.collected
	if m.msg == 2 {
		if lvl, ok := call.Args[1].(*ast.SelectorExpr); ok && lvl.Sel.Name == "LevelDebug" {
			collected = false
		}
	}
	return call.Args[m.msg+1:], collected, true
}

// pairs hands each key and value of a line's attributes to fn: a literal key
// and the value after it, and an slog constructor's, a group's recursively.
func pairs(args []ast.Expr, fn func(string, ast.Expr)) {
	for i := 0; i < len(args); i++ {
		if lit, ok := args[i].(*ast.BasicLit); ok && lit.Kind == token.STRING && i+1 < len(args) {
			key, _ := strconv.Unquote(lit.Value)
			fn(key, args[i+1])
			i++
			continue
		}
		call, ok := args[i].(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if pkg, isIdent := sel.X.(*ast.Ident); !isIdent || pkg.Name != "slog" {
			continue
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		key, _ := strconv.Unquote(lit.Value)
		if sel.Sel.Name == "Group" {
			pairs(call.Args[1:], fn)
		} else if len(call.Args) == 2 {
			fn(key, call.Args[1])
		}
	}
}

// contentField is the content field value ends in, or "". A field read on the
// way to another (`run.Answer.Held`) is not the value; a size is not content.
func contentField(value ast.Expr) string {
	switch x := value.(type) {
	case *ast.SelectorExpr:
		if slices.Contains(contentFields, x.Sel.Name) {
			return x.Sel.Name
		}
		return calledIn(x.X)
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && (id.Name == "len" || id.Name == "cap") {
			return ""
		}
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "utf8" {
				return ""
			}
		}
		for _, a := range x.Args {
			if field := contentField(a); field != "" {
				return field
			}
		}
	case *ast.ParenExpr:
		return contentField(x.X)
	case *ast.BinaryExpr:
		if field := contentField(x.X); field != "" {
			return field
		}
		return contentField(x.Y)
	case *ast.IndexExpr:
		return contentField(x.X)
	case *ast.SliceExpr:
		return contentField(x.X)
	}
	return ""
}

// calledIn is a content field read inside a call on the way to a selector's
// receiver (`f(m.Body).Len` is not content; `strings.Fields(m.Body)[0]` is).
func calledIn(x ast.Expr) string {
	switch y := x.(type) {
	case *ast.SelectorExpr:
		return calledIn(y.X)
	case *ast.CallExpr:
		return contentField(y)
	case *ast.IndexExpr:
		return contentField(y)
	}
	return ""
}

// clientAddress reports a value read off a request's peer or the guard's
// client resolution (auth.ClientOf, Guard.Client).
func clientAddress(value ast.Expr) bool {
	found := false
	ast.Inspect(value, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name == "RemoteAddr" || x.Sel.Name == "RemoteAddress" {
				found = true
			}
		case *ast.CallExpr:
			switch fun := x.Fun.(type) {
			case *ast.Ident:
				found = found || fun.Name == "ClientOf" || fun.Name == "sourceOf"
			case *ast.SelectorExpr:
				found = found || fun.Sel.Name == "ClientOf" || (fun.Sel.Name == "Client" && len(x.Args) == 1)
			}
		}
		return !found
	})
	return found
}

// handlers hands fn every plain log call (no context) made inside a function
// holding an http.ResponseWriter and a named *http.Request, closures included,
// except one taking a request of its own, which is judged on its own.
func handlers(f *ast.File, fn func(*ast.CallExpr)) {
	ast.Inspect(f, func(n ast.Node) bool {
		var ft *ast.FuncType
		var body *ast.BlockStmt
		switch x := n.(type) {
		case *ast.FuncDecl:
			ft, body = x.Type, x.Body
		case *ast.FuncLit:
			ft, body = x.Type, x.Body
		default:
			return true
		}
		if body == nil || !servesHTTP(ft) {
			return true
		}
		ast.Inspect(body, func(m ast.Node) bool {
			if lit, ok := m.(*ast.FuncLit); ok && takesRequest(lit.Type) {
				return false
			}
			call, ok := m.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			switch sel.Sel.Name {
			case "Debug", "Info", "Warn", "Error":
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					fn(call)
				}
			}
			return true
		})
		return true
	})
}

// servesHTTP reports a function holding a response writer and a named request.
func servesHTTP(ft *ast.FuncType) bool {
	writer, request := false, false
	for _, field := range ft.Params.List {
		writer = writer || isHTTP(field.Type, "ResponseWriter")
		if star, ok := field.Type.(*ast.StarExpr); ok && isHTTP(star.X, "Request") {
			request = len(field.Names) == 1 && field.Names[0].Name != "_"
		}
	}
	return writer && request
}

// takesRequest reports a function taking an *http.Request.
func takesRequest(ft *ast.FuncType) bool {
	for _, field := range ft.Params.List {
		if star, ok := field.Type.(*ast.StarExpr); ok && isHTTP(star.X, "Request") {
			return true
		}
	}
	return false
}

func isHTTP(x ast.Expr, name string) bool {
	sel, ok := x.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "http" && sel.Sel.Name == name
}
