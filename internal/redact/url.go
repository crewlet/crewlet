package redact

import (
	"encoding/base64"
	"net/url"
	"strings"
)

// AN ADDRESS CAN CARRY A KEY IN THREE PLACES, and an address is shown wherever
// its server is: a settings page, an API answer, a status row. A vendor that
// asks for a key in the address puts it in the query (`?api_key=`, `?token=`,
// a signed link's `sig=`), in a path segment (`/mcp/<key>/sse`), or in the
// fragment (`#access_token=...`). [URL] is the one reading of an address with
// its credentials withheld, so every surface that answers one answers it the
// same way.
//
// THE SCHEME, HOST AND PORT STAY READABLE, since they are what a reader
// recognises the server by, and an address with nothing to withhold comes back
// byte for byte as it went in: nothing is re-encoded or reordered unless a part
// of it was withheld.

// redactedValue replaces a credential: a word, so a reader sees that a value
// was there and that it was withheld.
const redactedValue = "redacted"

// credentialParams are the fragments of a parameter's name that mark it as
// holding a credential, matched case-insensitively anywhere in the name:
// `api_key`, `apikey`, `x-api-key`, `access_token`, `client_secret`,
// `password`, `sig` and `signature`, `auth`, `session`, `credential`, `jwt`.
var credentialParams = []string{
	"key", "token", "secret", "sig", "pass", "pwd", "auth", "session", "credential", "jwt", "bearer",
}

// URL is raw with every credential in it withheld:
//
//   - in the query, the value of each parameter named as a credential
//     ([credentialParams]) or that the text pass would redact ([Contains]);
//   - in the path, each segment the text pass would redact (a path has no
//     names to judge, so only a known credential's shape);
//   - in the fragment, the query's rule where it is a parameter list
//     (`#access_token=...&state=...`), the text pass otherwise;
//   - the user name and password.
//
// An address that does not parse is passed through [Secrets] whole, since it
// can still carry a key.
func URL(raw string) string {
	withheld, _ := readURL(raw)
	return withheld
}

// URLSecrets is what [URL] withholds of raw, each as raw writes it and decoded,
// for [Withhold] to take out of what a server said of its own address: it may
// know the path and the query alone, or a header its password was sent in.
// Nothing for an address that does not parse.
func URLSecrets(raw string) []string {
	_, secrets := readURL(raw)
	return secrets
}

// readURL is [URL]'s answer and [URLSecrets]' of raw.
func readURL(raw string) (withheld string, secrets []string) {
	if raw == "" {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Secrets(raw), nil
	}
	var took taken
	if u.User != nil {
		name, _, _ := strings.Cut(u.User.String(), ":")
		took.part(name, url.PathUnescape)
		if password, ok := u.User.Password(); ok {
			_, written, _ := strings.Cut(u.User.String(), ":")
			took.part(written, url.PathUnescape)
			took = append(took, HeaderSecrets("Basic "+
				base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+password)))...)
		}
		u.User = url.User(redactedValue)
	}
	path := redactPath(u.EscapedPath(), &took)
	if u.Path, err = url.PathUnescape(path); err != nil {
		return Secrets(raw), took
	}
	u.RawPath = path
	u.RawQuery = redactParams(u.RawQuery, &took)
	fragment := redactFragment(u.EscapedFragment(), &took)
	if u.Fragment, err = url.PathUnescape(fragment); err != nil {
		return Secrets(raw), took
	}
	u.RawFragment = fragment
	if len(took) == 0 {
		return raw, nil
	}
	return u.String(), took
}

// taken is what was withheld of an address, in every form of it.
type taken []string

// part adds a part of an address as it is written and as unescape reads it.
func (t *taken) part(written string, unescape func(string) (string, error)) {
	*t = append(*t, written)
	if read, err := unescape(written); err == nil && read != written {
		*t = append(*t, read)
	}
}

// redactPath is an escaped path with each segment the text pass would redact
// replaced.
func redactPath(path string, took *taken) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		if segment != "" && credentialText(segment) {
			took.part(segment, url.PathUnescape)
			segments[i] = redactedValue
		}
	}
	return strings.Join(segments, "/")
}

// redactParams is a raw `name=value&...` list with each credential's value
// replaced, and a name that is a credential itself, in the order and the
// spelling it was written.
func redactParams(raw string, took *taken) string {
	if raw == "" {
		return raw
	}
	pairs := strings.Split(raw, "&")
	for i, pair := range pairs {
		rawName, rawValue, hasValue := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(rawName)
		if err != nil {
			name = rawName
		}
		named := credentialText(rawName)
		valued := hasValue && credentialName(name) || credentialText(rawValue)
		if !named && !valued {
			continue
		}
		if named {
			took.part(rawName, url.QueryUnescape)
			rawName = redactedValue
		}
		if pairs[i] = rawName; hasValue {
			took.part(rawValue, url.QueryUnescape)
			pairs[i] = rawName + "=" + redactedValue
		}
	}
	return strings.Join(pairs, "&")
}

// redactFragment is an escaped fragment with its credentials withheld: as a
// parameter list where it is one, and whole where the text pass would redact
// it otherwise.
func redactFragment(fragment string, took *taken) string {
	if strings.Contains(fragment, "=") {
		return redactParams(fragment, took)
	}
	if fragment != "" && credentialText(fragment) {
		took.part(fragment, url.PathUnescape)
		return redactedValue
	}
	return fragment
}

// credentialText reports whether a raw part of an address, decoded or as
// written, holds something the text pass would redact.
func credentialText(raw string) bool {
	if Contains(raw) {
		return true
	}
	decoded, err := url.QueryUnescape(raw)
	return err == nil && decoded != raw && Contains(decoded)
}

// credentialName reports whether a parameter's name marks its value as a
// credential.
func credentialName(name string) bool {
	lower := strings.ToLower(name)
	for _, fragment := range credentialParams {
		if strings.Contains(lower, fragment) {
			return true
		}
	}
	return false
}
