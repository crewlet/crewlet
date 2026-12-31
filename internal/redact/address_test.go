package redact_test

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// urlPassword is what an address's password reads as once it is redacted.
const urlPassword = redact.Marker + "url-password]"

// readEveryWay holds text to want by every reader of the pass: whole, a second time, asked of,
// shown as it settles in pieces, and written to a stream and to a live one.
func readEveryWay(t *testing.T, name, text, want string) {
	t.Helper()
	got := redact.Secrets(text)
	if got != want {
		t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		return
	}
	if again := redact.Secrets(got); again != got {
		t.Errorf("%s: a second pass changed %q to %q", name, got, again)
	}
	if had := redact.Contains(text); had != (want != text) {
		t.Errorf("%s: Contains answers %v of %q", name, had, text)
	}
	for _, sizes := range [][]int{{1}, {5, 400}} {
		if shown, _ := settle(t, text, sizes); shown != want {
			t.Errorf("%s in pieces of %v: shown as it settled\n%q\nwant\n%q", name, sizes, shown, want)
		}
	}
	if wrote := cut(rand.New(rand.NewPCG(3870, 1)), text, 1); wrote != want {
		t.Errorf("%s: a stream wrote\n%q\nwant\n%q", name, wrote, want)
	}
	if run := readLines(t, text); run.err != nil || run.out != want {
		t.Errorf("%s: a live stream wrote\n%q\nwant\n%q\n%v", name, run.out, want, run.err)
	}
}

