package wordsgate

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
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
	wordstest.Hold(t, names, map[wordstest.Kind]int{wordstest.Key: 610, wordstest.Value: 228})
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
// cmd/crewlet is given, what a command is told apart by, the name a question is
// registered under, and every name a question's parameters are read by, also
// where a helper or a table of names stands between. A parameter counts for each
// question that takes it, and a flag where it is declared: commands that share a
// set of flags share its names. Mutation: give any of them an older word, or
// read a parameter by a name this cannot trace.
func TestNoFlagCommandOrQuestionIsNamedWithAnOldWord(t *testing.T) {
	t.Parallel()
	w := walkModule(t)
	for _, place := range w.untraced {
		t.Error(place)
	}
	wordstest.Hold(t, w.names, map[wordstest.Kind]int{wordstest.Flag: 224, wordstest.Command: 204,
		wordstest.Question: 177, wordstest.Parameter: 1220})
}

// nameReaders are the methods that are given a name people write, by their full
// name: the kind of it, and which argument it is.
//
// A FLAG SET'S ARE ITS OWN TYPE'S TO SAY: each method that is given a name and
// what the flag is for, and no list of them here that the next Go outgrows.
var nameReaders = func() map[string]named {
	out := map[string]named{"(*" + module + "/internal/api/queries.Registry).Register": {wordstest.Question, 0}}
	for method := range reflect.TypeFor[*flag.FlagSet]().Methods() {
		var texts []int
		for i := 1; i < method.Type.NumIn(); i++ {
			if method.Type.In(i) == reflect.TypeFor[string]() {
				texts = append(texts, i-1)
			}
		}
		if fails := method.Type.NumOut() == 1 && method.Type.Out(0) == reflect.TypeFor[error](); len(texts) > 1 && !fails {
			out["(*flag.FlagSet)."+method.Name] = named{wordstest.Flag, texts[0]}
		}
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

// computed are the calls that make a name out of a constant of a closed set,
// each with why its set may stand for it: every constant of the argument's type
// is read as the name.
var computed = map[string]string{
	"lossFlag": "a flag for each loss a node's removal may cause, which coord.RemovalLoss names",
}

// nameWalk reads names off one package after another, each after all it
// imports. through is every function that hands an argument of its own to a
// reader, so its callers are where the name is written.
type nameWalk struct {
	through  map[string][]named
	found    []foundName
	untraced []string
	uses     map[string]map[string]bool // the functions each one names, of the packages that read parameters
	answers  map[string]map[string]bool // the functions each question is answered with
	made     map[string]bool            // the entries of computed a name was made by
}

// foundName is a name and the function it was read in.
type foundName struct {
	wordstest.Name
	fn string
}

func newNameWalk() *nameWalk {
	return &nameWalk{through: map[string][]named{}, uses: map[string]map[string]bool{},
		answers: map[string]map[string]bool{}, made: map[string]bool{}}
}

// names are the names read, a parameter once for each question whose answer
// reads it: a helper that many questions share would otherwise pass its older
// word on to the next one unseen. One that no question reaches keeps the
// function's name.
func (n *nameWalk) names() []wordstest.Name {
	askedBy := map[string][]string{}
	for question, answers := range n.answers {
		reached := map[string]bool{}
		var reach func(map[string]bool)
		reach = func(functions map[string]bool) {
			for fn := range functions {
				if !reached[fn] {
					reached[fn] = true
					reach(n.uses[fn])
				}
			}
		}
		reach(answers)
		for fn := range reached {
			askedBy[fn] = append(askedBy[fn], question)
		}
	}
	var out []wordstest.Name
	for _, name := range n.found {
		if questions := askedBy[name.fn]; name.Kind == wordstest.Parameter && len(questions) > 0 {
			for _, question := range questions {
				asked := name.Name
				asked.At = question
				asked.In += ", which the question " + question + " takes"
				out = append(out, asked)
			}
			continue
		}
		out = append(out, name.Name)
	}
	return out
}

// read adds the names one package's calls are given. A COMMAND'S FLAGS ALONE:
// another program's (a box's helper, a gate's tool) nobody types.
func (n *nameWalk) read(u *sourcetree.Unit, at func(ast.Expr) string) {
	pkg := strings.TrimPrefix(u.Package.ImportPath, module+"/")
	r := packageNames{nameWalk: n, info: u.Info, at: at, pkg: path.Base(pkg), command: pkg == "cmd/crewlet",
		params: map[types.Object]owned{}, values: map[types.Object]ast.Expr{}, ranges: map[types.Object]ranged{},
		words: map[types.Object]bool{}, tables: map[string][]*ast.CompositeLit{}, called: map[*ast.Ident]bool{}}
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
	n.found, n.untraced = append(n.found, r.found...), append(n.untraced, r.lost...)
}

// packageNames is one package being read.
type packageNames struct {
	*nameWalk
	info    *types.Info
	at      func(ast.Expr) string
	pkg     string
	command bool
	params  map[types.Object]owned         // a parameter's function, and its place in it
	values  map[types.Object]ast.Expr      // what a variable was declared with
	ranges  map[types.Object]ranged        // the loop a variable is of
	words   map[types.Object]bool          // the variables that hold a word of the command line
	tables  map[string][]*ast.CompositeLit // the values of each map type that has a name
	called  map[*ast.Ident]bool            // the functions that a call names
	found   []foundName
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
		case *ast.CompositeLit:
			if named, ok := types.Unalias(r.info.TypeOf(node)).(*types.Named); ok {
				if _, ok := named.Underlying().(*types.Map); ok {
					of := types.TypeString(named, nil)
					r.tables[of] = append(r.tables[of], node)
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if i < len(node.Values) {
					variable(name, node.Values[i])
				}
			}
		case *ast.AssignStmt:
			call, ok := node.Rhs[0].(*ast.CallExpr)
			if split := ok && calls(call, "splitSubject"); r.command && (split || r.isWord(node.Rhs[0])) {
				if id, ok := node.Lhs[0].(*ast.Ident); ok && r.info.Defs[id] != nil {
					r.words[r.info.Defs[id]] = true
				}
			}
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

// place is where a name was read: its function as names.txt writes it, and by
// its whole name.
type place struct{ at, fn string }

// calls reads every call of the file, and all that a command is told apart by.
func (r *packageNames) calls(file *ast.File) {
	for _, decl := range file.Decls {
		where := place{at: r.pkg + ".init"}
		if fn, ok := decl.(*ast.FuncDecl); ok {
			where = place{r.pkg + "." + fn.Name.Name, key(r.info.Defs[fn.Name])}
		}
		if readsParameters[r.pkg] && where.fn != "" {
			r.uses[where.fn] = r.named(decl)
			if method := shape(r.info.Defs[decl.(*ast.FuncDecl).Name]); method != "" {
				if r.uses[method] == nil {
					r.uses[method] = map[string]bool{}
				}
				r.uses[method][where.fn] = true
			}
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SwitchStmt:
				if node.Tag == nil || !r.isWord(node.Tag) {
					break
				}
				for _, clause := range node.Body.List {
					for _, text := range clause.(*ast.CaseClause).List {
						r.take(wordstest.Command, where, text)
					}
				}
			case *ast.BinaryExpr:
				if node.Op != token.EQL && node.Op != token.NEQ {
					break
				}
				for _, pair := range [][2]ast.Expr{{node.X, node.Y}, {node.Y, node.X}} {
					// Against what somebody typed (`-confirm`) it is no command's name.
					if r.isWord(pair[0]) && r.info.Types[pair[1]].Value != nil {
						r.take(wordstest.Command, where, pair[1])
					}
				}
			case *ast.IndexExpr:
				if r.isWord(node.Index) {
					r.takeKeys(where, node.X)
				}
			case *ast.CallExpr:
				callee := calleeOf(node)
				r.called[callee] = true
				for _, reads := range r.readers(callee) {
					if reads.kind == wordstest.Flag && !r.command || reads.arg >= len(node.Args) {
						continue
					}
					before := len(r.found)
					r.take(reads.kind, where, node.Args[reads.arg])
					if reads.kind == wordstest.Question {
						for _, question := range r.found[before:] {
							r.answers[question.Text] = map[string]bool{}
							maps.Copy(r.answers[question.Text], r.named(node))
						}
						r.answered(node)
					}
				}
			case *ast.Ident:
				// A READER THAT IS HANDED ON is called where nobody sees its name. Its
				// call comes first in this walk, so what is left here is a value.
				for _, reads := range r.readers(node) {
					if !r.called[node] && (reads.kind != wordstest.Flag || r.command) {
						r.lost = append(r.lost, fmt.Sprintf("%s hands on %s, which reads a %s: call it where it is named, so that "+
							"this gate sees what it reads", r.at(node), node.Name, reads.kind))
					}
				}
			}
			return true
		})
	}
}

// readsParameters are the packages whose functions read a question's parameters
// for one another.
var readsParameters = map[string]bool{"queries": true, "worklet": true}

// shape is a method by its name and what it takes and returns, "" for a
// function: how a method called on an interface is found in the types that have
// it, for the questions read the tracker through one.
func shape(o types.Object) string {
	signature, ok := o.Type().(*types.Signature)
	if !ok || signature.Recv() == nil {
		return ""
	}
	out := "method " + o.Name()
	for _, tuple := range []*types.Tuple{signature.Params(), signature.Results()} {
		for v := range tuple.Variables() {
			out += " " + types.TypeString(v.Type(), nil)
		}
		out += ";"
	}
	return out
}

// answered reports an answer handed to Register that is a function nobody can
// see: an element of a table, or what another call returned. Its parameters
// would be no question's.
func (r *packageNames) answered(register *ast.CallExpr) {
	for _, arg := range register.Args {
		ast.Inspect(arg, func(node ast.Node) bool {
			if _, ok := node.(*ast.FuncLit); ok {
				return false
			}
			id, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			held, ok := r.info.Uses[id].(*types.Var)
			if !ok {
				return true
			}
			_, isFunc := held.Type().Underlying().(*types.Signature)
			if _, written := ast.Unparen(r.values[held]).(*ast.FuncLit); isFunc && !written {
				r.lost = append(r.lost, fmt.Sprintf("%s answers a question with %s: name the function in the call of Register, "+
					"so that this gate finds the parameters it takes", r.at(id), id.Name))
			}
			return true
		})
	}
}

// named is every function that node names, by itself or through a variable
// that holds one.
func (r *packageNames) named(node ast.Node) map[string]bool {
	out := map[string]bool{}
	r.nameInto(out, node, map[types.Object]bool{})
	return out
}

func (r *packageNames) nameInto(out map[string]bool, node ast.Node, followed map[types.Object]bool) {
	ast.Inspect(node, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok {
			if held := r.info.Uses[id]; held != nil && !followed[held] {
				if fn, ok := ast.Unparen(r.values[held]).(*ast.FuncLit); ok {
					followed[held] = true
					r.nameInto(out, fn, followed)
				}
			}
			if fn, ok := r.info.Uses[id].(*types.Func); ok {
				out[key(fn)] = true
				if recv := fn.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
					out[shape(fn)] = true
				}
			}
		}
		return true
	})
}

