package harnessprofile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// RouteEnv is every variable of env this profile declares says where a call
// goes, none of it a credential, sorted: those of its identity_env, and the
// switches among its sign_in_env (a gateway's token there is a credential, and
// left out). What an entry's identity as a session's entry is built from
// (internal/providers/llm/harness's Provider.EntryID).
func (p *Profile) RouteEnv(env map[string]string) []string {
	names := p.IdentityVariables(env)
	for _, name := range p.SignInEnv {
		if _, set := env[name]; set && !p.signsIn(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// IdentityVariables is every variable of env [Profile.IdentityEnv] declares,
// sorted.
func (p *Profile) IdentityVariables(env map[string]string) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(env)), func(name string) bool {
		return !slices.ContainsFunc(p.IdentityEnv, func(declared string) bool {
			return p.standsFor(declared, name)
		})
	})
}

// standsFor reports whether declared, a name of [Profile.IdentityEnv], stands
// for name: itself, or, ending in "*", every variable that begins with what is
// before it and is no credential, since an entry's identity takes none.
func (p *Profile) standsFor(declared, name string) bool {
	return stands(declared, name) && (name == declared || !p.signsIn(name))
}

// stands is [Profile.standsFor] with no profile to say what signs it in: a family
// takes no credential by its name.
func stands(declared, name string) bool {
	start, family := strings.CutSuffix(declared, "*")
	if !family {
		return name == declared
	}
	return strings.HasPrefix(name, start) && !IsCredentialName(name)
}

// ErrNotRoute is a route variable's value that is no route ([Profile.RouteValue]).
var ErrNotRoute = errors.New("the value is no route: give an address that parses as a URL " +
	"(scheme://host[:port][/path]), a host and port (host:port), a plain name (letters, digits, '.', " +
	"'_', '-', '~', '+'), or a file's path beginning with '/' or '~'")

// ErrRouteHoldsCredential is a route value, or a segment of its path, shaped
// like a credential ([Profile.credentialShaped]): a key belongs in the entry's
// credential, and an entry's identity never takes one.
var ErrRouteHoldsCredential = errors.New("the value, or a segment of its path, is shaped like a " +
	"credential: put the key in the entry's credential, never in its route")

// plainName is a route variable's value that is no address: a region, a
// project, a host, a switch, a provider type or a file's path.
var plainName = regexp.MustCompile(`^[A-Za-z0-9._/~+-]+$`)

// chosenNames is the route variables that hold a name somebody chose, spelled as
// they like: an AWS profile's, or its file's path, may hold a space, a
// domain-scoped Google project's a colon (example.com:my-project), and Hermes
// names a provider its configuration defines custom:<name>. A region is no such
// name: it is the cloud's own word, always a plain name, so any other value is a
// mistake.
var chosenNames = []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_CONFIG_FILE", "ANTHROPIC_VERTEX_PROJECT_ID",
	"VERTEX_PROJECT_ID", "GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT", "GOOGLE_VERTEX_PROJECT", "GCP_PROJECT", "HERMES_INFERENCE_PROVIDER"}

// credentialPrefixes is how the registered runners' credentials begin where no
// profile declares it (token_prefix, api_key_prefix): Anthropic's, OpenAI's and
// most OpenAI-compatible vendors' keys, xAI's, GitHub's tokens and Google's API
// keys. One list here rather than per profile, since a gateway's path can hold
// any vendor's key. A prefix and a key's length ([keyBody]), never an entropy
// test: a gateway's account id is 32 hex characters, and a route.
var credentialPrefixes = []string{"sk-", "xai-", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "AIza"}

// keyBody is the shortest body a credential prefix is followed by among those
// formats: DashScope's sk- and 32 hex characters (Google's 35 after AIza,
// GitHub's 36, the rest longer). Shorter, the segment is a name (a GCP project
// id is at most 30 characters; a gateway named xai-gw), never a key.
const keyBody = 32

