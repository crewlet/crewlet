package selfprofile

import (
	"cmp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/panics"
)

// Path is a place in the code: the functions of one owner that led there.
type Path struct {
	// Of is whose they are: "" for Crewlet's own, else the package that they are in, of what Crewlet is built with or
	// of Go itself. IT IS CREWLET'S wherever one of its functions is among them, since that is the one that somebody
	// can look at and change.
	Of string `json:"of,omitempty"`
	// Functions are its functions, the outermost first, each called by the one before, Crewlet's own with the package
	// that each is in. Of a longer path these are the outermost, which says what it is part of, "…", and the innermost
	// ones, which did it.
	Functions []string `json:"path"`
	// In is the first function of another's that the innermost of them called: what it was at.
	In string `json:"in,omitempty"`
}

// maxFunctions is how many functions of a path are told.
const maxFunctions = 6

// key is p as a word that no other path has.
func (p Path) key() string {
	return p.Of + "\x00" + strings.Join(p.Functions, "\x00") + "\x00\x00" + p.In
}

// pathOf is the place that a stack stands at, whose functions these are, the innermost first.
func pathOf(functions []string) Path {
	p := Path{Of: ownerOf(functions), Functions: []string{}}
	for _, f := range functions {
		pkg, name := split(f)
		switch {
		case p.Of == "" && isOwn(f):
			name = strings.TrimPrefix(strings.TrimPrefix(f, panics.ModulePrefix), "internal/")
		case p.Of == "" || pkg != p.Of:
			if len(p.Functions) == 0 {
				p.In = f // The last of these before the first of the owner's is the one it called.
			}
			continue
		}
		// A function that calls itself is one step.
		if last := len(p.Functions) - 1; last < 0 || p.Functions[last] != name {
			p.Functions = append(p.Functions, name)
		}
	}
	slices.Reverse(p.Functions)
	if cut := len(p.Functions) - maxFunctions; cut > 0 {
		p.Functions = slices.Concat(p.Functions[:1], []string{"…"}, p.Functions[cut+1:])
	}
	return p
}

// ownerOf is whose path a stack is: Crewlet's, "", where any of its functions is; else that of the outermost package that
// isn't Go's own; else of the outermost that isn't the runtime, or of the runtime.
func ownerOf(functions []string) string {
	if slices.ContainsFunc(functions, isOwn) {
		return ""
	}
	library, outermost := "", "runtime"
	for _, f := range functions {
		switch pkg, _ := split(f); {
		case pkg == "" || pkg == "runtime" || strings.HasPrefix(pkg, "internal/runtime/"):
		case strings.Contains(strings.SplitN(pkg, "/", 2)[0], "."):
			library = pkg
		default:
			outermost = pkg
		}
	}
	return cmp.Or(library, outermost)
}

// isOwn reports whether f is one of Crewlet's own functions, the binary's among them.
func isOwn(f string) bool {
	return strings.HasPrefix(f, panics.ModulePrefix) || strings.HasPrefix(f, "main.")
}

// split is a function's package and its name in it, as the runtime spells the two: the name begins past the first dot
// after the last slash, and a dot in a package's last word is spelled out.
func split(f string) (pkg, name string) {
	at := strings.LastIndexByte(f, '/') + 1
	dot := strings.IndexByte(f[at:], '.')
	if dot < 0 {
		return "", f
	}
	return strings.ReplaceAll(f[:at+dot], "%2e", "."), f[at+dot+1:]
}

// summed is what weighs at one place.
type summed struct {
	path  Path
	value int64
}

// byKey is what weighs at each place, by its key.
type byKey map[string]summed

// byPath sums all by the place that each is at.
func byPath(all []sample) byKey {
	out := byKey{}
	for _, s := range all {
		path := pathOf(s.functions)
		key := path.key()
		out[key] = summed{path: path, value: out[key].value + s.value}
	}
	return out
}

// most is the n places that weigh most, and what the others do together. A place where nothing does is none.
func (b byKey) most(n int) (most []summed, others int64) {
	all := make([]summed, 0, len(b))
	for _, s := range b {
		if s.value > 0 {
			all = append(all, s)
		}
	}
	slices.SortFunc(all, func(x, y summed) int {
		return cmp.Or(cmp.Compare(y.value, x.value), strings.Compare(x.path.key(), y.path.key()))
	})
	n = min(n, len(all))
	for _, s := range all[n:] {
		others += s.value
	}
	return all[:n], others
}
