package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// boxExports is the shell setting again, after the login shell's profile, what
// env says of the box's own workspace and its Gitlet: the clone commands and
// git's credential helper go by them, and a profile a run or a seat's file left
// in the box would otherwise answer for the engine. One env lacks is unset, a
// run with no Gitlet access having none to name. Quoted for the shell alone,
// since a direct box's home may hold any character. A login shell the harness
// starts itself reads the profile again.
func boxExports(env map[string]string) string {
	var b strings.Builder
	for _, name := range []string{sandbox.WorkspaceVar, sandbox.GitURLVar, sandbox.GitAccessFileVar} {
		if value, set := env[name]; set {
			b.WriteString("export " + name + "=" + shellword.Quote(value) + "; ")
		} else {
			b.WriteString("unset " + name + "; ")
		}
	}
	return b.String()
}
