package executor

import (
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// boxExports is the shell setting again, after the login shell's profile, what
// env says of the box's own workspace and its Gitlet: the clone commands and
// git's credential helper go by them, and a profile a run or a seat's file left
// in the box would otherwise answer for the engine. Then what held says
// ([sandbox.RunRequest.Held]). One env lacks is unset, a run with no Gitlet
// access having none to name. Quoted for the shell alone, since a direct box's
// home may hold any character. A login shell the harness starts itself reads the
// profile again.
func boxExports(env map[string]string, held map[string]string) string {
	var b strings.Builder
	export := func(name, value string, set bool) {
		if set {
			b.WriteString("export " + name + "=" + shellword.Quote(value) + "; ")
		} else {
			b.WriteString("unset " + name + "; ")
		}
	}
	for _, name := range []string{sandbox.WorkspaceVar, sandbox.GitURLVar, sandbox.GitAccessFileVar} {
		value, set := env[name]
		export(name, value, set)
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		export(name, held[name], held[name] != "")
	}
	return b.String()
}
