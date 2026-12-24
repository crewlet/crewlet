// mutswitch puts every break of a list into one tree, each behind an environment
// variable, so that one build holds them all.
//
//	go run mutswitch.go breaks.json   (at the tree's root)
//
// breaks.json is [{Name, File, Broken}], Broken the whole file as the break leaves it. A
// function a break changes is copied under a name of the break's own, and the original
// calls the copy where CREWLET_MUT names the break. Prints {name: why} of those it can't
// take: a break that changes more than functions' bodies.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

type brk struct{ Name, File, Broken string }

type fn struct {
	decl                            *ast.FuncDecl
	start, name, nameEnd, body, end int
}

type source struct {
	text, pkg, rest string
	fns             map[string]fn
	keys            []string
	twice           map[string]bool
	off             func(token.Pos) int
}

type edit struct {
	at, del int
	text    string
}

func parse(text string) (source, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", text, parser.ParseComments)
	if err != nil {
		return source{}, err
	}
	off := func(p token.Pos) int { return fset.PositionFor(p, false).Offset }
	s := source{text: text, pkg: f.Name.Name, fns: map[string]fn{}, twice: map[string]bool{}, off: off}
	last, rest := 0, strings.Builder{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		key := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) == 1 {
			t := fd.Recv.List[0].Type
			key = text[off(t.Pos()):off(t.End())] + "." + key
		}
		_, s.twice[key] = s.fns[key]
		s.fns[key] = fn{fd, off(fd.Pos()), off(fd.Name.Pos()), off(fd.Name.End()), off(fd.Body.Lbrace), off(fd.End())}
		s.keys = append(s.keys, key)
		rest.WriteString(text[last:off(fd.Pos())])
		last = off(fd.End())
	}
	rest.WriteString(text[last:])
	s.rest = rest.String()
	return s, nil
}

func copyName(name, brk string) string {
	return name + "__mut_" + strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(brk)
}

// dispatch is the edits that make f call the copy of the break CREWLET_MUT names.
func dispatch(s source, f fn, names []string) []edit {
	var edits []edit
	n, call, types := 0, "", ""
	fresh := func() string { n++; return fmt.Sprintf("mutArg%d", n) }
	d := f.decl
	if d.Recv != nil {
		r := d.Recv.List[0]
		switch {
		case len(r.Names) == 0:
			edits, call = append(edits, edit{s.off(r.Type.Pos()), 0, "mutRecv "}), "mutRecv."
		case r.Names[0].Name == "_":
			edits, call = append(edits, edit{s.off(r.Names[0].Pos()), 1, "mutRecv"}), "mutRecv."
		default:
			call = r.Names[0].Name + "."
		}
	}
	if d.Type.TypeParams != nil {
		var names []string
		for _, p := range d.Type.TypeParams.List {
			for _, id := range p.Names {
				names = append(names, id.Name)
			}
		}
		types = "[" + strings.Join(names, ", ") + "]"
	}
	var args []string
	for _, p := range d.Type.Params.List {
		spread := ""
		if _, ok := p.Type.(*ast.Ellipsis); ok {
			spread = "..."
		}
		if len(p.Names) == 0 {
			a := fresh()
			edits, args = append(edits, edit{s.off(p.Type.Pos()), 0, a + " "}), append(args, a+spread)
		}
		for _, id := range p.Names {
			a := id.Name
			if a == "_" {
				a = fresh()
				edits = append(edits, edit{s.off(id.Pos()), 1, a})
			}
			args = append(args, a+spread)
		}
	}
	var b strings.Builder
	for _, m := range names {
		c := call + copyName(d.Name.Name, m) + types + "(" + strings.Join(args, ", ") + ")"
		if d.Type.Results != nil && len(d.Type.Results.List) > 0 {
			fmt.Fprintf(&b, "\n\tif crewletMut == %q {\n\t\treturn %s\n\t}", m, c)
		} else {
			fmt.Fprintf(&b, "\n\tif crewletMut == %q {\n\t\t%s\n\t\treturn\n\t}", m, c)
		}
	}
	return append(edits, edit{f.body + 1, 0, b.String() + "\n"})
}

// taken is the functions b changes, or why it can't be switched.
func taken(was source, b brk) (now source, changed []string, why string) {
	now, err := parse(b.Broken)
	switch {
	case err != nil:
		return now, nil, "does not parse: " + err.Error()
	case now.rest != was.rest || !slices.Equal(now.keys, was.keys):
		return now, nil, "changes more than functions' bodies"
	}
	for _, k := range was.keys {
		a, c := was.fns[k], now.fns[k]
		if was.text[a.start:a.end] == now.text[c.start:c.end] {
			continue
		}
		if was.twice[k] || was.text[a.start:a.body] != now.text[c.start:c.body] {
			return now, nil, "changes the signature of " + k
		}
		changed = append(changed, k)
	}
	if len(changed) == 0 {
		return now, nil, "changes nothing"
	}
	return now, changed, ""
}

func main() {
	var breaks []brk
	raw, err := os.ReadFile(os.Args[1])
	if err == nil {
		err = json.Unmarshal(raw, &breaks)
	}
	must(err)
	left, byFile := map[string]string{}, map[string][]brk{}
	for _, b := range breaks {
		byFile[b.File] = append(byFile[b.File], b)
	}
	dirs := map[string]string{}
	for file, list := range byFile {
		text, err := os.ReadFile(file)
		must(err)
		was, err := parse(string(text))
		must(err)
		hits, copies := map[string][]string{}, []string{}
		for _, b := range list {
			now, changed, why := taken(was, b)
			if why != "" {
				left[b.Name] = why
				continue
			}
			for _, k := range changed {
				hits[k] = append(hits[k], b.Name)
				c := now.fns[k]
				copies = append(copies, now.text[c.start:c.name]+copyName(now.text[c.name:c.nameEnd], b.Name)+now.text[c.nameEnd:c.end])
			}
		}
		if len(copies) == 0 {
			continue
		}
		var edits []edit
		for k, names := range hits {
			edits = append(edits, dispatch(was, was.fns[k], names)...)
		}
		sort.SliceStable(edits, func(i, j int) bool { return edits[i].at > edits[j].at })
		out := was.text
		for _, e := range edits {
			out = out[:e.at] + e.text + out[e.at+e.del:]
		}
		must(os.WriteFile(file, []byte(out+"\n"+strings.Join(copies, "\n\n")+"\n"), 0o644))
		dirs[filepath.Dir(file)] = was.pkg
	}
	for dir, pkg := range dirs {
		must(os.WriteFile(filepath.Join(dir, "zz_mut_switch.go"),
			[]byte("package "+pkg+"\n\nimport \"os\"\n\nvar crewletMut = os.Getenv(\"CREWLET_MUT\")\n"), 0o644))
	}
	must(json.NewEncoder(os.Stdout).Encode(left))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "mutswitch:", err)
		os.Exit(2)
	}
}
