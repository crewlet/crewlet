package wordsgate

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/words/wordstest"
)

// A NEW SETTING HAS THE WORD THE PAGE HAS. Both configuration files' keys and
// fixed values are read from schema/, which a test holds to the Go types.
// Mutation: add a key `seat_limit` to either schema, or a value `per_unit` to
// one of its enums.
func TestNoSettingIsNamedWithAnOldWord(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	var names []wordstest.Name
	for _, file := range []string{"company", "bootstrap"} {
		in := "schema/" + file + ".schema.json"
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(in)))
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		names = append(names, settings(schema, file, in)...)
	}
	wordstest.Hold(t, names, map[wordstest.Kind]int{wordstest.Key: 500, wordstest.Value: 180})
}

// settings is every key and fixed value below node, whose own place is at: the
// file, then the block a key is in, and for a value the key it is given to.
func settings(node any, at, in string) []wordstest.Name {
	var out []wordstest.Name
	switch node := node.(type) {
	case []any:
		for _, child := range node {
			out = append(out, settings(child, at, in)...)
		}
	case map[string]any:
		for word, child := range node {
			switch word {
			case "properties", "$defs":
				children, _ := child.(map[string]any)
				for name, below := range children {
					if word == "properties" {
						out = append(out, wordstest.Name{Kind: wordstest.Key, At: at, Text: name, In: in + " (" + at + ")"})
						out = append(out, settings(below, at+"."+name, in)...)
						continue
					}
					file, _, _ := strings.Cut(at, ".")
					out = append(out, settings(below, file+"."+name, in)...)
				}
			case "enum", "const":
				values, several := child.([]any)
				if !several {
					values = []any{child}
				}
				for _, value := range values {
					if text, ok := value.(string); ok {
						out = append(out, wordstest.Name{Kind: wordstest.Value, At: at, Text: text, In: in + " (" + at + ")"})
					}
				}
			default:
				out = append(out, settings(child, at, in)...)
			}
		}
	}
	return out
}

// A NEW FLAG, COMMAND, QUESTION OR PARAMETER HAS THE WORD THE PAGE HAS. Each is
// read off the module's types where it is declared: the name a flag.FlagSet of
// cmd/crewlet is given, the cases of a command's switch, the name a question is
// registered under, and every name a question's parameters are read by, also
// where a helper or a table of names stands between. Mutation: give any of them
// an older word, or read a parameter by a name this cannot trace.
func TestNoFlagCommandOrQuestionIsNamedWithAnOldWord(t *testing.T) {
	t.Parallel()
	w := walkModule(t)
	for _, place := range w.untraced {
		t.Errorf("%s: write the name as a constant, or as an element of a literal the loop ranges over, "+
			"so that this gate can read it", place)
	}
	wordstest.Hold(t, w.names, map[wordstest.Kind]int{wordstest.Flag: 180, wordstest.Command: 120,
		wordstest.Question: 150, wordstest.Parameter: 450})
}

// nameReaders are the methods that are given a name people write, by their full
// name: the kind of it, and which argument it is.
var nameReaders = func() map[string]named {
	out := map[string]named{"(*" + module + "/internal/api/queries.Registry).Register": {wordstest.Question, 0}}
	for _, method := range []string{"Bool", "BoolFunc", "Duration", "Float64", "Func", "Int", "Int64", "String", "Uint", "Uint64"} {
		out["(*flag.FlagSet)."+method] = named{wordstest.Flag, 0}
	}
	for _, method := range []string{"BoolVar", "DurationVar", "Float64Var", "Int64Var", "IntVar", "StringVar", "TextVar",
		"Uint64Var", "UintVar", "Var"} {
		out["(*flag.FlagSet)."+method] = named{wordstest.Flag, 1}
	}
	for _, params := range []string{"/internal/api/queries.Params", "/internal/worklet.Params"} {
		for _, method := range []string{"Bool", "Has", "Int", "List", "String", "WholeInt"} {
			out["("+module+params+")."+method] = named{wordstest.Parameter, 0}
		}
	}
	return out
}()

// named is the kind of name a function is given, and the argument it is.
type named struct {
	kind wordstest.Kind
	arg  int
}

// computed are the names no constant says, by the expression that makes them,
// each held somewhere else.
var computed = map[string]string{
	"lossFlag(loss)": "a flag for each loss a node's removal may cause, which coord.RemovalLoss names",
}

// nameWalk reads names off one package after another, each after all it
// imports. through is every function that hands an argument of its own to a
// reader, so its callers are where the name is written.
type nameWalk struct {
	through  map[string][]named
	names    []wordstest.Name
	untraced []string
}

