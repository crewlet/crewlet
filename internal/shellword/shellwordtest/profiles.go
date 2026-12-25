// Package shellwordtest holds the login profiles a read of a box is tested under.
package shellwordtest

import "strings"

// PrintingProfiles are login profiles that print, by what they print: what no read of a
// box may take for its answer.
var PrintingProfiles = map[string]string{
	"a line":                     "echo welcome\n",
	"no line end":                "printf hi\n",
	"a release":                  "echo 'running 9.9.9 on 24.04 LTS'\n",
	"a banner of 6 KB":           "echo '" + strings.Repeat("welcome\n", 768) + "'\n",
	"as the shell ends":          "trap 'echo bye' EXIT\n",
	"a release as it ends":       "trap 'echo 9.9.9' EXIT\n",
	"no line end and as it ends": "printf hi; trap 'echo bye' EXIT\n",
}
