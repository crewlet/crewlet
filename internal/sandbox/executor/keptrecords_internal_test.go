package executor

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// unexportedPaths is each unexported path of [Paths], by its name, which the
// sweep below cannot reach by reflection: a method expression, or a call with
// the sweep's sample argument, so an entry whose method is gone does not compile.
var unexportedPaths = map[string]func(Paths) string{
	"boxTag":                 Paths.boxTag,
	"claudeFaultsHome":       Paths.claudeFaultsHome,
	"claudeMemorySeen":       Paths.claudeMemorySeen,
	"codexAskedConfig":       Paths.codexAskedConfig,
	"codexRememberedAnswer":  Paths.codexRememberedAnswer,
	"codexRememberedControl": Paths.codexRememberedControl,
	"codexRememberIDs":       Paths.codexRememberIDs,
	"claudeMemoryLooks":      Paths.claudeMemoryLooks,
	"grokMemoryDir":          Paths.grokMemoryDir,
	"kept":                   func(p Paths) string { return p.kept("x") },
	"laid":                   func(p Paths) string { return p.laid("x") },
	"memoryLaunchRecord":     Paths.memoryLaunchRecord,
	"memoryLaunchLast":       Paths.memoryLaunchLast,
	"memoryAnnounced":        Paths.memoryAnnounced,
	"memoryListing":          Paths.memoryListing,
	"memoryOwnerRead":        Paths.memoryOwnerRead,
	"memorySetupCopy":        Paths.memorySetupCopy,
	"memorySetupRead":        Paths.memorySetupRead,
	"memorySettingsRead":     Paths.memorySettingsRead,
	"memoryStoreRead":        Paths.memoryStoreRead,
	"memoryStated":           func(p Paths) string { return p.memoryStated("x") },
	"memoryCheckouts":        Paths.memoryCheckouts,
	"qwenAskedHome":          Paths.qwenAskedHome,
	"qwenExtensionsDir":      Paths.qwenExtensionsDir,
	"qwenPointSettings":      Paths.qwenPointSettings,
	"claudeMemoryDir":        Paths.claudeMemoryDir,
	"memorySaves":            Paths.memorySaves,
	"memorySavesDir":         Paths.memorySavesDir,
	"memorySavesState":       Paths.memorySavesState,
	"memoryMerge":            Paths.memoryMerge,
	"memorySavesURL":         Paths.memorySavesURL,
	"memorySavesURLFresh":    Paths.memorySavesURLFresh,
	"claudeMemoryPlugin":     Paths.claudeMemoryPlugin,
	"sessionReportStaging":   Paths.sessionReportStaging,
	"mcpNetwork":             Paths.mcpNetwork,
	"mcpMissing":             Paths.mcpMissing,
	"mcpStart":               Paths.mcpStart,
	"mcpServerPid":           func(p Paths) string { return p.mcpServerPid("x") },
	"mcpServerFile":          func(p Paths) string { return p.mcpServerFile("x") },
}

// workDirPaths is every path of [Paths] in the work directory, by the name of
// the method that gives it, read off the package's source: each method of
// Paths that returns a string, called with a sample for each argument.
func workDirPaths(t *testing.T) map[string]string {
	t.Helper()
	p := Paths{Home: "/h"}
	out := map[string]string{}
	for name, params := range pathsMethods(t) {
		var at string
		if f, ok := unexportedPaths[name]; ok {
			at = f(p)
		} else if m := reflect.ValueOf(p).MethodByName(name); m.IsValid() {
			args := make([]reflect.Value, m.Type().NumIn())
			for i := range args {
				args[i] = reflect.Zero(m.Type().In(i))
				if m.Type().In(i).Kind() == reflect.String {
					args[i] = reflect.ValueOf("x").Convert(m.Type().In(i))
				}
			}
			at = m.Call(args)[0].String()
		} else {
			t.Fatalf("Paths.%s(%d arguments) is unexported: name it in unexportedPaths", name, params)
		}
		if strings.HasPrefix(at, p.WorkDir()+"/") {
			out[name] = at
		}
	}
	return out
}