// isWord reports whether expr is the word of the command line that says which
// command to run: one splitSubject took off it, args[0], a flag set's Arg(0), a
// variable of either, what a command calls cmd or sub, or any of them as
// package strings cleans it up.
func (r *packageNames) isWord(expr ast.Expr) bool {
	if !r.command {
		return false
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return expr.Name == "cmd" || expr.Name == "sub" || r.words[r.info.Uses[expr]]
	case *ast.CallExpr:
		if len(expr.Args) != 1 {
			return false
		}
		fn, ok := r.info.Uses[calleeOf(expr)].(*types.Func)
		if !ok || fn.Pkg() == nil {
			return false
		}
		first, constant := expr.Args[0].(*ast.BasicLit)
		return fn.Pkg().Path() == "strings" && r.isWord(expr.Args[0]) ||
			fn.FullName() == "(*flag.FlagSet).Arg" && constant && first.Value == "0"
	case *ast.IndexExpr:
		list, ok := expr.X.(*ast.Ident)
		at, constant := expr.Index.(*ast.BasicLit)
		return ok && constant && list.Name == "args" && at.Value == "0"
	}
	return false
}

// takeKeys records the keys of the map that commands are looked up in.
func (r *packageNames) takeKeys(where place, in ast.Expr) {
	over := ast.Unparen(in)
	if id, ok := over.(*ast.Ident); ok && r.values[r.info.Uses[id]] != nil {
		over = r.values[r.info.Uses[id]]
	}
	tables := r.tables[types.TypeString(r.info.TypeOf(in), nil)]
	if table, ok := over.(*ast.CompositeLit); ok {
		tables = []*ast.CompositeLit{table}
	}
	if len(tables) == 0 {
		r.lost = append(r.lost, fmt.Sprintf("%s looks a command up in %s: look it up in a map written as a literal, so that "+
			"this gate can read its keys", r.at(in), types.ExprString(in)))
	}
	for _, table := range tables {
		for _, element := range table.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				r.take(wordstest.Command, where, pair.Key)
			}
		}
	}
}

