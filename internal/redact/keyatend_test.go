package redact_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// A TEXT'S LAST KEY IS READ ONLY WHERE NOTHING FOLLOWS ITS SEPARATOR, each kind of
// key with each separator its own rule reads, and what it answers, with a value
// after it, is what that rule takes the value by.
//
// Mutation: answer a key with no separator, one with a value after it, a
// password's alone, or one without the quote that opens it.
func TestATextsLastKeyIsReadWhereNothingFollowsItsSeparator(t *testing.T) {
	t.Parallel()
	const value = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYzz9Kq7Wm3X"
	for text, want := range map[string]string{
		"password:":                               "password:",
		"it is not the Password = ":               "Password = ",
		"Enter password:\n":                       "password:\n",
		`{"user":"dev","password":`:               `"password":`,
		"passwd=>":                                "passwd=>",
		"aws_secret_access_key = ":                "ecret_access_key = ",
		"export AWS_SESSION_TOKEN=":               "ESSION_TOKEN=",
		`"SecretAccessKey": `:                     `ecretAccessKey": `,
		"aws configure set session_token ":        "ession_token ",
		strings.Repeat("é", 300) + "pwd: ":        "pwd: ",
		"":                                        "",
		"password":                                "",
		"password: hunter2":                       "",
		"password: hunter2\n":                     "",
		"the answer is:":                          "",
		"aws_secret_access_key = " + value + "\n": "",
		"aws_secret_access_key = " + value:        "",
	} {
		got := redact.KeyAtEnd(text)
		if got != want {
			t.Errorf("KeyAtEnd(%q) = %q, want %q", text, got, want)
		}
		if got != "" && strings.Contains(redact.Secrets(got+value), value) {
			t.Errorf("the value after %q is read as none", got)
		}
	}
}