// AN ADDRESS'S PASSWORD IS HIDDEN, AND NOTHING ELSE OF IT: from the `:` after its user to the last
// `@` before the address ends, whatever scheme, user, host and text around it.
//
// Mutation: end it at the first `@`, read an address with no user as none, take digits alone for a
// port, let a marker end the user, let a quote, a blank or a line break pass, or end an address at
// a sign no port stands before, and a row fails.
func TestAnAddressesPasswordIsHidden(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ text, want string }{
		"in a command":        {"git clone https://tom:hunter2pass@git.example.com/a.git", "git clone https://tom:§@git.example.com/a.git"},
		"in a setting":        {"DATABASE_URL=postgres://app:hunter2pass@db.example.com/x failed", "DATABASE_URL=postgres://app:§@db.example.com/x failed"},
		"with no user":        {"redis://:hunter2pass@cache.example.com:6379/0", "redis://:§@cache.example.com:6379/0"},
		"digits alone":        {"https://tom:12345678@git.example.com/a", "https://tom:§@git.example.com/a"},
		"with @ and : in it":  {"https://tom:p@ss:w@rd@git.example.com", "https://tom:§@git.example.com"},
		"escaped in it":       {"https://tom%40example.com:hunter%2F2@git.example.com", "https://tom%40example.com:§@git.example.com"},
		"with / in it":        {"https://tom:hunter2/xY9zz@git.example.com/a.git", "https://tom:§@git.example.com/a.git"},
		"with ? and # in it":  {"postgres://app:hun?ter#2@db.example.com/x", "postgres://app:§@db.example.com/x"},
		"with / in a refusal": {"unable to access 'https://tom:a/b@h/a.git/': Port number", "unable to access 'https://tom:§@h/a.git/': Port number"},
		"with / and a key":    {"https://tom:a/b@h/x?password=y c", "https://tom:§password=" + redact.Marker + "password] c"},
		"/, a key and no @":   {"https://tom:a/x?password=y@h c", "https://tom:a/x?password=" + redact.Marker + "password] c"},
		"before no host":      {"https://tom:hunter2@", "https://tom:§@"},
		"of an IPv6 host":     {"postgres://app:hunter2@[2001:db8::1]:5432/x", "postgres://app:§@[2001:db8::1]:5432/x"},
		"under two schemes":   {"jdbc:postgresql://app:hunter2@db.example.com/x", "jdbc:postgresql://app:§@db.example.com/x"},
		"in a JSON string":    {`{"url":"https://tom:hunter2@git.example.com","by":"a@b"}`, `{"url":"https://tom:§@git.example.com","by":"a@b"}`},
		"in a string's line":  {`{"log":"get https://tom:hunter2@git.example.com\nfrom a:b@c"}`, `{"log":"get https://tom:§@git.example.com\nfrom a:b@c"}`},
		"with CORP\\nancy":    {`https://CORP\nancy:hunter2@git.example.com`, `https://CORP\nancy:§@git.example.com`},
		"twice on a line":     {"https://a:one1@h.example.com http://b:two2@h.example.com", "https://a:§@h.example.com http://b:§@h.example.com"},
		"in another's query":  {"https://a:one1@h.example.com/?to=http://b:two2@h.example.com", "https://a:§@h.example.com/?to=http://b:§@h.example.com"},
		"behind a port":       {"http://host:8080/x?to=http://b:two2@h.example.com", "http://host:8080/x?to=http://b:§@h.example.com"},
		"behind a word":       {"http://host:name/x?to=http://b:two2@h.example.com", "http://host:name/x?to=http://b:§@h.example.com"},
		"on lines":            {"https://a:one1@h.example.com\nhttps://b:two2@h.example.com\n", "https://a:§@h.example.com\nhttps://b:§@h.example.com\n"},
		"a variable's own":    {"postgres://app:${DB_PASS:-hunter2}@db.example.com/x", "postgres://app:§@db.example.com/x"},
		"beside a variable":   {"postgres://app:${DB_PASS}hunter2@db.example.com/x", "postgres://app:§@db.example.com/x"},
		"a password's own":    {"postgres://app:${DB_PASSWORD:-hunter2}@db.example.com/x", "postgres://app:§@db.example.com/x"},
		"a default's user":    {"postgres://${DB_USER:-app}:hunter2@db.example.com/x", "postgres://${DB_USER:-app}:§@db.example.com/x"},
		"a place's user":      {"postgres://{env:DB_USER}:hunter2@db.example.com/x", "postgres://{env:DB_USER}:§@db.example.com/x"},
		"a command's user":    {"https://$($env:GH_USER):hunter2@git.example.com", "https://$($env:GH_USER):§@git.example.com"},
		"an open brace's":     {"https://${to:hunter2@git.example.com", "https://${to:§@git.example.com"},
		"a brace's user":      {"https://a{b:hun}ter2@git.example.com", "https://a{b:§@git.example.com"},
		"digits and a sign":   {"https://tom:12;hunter2@git.example.com", "https://tom:§@git.example.com"},
		"before a digest":     {"docker://tom:hunter2@h:3@sha256:9f86", "docker://tom:§@h:3@sha256:9f86"},
		"a token's user":      {"sqs://AKIAABCDEFGHIJKLMNOP:hunter2@queue.example.com", "sqs://" + redact.Marker + "aws-key]:§@queue.example.com"},
		"a token":             {"https://x:ghp_" + strings.Repeat("b", 36) + "@git.example.com", "https://x:" + redact.Marker + "github-token]@git.example.com"},
		"a token and more":    {"https://x:sk-" + strings.Repeat("Q", 24) + ".hunter2@git.example.com", "https://x:§@git.example.com"},
		"with no line's end":  {"https://tom:" + strings.Repeat("x", 9000) + "@git.example.com", "https://tom:§@git.example.com"},
		"a password's before": {"password=https://tom:hunter2@git.example.com/a b", "password=" + redact.Marker + "password] b"},
		"a password's lines": {
			"password: |\n  a1\n  https://tom:hunter2@git.example.com/a\n  b2\nnext: c\n",
			"password: |\n  " + redact.Marker + "password]\n  " + redact.Marker + "password]\n  " + redact.Marker + "password]\nnext: c\n",
		},
		"a password's next line": {"password:\nhttps://tom:hunter2@git.example.com/a\n", "password:\n" + redact.Marker + "password]\n"},
		"a password's item":      {"password:\n- https://tom:hunter2@git.example.com/a\n", "password:\n- " + redact.Marker + "password]\n"},
		"behind a key's line": {
			"-----BEGIN RSA PRIVATE KEY-----" + keyLine + "https://" + keyLine[:24] + ":hunter2@git.example.com b",
			redact.Marker + "private-key]://" + keyLine[:24] + ":§@git.example.com b",
		},
		"a place, / and a key": {
			"https://tom:a${PWD:-x}/b;pwd=y@h c", "https://tom:§pwd=" + redact.Marker + "password] c",
		},
		"one that must be set": {
			"postgres://app:${DB_PASSWORD:?set it}@db.example.com/x", "postgres://app:${DB_PASSWORD:" + redact.Marker + "password] it}@db.example.com/x",
		},
		"one a pass took part of": {
			`https://tom:${PWD:-"x"` + redact.Marker + "password]}@git.example.com",
			"https://tom:${PWD:" + strings.Repeat(redact.Marker+"password]", 2) + "}@git.example.com",
		},
		"a key's line before an END": {
			"https://tom:" + keyLine + "@h -----END RSA PRIVATE KEY-----\nb", "https://tom:§@h -----END RSA PRIVATE KEY-----\nb",
		},
		"a password's in it":  {"https://tom:hunter2;password=x@git.example.com b", "https://tom:§password=" + redact.Marker + "password] b"},
		"a password's user":   {"https://pwd:hunter2@git.example.com b", "https://pwd:" + redact.Marker + "password] b"},
		"a driver's settings": {"sqlserver://db.example.com:1433;user=sa;password=P@ssw0rd b", "sqlserver://db.example.com:1433;user=sa;password=" + redact.Marker + "password] b"},
	} {
		readEveryWay(t, name, c.text, strings.ReplaceAll(c.want, "§", urlPassword))
	}
}