// pathsMethods is each method of Paths in the package's source returning one
// string, with its count of parameters.
func pathsMethods(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, f := range packageFiles(t) {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 || fd.Type.Results == nil ||
				len(fd.Type.Results.List) != 1 || len(fd.Type.Results.List[0].Names) > 1 {
				continue
			}
			recv, ok := fd.Recv.List[0].Type.(*ast.Ident)
			res, isString := fd.Type.Results.List[0].Type.(*ast.Ident)
			if !ok || recv.Name != "Paths" || !isString || res.Name != "string" {
				continue
			}
			n := 0
			for _, f := range fd.Type.Params.List {
				n += max(1, len(f.Names))
			}
			out[fd.Name.Name] = n
		}
	}
	return out
}

// packageFiles is the package's own source, its tests left out.
func packageFiles(t *testing.T) []*ast.File {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []*ast.File
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		t.Fatal("read no source: the sweep would hold nothing")
	}
	return out
}

// clearedOrKept is how the clear before a launch leaves at, a path in the
// work directory: cleared (removed by name, below a removed directory or by a
// glob, by the launch's clear or by the memory setup's once it has read its
// record), kept (a record it keeps, left in shape), or neither.
func clearedOrKept(p Paths, at string) (cleared, kept bool) {
	var removed []string
	for _, h := range Registered() {
		removed = append(removed, (&Runner{harness: h}).launchClears(p)...)
	}
	removed = append(removed, p.memoryLaunchFiles()...)
	for _, r := range removed {
		if at == r || strings.HasPrefix(at, r+"/") {
			cleared = true
		}
	}
	for _, g := range clearGlobs {
		if ok, _ := path.Match(p.WorkDir()+"/"+g, at); ok {
			cleared = true
		}
	}
	for _, k := range keptRecords(p) {
		if ok, _ := path.Match(k.at, at); ok || k.dir && strings.HasPrefix(at, k.at+"/") {
			kept = true
		}
	}
	return cleared, kept
}

// EVERY PATH IN THE WORK DIRECTORY IS CLEARED OR KEPT IN SHAPE, so a run can
// break or skew no later launch by what it leaves at one: the clear before a
// launch removes it, whatever stands there ([clearLaunchFiles]), or keeps it as
// a record and leaves it as its readers take it ([keptInShape]). A path that
// is neither, or both, is named.
//
// Mutation: drop a path from its runner's clear lists, or a record from
// keptRecords, or keep one the clear also removes: this goes red naming it.
func TestEveryPathInTheWorkDirectoryIsClearedOrKeptInShape(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/h"}
	paths := workDirPaths(t)
	if len(paths) < 100 {
		t.Fatalf("found %d paths in the work directory, want the package's hundreds: the sweep reads too little",
			len(paths))
	}
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		switch cleared, kept := clearedOrKept(p, paths[name]); {
		case cleared && kept:
			t.Errorf("Paths.%s (%s) is kept as a record and removed by the clear", name, paths[name])
		case !cleared && !kept:
			t.Errorf("Paths.%s (%s) is neither cleared before a launch nor a kept record: add it to its "+
				"runner's artifactFiles or artifactDirs, or to keptRecords with why it is kept", name, paths[name])
		}
	}
}