// read adds the names one package's calls are given. A COMMAND'S FLAGS ALONE:
// another program's (a box's helper, a gate's tool) nobody types.
func (n *nameWalk) read(u *sourcetree.Unit, at func(ast.Expr) string) {
	pkg := strings.TrimPrefix(u.Package.ImportPath, module+"/")
	r := packageNames{nameWalk: n, info: u.Info, at: at, pkg: path.Base(pkg), command: pkg == "cmd/crewlet",
		params: map[types.Object]owned{}, values: map[types.Object]ast.Expr{}, ranges: map[types.Object]ranged{}}
	for _, file := range u.Files {
		r.declared(file)
	}
	// A HELPER MAY CALL A HELPER and stand below its callers, so the package
	// is read until no function is found that passes a name on.
	for found := -1; found != r.passing(); {
		found = r.passing()
		r.found, r.lost = nil, nil
		for _, file := range u.Files {
			r.calls(file)
		}
	}
	n.names, n.untraced = append(n.names, r.found...), append(n.untraced, r.lost...)
}

// packageNames is one package being read.
type packageNames struct {
	*nameWalk
	info    *types.Info
	at      func(ast.Expr) string
	pkg     string
	command bool
	params  map[types.Object]owned    // a parameter's function, and its place in it
	values  map[types.Object]ast.Expr // what a variable was declared with
	ranges  map[types.Object]ranged   // the loop a variable is of
	found   []wordstest.Name
	lost    []string
}

type owned struct {
	fn  string
	arg int
}

type ranged struct {
	over ast.Expr
	key  bool
}

func (r *packageNames) passing() int {
	sum := 0
	for _, passes := range r.through {
		sum += len(passes)
	}
	return sum
}

// key names a function or a variable holding one, the same from every package
// that reads it: an import's objects are not the ones its own check made.
func key(o types.Object) string {
	if fn, ok := o.(*types.Func); ok {
		return fn.FullName()
	}
	return fmt.Sprintf("%s@%d", o.Name(), o.Pos())
}

// declared records what the file's variables and parameters are.
func (r *packageNames) declared(file *ast.File) {
	params := func(fn string, fields *ast.FieldList) {
		i := 0
		for _, field := range fields.List {
			for _, name := range field.Names {
				r.params[r.info.Defs[name]] = owned{fn, i}
				i++
			}
			if len(field.Names) == 0 {
				i++
			}
		}
	}
	variable := func(name ast.Expr, value ast.Expr) {
		id, ok := name.(*ast.Ident)
		if !ok || r.info.Defs[id] == nil {
			return
		}
		r.values[r.info.Defs[id]] = value
		if fn, ok := ast.Unparen(value).(*ast.FuncLit); ok {
			params(key(r.info.Defs[id]), fn.Type.Params)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			params(key(r.info.Defs[node.Name]), node.Type.Params)
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if i < len(node.Values) {
					variable(name, node.Values[i])
				}
			}
		case *ast.AssignStmt:
			for i, name := range node.Lhs {
				if len(node.Lhs) == len(node.Rhs) {
					variable(name, node.Rhs[i])
				}
			}
		case *ast.RangeStmt:
			for i, name := range []ast.Expr{node.Key, node.Value} {
				if id, ok := name.(*ast.Ident); ok && r.info.Defs[id] != nil {
					r.ranges[r.info.Defs[id]] = ranged{node.X, i == 0}
				}
			}
		}
		return true
	})
}

// calls reads every call of the file, and the switch of every command.
func (r *packageNames) calls(file *ast.File) {
	for _, decl := range file.Decls {
		where := "init"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			where = fn.Name.Name
		}
		where = r.pkg + "." + where
		ast.Inspect(decl, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SwitchStmt:
				if tag, ok := node.Tag.(*ast.Ident); ok && r.command && (tag.Name == "cmd" || tag.Name == "sub") {
					for _, clause := range node.Body.List {
						for _, text := range clause.(*ast.CaseClause).List {
							r.take(wordstest.Command, where, text)
						}
					}
				}
			case *ast.CallExpr:
				for _, reads := range r.readers(node) {
					if reads.kind == wordstest.Flag && !r.command || reads.arg >= len(node.Args) {
						continue
					}
					r.take(reads.kind, where, node.Args[reads.arg])
				}
			}
			return true
		})
	}
}

// readers is the names a call is given: none for most.
func (r *packageNames) readers(call *ast.CallExpr) []named {
	fun := ast.Unparen(call.Fun)
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		fun = sel.Sel
	}
	id, ok := fun.(*ast.Ident)
	if !ok || r.info.Uses[id] == nil {
		return nil
	}
	callee := key(r.info.Uses[id])
	if reads, ok := nameReaders[callee]; ok {
		return []named{reads}
	}
	return r.through[callee]
}

// take records the name expr is: itself where it is a constant, each element of
// the literal a loop takes it from, and where the function is handed it, that
// its callers write it.
func (r *packageNames) take(kind wordstest.Kind, where string, expr ast.Expr) {
	add := func(e ast.Expr) bool {
		text, ok := constantText(r.info, e)
		if ok && text != "" {
			r.found = append(r.found, wordstest.Name{Kind: kind, At: where, Text: text, In: r.at(e)})
		}
		return ok
	}
	if add(expr) {
		return
	}
	of, field := ast.Unparen(expr), types.Object(nil)
	if sel, ok := of.(*ast.SelectorExpr); ok {
		of, field = sel.X, r.info.Uses[sel.Sel]
	}
	if id, ok := of.(*ast.Ident); ok {
		object := r.info.Uses[id]
		if owner, ok := r.params[object]; ok && field == nil {
			if pass := (named{kind, owner.arg}); !slices.Contains(r.through[owner.fn], pass) {
				r.through[owner.fn] = append(r.through[owner.fn], pass)
			}
			return
		}
		if loop, ok := r.ranges[object]; ok && r.fromLoop(loop, field, add) {
			return
		}
	}
	if _, ok := computed[types.ExprString(expr)]; !ok {
		r.lost = append(r.lost, fmt.Sprintf("%s reads the %s %s", r.at(expr), kind, types.ExprString(expr)))
	}
}

