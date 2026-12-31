package redact

import (
	"regexp/syntax"
	"strings"
	"testing"
	"unicode/utf8"
)

// crossingLongest is, for each rule whose pattern does not bound its match,
// the longest real credential of its shape, and where that is from: a
// documented limit, or a size derived from the credential's format.
var crossingLongest = map[string]struct {
	bytes  int
	source string
}{
	"run-token":            {headerBytes, "the engine's run token travels in an HTTP request header"},
	"machine-token":        {headerBytes, "the engine's machine token travels in an HTTP request header"},
	"google-token":         {2048, "Google's OAuth 2.0 docs: access tokens up to 2048 bytes (Token size)"},
	"jwt":                  {headerBytes, "a JSON Web Token is a bearer token in an HTTP request header"},
	"google-refresh-token": {512, "Google's OAuth 2.0 docs: refresh tokens up to 512 bytes (Token size)"},
	"google-client-secret": {headerBytes, "an OAuth client's secret travels in a token request's header or body"},
	"api-key":              {headerBytes, "a vendor's API key is a bearer token in an HTTP request header"},
	"slack-token":          {headerBytes, "Slack's tokens are bearer tokens in an HTTP request header"},
	"github-token":         {headerBytes, "GitHub's tokens (40 and 93 characters) are bearer tokens in a header"},
	"gitlab-token":         {headerBytes, "GitLab's tokens are sent in an HTTP request header (PRIVATE-TOKEN)"},
	"digitalocean-token":   {headerBytes, "DigitalOcean's tokens are bearer tokens in an HTTP request header"},
	"ssh-certificate": {12 << 10, "DERIVED from the format (PROTOCOL.certkeys), not a documented limit: " +
		"at OpenSSH's largest RSA key (16,384 bits, SSH_RSA_MAXIMUM_MODULUS_SIZE) the key's modulus, " +
		"the CA's and the CA's signature are 2,048 bytes each; with every fixed field and length 6,323 " +
		"bytes, and ssh-keygen's five default extensions 130 more, 6,453. 12 KiB of base64 is 9,216 " +
		"bytes, so it holds such a certificate with 2,763 bytes of key id and principals"},
}

// headerBytes is the most an HTTP request header holds at a server's default:
// nginx's large_client_header_buffers (4 8k), Apache's LimitRequestFieldSize
// (8190).
const headerBytes = 8 << 10

// longestMatch is the most bytes re matches, or -1 where it bounds none.
func longestMatch(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		n := 0
		for _, r := range re.Rune {
			n += utf8.RuneLen(r)
		}
		return n
	case syntax.OpCharClass:
		n := 0
		for i := 1; i < len(re.Rune); i += 2 {
			n = max(n, utf8.RuneLen(min(re.Rune[i], utf8.MaxRune)))
		}
		return n
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return utf8.UTFMax
	case syntax.OpConcat, syntax.OpAlternate:
		n := 0
		for _, sub := range re.Sub {
			m := longestMatch(sub)
			if m < 0 {
				return -1
			}
			if re.Op == syntax.OpConcat {
				n += m
			} else {
				n = max(n, m)
			}
		}
		return n
	case syntax.OpCapture, syntax.OpQuest:
		return longestMatch(re.Sub[0])
	case syntax.OpStar, syntax.OpPlus:
		return -1
	case syntax.OpRepeat:
		m := longestMatch(re.Sub[0])
		if re.Max < 0 || m < 0 {
			return -1
		}
		return re.Max * m
	}
	return 0
}

// patternLongest is longestMatch of pattern.
func patternLongest(t *testing.T, pattern string) int {
	t.Helper()
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		t.Fatal(err)
	}
	return longestMatch(parsed.Simplify())
}

// A BREAK'S PRIME HOLDS EVERY CREDENTIAL THAT CROSSES IT: a payload-like run's
// break is shaped after the run's last bytes, every rule's reach back
// ([MaxReach]) and [MaxCredentialBytes], so a credential whose head the run
// holds is read from that head. Of every rule: a token's longest match, where
// its pattern bounds one, or the longest real credential of its shape, cited
// ([crossingLongest]); a keyed rule's key and the `=` its value follows, since
// any other separator, or a space, breaks the run first.
//
// Mutation: lower MaxCredentialBytes under a rule's longest or a cited
// credential's, or add a rule whose pattern bounds no match and cite none, and
// the case goes red.
func TestABreaksPrimeHoldsEveryCredentialThatCrossesIt(t *testing.T) {
	t.Parallel()
	// A keyed rule's in-run part is its key, what may close it
	// ([passwordClose]) and the `=`.
	closing := patternLongest(t, passwordClose)
	awsKey := 0
	for _, k := range awsSecretKeys {
		m := patternLongest(t, k.key)
		if m < 0 {
			t.Errorf("the AWS secret key %q bounds no match, so no prime holds it", k.key)
		}
		awsKey = max(awsKey, m+1)
	}
	named := map[string]bool{}
	for _, r := range rules() {
		what := strings.TrimSuffix(strings.TrimPrefix(r.with, Marker), "]")
		named[what] = true
		var n int
		switch {
		case r.keyed == addressRule():
			// Begins in no run: a payload is written with no `:`.
		case r.keyed == passwordRule():
			n = PasswordKeyMaxBytes() + closing + 1
		case r.value != nil:
			n = awsKey + closing + 1
		default:
			n = patternLongest(t, r.pattern.String())
		}
		if n < 0 {
			c, ok := crossingLongest[what]
			if !ok {
				t.Errorf("the %s rule bounds no match: cite the longest real credential of its shape", what)
				continue
			}
			n = c.bytes
		}
		if n > MaxCredentialBytes {
			t.Errorf("the %s rule's credential runs %d bytes, past the %d a break's prime holds before it", what,
				n, MaxCredentialBytes)
		}
	}
	for what, c := range crossingLongest {
		if !named[what] {
			t.Errorf("crossingLongest cites %q, which no rule writes", what)
		}
		if c.bytes > MaxCredentialBytes {
			t.Errorf("crossingLongest cites a %s of %d bytes, past MaxCredentialBytes (%d): raise it", what,
				c.bytes, MaxCredentialBytes)
		}
	}
}
