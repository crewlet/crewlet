package redact_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// The values here are SHAPES, not credentials: each is a syntactically valid
// example of a vendor's format built from filler characters, which is what the
// denylist matches on. A session's credentials are among them: an AWS
// session's key id, and its secret access key and session token under the
// keys AWS writes them under; a Google access token, a service account's in
// the dotted segments its metadata server writes; a JSON Web Token; and a
// DigitalOcean token of each kind.
//
// Mutation: drop a rule from the table, or narrow its pattern past the shape
// its row spells — the AWS id rule to long-term keys alone, the Google one to
// a body with no dot, the DigitalOcean ones to a personal token — and that
// row fails.
func TestEveryKnownShapeIsReplaced(t *testing.T) {
	jwt := "eyJ" + strings.Repeat("a", 20) + ".eyJ" + strings.Repeat("b", 30) + "." + strings.Repeat("c", 43)
	cases := map[string]string{
		"sk-proj-" + strings.Repeat("A", 32):                              "api-key",
		"sk-ant-api03-" + strings.Repeat("x", 40):                         "api-key",
		"sk-" + strings.Repeat("z", 40):                                   "api-key",
		"xoxb-" + strings.Repeat("1", 12) + "-" + strings.Repeat("2", 12): "slack-token",
		"xoxp-" + strings.Repeat("3", 24):                                 "slack-token",
		"AKIA" + strings.Repeat("Q", 16):                                  "aws-key",
		"ASIA" + strings.Repeat("R", 16):                                  "aws-key",
		"AWS_SECRET_ACCESS_KEY=" + strings.Repeat("Qw3/", 10):             "secret-access-key",
		"AWS_SESSION_TOKEN=" + strings.Repeat("Ab3+", 60):                 "session-token",
		"ya29.a0" + strings.Repeat("g", 40):                               "google-token",
		"ya29.c.c0" + strings.Repeat("h", 40):                             "google-token",
		jwt:                                                               "jwt",
		"ghp_" + strings.Repeat("b", 36):                                  "github-token",
		"gho_" + strings.Repeat("c", 36):                                  "github-token",
		"github_pat_" + strings.Repeat("d", 60):                           "github-token",
		"glpat-" + strings.Repeat("e", 20):                                "gitlab-token",
		"glrt-" + strings.Repeat("f", 20):                                 "gitlab-token",
		"dop_v1_" + strings.Repeat("0a", 32):                              "digitalocean-token",
		"doo_v1_" + strings.Repeat("1b", 32):                              "digitalocean-token",
		"dor_v1_" + strings.Repeat("2c", 32):                              "digitalocean-token",
		runToken("4bf92f3577b34da6a3ce929d0e0e4736"):                      "run-token",
		machineToken("1099511627793", 64):                                 "machine-token",
		"password: hunter2":                                               "password",
		"PASSWORD=hunter2":                                                "password",
		"pwd = hunter2":                                                   "password",
		"https://tom:hunter2@git.example.com":                             "url-password",
	}
	for secret, want := range cases {
		text := "before " + secret + " after"
		got := redact.Secrets(text)
		if strings.Contains(got, secret) {
			t.Fatalf("%s survived redaction: %q", want, got)
		}
		if !strings.Contains(got, redact.Marker+want+"]") {
			t.Fatalf("redacting a %s gave %q, want a %s marker", want, got, want)
		}
		if !strings.HasPrefix(got, "before ") || !strings.HasSuffix(got, " after") {
			t.Fatalf("surrounding text was disturbed: %q", got)
		}
	}
}

// A project key must not be labelled a plain api-key: the bare sk- rule would
// swallow it, so order is load-bearing.
func TestTheMoreSpecificShapeWinsOverThePrefixThatContainsIt(t *testing.T) {
	got := redact.Secrets("sk-proj-" + strings.Repeat("A", 32))
	if got != redact.Marker+"api-key]" {
		t.Fatalf("got %q, want exactly one marker with nothing left over", got)
	}
}

// runToken is the shape of the engine's own per-run token (internal/runtoken)
// over subject, built from filler as every shape here is: the version, an
// eight-character tag, the subject, a Unix expiry and a 43-character
// signature, a dot between each.
func runToken(subject string) string {
	return "crewlet_rt1.Tq0d_8-x." + subject + ".1792927401." + strings.Repeat("S", 40) + "a_-"
}

