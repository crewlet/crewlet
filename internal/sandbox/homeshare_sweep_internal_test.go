package sandbox

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// boxFileAccess is every access of a box's files by its own contract, which
// follows no link a person keeps a home file by, by the function making it,
// and why the file is none a person keeps. The runners' are held by
// [HomeFiles] whole (the executor package's own sweep).
var boxFileAccess = map[string]string{
	"sandbox.replaceHomeFile":         "a file of a box whose home files cannot be wrapped, written as the box writes any",
	"sandbox.EnsureBrowser":           "the browser helper's folder, in the work directory",
	"engine.runBox.Open":              "a file a turn publishes from its workspace, refused where it is a link",
	"engine.shotBox.Replace":          "screenshots in a directory the engine just made, in the workspace",
	"gitlet/checkrun.openLog":         "a check's output, in a box no person has a home in",
	"gitlet/checkrun.attempt.exited":  "a check's exit status, in a box no person has a home in",
	"gitlet/checkrun.attempt.reports": "a check's reports, in a box no person has a home in",
	"gitlet/checkrun.attempt.summary": "a check's summary, in a box no person has a home in",
	"gitlet/checkrun.readEnd":         "a check's output, in a box no person has a home in",
}

// fileMethods are the [Sandbox] methods that reach a file.
var fileMethods = map[string]bool{"ReadFile": true, "WriteFile": true, "WriteStream": true, "OpenFile": true,
	"OpenWhole": true, "OpenTail": true, "OpenRange": true, "ReadTail": true}

// NO PART OF THE ENGINE REACHES A HOME FILE AROUND ITS LINKS: outside the
// runners, every read and write of a [Sandbox]'s files, and every box handed
// on as something that reads or writes them, is [ReadHomeFile]'s,
// [replaceHomeFile]'s, a wrapper's own, or in [boxFileAccess] with why its
// file is none a person keeps; and each entry there is still made.
//
// Mutation: read a token file, or write a step's, through the box itself, and
// it is reported.
func TestNoHomeFileIsReachedAroundItsLinks(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	made := map[string]bool{}
	err := sourcetree.TypeCheck{
		Fset: fset,
		Select: func(p *sourcetree.Listed) bool {
			return p.ImportPath != thisPackagePath+"/executor" && p.ImportPath != thisPackagePath+"/sandboxtest" &&
				(p.ImportPath == thisPackagePath || importsThisPackage(t, p))
		},
	}.Run(sourcetree.Root(t), func(u *sourcetree.Unit) error {
		pkg := strings.TrimPrefix(u.Package.ImportPath, "github.com/crewlet/crewlet/internal/")
		for _, f := range u.Files {
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				recv := receiverName(fn)
				if pkg == "sandbox" && (recv == "HomeFiles" || fn.Name.Name == "ReadHomeFile") {
					continue
				}
				at := pkg + "." + fn.Name.Name
				if recv != "" {
					at = pkg + "." + recv + "." + fn.Name.Name
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok || !reachesBoxFile(u.Info, call) {
						return true
					}
					made[at] = true
					if boxFileAccess[at] == "" {
						t.Errorf("%s: %s reaches a file of a box around the links a person keeps home files by: "+
							"use ReadHomeFile or ReplaceHomeFile, or say in boxFileAccess why no person keeps it",
							fset.Position(call.Pos()), at)
					}
					return true
				})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for at := range boxFileAccess {
		if !made[at] {
			t.Errorf("boxFileAccess names %s, which reaches no box's file: drop it", at)
		}
	}
}

// receiverName is the name of fn's receiver type, "" for a function.
func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	typ := fn.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// reachesBoxFile reports whether call is a [fileMethods] method of a
// [Sandbox], or hands one on as a narrower interface that has such a method.
func reachesBoxFile(info *types.Info, call *ast.CallExpr) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && fileMethods[sel.Sel.Name] {
		if typ := info.Types[sel.X].Type; typ != nil && isBoxType(typ) {
			return true
		}
	}
	sig, ok := info.Types[call.Fun].Type.(*types.Signature)
	if !ok {
		return false
	}
	for i, arg := range call.Args {
		typ := info.Types[arg].Type
		if typ == nil || !isBoxType(typ) || i >= sig.Params().Len() {
			continue
		}
		param := sig.Params().At(i).Type()
		iface, ok := param.Underlying().(*types.Interface)
		if !ok || isBoxType(param) {
			continue
		}
		for m := range iface.Methods() {
			if fileMethods[m.Name()] {
				return true
			}
		}
	}
	return false
}