// EVERY PATH BUILT ONTO THE WORK DIRECTORY IS CLEARED OR KEPT: outside a
// Paths method, a path built onto the work directory or a Paths path in it
// (`+`, path.Join, filepath.Join, a Sprintf opening with it), directly or
// through a variable, quoted for the shell or not, is one the clear removes or
// keeps ([clearedOrKept]), or under a directory it does. A quoted root's
// path, or one within a longer string, ends at the shell's next word; a
// loop's variable over a list the case knows ([rangedLists]) is each word.
//
// Mutation: build a path onto the work directory that no list names, in any
// of those forms (or drop a `.next` from a runner's clear list), and this
// goes red.
func TestEveryPathBuiltOntoTheWorkDirectoryIsClearedOrKept(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/h"}
	paths := workDirPaths(t)
	paths["WorkDir"] = p.WorkDir()
	methods := pathsMethods(t)
	built := 0
	for _, f := range packageFiles(t) {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || isPathsMethod(fd, methods) {
				continue
			}
			quotes := quoteFuncs(fd.Body)
			held := heldWorkPaths(fd.Body, paths, quotes)
			ranged := rangedVars(fd.Body)
			root := func(e ast.Expr) (workPath, bool) {
				if id, ok := e.(*ast.Ident); ok {
					at, ok := held[id.Name]
					return at, ok
				}
				return quotedWorkPath(e, paths, quotes)
			}
			var judge func(base workPath, ops []ast.Expr, sep string)
			judge = func(base workPath, ops []ast.Expr, sep string) {
				if len(ops) == 0 {
					return // a command's last word is the root alone: nothing is built onto it
				}
				for i, op := range ops {
					id, ok := op.(*ast.Ident)
					if !ok {
						continue
					}
					if words, known := rangedLists[ranged[id.Name]]; known {
						for _, w := range words {
							each := slices.Clone(ops)
							each[i] = &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(w)}
							judge(base, each, sep)
						}
						return
					}
				}
				at := base.at
				for i, op := range ops {
					word, ok := stringLit(t, op)
					if !ok {
						// What follows is not known here: only a directory the clear
						// removes or keeps holds whatever it is.
						at = strings.TrimSuffix(at, "/") + "/x"
						break
					}
					// A quoted root's path ends at the first character no path of the
					// package holds: the shell's next word, a PATH's colon, a quote.
					end := len(word)
					if base.quoted {
						end = strings.IndexFunc(word, func(r rune) bool {
							return !strings.ContainsRune(pathRunes, r)
						})
						if end == 0 && i == 0 && sep == "" {
							return
						}
						if end < 0 {
							end = len(word)
						}
					}
					if i > 0 || sep != "" {
						at += sep
					}
					at += word[:end]
					if end < len(word) {
						break
					}
				}
				built++
				if cleared, kept := clearedOrKept(p, at); !cleared && !kept {
					t.Errorf("%s builds %s onto the work directory, which the clear neither removes nor keeps: "+
						"make it a method of Paths and add it to its runner's clear lists or to keptRecords",
						fd.Name.Name, at)
				}
			}
			seen := map[ast.Expr]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BinaryExpr:
					if n.Op != token.ADD || seen[n] {
						return true
					}
					// A root past the first operand is a word of a longer string, a
					// shell command's: its path ends where the shell's next word begins.
					ops := addOperands(n, seen)
					for i, op := range ops {
						if at, ok := root(op); ok {
							at.quoted = at.quoted || i > 0
							judge(at, ops[i+1:], "")
						}
					}
				case *ast.CallExpr:
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if !ok || len(n.Args) < 2 {
						return true
					}
					pkg, _ := sel.X.(*ast.Ident)
					switch {
					case pkg != nil && (pkg.Name == "path" || pkg.Name == "filepath") && sel.Sel.Name == "Join":
						if at, ok := root(n.Args[0]); ok {
							judge(at, n.Args[1:], "/")
						}
					case pkg != nil && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf":
						format, ok := stringLit(t, n.Args[0])
						at, rooted := root(n.Args[1])
						if !ok || !rooted || !strings.HasPrefix(format, "%s") {
							return true
						}
						rest, _, more := strings.Cut(format[2:], "%")
						ops := []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(rest)}}
						if more {
							ops = append(ops, n.Args[1])
						}
						judge(at, ops, "")
					}
				}
				return true
			})
		}
	}
	if built < 20 {
		t.Fatalf("found %d paths built onto the work directory, want the package's dozens: the sweep reads too "+
			"little", built)
	}
}

// workPath is a path of the work directory's a function builds on, and
// whether it is quoted for the shell there.
type workPath struct {
	at     string
	quoted bool
}