// AN ADDRESS WITH NO PASSWORD STANDS AS WRITTEN, whatever `:` and `@` it and the text after it
// hold: a port, a path's scope, a name alone, a variable that says where the password is, a host
// written as a number, an image's tag and digest, and what is no address with a `://`.
//
// Mutation: read past what ends an address, take a tag before a digest, a variable's name, a
// driver's settings or what stands for a port for a password, end a user within a variable, or open
// one with a `[`, and a row fails.
func TestAnAddressWithNoPasswordStandsAsWritten(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"http://host:8080/a@b",
		"http://host:8080?to=tom@example.com",
		"http://host:8080#tom@example.com",
		"http://localhost:4873/@types/node",
		"http://localhost:$PORT/@vite/client",
		"http://localhost:${PORT:-5173}/@vite/client",
		"http://{host}:{port}/users/tom@example.com",
		"http://localhost:<port>/tom@example.com",
		"http://%s:%d/users/tom@example.com",
		"http://host:name/x tom@example.com",
		`"http://host:name/x","tom@example.com"`,
		`{"log":"up at http://host:name/x\ntom@example.com came"}`,
		"ssh://git@github.com:org/repo.git@v1",
		"nats://a.example.com:4222,nats://b.example.com:4222/x@y",
		"https://registry.example.com/@types/node",
		"http://host:8080 tom@example.com",
		"http://host:8080\ttom@example.com",
		"http://host:8080\ntom@example.com",
		"http://host:8080\r\ntom@example.com",
		`"http://host:8080","tom@example.com"`,
		`'http://host:8080','tom@example.com'`,
		"`http://host:8080`,`tom@example.com`",
		`{"log":"up at http://host:8080\ntom@example.com came"}`,
		"http://host:8080",
		"http://",
		"://",
		"://:@",
		"https://tom:@git.example.com",
		"https://tom@git.example.com/a",
		"https://tom@git.example.com:8443/a@b",
		"mailto:tom@example.com",
		"git@github.com:org/repo",
		"ssh://git@github.com:22/org/repo",
		"tom:hunter2@git.example.com",
		"https:/tom:hunter2@git.example.com",
		"http://[2001:db8::1]:8080/a@b",
		"http://[::1]:8080,tom@example.com",
		"postgres://app:${DB_PASSWORD}@db.example.com/x",
		"postgres://${DB_USER}:${DB_PASSWORD}${SUFFIX_2}@db.example.com/x",
		"postgres://${DB_USER:-app}:${DB_PASSWORD}@db.example.com/x",
		"https://${GH_USER:-git}@git.example.com/o/r",
		"jdbc:sqlserver://db.example.com:1433;database=shop;user=tom@example.com;encrypt=true",
		"docker://alpine:3.19@sha256:" + strings.Repeat("9f86d081", 8),
		"https://tom:" + urlPassword + "@git.example.com",
		"https://tom:" + redact.Marker + "password]@git.example.com",
	} {
		readEveryWay(t, text, text, text)
	}
}