// fromLoop hands add each name a loop takes from the literal it ranges over, and
// is whether it could: every one has to be a constant. What the CALLER sent
// (Params.Keys) is nobody's declaration, and is no fault.
func (r *packageNames) fromLoop(loop ranged, field types.Object, add func(ast.Expr) bool) bool {
	over := ast.Unparen(loop.over)
	if call, ok := over.(*ast.CallExpr); ok {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Keys" && len(call.Args) == 0
	}
	if id, ok := over.(*ast.Ident); ok {
		over = r.values[r.info.Uses[id]]
	}
	list, ok := over.(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, element := range list.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if element = pair.Value; loop.key {
				element = pair.Key
			}
		}
		if field != nil {
			if element = fieldOf(r.info, element, field); element == nil {
				continue // the zero value, which names nothing
			}
		}
		if !add(element) {
			return false
		}
	}
	return true
}

// fieldOf is what a struct literal sets field to, or nil.
func fieldOf(info *types.Info, element ast.Expr, field types.Object) ast.Expr {
	literal, ok := element.(*ast.CompositeLit)
	if !ok {
		return element
	}
	shape, ok := types.Unalias(info.TypeOf(literal)).Underlying().(*types.Struct)
	if !ok {
		return element
	}
	for i, value := range literal.Elts {
		if pair, keyed := value.(*ast.KeyValueExpr); keyed {
			if name, ok := pair.Key.(*ast.Ident); ok && name.Name == field.Name() {
				return pair.Value
			}
		} else if i < shape.NumFields() && shape.Field(i).Name() == field.Name() {
			return value
		}
	}
	return nil
}

// EVERY WAY A NAME REACHES ITS READER IS FOLLOWED, and one this cannot follow is
// said rather than passed over. Mutation: drop any arm of [packageNames.take].
func TestAParametersNameIsReadHoweverItReachesItsReader(t *testing.T) {
	t.Parallel()
	const head = `package p
type Params struct{}
func (Params) String(key string) string { return "" }
func (Params) Keys() []string { return nil }
`
	for name, tc := range map[string]struct {
		body     string
		want     []string
		untraced int
	}{
		"as it is":                 {`func f(p Params) { p.String("a") }`, []string{"a"}, 0},
		"through a helper below":   {`func f(p Params) { g(p, "a") }; func g(p Params, key string) { p.String(key) }`, []string{"a"}, 0},
		"through two helpers":      {`func f(p Params) { g(p, "a") }; func g(p Params, key string) { h(key, p) }; func h(key string, p Params) { p.String(key) }`, []string{"a"}, 0},
		"through a closure":        {`func f(p Params) { text := func(name string) { p.String(name) }; text("a") }`, []string{"a"}, 0},
		"from a list":              {`func f(p Params) { for _, key := range []string{"a", "b"} { p.String(key) } }`, []string{"a", "b"}, 0},
		"from a list with a name":  {`var names = []string{"a"}; func f(p Params) { for _, key := range names { p.String(key) } }`, []string{"a"}, 0},
		"from a map's keys":        {`func f(p Params) { for key := range map[string]int{"a": 1} { p.String(key) } }`, []string{"a"}, 0},
		"from a field of a table":  {`func f(p Params) { for _, n := range []struct{ at int; key string }{{1, "a"}, {key: "b"}} { p.String(n.key) } }`, []string{"a", "b"}, 0},
		"one the caller sent":      {`func f(p Params) { for _, key := range p.Keys() { p.String(key) } }`, nil, 0},
		"one made as it is needed": {`func f(p Params, n int) { p.String("a" + string(rune(n))) }`, nil, 1},
	} {
		fset := token.NewFileSet()
		n := nameWalk{through: map[string][]named{"(p.Params).String": {{wordstest.Parameter, 0}}}}
		n.read(checked(t, fset, head+tc.body), func(ast.Expr) string { return "here" })
		var got []string
		for _, found := range n.names {
			got = append(got, found.Text)
		}
		if !slices.Equal(got, tc.want) || len(n.untraced) != tc.untraced {
			t.Errorf("%s: read %q with %d untraced, want %q with %d", name, got, len(n.untraced), tc.want, tc.untraced)
		}
	}
}

// checked is one package p of src alone, type-checked.
func checked(t *testing.T, fset *token.FileSet, src string) *sourcetree.Unit {
	t.Helper()
	file, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{},
		Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	pkg, err := new(types.Config).Check("p", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &sourcetree.Unit{Package: &sourcetree.Listed{ImportPath: "p"}, Files: []*ast.File{file}, Types: pkg, Info: info}
}