// A RUN TOKEN IS TAKEN WHOLE AND ONCE: the engine's own per-run token is one
// marker however its subject reads, and redacting it again changes nothing.
// Its subject is anything but the dot that ends it, so a vendor's prefix and
// body can be spelled inside one, and one can follow a vendor's key: it is
// taken FIRST, else a piece of its subject is replaced and its signature
// left, or `crewlet_rt1` is read as the end of the key before it. Its subject
// may be EMPTY (a runtoken signs one). It takes no line break or space (it
// rides a URL path) and no marker's bracket, so a second pass never reads a
// redacted value as a subject.
//
// Mutation: take the run token after the vendors' rules, admit a space, line
// break or bracket in its subject, or require a subject, and a row fails.
func TestARunTokenIsTakenWholeAndOnce(t *testing.T) {
	t.Parallel()
	m := redact.Marker + "run-token]"
	sig := strings.Repeat("S", 40) + "a_-"
	for name, c := range map[string]struct{ text, want string }{
		"bare":                    {runToken("4bf92f3577b34da6a3ce929d0e0e4736"), m},
		"a vendor's key inside":   {runToken("eyJhcnRp" + "sk-" + strings.Repeat("Q", 24) + "In0"), m},
		"a GitHub token inside":   {runToken("ghp_" + strings.Repeat("b", 36)), m},
		"after a vendor's key":    {"sk-" + strings.Repeat("A", 24) + runToken("x"), redact.Marker + "api-key]" + m},
		"an empty subject":        {runToken(""), m},
		"in a URL, then a line":   {"url: https://engine.example.com/otlp/" + runToken("t") + "/v1/traces\nnext", "url: https://engine.example.com/otlp/" + m + "/v1/traces\nnext"},
		"a line break in it":      {"crewlet_rt1.Tq0d_8-x.sub\nject.1792927401." + sig, "crewlet_rt1.Tq0d_8-x.sub\nject.1792927401." + sig},
		"a space in it":           {"crewlet_rt1.Tq0d_8-x.sub ject.1792927401." + sig, "crewlet_rt1.Tq0d_8-x.sub ject.1792927401." + sig},
		"a signature too short":   {"crewlet_rt1.Tq0d_8-x.s.1792927401." + sig[1:], "crewlet_rt1.Tq0d_8-x.s.1792927401." + sig[1:]},
		"prose naming its prefix": {"every per-run token opens with crewlet_rt1.", "every per-run token opens with crewlet_rt1."},
		// No token — its subject would hold a dot, which no token's does —
		// and the password's value up to the key after it is redacted
		// where a subject would stand.
		"a value redacted where a subject would stand": {
			"crewlet_rt1.Tq0d_8-x.pwd=a.bsk-" + strings.Repeat("Q", 24) + ".1792927401." + sig,
			"crewlet_rt1.Tq0d_8-x.pwd=" + redact.Marker + "password]" + redact.Marker + "api-key].1792927401." + sig,
		},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

// machineToken is the shape of the engine's own machine token
// (internal/iam/credential) with the log position and a secret of n digits:
// its prefix, a credential's id, the position and the secret, a `_` between
// each.
func machineToken(position string, n int) string {
	return "cwl_pat_019948a2-7c1e-7000-8000-0123456789ab_" + position + "_" + strings.Repeat("0a", n/2)
}

// A MACHINE TOKEN IS TAKEN WHOLE, as it is minted, cut short and written after
// a vendor's key: a rule whose body takes no `_` would read the token's head
// as that key's end and leave the rest, so it is taken before them. What names
// its prefix, or cuts it before its secret says anything, is left as written.
//
// Mutation: take it after the vendors' rules, ask for the whole secret, or
// bound its position to fewer digits than a uint64 has, and a row fails.
func TestAMachineTokenIsTakenWhole(t *testing.T) {
	t.Parallel()
	m := redact.Marker + "machine-token]"
	most := machineToken("18446744073709551615", 64)
	for name, c := range map[string]struct{ text, want string }{
		"bare":                    {machineToken("17", 64), m},
		"at the last position":    {most, m},
		"in a header":             {"Authorization: Bearer " + most + "\nnext", "Authorization: Bearer " + m + "\nnext"},
		"in an address":           {"https://x:" + most + "@engine.example.com/git/nimbus/app", "https://x:" + m + "@engine.example.com/git/nimbus/app"},
		"cut short":               {machineToken("17", 20), m},
		"after a GitHub token":    {"ghp_" + strings.Repeat("b", 36) + most, redact.Marker + "github-token]" + m},
		"after a Slack token":     {"xoxb-" + strings.Repeat("1", 24) + most, redact.Marker + "slack-token]" + m},
		"cut before its secret":   {machineToken("17", 18), machineToken("17", 18)},
		"prose naming its prefix": {"a machine token opens with cwl_pat_", "a machine token opens with cwl_pat_"},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

// A RUN TOKEN NEVER TAKES AN ESCAPED LINE BREAK: its subject holds no
// backslash, so a shape whose subject runs across the lines of a string is no
// token, as across real lines. A rule's replacement takes no line break of
// either kind ([redact.Secrets]): a subject that took one put the lines it
// crossed into the marker, which a second pass read as one line. Each comes out
// as given, redacting it again changes nothing, and shown as it settles it is
// the same.
//
// Mutation: admit a backslash in a run token's subject, and the key above the
// shape is published by the first pass and redacted by the second.
func TestARunTokenNeverTakesAnEscapedLineBreak(t *testing.T) {
	t.Parallel()
	sig := strings.Repeat("S", 40) + "a_-"
	token := func(subject string) string { return "crewlet_rt1.Tq0d_8-x." + subject + ".1792927401." + sig }
	end := "-----END RSA PRIVATE KEY-----"
	key := redact.Marker + "private-key]"
	url := func(subject string) string {
		return `{"url": "https://engine.example.com/otlp/` + token(subject) + `/v1/traces"}` + "\n"
	}
	for name, c := range map[string]struct{ text, want string }{
		"an escaped break in its subject":                    {token(`sub\nject`), token(`sub\nject`)},
		"an escaped CRLF in its subject":                     {token(`sub\r\nject`), token(`sub\r\nject`)},
		"a backslash in its subject":                         {token(`sub\zone`), token(`sub\zone`)},
		"in a string, its subject across the string's lines": {url(`sub\nject`), url(`sub\nject`)},
		"its subject across escaped lines between a key's body and its END": {
			`{"log": "` + keyLine + `\n` + keyLine + `\n` + token(`ab\ncd\nef\ngh`) + `\n` + end + `\n"}` + "\n",
			`{"log": "` + key + `\n"}` + "\n",
		},
		"its subject across a key's escaped lines above their END": {
			`{"log": "` + token(keyLine+`\n`+keyLine+`\n`+keyLine) + `\n` + end + `\n"}` + "\n",
			`{"log": "crewlet_rt1.Tq0d_8-x.` + key + `\n"}` + "\n",
		},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

// A SESSION'S CREDENTIAL IS TAKEN WHOLE AND ONCE, as a run prints it: the key
// id STS opens an AWS session's with, ASIA, and a Google access token, `ya29.`
// and a base64url body (dots between a service account's segments). The body
// ends on a character of its own, so a sentence's full stop stays, and runs to
// twenty characters at least: nineteen are kept. A Google token is taken AFTER
// THE RUN TOKEN AND BEFORE THE VENDORS' RULES: its body can spell `sk-` or a
// key's body, so a vendor's rule first leaves its head or reads `ya29` as a
// key's end; its dots would read on from a run token's subject ending in
// `ya29`. Each is stable under a second pass and as it settles. Mutation: drop
// the ASIA rule or a body's dots, move the floor, reorder the rules, or read a
// body across a line break, and a row turns.
func TestASessionsCredentialIsTakenWholeAndOnce(t *testing.T) {
	t.Parallel()
	aws, google, api := redact.Marker+"aws-key]", redact.Marker+"google-token]", redact.Marker+"api-key]"
	pw := redact.Marker + "password]"
	keyID := "ASIA" + "QWERTYUIOP234567"
	body := "a0AfB_byC-" + strings.Repeat("Xy3", 12)
	metadata := "ya29.c.c0ASRK0Ga" + strings.Repeat("Qw-4_", 8)
	nineteen := strings.Repeat("Ab3", 6) + "x"
	answer := func(id string) string {
		return "{\n    \"Credentials\": {\n        \"AccessKeyId\": \"" + id + "\",\n" +
			"        \"Expiration\": \"2026-11-04T12:00:00+00:00\"\n    }\n}\n"
	}
	for name, c := range map[string]struct{ text, want string }{
		"an STS key id": {keyID, aws},
		"one too short": {keyID[:19], keyID[:19]},
		"the AWS CLI's answer": {
			`{"Credentials": {"AccessKeyId": "` + keyID + `", "Expiration": "2026-11-04T12:00:00Z"}}`,
			`{"Credentials": {"AccessKeyId": "` + aws + `", "Expiration": "2026-11-04T12:00:00Z"}}`,
		},
		"the AWS CLI's answer, a member a line": {answer(keyID), answer(aws)},
		"its environment":                       {"export AWS_ACCESS_KEY_ID=" + keyID + "\n", "export AWS_ACCESS_KEY_ID=" + aws + "\n"},
		"a Google access token":                 {"ya29." + body, google},
		"a metadata server's, in segments": {
			`{"access_token":"` + metadata + `","expires_in":3599}`, `{"access_token":"` + google + `","expires_in":3599}`,
		},
		"a bearer header":               {"Authorization: Bearer ya29." + body + "\n", "Authorization: Bearer " + google + "\n"},
		"ending a sentence":             {"the token is ya29." + body + ".", "the token is " + google + "."},
		"a body too short":              {"ya29.a0AfB_byC", "ya29.a0AfB_byC"},
		"a body of nineteen":            {"ya29." + nineteen, "ya29." + nineteen},
		"a body of twenty":              {"ya29." + nineteen + "y", google},
		"twenty, then a full stop":      {"ya29." + nineteen + "y.", google + "."},
		"prose naming its prefix":       {"Google's access tokens open with ya29.", "Google's access tokens open with ya29."},
		"a vendor's key spelled inside": {"ya29.a0Ab" + "sk-" + strings.Repeat("Q", 24) + "x", google},
		"an Anthropic key as its body":  {"ya29.sk-ant-" + strings.Repeat("Q", 20), google},
		"a project key as its body":     {"ya29.sk-proj-" + strings.Repeat("Q", 20), google},
		"after a vendor's key":          {"sk-" + strings.Repeat("A", 24) + "ya29." + body, api + google},
		"a run token whose subject ends in its prefix": {
			runToken("ab12ya29"), redact.Marker + "run-token]",
		},
		"written up to an armour": {
			"ya29." + body + "-----END RSA PRIVATE KEY-----\n", google + "-----END RSA PRIVATE KEY-----\n",
		},
		"a body broken over two lines": {
			"ya29.a0AfB_byC-\n" + strings.Repeat("Xy3", 12) + "\n", "ya29.a0AfB_byC-\n" + strings.Repeat("Xy3", 12) + "\n",
		},
		"a token above a password whose value is on the line after its key": {
			"Authorization: Bearer ya29." + body + "\npassword:\n  hunter2\nnext\n",
			"Authorization: Bearer " + google + "\npassword:\n  " + pw + "\nnext\n",
		},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

// AN AWS SESSION'S SECRETS ARE TAKEN BY THE KEYS THEY ARE WRITTEN UNDER, in
// every format that writes them: the CLI's, a credential process's, an SDK's
// printed by Python, Go and JavaScript, exported environment, credentials file,
// a flag, a request's header in either case, a presigned URL's escaped
// parameter. The value alone goes. A secret access key is taken however it
// reads, being forty characters; a shorter value only where it reads as random,
// sixteen characters at least. What such a key names that is no secret is left,
// and so is a value on the line after the key, which the rule never reads.
// Mutation: drop a spelling, take a value on into a `-`, move a digit rule or
// the floor, or read across a line break, and a row turns.
func TestAnAWSSessionsSecretsAreTakenByTheirKeys(t *testing.T) {
	t.Parallel()
	id := "ASIA" + "QWERTYUIOP234567"
	secret, token := strings.Repeat("Qw3/", 10), strings.Repeat("Ab3+", 60)+"=="
	marks := [3]string{redact.Marker + "aws-key]", redact.Marker + "secret-access-key]", redact.Marker + "session-token]"}
	// Each form is written twice: with the session, and with the markers it
	// redacts to.
	forms := map[string]func(id, secret, token string) string{
		"the CLI's answer, a member a line": func(id, secret, token string) string {
			return "{\n    \"Credentials\": {\n        \"AccessKeyId\": \"" + id + "\",\n" +
				"        \"SecretAccessKey\": \"" + secret + "\",\n" +
				"        \"SessionToken\": \"" + token + "\",\n" +
				"        \"Expiration\": \"2026-11-04T12:00:00+00:00\"\n    }\n}\n"
		},
		"a credential process's, on one line": func(id, secret, token string) string {
			return `{"Version":1,"AccessKeyId":"` + id + `","SecretAccessKey":"` + secret + `","SessionToken":"` +
				token + `","Expiration":"2026-11-04T12:15:00Z"}` + "\n"
		},
		"Python's": func(id, secret, token string) string {
			return "{'AccessKeyId': '" + id + "', 'SecretAccessKey': '" + secret + "', 'SessionToken': '" + token + "'}\n"
		},
		"Go's": func(id, secret, token string) string {
			return "{AccessKeyID:" + id + " SecretAccessKey:" + secret + " SessionToken:" + token +
				" Source:AssumeRoleProvider CanExpire:true}\n"
		},
		"JavaScript's": func(id, secret, token string) string {
			return "{ accessKeyId: '" + id + "', secretAccessKey: '" + secret + "', sessionToken: '" + token + "' }\n"
		},
		"the environment the CLI exports": func(id, secret, token string) string {
			return "export AWS_ACCESS_KEY_ID=" + id + "\nexport AWS_SECRET_ACCESS_KEY=" + secret +
				"\nexport AWS_SESSION_TOKEN=" + token + "\nexport AWS_CREDENTIAL_EXPIRATION=2026-11-04T12:15:00+00:00\n"
		},
		"the credentials file": func(id, secret, token string) string {
			return "[crewlet]\naws_access_key_id = " + id + "\naws_secret_access_key = " + secret +
				"\naws_session_token = " + token + "\n"
		},
	}
	escaped := strings.NewReplacer("+", "%2B", "/", "%2F", "=", "%3D").Replace(token)
	cases := map[string]struct{ text, want string }{
		"a command setting one": {
			"aws configure set aws_session_token " + token + " --profile crewlet\n",
			"aws configure set aws_session_token " + marks[2] + " --profile crewlet\n",
		},
		"the older variable": {"AWS_SECURITY_TOKEN=" + token + "\n", "AWS_SECURITY_TOKEN=" + marks[2] + "\n"},
		"a flag":             {"rclone lsd s3: --s3-session-token " + token + "\n", "rclone lsd s3: --s3-session-token " + marks[2] + "\n"},
		"a request's header": {"> X-Amz-Security-Token: " + token + "\n", "> X-Amz-Security-Token: " + marks[2] + "\n"},
		"the header in HTTP/2's lower case": {
			"x-amz-security-token: " + token + "\n", "x-amz-security-token: " + marks[2] + "\n",
		},
		"a presigned URL": {
			"https://bucket.s3.amazonaws.com/a.csv?X-Amz-Credential=" + id + "%2F20261104%2Fus-east-1%2Fs3%2Faws4_request" +
				"&X-Amz-Security-Token=" + escaped + "&X-Amz-Signature=0a1b2c\n",
			"https://bucket.s3.amazonaws.com/a.csv?X-Amz-Credential=" + marks[0] + "%2F20261104%2Fus-east-1%2Fs3%2Faws4_request" +
				"&X-Amz-Security-Token=" + marks[2] + "&X-Amz-Signature=0a1b2c\n",
		},
		"written up to an armour": {
			"AWS_SESSION_TOKEN=" + token + "-----END RSA PRIVATE KEY-----\n",
			"AWS_SESSION_TOKEN=" + marks[2] + "-----END RSA PRIVATE KEY-----\n",
		},
		"a secret with no digit": {
			"aws_secret_access_key = " + strings.Repeat("AbCd", 10) + "\n", "aws_secret_access_key = " + marks[1] + "\n",
		},
		"a short value that reads as random": {`"sessionToken": "a1b2c3d4e5f6a7b8"`, `"sessionToken": "` + marks[2] + `"`},
		"one character shorter":              {`"sessionToken": "a1b2c3d4e5f6a7b"`, `"sessionToken": "a1b2c3d4e5f6a7b"`},
		"a name a program gives":             {"const sessionToken = currentSessionToken;\n", "const sessionToken = currentSessionToken;\n"},
		"a placeholder":                      {"AWS_SESSION_TOKEN=test\n", "AWS_SESSION_TOKEN=test\n"},
		"a reference":                        {`AWS_SESSION_TOKEN="${AWS_SESSION_TOKEN}"` + "\n", `AWS_SESSION_TOKEN="${AWS_SESSION_TOKEN}"` + "\n"},
		"prose":                              {"Set AWS_SECRET_ACCESS_KEY to the key's secret.\n", "Set AWS_SECRET_ACCESS_KEY to the key's secret.\n"},
		"a declaration's type": {
			"\tSessionToken string `json:\"SessionToken\"`\n", "\tSessionToken string `json:\"SessionToken\"`\n",
		},
		"a value on the line after its key": {
			"AWS_SESSION_TOKEN=\n" + token + "\n", "AWS_SESSION_TOKEN=\n" + token + "\n",
		},
	}
	for name, form := range forms {
		cases[name] = struct{ text, want string }{form(id, secret, token), form(marks[0], marks[1], marks[2])}
	}
	for name, c := range cases {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

func TestAPrivateKeyBlockGoesWholeRatherThanLineByLine(t *testing.T) {
	block := "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
		strings.Repeat(sshLine+"\n", 20) +
		"-----END OPENSSH PRIVATE KEY-----"
	got := redact.Secrets("log line\n" + block + "\ntrailing")
	if strings.Contains(got, "b3BlbnNzaC") {
		t.Fatalf("key material survived: %q", got)
	}
	if !strings.Contains(got, redact.Marker+"private-key]") {
		t.Fatalf("no private-key marker in %q", got)
	}
	if !strings.Contains(got, "log line") || !strings.Contains(got, "trailing") {
		t.Fatalf("the surrounding log was eaten: %q", got)
	}
}

// Two keys in one payload must not be merged into a single span by a greedy
// match that runs from the first BEGIN to the last END.
func TestTwoPrivateKeysDoNotSwallowWhatIsBetweenThem(t *testing.T) {
	key := "-----BEGIN RSA PRIVATE KEY-----\n" + pemBody(2) + "-----END RSA PRIVATE KEY-----"
	got := redact.Secrets(key + "\nIMPORTANT LOG\n" + key)
	if !strings.Contains(got, "IMPORTANT LOG") {
		t.Fatalf("a greedy match ate the text between two keys: %q", got)
	}
	if strings.Count(got, redact.Marker+"private-key]") != 2 {
		t.Fatalf("want two markers, got %q", got)
	}
}

// A PASSWORD'S VALUE IS ALL ITS RULE REPLACES: the key and the separator stay
// as they were, line breaks and all, real or escaped in a string, and the value
// ends where no password goes on: at an armour line's armour, a marker, and an
// escaped line break that only punctuation follows to the next space (the
// string's closing quote). An escaped break followed by a letter or digit stays
// in the value, redacted on either side in a string and with it outside one, so
// a password holding a backslash and an `n` or `r` is not published past them. A token's match stops at an armour.
// Each is stable under a second pass.
//
// Mutation: replace the whole match, end at every escaped break or at none,
// read an escaped CRLF as its `\n` alone, end at a backslash and punctuation,
// or run through an armour or a marker, and a row turns.
func TestAPasswordsValueIsAllItsRuleReplaces(t *testing.T) {
	m := redact.Marker + "password]"
	key := "-----BEGIN RSA PRIVATE KEY----- " + strings.Repeat("Ab1", 22) + " -----END RSA PRIVATE KEY-----"
	for name, c := range map[string]struct{ text, want string }{
		"on its line":             {"password: hunter2 rest", "password: " + m + " rest"},
		"on the next line":        {"login\npassword:\n  hunter2\nnext\n", "login\npassword:\n  " + m + "\nnext\n"},
		"after an escaped break":  {`{"k": "password:\n  hunter2 x"}`, `{"k": "password:\n  ` + m + `"}`},
		"after an escaped CRLF":   {`"pwd=\r\nhunter2 x"`, `"pwd=\r\n` + m + ` x"`},
		"across an escaped break": {`"pwd=hunter2\nnext" x`, `"pwd=` + m + `\n` + m + ` x`},
		"across an escaped CRLF":  {`"pwd=Xk9\r\nQ2#vL8" x`, `"pwd=` + m + `\r\n` + m + ` x`},
		"holding a backslash-n":   {`export DB_PASSWORD=Xk9\nQ2#vL8pZ`, `export DB_PASSWORD=` + m},
		"holding a backslash-r-n": {`pwd=Xk9\r\nQ2#vL8 x`, `pwd=` + m + ` x`},
		"holding a backslash-r":   {`mysql -u root --password=r00t\rT0ps3cret -e x`, `mysql -u root --password=` + m + ` -e x`},
		"in a string escaped twice, its break straight after the key": {
			`{"v": "pwd=\\nabc"}`, `{"v": "pwd=\\n` + m,
		},
		"up to an escaped break and the quote that closes the string": {`{"v": "pwd=x\n"}`, `{"v": "pwd=` + m + `\n"}`},
		"up to an escaped CRLF and the quote":                         {`{"v": "pwd=x\r\n"}`, `{"v": "pwd=` + m + `\r\n"}`},
		"ending in a backslash and punctuation":                       {`pwd=P4ss\!`, "pwd=" + m},
		"up to a marker":                                              {"pwd=x" + redact.Marker + "api-key] y", "pwd=" + m + redact.Marker + "api-key] y"},
		"already redacted":                                            {"password: " + m, "password: " + m},
		"a key redacted":                                              {"PASSWORD=" + key, "PASSWORD=" + redact.Marker + "private-key]"},
		"an armour line":                                              {"password:\n-----END RSA PRIVATE KEY-----\n", "password:\n-----END RSA PRIVATE KEY-----\n"},
		"up to an armour":                                             {"pwd=hunter2-----END RSA PRIVATE KEY-----\n", "pwd=" + m + "-----END RSA PRIVATE KEY-----\n"},
		"a token written up to an armour": {
			"sk-" + strings.Repeat("q", 21) + "-----END RSA PRIVATE KEY-----\n",
			redact.Marker + "api-key]-----END RSA PRIVATE KEY-----\n",
		},
		"a token too short without the armour": {
			"sk-" + strings.Repeat("q", 15) + "-----END RSA PRIVATE KEY-----\n",
			"sk-" + strings.Repeat("q", 15) + "-----END RSA PRIVATE KEY-----\n",
		},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		if redact.Contains(got) {
			t.Errorf("%s: %q still holds something to replace", name, got)
		}
	}
}

// A PASSWORD'S KEY IS READ AS THE TEXT WRITES IT: closed by the quote or markup
// it is written in, and separated from its value by the operator the language
// assigns or compares with (`:=`, `==`, `=>`; an operator's second character is
// never taken for the value). Markup that closes what the key's line opened
// before its label (a bold `**`, a code span's backtick, a table cell's `|`)
// is the key's, and the value is read after it, on its line or the next. A
// quote is no such markup, since a logged string closes with one and the next
// field follows; and it closes the key only where it closes the key's own
// string, not a longer one ending in the key's word. Each is stable under a
// second pass and as it settles in pieces. Mutation: change what closes a key,
// an operator, a markup's opening or suffix, or where its punctuation is read
// from, and a row turns.
func TestAPasswordsKeyIsReadAsTheTextWritesIt(t *testing.T) {
	t.Parallel()
	m := redact.Marker + "password]"
	for name, c := range map[string]struct{ text, want string }{
		"a JSON object's key":           {"{\"password\": \"hunter2x9\", \"user\": \"bob\"}\n", "{\"password\": " + m + " \"user\": \"bob\"}\n"},
		"a quoted key a name runs into": {"{\"db_password\": \"hunter2x9\"}\n", "{\"db_password\": " + m + "\n"},
		"a quoted key and PHP's arrow":  {"'password' => 'hunter2x9',\n", "'password' => " + m + "\n"},
		"Go's short declaration":        {"\tpassword := \"hunter2x9\"\n", "\tpassword := " + m + "\n"},
		"a make variable":               {"DB_PASSWORD := hunter2x9\n", "DB_PASSWORD := " + m + "\n"},
		"a comparison":                  {"if password == \"hunter2x9\":\n", "if password == " + m + "\n"},
		"a bold key":                    {"**Password**: hunter2x9\n", "**Password**: " + m + "\n"},
		"a bold label":                  {"**Password:** hunter2x9\n", "**Password:** " + m + "\n"},
		"a code span":                   {"`password:` hunter2x9\n", "`password:` " + m + "\n"},
		"a table's cell":                {"| Password: | hunter2x9 |\n", "| Password: | " + m + " |\n"},
		"a quoted key on the next line": {"{\n  \"password\":\n    \"hunter2x9\"\n}\n", "{\n  \"password\":\n    " + m + "\n}\n"},
		"a quoted key and its arrow on the next line": {
			"    'password'\n        => 'hunter2x9',\n", "    'password'\n        => " + m + "\n",
		},
		"a bold label of two words":      {"**Root password:** hunter2x9\n", "**Root password:** " + m + "\n"},
		"a bold label in a table's cell": {"| **Password:** | hunter2x9 |\n", "| **Password:** | " + m + " |\n"},
		"a bold label and its value on the next line": {
			"**Password:**\nhunter2x9\n", "**Password:**\n" + m + "\n",
		},
		"a list item's bold label and its value indented under it": {
			"- **Root password:**\n  hunter2x9\n", "- **Root password:**\n  " + m + "\n",
		},
		"a code span and its value on the next line": {"`password:`\n\nhunter2x9\n", "`password:`\n\n" + m + "\n"},
		"a bold label in a list of strings": {
			"\"**Password:**\",\n\"hunter2x9\",\n", "\"**Password:**\",\n\"" + m + "\",\n",
		},
		"a bold label echoed into a file": {
			"echo \"**Password:** \" >> notes.md\necho \"hunter2x9\" >> notes.md\n",
			"echo \"**Password:** \" >> notes.md\necho \"" + m + "\" >> notes.md\n",
		},
		"a compact table's rows": {"|Password:|\n|hunter2x9|\n", "|Password:|\n|" + m + "|\n"},
		"a bold label in a table's cell over a blank row": {
			"| **Password:** |\n|  |\n| hunter2x9 |\n", "| **Password:** |\n|  |\n| " + m + " |\n",
		},
		"a bold key and a bold value":                {"**Root password**: **hunter2x9**\n", "**Root password**: " + m + "\n"},
		"a key a name's underscore opens":            {"**db_password:** hunter2x9\n", "**db_password:** " + m + "\n"},
		"a bold label in underscores":                {"__Root password:__ hunter2x9\n", "__Root password:__ " + m + "\n"},
		"a label with a parenthesis":                 {"* **Root (prod) password:** hunter2x9\n", "* **Root (prod) password:** " + m + "\n"},
		"punctuation for a value after a bold label": {"**Password:** ****\n", "**Password:** " + m + "\n"},
		"punctuation for a value and another key on its line": {
			"**Password:** -- Retype password: x\n", "**Password:** " + m + " Retype password: " + m + "\n",
		},
		"a bold label and another key after an escaped break": {
			"\"**Password:**\\n-- password: hunter2x9\"", "\"**Password:**\\n-- password: " + m,
		},
		"an identifier's underscore and an underscore after it": {
			"DB_PASSWORD: _\nnext\n", "DB_PASSWORD: " + m + "\nnext\n",
		},
		"a table row under a key that took its first pipe": {
			"password:\n| Password: |\nnext\n", "password:\n" + m + " Password: " + m + "\nnext\n",
		},
		// The row below holds a key of its own, whose value may be the pipe
		// that said the row was the table's: the key above takes its own
		// cell's closing, as it takes punctuation.
		"a table of prompts, the second's key after punctuation": {
			"| Password: |\n| > Retype password: |\n", "| Password: " + m + "\n| > Retype password: " + m + "\n",
		},
		"a logged prompt and the field after it": {
			"msg=\"password:\" level=info\n", "msg=\"password:" + m + " level=info\n",
		},
		"a pipe after a prompt that opened nothing": {"echo Password: | tee -a log\n", "echo Password: " + m + " tee -a log\n"},
		"a string that ends in the key's word": {
			"\"POST /auth/password\": () => ok,\n", "\"POST /auth/password\": () => ok,\n",
		},
		"echoed beside a string that ends in the key's word": {
			"echo \"Password:\" # see \"the password\": below\necho \"hunter2x9\" # see \"the password\": below\n",
			"echo \"Password:\" # see \"the password\": below\necho \"" + m + "\" # see \"the password\": below\n",
		},
		"still published: a quoted key whose name has a space in it": {
			"{\"Admin Password\": \"hunter2x9\"}\n", "{\"Admin Password\": \"hunter2x9\"}\n",
		},
		"a choice between two strings": {
			"x ? \"Choose your password\" : \"Choose a new one\"\n", "x ? \"Choose your password\" : \"Choose a new one\"\n",
		},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

// This pass runs at more than one layer and a transcript can cross both.
func TestRedactionIsIdempotent(t *testing.T) {
	text := "token " + strings.Repeat("k", 40) + " and sk-" + strings.Repeat("q", 40)
	once := redact.Secrets(text)
	if twice := redact.Secrets(once); twice != once {
		t.Fatalf("a second pass changed the text:\n once: %q\ntwice: %q", once, twice)
	}
}

func TestOrdinaryTextIsUntouched(t *testing.T) {
	for _, text := range []string{
		"",
		"the build passed",
		"sk-short", // below the length floor: not a key shape
		"see docs/concepts/code-sandbox.md",
		"password rotation is documented in SECURITY.md",
	} {
		if got := redact.Secrets(text); got != text {
			t.Fatalf("Secrets(%q) = %q, want it unchanged", text, got)
		}
	}
}

func TestContainsAnswersWithoutRewriting(t *testing.T) {
	if redact.Contains("nothing here") {
		t.Fatal("Contains flagged clean text")
	}
	if !redact.Contains("glpat-" + strings.Repeat("e", 20)) {
		t.Fatal("Contains missed a known shape")
	}
}

// AND DIRTY TEXT IS STILL REDACTED WHOLE. The guard must not turn into a
// short-circuit that stops at the first rule that matched.
func TestEveryMatchingRuleStillFiresWhenSeveralDo(t *testing.T) {
	text := "glpat-" + strings.Repeat("e", 20) +
		" and sk-ant-" + strings.Repeat("a", 40) +
		" and password: hunter2"
	got := redact.Secrets(text)
	if redact.Contains(got) {
		t.Errorf("Secrets left something behind: %q", got)
	}
	for _, want := range []string{"gitlab-token", "api-key", "password"} {
		if !strings.Contains(got, want) {
			t.Errorf("Secrets(%q) = %q, missing the %s marker", text, got, want)
		}
	}
}

// A PASSWORD'S VALUE IS READ WHERE ITS WRAPPING PUTS IT. A key and its value a
// line apart are two lines of whatever wraps every line, and the value is on
// the key's line only when what follows the separator holds one: an `echo`'s
// closing quote, a concatenation's `\n" +`, the next line's number and a
// diff's `+` are the wrapping's. The value is then on the line after, behind
// the gutter every line repeats and before the suffix it ends in (or what a
// list's, a concatenation's last line or a `>>` append closes with instead).
// Read from the first word past the separator, most of these published the
// value or redacted a line's number. Only the value is replaced; each is
// stable under a second pass and as it settles. Mutation: read from the first
// word, or change the gutter, suffix, closing, marker or escaped-break rules,
// and the wrapped rows fail.
func TestAPasswordsValueIsReadWhereItsWrappingPutsIt(t *testing.T) {
	t.Parallel()
	m := redact.Marker + "password]"
	tok, api := "sk-"+strings.Repeat("A", 24), redact.Marker+"api-key]"
	for name, c := range map[string]struct{ text, want string }{
		"a line echoed into a file at a time": {
			"echo \"Password:\" >> key.pem\necho \"hunter2x9\" >> key.pem\n",
			"echo \"Password:\" >> key.pem\necho \"" + m + "\" >> key.pem\n",
		},
		"echoed into a file the key's line opened, a blank line appended": {
			"echo \"Password:\" > creds.txt\necho \"\" >> creds.txt\necho \"hunter2x9\" >> creds.txt\n",
			"echo \"Password:\" > creds.txt\necho \"\" >> creds.txt\necho \"" + m + "\" >> creds.txt\n",
		},
		"echoed into a file whose name opens with a key's word": {
			"echo \"Password:\" >> passwords.txt\necho \"hunter2x9\" >> passwords.txt\n",
			"echo \"Password:\" >> passwords.txt\necho \"" + m + "\" >> passwords.txt\n",
		},
		"echoed, words before the key and a blank line echoed between": {
			"echo \"Enter the password:\" >> key.pem\necho \"\" >> key.pem\necho \"hunter2x9\" >> key.pem\n",
			"echo \"Enter the password:\" >> key.pem\necho \"\" >> key.pem\necho \"" + m + "\" >> key.pem\n",
		},
		"echoed, an escaped break after the key": {
			"echo \"password:\\n\" >> key.pem\necho \"hunter2x9\" >> key.pem\n",
			"echo \"password:\\n\" >> key.pem\necho \"" + m + "\" >> key.pem\n",
		},
		"a string concatenated across lines": {
			"const s = \"login\\n\" +\n\t\"Password:\\n\" +\n\t\"hunter2x9\\n\" +\n\t\"done\\n\"\n",
			"const s = \"login\\n\" +\n\t\"Password:\\n\" +\n\t\"" + m + "\\n\" +\n\t\"done\\n\"\n",
		},
		"on a concatenation's first line, a blank string between": {
			"const s = \"Password:\\n\" +\n\t\"\\n\" +\n\t\"hunter2x9\\n\"\n",
			"const s = \"Password:\\n\" +\n\t\"\\n\" +\n\t\"" + m + "\\n\"\n",
		},
		"concatenated, the key's string ending in a blank line of its own": {
			"const s = \"password:\\n\\n\" +\n\t\"hunter2x9\\n\"\n",
			"const s = \"password:\\n\\n\" +\n\t\"" + m + "\\n\"\n",
		},
		"concatenated under a reader's line numbers": {
			"    12\u2192const s = \"pwd:\\n\" +\n    13\u2192\t\"hunter2x9\\n\"\n",
			"    12\u2192const s = \"pwd:\\n\" +\n    13\u2192\t\"" + m + "\\n\"\n",
		},
		"concatenated, the key after an earlier break of its string, under a diff's marks": {
			"+\tconst creds = \"login: admin\\nPassword:\\n\" +\n+\t\t\"hunter2x9\\n\" +\n",
			"+\tconst creds = \"login: admin\\nPassword:\\n\" +\n+\t\t\"" + m + "\\n\" +\n",
		},
		"the same, under a reader's line numbers": {
			"    12\u2192const s = \"login\\npwd:\\n\" +\n    13\u2192\t\"hunter2x9\\n\"\n",
			"    12\u2192const s = \"login\\npwd:\\n\" +\n    13\u2192\t\"" + m + "\\n\"\n",
		},
		"a reader's line numbers": {
			"     9\u2192Password:\n    10\u2192hunter2x9\n",
			"     9\u2192Password:\n    10\u2192" + m + "\n",
		},
		"a reader's line numbers, a blank line between": {
			"     9\u2192Password:\n    10\u2192\n    11\u2192hunter2x9\n",
			"     9\u2192Password:\n    10\u2192\n    11\u2192" + m + "\n",
		},
		"a numbered list item under a reader's line numbers, a value of digits": {
			"     1\u21921. Password:\n     2\u2192839201\n", "     1\u21921. Password:\n     2\u2192" + m + "\n",
		},
		"the same under a diff's marks": {"+1. Password:\n+839201\n", "+1. Password:\n+" + m + "\n"},
		"the same under a grep's marks": {"f.go-1-1. Password:\nf.go-2-839201\n", "f.go-1-1. Password:\nf.go-2-" + m + "\n"},
		"a grep's match and context lines": {
			"a.pem:9:password:\na.pem-10-\na.pem-11-hunter2x9\n",
			"a.pem:9:password:\na.pem-10-\na.pem-11-" + m + "\n",
		},
		"a diff, an escaped break written at the end of the key's line": {
			"+password:\\n\n+\n+hunter2x9\n", "+password:\\n\n+\n+" + m + "\n",
		},
		"a token on every line, alone on the blank one": {
			tok + " password:\n" + tok + "\n" + tok + " hunter2x9\n",
			api + " password:\n" + api + "\n" + api + " " + m + "\n",
		},
		"a token before the key, the value alone on its line": {
			tok + " password:\n" + tok + "\nhunter2x9\n", api + " password:\n" + api + "\n" + m + "\n",
		},
		"a diff, words before the key": {
			"+Enter the passwd=\n+\n+hunter2x9\n",
			"+Enter the passwd=\n+\n+" + m + "\n",
		},
		"a log's timestamps, the key's line with its message": {
			"2026-10-06T09:00:00.120Z loaded key: password:\n2026-10-06T09:00:00.121Z \n2026-10-06T09:00:00.122Z hunter2x9\n",
			"2026-10-06T09:00:00.120Z loaded key: password:\n2026-10-06T09:00:00.121Z \n2026-10-06T09:00:00.122Z " + m + "\n",
		},
		"a log's timestamps, their fraction written where it is not zero": {
			"2026-10-06T09:00:00Z Password:\n2026-10-06T09:00:00.5Z hunter2x9\n",
			"2026-10-06T09:00:00Z Password:\n2026-10-06T09:00:00.5Z " + m + "\n",
		},
		"and the other way round, a blank line between": {
			"2026-10-06T09:00:00.25Z password:\n2026-10-06T09:00:01Z \n2026-10-06T09:00:01.125Z hunter2x9\n",
			"2026-10-06T09:00:00.25Z password:\n2026-10-06T09:00:01Z \n2026-10-06T09:00:01.125Z " + m + "\n",
		},
		"nl's numbers and a tab": {
			"    31\tEnter the password:\n    32\t\n    33\thunter2x9\n",
			"    31\tEnter the password:\n    32\t\n    33\t" + m + "\n",
		},
		"a gutter of a rune that shares its first byte with the value's": {
			"\u2192password:\n\u2014hunter2x9\n", "\u2192password:\n" + m + "\n",
		},
		"a YAML list of strings": {
			"  - \"PWD:\"\n  - \"\"\n  - \"hunter2x9\"\n",
			"  - \"PWD:\"\n  - \"\"\n  - \"" + m + "\"\n",
		},
		"a list across lines, an escaped break after the key": {
			"lines = [\n    \"password:\\n\",\n    \"\",\n    \"hunter2x9\",\n]\n",
			"lines = [\n    \"password:\\n\",\n    \"\",\n    \"" + m + "\",\n]\n",
		},
		"the last element of a list": {
			"[\n  \"Password:\",\n  \"hunter2x9\"\n]\n", "[\n  \"Password:\",\n  \"" + m + "\"\n]\n",
		},
		"a table's rows": {
			"| Password: |\n|  |\n| hunter2x9 |\n",
			"| Password: |\n|  |\n| " + m + " |\n",
		},
		"JSON lines": {
			"{\"log\": \"password:\\n\"}\n{\"log\": \"hunter2x9\"}\n",
			"{\"log\": \"password:\\n\"}\n{\"log\": \"" + m + "\"}\n",
		},
		"a quoted scalar broken across lines, its breaks kept": {
			"key: \"password:\\n\n  \\n\n  hunter2x9\\n\"\n",
			"key: \"password:\\n\n  \\n\n  " + m + "\\n\"\n",
		},
		// The rest of the key's line is a line of its string where another
		// escaped break follows it there: the punctuation closing that real
		// line is passed, and the value read below it.
		"a quoted scalar broken across lines, a line of punctuation after the key's": {
			"key: \"Password:\\n--\\n\n  hunter2x9\\n\"\n",
			"key: \"Password:\\n--\\n\n  " + m + "\\n\"\n",
		},
		"a YAML double-quoted scalar": {
			"password: \"\n  hunter2x9\"\n",
			"password: \"\n  " + m + "\"\n",
		},
		"a JSON string, a blank line in it": {
			"{\"k\": \"login\\npassword:\\n\\nhunter2x9\\n\"}\n",
			"{\"k\": \"login\\npassword:\\n\\n" + m + "\\n\"}\n",
		},
		"a JSON string escaped twice": {
			"\"{\\\"k\\\": \\\"password:\\\\nhunter2x9\\\\n\\\"}\"\n",
			"\"{\\\"k\\\": \\\"password:\\\\n" + m + "\\\\n\\\"}\"\n",
		},
		"a value on a later line with an escaped break in it, run on across it as on the key's line": {
			"Password:\nXk9\\nQ2#vL8\n", "Password:\n" + m + "\n",
		},
		"under a key beside another's value, its quote the value's": {
			"    change_password(old_password=\"hunter2\", new_password=\n                    \"hunter3x9\")\n",
			"    change_password(old_password=" + m + " new_password=\n                    " + m + "\n",
		},
		"the same in single quotes": {
			"    client.login(password='hunter2', confirm_password=\n                 'hunter3x9')\n",
			"    client.login(password=" + m + " confirm_password=\n                 " + m + "\n",
		},
		"under a key beside a masked value": {
			"Password: *** Retype password:\n***\n", "Password: " + m + " Retype password:\n" + m + "\n",
		},
		"under a key after an escaped break beside punctuation": {
			"prompt: Password:\\n- Confirm password:\nhunter2 ok\n", "prompt: Password:\\n" + m + " Confirm password:\n" + m + " ok\n",
		},
		"under a key beside a quote that is its own value": {"Pwd:\" pwd=\n\"\n", "Pwd:" + m + " pwd=\n" + m + "\n"},
		"a map's line under a key, holding a key of its own": {
			"Password:\n{\"log\": \"password:\\n\"}\nnext\n", "Password:\n{\"log\": \"password:\\n" + m + "\nnext\n",
		},
		"under timestamps, after a key's END on its line": {
			"2026-10-06T09:00:00.120Z -----BEGIN RSA PRIVATE KEY-----\n2026-10-06T09:00:00.121Z " + keyLine +
				"\n2026-10-06T09:00:00.122Z -----END RSA PRIVATE KEY----- Password:\n2026-10-06T09:00:00.123Z hunter2x9\n",
			"2026-10-06T09:00:00.120Z " + redact.Marker + "private-key] Password:\n2026-10-06T09:00:00.123Z " + m + "\n",
		},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		if redact.Contains(got) {
			t.Errorf("%s: %q still holds something to replace", name, got)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

// A PASSWORD'S VALUE IS READ NO FURTHER THAN A VALUE IS. The first line after
// the key that is no blank line of the wrapping ends the read: its first word
// past the gutter is the value, unless a password's key, a redacted value or an
// armour stands there. A key further along a line is that line's own.
// Punctuation no later line ends in, an empty quoted string and a word in any
// script are values; a gutter ends where a word of both lines does, never by
// shape alone; a line ends as the key's did only by the same suffix.
// Still published: a gutter holding an escaped break of its own, a blank line
// that lost the space after its gutter, a value shaped like the word the key's
// line opens with, and punctuation alone after an escaped break inside a
// value (`pwd=abc\n!!`). A value written over several lines, a block's, is
// read a line at a time (TestEveryLineOfAValueWrittenOverSeveralLinesIsHidden).
func TestAPasswordsValueIsReadNoFurtherThanAValueIs(t *testing.T) {
	t.Parallel()
	m := redact.Marker + "password]"
	for name, c := range map[string]struct{ text, want string }{
		"a key of its own on the next line": {
			"password:\n  password: hunter2x9\n", "password:\n  password: " + m + "\n",
		},
		"a value with another key after it on its line": {
			"Password:\nhunter2x9 (the old password: hunter1)\n", "Password:\n" + m + " (the old password: " + m + "\n",
		},
		"a value beside a key naming one further down": {
			"Password:\nhunter2x9 Retype password:\nhunter2x9\n", "Password:\n" + m + " Retype password:\n" + m + "\n",
		},
		"under a diff's marks, the value under that key too": {
			"+Password:\n+hunter2x9 Retype password:\n+hunter2x9\n", "+Password:\n+" + m + " Retype password:\n+" + m + "\n",
		},
		"a value whose line ends in a key with nothing after it": {
			"Password:\nhunter2x9  # rotate the password:\n", "Password:\n" + m + "  # rotate the password:\n",
		},
		"a value whose line ends in a key with punctuation after it": {
			"+Password:\n+hunter2x9 (the admin password:)\n", "+Password:\n+" + m + " (the admin password:" + m + "\n",
		},
		"a key on the next line naming its value on a later one": {
			"     9\u2192password:\n    10\u2192PASSWORD:\n    11\u2192hunter2x9\n",
			"     9\u2192password:\n    10\u2192PASSWORD:\n    11\u2192" + m + "\n",
		},
		"an empty quoted value": {"password=\"\"\ngo build ./...\n", "password=" + m + "\ngo build ./...\n"},
		"an empty quoted value over a line ending as it does": {
			"password=\"\"\nuser=\"\"\n", "password=" + m + "\nuser=\"\"\n",
		},
		"an empty single-quoted value over a line ending as it does": {
			"password: ''\nusername: ''\n", "password: " + m + "\nusername: ''\n",
		},
		"a value in another script over a line ending as it does": {
			"password: \u041f\u0430\u0440\u043e\u043b\u044c\n\u0434\u0440\u0443\u0433\u043e\u0439 \u041f\u0430\u0440\u043e\u043b\u044c\n",
			"password: " + m + "\n\u0434\u0440\u0443\u0433\u043e\u0439 \u041f\u0430\u0440\u043e\u043b\u044c\n",
		},
		"punctuation alone on the line after the key": {"password:\n!@#$%^\nnext\n", "password:\n" + m + "\nnext\n"},
		"punctuation alone on the next line of a string": {
			"{\"k\": \"password:\\n!@#$%^\\nnext\\n\"}\n", "{\"k\": \"password:\\n" + m + "\\n" + m + "\\n\"}\n",
		},
		"punctuation before another key on its line": {"password: \" pwd: x\n\"y\"\n", "password: " + m + " pwd: " + m + "\n\"y\"\n"},
		"an escaped break in a value, a key with its own value after it": {
			"export PASSWORD=Xk9\\nQ2#vL8 pwd=abc\n", "export PASSWORD=" + m + " pwd=" + m + "\n",
		},
		"an escaped break in a value, a key with punctuation after it": {
			"pwd=ab\\ncd pwd=\" next\n", "pwd=" + m + " pwd=" + m + " next\n",
		},
		"an escaped break in a value, a key straight after it": {
			"\"pwd=hunter2\\npassword: x\"\n", "\"pwd=" + m + "\\npassword: " + m + "\n",
		},
		"punctuation after an escaped break before another key": {
			"\"password:\\n\" + pwd: x\n", "\"password:\\n" + m + " + pwd: " + m + "\n",
		},
		"an armour under a gutter a dash ends":         {"- password:\n-----END CERTIFICATE-----\n", "- password:\n-----END CERTIFICATE-----\n"},
		"an armour under a gutter it would end inside": {"-password:\n-----END CERTIFICATE-----\n", "-password:\n-----END CERTIFICATE-----\n"},
		"punctuation no line after it ends in":         {"password: ***\nok\n", "password: " + m + "\nok\n"},
		"a value already redacted": {
			"echo \"Password:\" >> key.pem\necho \"" + m + "\" >> key.pem\n",
			"echo \"Password:\" >> key.pem\necho \"" + m + "\" >> key.pem\n",
		},
		"an armour where the value would begin": {
			"     9\u2192password:\n    10\u2192-----END CERTIFICATE-----\n",
			"     9\u2192password:\n    10\u2192-----END CERTIFICATE-----\n",
		},
		"punctuation after an escaped break that no line closes with": {
			"{\"msg\": \"password:\\n!@#$%\"}\nnext\n", "{\"msg\": \"password:\\n" + m + "\nnext\n",
		},
		"a call closing a string after an escaped break, under a key whose string closed": {
			"\ttext := \"Enter password:\\n\"\n\tfmt.Fprintf(w, \"done\\n\")\n",
			"\ttext := \"Enter password:\\n" + m + "\n\tfmt.Fprintf(w, \"done\\n\")\n",
		},
		"the same under a reader's line numbers, the key after an earlier break": {
			"     1\u2192\ttext := \"user: bob\\npassword:\\n\"\n     2\u2192\tfmt.Println(\"x\\n\")\n",
			"     1\u2192\ttext := \"user: bob\\npassword:\\n" + m + "\n     2\u2192\tfmt.Println(\"x\\n\")\n",
		},
		"a value of digits under a key whose line opens with a number": {"3 password:\n4567\n", "3 password:\n" + m + "\n"},
		"and one opening with digits":                                  {"3 password:\n4567x9\n", "3 password:\n" + m + "\n"},
		"a value opening as the key's line does":                       {"Enter the password:\nEnter2x9\n", "Enter the password:\n" + m + "\n"},
		"a value opening with the shape of a numbered list's item":     {"1. Password:\n   2024.Summer!\n", "1. Password:\n   " + m + "\n"},
		"and with a list item's parentheses":                           {"(1) password:\n(9)Xk9Q2vL8\n", "(1) password:\n" + m + "\n"},
		"and with a time's":                                            {"10:00:01 password:\n10:00:02Xk9Q2vL8\n", "10:00:01 password:\n" + m + "\n"},
		"still published: each line printf'd with its own break": {
			"printf '%s\\n' 'password:'\nprintf '%s\\n' 'hunter2x9'\n",
			"printf '%s\\n' 'password:" + m + "\nprintf '%s\\n' 'hunter2x9'\n",
		},
		"still published: a blank numbered line that lost its tab": {
			"     3\tpassword:\n     4\n     5\thunter2x9\n", "     3\tpassword:\n     " + m + "\n     5\thunter2x9\n",
		},
		"still published: a log's blank line that lost its space": {
			"2026-10-06T09:00:00.120Z loaded key: password:\n2026-10-06T09:00:00.121Z\n2026-10-06T09:00:00.122Z hunter2x9\n",
			"2026-10-06T09:00:00.120Z loaded key: password:\n2026-10-06T09:00:" + m + "\n2026-10-06T09:00:00.122Z hunter2x9\n",
		},
		"still published: a value shaped like the word the key's line opens with": {
			"pass1 Retype password:\npass2 next\n", "pass1 Retype password:\npass2 " + m + "\n",
		},
		"still published: the wrapping's blank line holding a key in its gutter": {
			"pwd=x password:\npwd=x\nhunter2x9\n", "pwd=" + m + " password:\npwd=" + m + "\nhunter2x9\n",
		},
		"a YAML block scalar": {"password: |\n  hunter2x9\n", "password: |\n  " + m + "\n"},
		"still published: under an echo's suffix, a value beside a key of its own": {
			"echo \"Password:\" >> f\necho \"hunter2 password: x\" >> f\n",
			"echo \"Password:" + m + " >> f\necho \"hunter2 password: " + m + " >> f\n",
		},
		"still published: punctuation after an escaped break in a value": {"pwd=abc\\n!!\n", "pwd=" + m + "\\n!!\n"},
		// Punctuation after an escaped break ends a line only at the real
		// line's end, an escaped break written there included, and there
		// it closes the line rather than holding its value.
		"punctuation after an escaped break that an escaped break ends": {
			"a.pem-0-Passwd:+\na.pem-1-\\n\"+\\n\n", "a.pem-0-Passwd:" + m + "\na.pem-1-\\n\"+\\n\n",
		},
		"punctuation after an escaped break that another one follows": {"#passwd:+\n#\\n+\\n+\n", "#passwd:" + m + "\n#\\n+\\n+\n"},
	} {
		got := redact.Secrets(c.text)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
		if again := redact.Secrets(got); again != got {
			t.Errorf("%s: a second pass changed %q to %q", name, got, again)
		}
		for _, sizes := range [][]int{{1}, {5, 400}} {
			if shown, _ := settle(t, c.text, sizes); shown != c.want {
				t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, c.want)
			}
		}
	}
}

// A KEY NAMES A PASSWORD AS THE RULES READ ONE, whatever its case or what
// surrounds the word: a reader that takes a document apart asks the same list
// the text's rules match, so a word added there is a key both take a value
// under — and a key that only shares letters with one names none.
//
// Mutation: compare the key whole, or in its own case, and a key below a
// document spells differently is read as naming nothing.
func TestAKeyNamesAPasswordAsTheRulesReadOne(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"password": true, "DB_PASSWORD": true, "passwd": true, "smtpPwd": true, "Password2": true,
		"passport": false, "token": false, "compass": false, "": false,
	} {
		if got := redact.NamesPassword(key); got != want {
			t.Errorf("NamesPassword(%q) = %v, want %v", key, got, want)
		}
	}
}

// A LINE IS CUT AT EVERY ARMOUR IT HOLDS, and what is left is the line's own: a
// reader that takes a key's lines out by value leaves the armour the redaction
// reads every key of that kind by, and takes out a one-line key's body all the
// same.
//
// Mutation: hand the armour back as a piece, or drop what sits beside it, and
// a row below differs.
func TestALineIsCutAtTheArmourAKeyIsReadBy(t *testing.T) {
	t.Parallel()
	for line, want := range map[string][]string{
		"-----BEGIN OPENSSH PRIVATE KEY-----":                          nil,
		"  -----END RSA PRIVATE KEY-----  ":                            nil,
		"b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAE":                         {"b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAE"},
		"-----BEGIN CERTIFICATE-----MIIBbody-----END CERTIFICATE-----": {"MIIBbody"},
		"key: -----BEGIN EC PRIVATE KEY----- body":                     {"key:", "body"},
		"": nil,
	} {
		if got := redact.Unarmoured(line); !slices.Equal(got, want) {
			t.Errorf("Unarmoured(%q) = %q, want %q", line, got, want)
		}
	}
}