// pathRunes is every character a path of the package's holds, globs included.
const pathRunes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-/*?[]+@,%~"

// rangedLists is each list of the package's whose words a loop builds onto
// the work directory, by the name the loop ranges over.
var rangedLists = map[string][]string{"clearGlobs": clearGlobs}

// quoteFuncs is each name body binds to shellword.Quote (q := shellword.Quote),
// with shellword.Quote's own.
func quoteFuncs(body *ast.BlockStmt) map[string]bool {
	quotes := map[string]bool{"shellword.Quote": true}
	ast.Inspect(body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
			for i, l := range as.Lhs {
				if id, ok := l.(*ast.Ident); ok && exprName(as.Rhs[i]) == "shellword.Quote" {
					quotes[id.Name] = true
				}
			}
		}
		return true
	})
	return quotes
}

// exprName is e as its source names it, where it is a name or a selector of one.
func exprName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			return x.Name + "." + e.Sel.Name
		}
	}
	return ""
}

// quotedWorkPath is the work directory's path e calls for ([workPathCall]),
// itself or quoted by one of quotes.
func quotedWorkPath(e ast.Expr, paths map[string]string, quotes map[string]bool) (workPath, bool) {
	if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 && quotes[exprName(call.Fun)] {
		at, ok := workPathCall(call.Args[0], paths)
		return workPath{at, true}, ok
	}
	at, ok := workPathCall(e, paths)
	return workPath{at, false}, ok
}

// rangedVars is each variable body's range loops bind, by its name, with the
// name of what it ranges over.
func rangedVars(body *ast.BlockStmt) map[string]string {
	vars := map[string]string{}
	ast.Inspect(body, func(n ast.Node) bool {
		if r, ok := n.(*ast.RangeStmt); ok {
			if v, ok := r.Value.(*ast.Ident); ok {
				vars[v.Name] = exprName(r.X)
			}
		}
		return true
	})
	return vars
}

// workPathCall is the path of the Paths method e calls, where it is one of
// paths (the work directory's).
func workPathCall(e ast.Expr, paths map[string]string) (string, bool) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	at, ok := paths[sel.Sel.Name]
	return at, ok
}

// heldWorkPaths is each variable body assigns a path of the work directory's
// to, by its name, with that path.
func heldWorkPaths(body *ast.BlockStmt, paths map[string]string, quotes map[string]bool) map[string]workPath {
	held := map[string]workPath{}
	ast.Inspect(body, func(n ast.Node) bool {
		var names []*ast.Ident
		var values []ast.Expr
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, l := range n.Lhs {
				id, _ := l.(*ast.Ident)
				names = append(names, id)
			}
			values = n.Rhs
		case *ast.ValueSpec:
			names, values = n.Names, n.Values
		}
		for i, id := range names {
			if id == nil || i >= len(values) || len(names) != len(values) {
				continue
			}
			if at, ok := quotedWorkPath(values[i], paths, quotes); ok {
				held[id.Name] = at
			}
		}
		return true
	})
	return held
}

// stringLit is the text of e where it is a string literal.
func stringLit(t *testing.T, e ast.Expr) (string, bool) {
	t.Helper()
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	word, err := strconv.Unquote(lit.Value)
	if err != nil {
		t.Fatal(err)
	}
	return word, true
}

// isPathsMethod reports whether fd is a method of Paths giving a path.
func isPathsMethod(fd *ast.FuncDecl, methods map[string]int) bool {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return false
	}
	recv, ok := fd.Recv.List[0].Type.(*ast.Ident)
	_, gives := methods[fd.Name.Name]
	return ok && recv.Name == "Paths" && gives
}

// addOperands is the operands of the `+` chain be, in order, each `+` of it
// marked seen so the chain is judged once, whole.
func addOperands(be *ast.BinaryExpr, seen map[ast.Expr]bool) []ast.Expr {
	seen[be] = true
	var out []ast.Expr
	if x, ok := be.X.(*ast.BinaryExpr); ok && x.Op == token.ADD {
		out = addOperands(x, seen)
	} else {
		out = []ast.Expr{be.X}
	}
	return append(out, be.Y)
}

// keptReaders is each function of the package that reads a kept record
// ([keptRecords]) or a memory setup's file before its clear, by its name, with
// the call that makes the read safe from what a run left there: a refusal
// read as no record ([setupRecordRefused]), or the record staged afresh by
// the clear of what stood there ([clearLaunchFiles], [memoryListCommand],
// [memoryFactsCommand], [readSetupFiles]). A held copy is read by the hold that has just made it:
// [holdHomeBytes], and [codexHomeConfig] past its own.
var keptReaders = map[string]string{
	"Runner.priorPlaces":     "setupRecordRefused",
	"Runner.SaveMemory":      "setupRecordRefused",
	"Runner.takeRow":         "setupRecordRefused",
	"codexHomeConfig":        "holdHomeShell",
	"codexThreadsChosen":     "readCodexAnswered",
	"codexThreadsKept":       "readCodexAnswered",
	"judgeSetup":             "readSetupFiles",
	"keepStated":             "setupRecordRefused",
	"listScopes":             "memoryListCommand",
	"memoryStore.clearParts": "setupRecordRefused",
	"qwenStatedProjects":     "setupRecordRefused",
	"readIfAny":              "clearLaunchFiles",
	"readMemoryFacts":        "memoryFactsCommand",
	"readSetupFiles":         "clearLaunchFiles",
	"repositoriesFound":      "setupRecordRefused",
	"setupRecord":            "setupRecordRefused",
}

// EVERY READ OF A KEPT RECORD GOES THROUGH A GUARD: a function that hands a
// kept record's path, or one a memory setup reads before its clear, to a read
// (a box's ReadFile or OpenFile, or a function of the package that reads its
// argument) is in keptReaders, and calls the guard it is listed with. A read
// a new function makes plainly fails here, named.
//
// Mutation: read a held copy plainly in Kimi.WriteConfig, drop the hold from
// codexHomeConfig, or setupRecordRefused from setupRecord: this goes red.
func TestEveryReadOfAKeptRecordGoesThroughAGuard(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/h"}
	kept := map[string]bool{}
	late := p.memoryLaunchFiles()
	for name, at := range workDirPaths(t) {
		if _, isKept := clearedOrKept(p, at); isKept || slices.Contains(late, at) {
			kept[name] = true
		}
	}
	files := packageFiles(t)
	funcs := map[string]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				funcs[funcKey(fd)] = fd
			}
		}
	}
	readers := packageReaders(funcs)
	found := map[string]bool{}
	for key, fd := range funcs {
		if readsKept(fd, kept, readers) {
			found[key] = true
		}
	}
	for key := range found {
		guard, listed := keptReaders[key]
		switch {
		case !listed:
			t.Errorf("%s reads a kept record unguarded: name it in keptReaders with the call that makes "+
				"the read safe", key)
		case !calls(funcs[key], guard):
			t.Errorf("%s reads a kept record and no longer calls %s, its guard", key, guard)
		}
	}
	for key := range keptReaders {
		if !found[key] {
			t.Errorf("keptReaders names %s, which reads no kept record: delete the entry", key)
		}
	}
}

// funcKey is fd's name, after its receiver's type where it has one.
func funcKey(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// calledName is the name a call calls: an identifier, or a selector's last.
func calledName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// calls is whether fd's body calls name.
func calls(fd *ast.FuncDecl, name string) bool {
	hit := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && calledName(c) == name {
			hit = true
		}
		return !hit
	})
	return hit
}

// localNames is every name fd declares for itself: its receiver, parameters
// and results, and every variable and closure in its body. A call of one of
// them is never a call of the package's function of that name.
func localNames(fd *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	fields := func(l *ast.FieldList) {
		if l == nil {
			return
		}
		for _, f := range l.List {
			for _, n := range f.Names {
				out[n.Name] = true
			}
		}
	}
	fields(fd.Recv)
	ast.Inspect(fd, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.FuncType:
			fields(s.Params)
			fields(s.Results)
		case *ast.AssignStmt:
			if s.Tok == token.DEFINE {
				for _, l := range s.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						out[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, n := range s.Names {
				out[n.Name] = true
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{s.Key, s.Value} {
				if id, ok := e.(*ast.Ident); ok && s.Tok == token.DEFINE {
					out[id.Name] = true
				}
			}
		}
		return true
	})
	return out
}

// isReader is whether c, a call in a function declaring locals, calls one of
// readers: a box's ReadFile or OpenFile, or a function of the package that
// reads, never a closure or parameter of the caller's own of that name.
func isReader(c *ast.CallExpr, locals, readers map[string]bool) bool {
	name := calledName(c)
	if id, ok := c.Fun.(*ast.Ident); ok && locals[id.Name] {
		return false
	}
	return readers[name]
}

// packageReaders is the names of the package's functions that read a file of
// the box, by a box's ReadFile or OpenFile or by another such function: a
// name whose every declaration reads, so a method that reads lends its name
// to no other of that name that does not. [holdHomeBytes] is none: what it
// reads is the copy its own hold has just made.
func packageReaders(funcs map[string]*ast.FuncDecl) map[string]bool {
	byName := map[string][]*ast.FuncDecl{}
	for _, fd := range funcs {
		byName[fd.Name.Name] = append(byName[fd.Name.Name], fd)
	}
	readers := map[string]bool{"ReadFile": true, "OpenFile": true}
	for grown := true; grown; {
		grown = false
		for name, decls := range byName {
			if readers[name] || name == "holdHomeBytes" {
				continue
			}
			all := true
			for _, fd := range decls {
				all = all && callsReader(fd, readers)
			}
			if all {
				readers[name], grown = true, true
			}
		}
	}
	return readers
}

func callsReader(fd *ast.FuncDecl, readers map[string]bool) bool {
	locals := localNames(fd)
	hit := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && isReader(c, locals, readers) {
			hit = true
		}
		return !hit
	})
	return hit
}

// readsKept is whether fd hands a read a kept path: a call of a kept path's
// method in the read's arguments, or a variable assigned or ranged from one,
// or ranged from a variable holding one.
func readsKept(fd *ast.FuncDecl, kept, readers map[string]bool) bool {
	locals := localNames(fd)
	holds := func(e ast.Node) bool {
		hit := false
		ast.Inspect(e, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && kept[calledName(c)] && len(c.Args) <= 1 {
				if _, sel := c.Fun.(*ast.SelectorExpr); sel {
					hit = true
				}
			}
			return !hit
		})
		return hit
	}
	tainted := map[string]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, r := range s.Rhs {
				if holds(r) && i < len(s.Lhs) {
					if id, ok := s.Lhs[i].(*ast.Ident); ok {
						tainted[id.Name] = true
					}
				}
			}
		case *ast.RangeStmt:
			x, ranged := s.X.(*ast.Ident)
			if holds(s.X) || ranged && tainted[x.Name] {
				if id, ok := s.Value.(*ast.Ident); ok {
					tainted[id.Name] = true
				}
			}
		}
		return true
	})
	hit := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || !isReader(c, locals, readers) {
			return !hit
		}
		for _, a := range c.Args {
			if holds(a) {
				hit = true
			}
			if id, ok := a.(*ast.Ident); ok && tainted[id.Name] {
				hit = true
			}
		}
		return !hit
	})
	return hit
}

// A RECORD A RUN LEFT LOST READS AS NONE AFTER THE CLEAR: a directory at a
// session's index (where a write by `mv` would land inside it, so no later
// launch would find its session), a link at the box's digests, a directory at
// a session's policy, a file at the box's setup copy; and the box's bin,
// locked, is opened, while a whole record stays as it was.
//
// Mutation: drop keptInShape from the clear, or its glob, link or open: red.
func TestARecordARunLeftLostReadsAsNoneAfterTheClear(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	p := PathsFor(box)
	leftDir(t, p.HermesSessions())
	leftDir(t, p.HermesPolicy("5e55f1d0"))
	putAt(t, p.Home+"/elsewhere", "a run's\n")
	if err := os.Symlink(p.Home+"/elsewhere", p.SessionDigests()); err != nil {
		t.Fatal(err)
	}
	putAt(t, p.memorySetupCopy(), "a run's\n")
	putAt(t, p.HermesPolicy("an-earlier-session"), "")
	putAt(t, p.BinDir()+"/tool", "#!/bin/sh\n")
	if err := os.Chmod(p.BinDir(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p.BinDir(), 0o700) })

	if _, err := r.ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	for _, gone := range []string{p.HermesSessions(), p.HermesPolicy("5e55f1d0"), p.SessionDigests(),
		p.memorySetupCopy()} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("%s, which a run left lost, stays after the clear (%v)", gone, err)
		}
	}
	if raw, err := os.ReadFile(p.Home + "/elsewhere"); err != nil || string(raw) != "a run's\n" {
		t.Errorf("the clear changed what the link led to: %q, %v", raw, err)
	}
	if _, err := os.Stat(p.HermesPolicy("an-earlier-session")); err != nil {
		t.Errorf("a whole record is gone after the clear: %v", err)
	}
	if _, err := os.Stat(p.BinDir() + "/tool"); err != nil {
		t.Errorf("the box's bin is still closed after the clear: %v", err)
	}
}