// NO PART OF AN ADDRESS'S PASSWORD IS SHOWN BESIDE A KEY'S BLOCK, whose reader takes a run of
// base64 near an armour for the key's own: a password that reads as one goes whole, with the block
// or under its own marker, on the armour's line, on the line beside it and glued to it, as lines
// and as a string's.
//
// Mutation: hand the keys' blocks no claim of the rule's ([claims]), or let a one-line key run on
// over an address's user as wide as a line of it, and a block takes the user, or the tail of a
// password, and leaves the rest.
func TestNoPartOfAnAddressesPasswordIsShownBesideAKeysBlock(t *testing.T) {
	t.Parallel()
	const begin, end = "-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----"
	for _, glue := range []string{"!", "%", ".", ",", "+", "=", ":", "@", "~", "é", "/", "?", "#"} {
		for _, user := range []string{"tom", "", "tom%40example.com", keyLine[:28], keyLine} {
			address := "https://" + user + ":QqZ7x" + glue + keyLine[:40] + glue + "Zq9Kp@git.example.com/a"
			for name, text := range map[string]string{
				"after a BEGIN":            begin + "\n" + address + "\nnext\n",
				"on a BEGIN's line":        begin + " " + address + "\nnext\n",
				"after a one-line key":     begin + " " + keyLine + " " + address + "\nnext\n",
				"glued to a one-line key":  begin + keyLine + address + "\nnext\n",
				"glued to a cut END":       address + keyLine + end + "\n",
				"in a key's lines":         begin + "\n" + keyLine + "\n" + address + "\n" + keyLine + "\n" + end + "\n",
				"before an END":            keyLine + "\n" + address + "\n" + end + "\n",
				"on an END's line":         address + " " + end + "\n",
				"glued to an END":          strings.TrimSuffix(address, "/a") + end + "\n",
				"before a cut key":         address + "\n" + begin + "\n" + keyLine + "\n",
				"on the line of a cut key": address + " " + begin + " " + keyLine + "\n",
			} {
				for form, text := range map[string]string{
					"lines":            text,
					"a string's lines": `{"log": "` + strings.ReplaceAll(text, "\n", `\n`) + `"}` + "\n",
				} {
					got := redact.Secrets(text)
					for _, part := range []string{"QqZ7x", keyLine[:12], keyLine[14:26], keyLine[28:40], "Zq9Kp"} {
						if !strings.Contains(user, part) && strings.Contains(got, part) {
							t.Errorf("%s, %s, user %q, %q in the password: %q is shown of %q:\n%s", name, form, user, glue, part, text, got)
						}
					}
					if wrote := cut(rand.New(rand.NewPCG(3870, 2)), text, 7); wrote != got {
						t.Errorf("%s, %s: a stream %s", name, form, streamParted(wrote, got))
					}
					if shown, _ := settle(t, text, []int{3, 40}); shown != got {
						t.Errorf("%s, %s: as it settled %s", name, form, streamParted(shown, got))
					}
				}
			}
		}
	}
}
