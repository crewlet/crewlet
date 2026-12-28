package shellword

import "strings"

// LoginReady is the line [Login] prints between what the login profile printed and what
// its script does.
const LoginReady = "crewlet-login-shell-ready"

// Login is the command running script in a login shell, as a harness starts, after
// [LoginReady] on a line of its own: a profile may print too, with or without a line end.
// [LoginSaid] reads what the script printed. It is the ONE way the engine starts a login
// shell in a box, read or not (TestALoginShellIsStartedThroughLogin): a second one without
// the mark would be the one the next read takes.
func Login(script string) string {
	return "sh -lc " + Quote(`printf '\n%s\n' `+LoginReady+"\n"+script)
}

// LoginSaid is what [Login]'s script printed, of the shell's whole output, and false where
// the shell ended before the script began. A profile's EXIT trap may print after it, so an
// answer ends by a line of its own.
func LoginSaid(out string) (string, bool) {
	_, said, ready := strings.Cut(out, "\n"+LoginReady+"\n")
	return said, ready
}

// LoginAnswer is the output of a login shell under a silent profile whose script printed
// said: what a double of a box answers [Login] with.
func LoginAnswer(said string) string { return "\n" + LoginReady + "\n" + said }
