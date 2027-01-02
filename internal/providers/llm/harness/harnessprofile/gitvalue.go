package harnessprofile

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/redact"
)

// gitPasswords are the settings git documents whose value is a password, by the
// last word of their names, which [IsCredentialName] doesn't know: imap.pass,
// gitcvs.dbPass and sendemail.smtpPass.
var gitPasswords = []string{"pass", "dbpass", "smtppass"}

// writtenAnswer is a credential helper's own command that writes a secret into its
// answer, in the words git reads one by. ONE THAT ANSWERS FROM A VARIABLE, a file or
// a command holds none: `!f() { echo "password=$GITHUB_TOKEN"; }; f`.
var writtenAnswer = regexp.MustCompile(
	`(?s)\b(?:password|credential)=["']?[A-Za-z0-9%_.~+-](?:[^$` + "`" + `]|\$[^A-Za-z_{(])*$`)

// gitValue is the n of git's GIT_CONFIG_VALUE_<n>, and whether name is one.
func gitValue(name string) (string, bool) {
	n, counted := strings.CutPrefix(name, "GIT_CONFIG_VALUE_")
	return n, counted && n != "" && strings.Trim(n, "0123456789") == ""
}

// GitValueSecrets is what of env's name is a secret where name is git's
// GIT_CONFIG_VALUE_<n>, a setting's value handed through the environment: nil for a
// value that holds none, and for every other variable.
//
// JUDGED BY THE SETTING THAT ITS OWN GIT_CONFIG_KEY_<n> NAMES, since the variable's
// name says nothing and a token has no shape to be known by. Where env names no
// setting for it, by every form a setting could hold one in.
func GitValueSecrets(env map[string]string, name string) []string {
	n, isValue := gitValue(name)
	value := strings.TrimSpace(env[name])
	if !isValue || value == "" {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(env["GIT_CONFIG_KEY_"+n]))
	section, _, _ := strings.Cut(key, ".")
	last := key[strings.LastIndex(key, ".")+1:]
	header, said, isHeader := strings.Cut(value, ":")
	said = strings.TrimSpace(said)
	switch {
	case section == "http" && last == "extraheader":
		// EVERY HEADER'S, as a tool server's are: nobody can tell by its name
		// whether one that a vendor made up signs the request in.
		if isHeader {
			return redact.HeaderSecrets(said)
		}
		return []string{value}
	case section == "credential" && last == "helper":
		if strings.HasPrefix(value, "!") && writtenAnswer.MatchString(value) {
			return []string{value}
		}
		return nil
	case slices.Contains(gitPasswords, last), section != "trailer" && IsCredentialName(last):
		// trailer.<name>.key is the text before a trailer's value.
		return []string{value}
	case last == "proxy" && !strings.Contains(value, "://"):
		return loginIn("http://" + value) // as curl reads one
	case key != "":
		return loginIn(value)
	case isHeader && (IsCredentialName(header) || strings.EqualFold(header, "Authorization") ||
		strings.EqualFold(header, "Proxy-Authorization") || strings.EqualFold(header, "Cookie")):
		return redact.HeaderSecrets(said)
	case strings.HasPrefix(value, "!") && writtenAnswer.MatchString(value):
		return []string{value}
	}
	return loginIn(value)
}

// loginIn is the login in the address value may be, and value whole where it's none
// that reads and its text holds one. THE USER NAME ALONE COUNTS, since a token is
// written as one, but for an account's: git's at every host, and any over ssh, which
// takes no token.
func loginIn(value string) []string {
	shaped := redact.Contains(value)
	if u, err := url.Parse(value); err == nil && !shaped && u.User != nil &&
		(u.User.String() == "git" || strings.Contains(u.Scheme, "ssh")) {
		return nil
	}
	if secrets := redact.URLSecrets(value); len(secrets) > 0 {
		return secrets
	}
	if shaped {
		return []string{value}
	}
	return nil
}
