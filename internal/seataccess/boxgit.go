package seataccess

import (
	"cmp"
	"slices"
	"strings"
)

// GitHost is a host that git in a seat's box signs in to as the seat, with the file
// that names it ([BoxFile.Git]).
type GitHost struct {
	// Address is what the host's repositories stand under: a scheme and a host, with
	// a port or a path where it has one.
	Address BoxValue

	// Name and Email are whom the seat's commits in those repositories are by, nil
	// for the seat as the company names it.
	Name, Email BoxValue
}

// Said is the host as a person reads it, and as one connection's is told from
// another's: its address as configured, without the https:// that most have.
func (h GitHost) Said() string {
	return strings.TrimRight(strings.TrimPrefix(h.Address.String(), "https://"), "/")
}

// GitSignIn is the file at path that git in a seat's box signs in to host with, as
// user with password, the seat's own credential.
//
// THE FILE IS GIT'S ANSWER WHOLE, as git asks a credential helper for one
// (gitcredentials(7)). What reads it out at each request so has no credential to put
// in an argument or a variable, and nobody's words to quote for a shell.
func GitSignIn(path string, host GitHost, user, password BoxValue) BoxFile {
	return BoxFile{Path: path, Content: gitAnswer{address: host.Address, user: user, password: password}, Git: &host}
}

// gitAnswer is the content of a [GitSignIn] file.
type gitAnswer struct{ address, user, password BoxValue }

func gitAnswerText(user, password string) string {
	return "username=" + user + "\npassword=" + password + "\n"
}

// String implements [BoxValue].
func (g gitAnswer) String() string { return gitAnswerText(g.user.String(), g.password.String()) }

// Secret implements [BoxValue].
func (gitAnswer) Secret() bool { return true }

// Fill implements [BoxValue]: whole or not at all, since half an answer has git ask
// whatever else the box answers by, which may be another account.
func (g gitAnswer) Fill(read func(name string) (string, bool)) BoxFill {
	address, user, password := g.address.Fill(read), g.user.Fill(read), g.password.Fill(read)
	var out BoxFill
	for _, part := range []BoxFill{address, user, password} {
		out.Left = cmp.Or(out.Left, part.Left)
		out.Missing = append(out.Missing, part.Missing...)
	}
	slices.Sort(out.Missing)
	out.Missing = slices.Compact(out.Missing)
	at, name, credential := address.Whole(), user.Whole(), password.Whole()
	switch {
	case out.Left != "":
	case at == "" && len(address.Missing) == 0:
		return BoxFill{} // no host, whatever else is missing
	case strings.ContainsAny(at, "=*"):
		// THE BOX'S GIT IS SET UP BY ITS ENVIRONMENT, where a setting's name ends at
		// the first = in it (sandbox.GitConfigParameter), and a * in a host is any name.
		out.Left = "git can't be set up for " + at + ": its address holds a = or a *"
	case len(out.Missing) > 0 || name == "" || credential == "":
	case strings.ContainsAny(name+credential, "\r\n\x00"):
		out.Left = "what git would sign in to " + at + " with is more than one line"
	default:
		out.Text = []string{gitAnswerText(name, credential)}
		out.Secrets = slices.Concat(user.Secrets, password.Secrets)
	}
	return out
}