// calleeOf is the name of the function a call names, or nil.
func calleeOf(call *ast.CallExpr) *ast.Ident {
	fun := ast.Unparen(call.Fun)
	if sel, ok := fun.(*ast.SelectorExpr); ok {
		fun = sel.Sel
	}
	id, _ := fun.(*ast.Ident)
	return id
}

// calls reports whether a call is of the function with this name.
func calls(call *ast.CallExpr, name string) bool {
	id := calleeOf(call)
	return id != nil && id.Name == name
}

// readers is the names the function id names is given: none for most.
func (r *packageNames) readers(id *ast.Ident) []named {
	if id == nil || r.info.Uses[id] == nil {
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
func (r *packageNames) take(kind wordstest.Kind, where place, expr ast.Expr) {
	found := func(text string, at ast.Expr) {
		r.found = append(r.found, foundName{wordstest.Name{Kind: kind, At: where.at, Text: text, In: r.at(at)}, where.fn})
	}
	add := func(e ast.Expr) bool {
		text, ok := constantText(r.info, e)
		if ok && text != "" {
			found(text, e)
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
	if call, ok := ast.Unparen(expr).(*ast.CallExpr); ok && len(call.Args) == 1 {
		if id := calleeOf(call); id != nil && computed[id.Name] != "" {
			for _, text := range constantsOf(r.info.TypeOf(call.Args[0])) {
				r.made[id.Name] = true
				found(text, expr)
			}
			return
		}
	}
	r.lost = append(r.lost, fmt.Sprintf("%s reads the %s %s: write the name as a constant, or as an element of a "+
		"literal the loop ranges over, so that this gate can read it", r.at(expr), kind, types.ExprString(expr)))
}

// constantsOf is every constant of a named type of text.
func constantsOf(of types.Type) []string {
	typ, ok := types.Unalias(of).(*types.Named)
	if !ok {
		return nil
	}
	var out []string
	scope := typ.Obj().Pkg().Scope()
	for _, name := range scope.Names() {
		if value, ok := scope.Lookup(name).(*types.Const); ok && types.Identical(value.Type(), typ) &&
			value.Val().Kind() == constant.String {
			out = append(out, constant.StringVal(value.Val()))
		}
	}
	return out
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
		"by a reader handed on":    {`func f(p Params) { read := p.String; read("a") }`, nil, 1},
		"by a reader given away":   {`func f(p Params) { g(p.String) }; func g(func(string) string) {}`, nil, 1},
	} {
		n := newNameWalk()
		n.through["(p.Params).String"] = []named{{wordstest.Parameter, 0}}
		n.read(checked(t, "p", head+tc.body), func(ast.Expr) string { return "here" })
		var got []string
		for _, found := range n.names() {
			got = append(got, found.Text)
		}
		if !slices.Equal(got, tc.want) || len(n.untraced) != tc.untraced {
			t.Errorf("%s: read %q with %d untraced, want %q with %d", name, got, len(n.untraced), tc.want, tc.untraced)
		}
	}
}

// A PARAMETER IS EACH QUESTION'S THAT TAKES IT, however many helpers it goes
// through, and the reading function's own where no question reaches it.
// Mutation: answer [nameWalk.names] with what was found as it was.
func TestAParameterIsNamedForEachQuestionThatTakesIt(t *testing.T) {
	t.Parallel()
	n := newNameWalk()
	n.through["(queries.Params).String"] = []named{{wordstest.Parameter, 0}}
	n.through["(*queries.Registry).Register"] = []named{{wordstest.Question, 0}}
	n.read(checked(t, module+"/internal/api/queries", `package queries
type Params struct{}
func (Params) String(key string) string { return "" }
type Registry struct{}
func (*Registry) Register(name string, answer func(Params)) {}
type S struct{}
func (s S) items(p Params) { s.helper(p); p.String("limit") }
func (s S) agents(p Params) { s.helper(p) }
func (s S) within(answer func(Params)) func(Params) { return answer }
func (s S) helper(p Params) { deeper(p) }
type reader interface{ Expanded(p Params) error }
type tracker struct{}
func (tracker) Expanded(p Params) error { p.String("routing_unit"); return nil }
func (tracker) Other(p Params) error { p.String("box"); return nil }
func (s S) tasks(p Params) { var r reader = tracker{}; r.Expanded(p) }
func deeper(p Params) { p.String("seat") }
func alone(p Params) { p.String("unit") }
func register(r *Registry, s S) {
	local := func(p Params) { deeper(p) }
	r.Register("local", s.within(local))
	r.Register("items", s.items)
	r.Register("tasks", s.tasks)
	r.Register("agents", s.within(s.agents))
	r.Register("lit", func(p Params) { deeper(p) })
}`), func(ast.Expr) string { return "here" })
	var got []string
	for _, name := range n.names() {
		if name.Kind == wordstest.Parameter {
			got = append(got, name.At+" "+name.Text)
		}
	}
	slices.Sort(got)
	want := []string{"agents seat", "items limit", "items seat", "lit seat", "local seat", "queries.Other box",
		"queries.alone unit", "tasks routing_unit"}
	if !slices.Equal(got, want) || len(n.untraced) != 0 {
		t.Errorf("read %q with %q untraced, want %q", got, n.untraced, want)
	}
}

// AN ANSWER NOBODY CAN SEE IS REPORTED, for its parameters would belong to no
// question. Mutation: drop [packageNames.answered].
func TestAQuestionAnsweredOutOfATableIsReported(t *testing.T) {
	t.Parallel()
	n := newNameWalk()
	n.through["(*queries.Registry).Register"] = []named{{wordstest.Question, 0}}
	n.read(checked(t, module+"/internal/api/queries", `package queries
type Registry struct{}
func (*Registry) Register(name string, answer func()) {}
func register(r *Registry) {
	for _, q := range []struct { name string; answer func() }{{"items", func() {}}} {
		r.Register("items", q.answer)
	}
}`), func(ast.Expr) string { return "here" })
	if len(n.untraced) != 1 || !strings.Contains(n.untraced[0], "answers a question with answer: name the function") {
		t.Errorf("untraced %q, want the answer and what to do", n.untraced)
	}
}

// EVERY WAY A COMMAND IS TOLD APART IS READ: a switch, a comparison, and a map
// it is looked up in. Mutation: drop any arm of [packageNames.calls].
func TestACommandIsReadHoweverItIsToldApart(t *testing.T) {
	t.Parallel()
	const head = `package main
import ("flag"; "strings")
var _, _ = flag.Parse, strings.ToLower
func splitSubject(args []string) (string, []string) { return args[0], args[1:] }
`
	for name, tc := range map[string]struct {
		body     string
		want     []string
		untraced int
	}{
		"a switch":                     {`func f(cmd string) { switch cmd { case "a", "b": case "c": } }`, []string{"a", "b", "c"}, 0},
		"a switch on a word taken off": {`func f(args []string) { verb, _ := splitSubject(args); switch verb { case "a": } }`, []string{"a"}, 0},
		"a switch over conditions":     {`func f(sub string, n int) { switch { case sub == "a" || n > 1: } }`, []string{"a"}, 0},
		"a comparison":                 {`func f(args []string) bool { return args[0] != "a" }`, []string{"a"}, 0},
		"one the other way round":      {`func f(sub string) bool { return "a" == sub }`, []string{"a"}, 0},
		"a map":                        {`func f(sub string) int { return map[string]int{"a": 1, "b": 2}[sub] }`, []string{"a", "b"}, 0},
		"a map with a name":            {`func f(args []string) int { verb, _ := splitSubject(args); run := map[string]int{"a": 1}; return run[verb] }`, []string{"a"}, 0},
		"a map of the package":         {`var run = map[string]int{"a": 1}; func f(sub string) int { return run[sub] }`, []string{"a"}, 0},
		"a map of a type with a name":  {`type table map[string]int; var run = table{"a": 1}; func (t table) f(sub string) int { return t[sub] }`, []string{"a"}, 0},
		"what somebody typed":          {`func f(args []string, confirm string) bool { return args[0] == confirm }`, nil, 0},
		"a map from elsewhere":         {`func f(sub string, run map[string]int) int { return run[sub] }`, nil, 1},
		"a word with a name":           {`func f(args []string) { verb := args[0]; switch verb { case "a": } }`, []string{"a"}, 0},
		"a word cleaned up":            {`func f(sub string) { switch strings.ToLower(sub) { case "a": } }`, []string{"a"}, 0},
		"a flag set's word":            {`func f(fs *flag.FlagSet) bool { return fs.Arg(0) == "a" && fs.Arg(1) == "b" }`, []string{"a"}, 0},
		"no word at all":               {`func f(sub string) bool { return sub == "" }`, nil, 0},
		"something else":               {`func f(name string) bool { switch name { case "a": }; return name == "b" }`, nil, 0},
	} {
		n := newNameWalk()
		n.read(checked(t, module+"/cmd/crewlet", head+tc.body), func(ast.Expr) string { return "here" })
		var got []string
		for _, found := range n.names() {
			got = append(got, found.Text)
			if found.Kind != wordstest.Command {
				t.Errorf("%s: %q is a %s", name, found.Text, found.Kind)
			}
		}
		if !slices.Equal(got, tc.want) || len(n.untraced) != tc.untraced {
			t.Errorf("%s: read %q with %q untraced, want %q with %d", name, got, n.untraced, tc.want, tc.untraced)
		}
	}
}

// A FLAG'S NAME IS WHERE ITS METHOD TAKES IT, the methods that fill a variable
// too, and those that read or set a flag are no declaration of one. Mutation:
// drop a method, or take the first text of a method that fails.
func TestAFlagsNameIsFoundInEveryMethodThatDeclaresOne(t *testing.T) {
	t.Parallel()
	for method, at := range map[string]int{"Bool": 0, "Func": 0, "String": 0, "StringVar": 1, "DurationVar": 1,
		"TextVar": 1, "Var": 1} {
		if got, ok := nameReaders["(*flag.FlagSet)."+method]; !ok || got != (named{wordstest.Flag, at}) {
			t.Errorf("%s: %+v, %v; want its name as argument %d", method, got, ok, at)
		}
	}
	for _, method := range []string{"Set", "Lookup", "Init", "Parse", "Arg"} {
		if got, ok := nameReaders["(*flag.FlagSet)."+method]; ok {
			t.Errorf("%s declares no flag, and is read as %+v", method, got)
		}
	}
}

// EVERY KEY AND FIXED VALUE OF A SCHEMA IS READ, wherever it stands, and a word
// of the schema's own is none. Mutation: drop "const", "$defs" or the walk into
// a list.
func TestEveryKeyAndFixedValueOfASchemaIsRead(t *testing.T) {
	t.Parallel()
	var schema map[string]any
	if err := json.Unmarshal([]byte(`{
		"description": "a seat",
		"properties": {"a": {"type": "object", "properties": {"b": {"enum": ["one", 2, "two"]}}},
			"c": {"type": "array", "items": {"properties": {"d": {"const": "three"}}}},
			"enum": {"anyOf": [{"const": "four"}, {"$ref": "#/$defs/Shared"}]}},
		"$defs": {"Shared": {"properties": {"e": {"additionalProperties": {"enum": ["five"]}}}}}}`), &schema); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, name := range settings(schema, "file", "file.json") {
		got = append(got, string(name.Kind)+" "+name.At+" "+name.Text)
	}
	slices.Sort(got)
	want := []string{"key file a", "key file c", "key file enum", "key file.Shared e", "key file.a b", "key file.c d",
		"value file.Shared.e five", "value file.a.b one", "value file.a.b two", "value file.c.d three", "value file.enum four"}
	if !slices.Equal(got, want) {
		t.Errorf("read %q\nwant %q", got, want)
	}
}

// standIns are the two packages of the standard library a command reads its
// word with, as much of each as the cases name.
type standIns struct{}

func (standIns) Import(path string) (*types.Package, error) {
	src, ok := map[string]string{
		"flag": "package flag; type FlagSet struct{}; func (*FlagSet) Arg(int) string { return \"\" }; " +
			"func Parse() {}",
		"strings": "package strings; func ToLower(s string) string { return s }",
	}[path]
	if !ok {
		return nil, fmt.Errorf("no stand-in for %s", path)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path+".go", src, 0)
	if err != nil {
		return nil, err
	}
	return new(types.Config).Check(path, fset, []*ast.File{file}, nil)
}

// checked is one package of src alone, type-checked.
func checked(t *testing.T, importPath, src string) *sourcetree.Unit {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{},
		Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	pkg, err := (&types.Config{Importer: standIns{}}).Check(file.Name.Name, fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &sourcetree.Unit{Package: &sourcetree.Listed{ImportPath: importPath}, Files: []*ast.File{file}, Types: pkg, Info: info}
}