// keyChars is what a credential's body is made of, and betweenKeys what is not.
var (
	keyChars    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	betweenKeys = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

// defaultPorts is the port each scheme reaches unnamed.
var defaultPorts = map[string]string{"http": "80", "https": "443", "ws": "80", "wss": "443"}

// RouteValue is variable's value as a route, an entry's identity is built from,
// a name somebody chose ([chosenNames]) by [Profile.chosenName]. An address
// is cleaned of all that cannot change where a request goes: its userinfo,
// query and fragment are dropped, its scheme and host lower-cased, a default
// port dropped, dot segments resolved and one trailing slash dropped, so
// /v1 and /v1/ are one route and /v1/a and /v1/b two (a gateway routed by path).
// A schemeless host:port keeps both, its host lower-cased ([Profile.hostPortRoute]).
// A plain name or a file's path is kept as it is, case included. A value, or a
// segment of its path, shaped like a credential is [ErrRouteHoldsCredential],
// and anything else [ErrNotRoute]: neither error holds the value.
func (p *Profile) RouteValue(variable, value string) (string, error) {
	if slices.Contains(chosenNames, variable) {
		return p.chosenName(value)
	}
	if hostPort, ok, err := p.hostPortRoute(value); ok {
		return hostPort, err
	}
	if !strings.Contains(value, "://") {
		filePath := strings.HasPrefix(value, "/") || strings.HasPrefix(value, "~")
		if !plainName.MatchString(value) || (strings.Contains(value, "/") && !filePath) {
			return "", ErrNotRoute
		}
		for segment := range strings.SplitSeq(value, "/") {
			if p.labelKeyShaped(segment) {
				return "", ErrRouteHoldsCredential
			}
		}
		return value, nil
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" || (u.Port() != "" && !validPort(u.Port())) {
		return "", ErrNotRoute
	}
	for segment := range strings.SplitSeq(u.Path, "/") {
		if p.labelKeyShaped(segment) {
			return "", ErrRouteHoldsCredential
		}
	}
	host, err := p.routeHost(u)
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(u.Scheme)
	if port := u.Port(); port != "" && port != defaultPorts[scheme] {
		host += ":" + port
	}
	// ResolveReference resolves an absolute reference's dot segments
	// (RFC 3986, 5.2.4) and nothing else of its path.
	path := (&url.URL{}).ResolveReference(&url.URL{Scheme: scheme, Host: host, Path: u.Path,
		RawPath: u.RawPath}).EscapedPath()
	return scheme + "://" + host + strings.TrimSuffix(path, "/"), nil
}

// chosenName is value, a name somebody chose ([chosenNames]), as a route: itself
// where it is a plain name, case included, and else its digest, since it may be
// anything (user:password too) and a route is never to hold that. No plain name
// has a digest's colon, so no two names are one route. One with a part shaped
// like a credential is [ErrRouteHoldsCredential].
func (p *Profile) chosenName(value string) (string, error) {
	if slices.ContainsFunc(betweenKeys.Split(value, -1), p.credentialShaped) {
		return "", ErrRouteHoldsCredential
	}
	if plainName.MatchString(value) {
		return value, nil
	}
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// credentialShaped reports whether segment is shaped like a credential: one of
// [credentialPrefixes], or this profile's own token or key prefix, followed by
// at least [keyBody] key characters.
func (p *Profile) credentialShaped(segment string) bool {
	for _, prefix := range slices.Concat(credentialPrefixes, []string{p.TokenPrefix, p.APIKeyPrefix}) {
		body, ok := strings.CutPrefix(segment, prefix)
		if prefix != "" && ok && len(body) >= keyBody && keyChars.MatchString(body) {
			return true
		}
	}
	return false
}

// routeHost is u's host as a route: it and each of its labels checked for a
// key's shape as written, since a prefix's case is the key's (AIza), then
// lower-cased, an IPv6 host bracketed.
func (p *Profile) routeHost(u *url.URL) (string, error) {
	if p.labelKeyShaped(u.Hostname()) {
		return "", ErrRouteHoldsCredential
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return host, nil
}

// hostPortRoute reads value as a schemeless host and port (OLLAMA_HOST's
// 127.0.0.1:11434): one that parses as "//"+value to a host and a port and
// nothing else, its host read by [Profile.routeHost]. ok is false for any other
// value, which [Profile.RouteValue] reads otherwise.
func (p *Profile) hostPortRoute(value string) (string, bool, error) {
	u, ok := parseHostPort(value)
	if !ok {
		return "", false, nil
	}
	host, err := p.routeHost(u)
	if err != nil {
		return "", true, err
	}
	return host + ":" + u.Port(), true, nil
}

// parseHostPort is value parsed as "//"+value, and whether that is a host and
// a port (1 to 65535) and nothing else, an IPv6 host in its brackets: a bare
// ::1 would split at its last colon into a host and a "port".
func parseHostPort(value string) (*url.URL, bool) {
	if strings.Contains(value, "://") || !strings.Contains(value, ":") {
		return nil, false
	}
	u, err := url.Parse("//" + value)
	return u, err == nil && u.Host != "" && u.User == nil && u.Path == "" && u.RawQuery == "" &&
		u.Fragment == "" && !u.ForceQuery && validPort(u.Port()) &&
		(!strings.Contains(u.Hostname(), ":") || strings.HasPrefix(u.Host, "["))
}

// validPort reports whether s is a port: decimal digits naming 1 to 65535.
func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && strings.Trim(s, "0123456789") == "" && n >= 1 && n <= 65535
}

// labelKeyShaped reports whether one of name's dot-separated labels is shaped
// like a credential as written ([Profile.credentialShaped]): a key can be a
// host's first label or a file's stem, and a dot is no key character.
func (p *Profile) labelKeyShaped(name string) bool {
	for label := range strings.SplitSeq(name, ".") {
		if p.credentialShaped(label) {
			return true
		}
	}
	return false
}
