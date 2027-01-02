// Package registry fetches a module's package from the container registry its
// author published it to, over the OCI distribution protocol and net/http
// alone.
//
// # One request where the digest is known
//
// The package is the one layer of an image, so the digest a company document
// pins is the layer's own name in the registry. [Client.Fetch] asks for that
// blob and nothing else. The manifest is read only by [Client.Resolve], for
// the digest of a version somebody typed. A registry's own page names the image
// by another digest, its manifest's, so an address may end with either.
//
// # What a registry can do to a node
//
// Nothing beyond handing over the bytes that were pinned. Its address, the
// place its sign-in names and every redirect are a remote party's words, so
// all go through the public-address guard (ADR-0072) and https. Each answer is
// read to a bound, a registry that says nothing is given up on, and [Fetch]
// hands out no byte before the digest matched.
//
// # Public packages only
//
// Sign-in is the token a registry gives anybody. A company's own private
// module, and a registry on a private address, are added as a file instead, so
// no company document holds a registry's credential. Only an author signs in as
// somebody, to publish ([Client.Push]) and to look at what they published
// ([Client.Published]).
package registry

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/module/pack"
)

const (
	// answerWithin is how long a registry may take to begin an answer, and
	// to finish a small one. A person waits on it.
	answerWithin = 15 * time.Second

	// fetchWithin bounds a whole package: the largest at 280 KB a second,
	// and the usual one, under 4 MB, at 35.
	fetchWithin = 2 * time.Minute

	// maxManifest and maxToken bound the two small answers. A manifest of
	// one layer is under a kilobyte.
	maxManifest = 256 << 10
	maxToken    = 64 << 10
)

var (
	// ErrNotFound is a registry without the package, or one that keeps it
	// from the public, which registries answer alike.
	ErrNotFound = errors.New("the registry has no such public package")

	// ErrOtherBytes is a registry whose answer is not what the digest names.
	ErrOtherBytes = errors.New("the registry answered with other bytes than the digest names")
)

// NotFound is [ErrNotFound] with the answer it was read from. Its words leave the
// answer out, which says nothing to a person who mistyped an address.
type NotFound struct{ Answer string }

func (*NotFound) Error() string { return ErrNotFound.Error() }
func (*NotFound) Unwrap() error { return ErrNotFound }

// Reference is a package's address: a registry, a repository in it, and the
// version asked for, empty where the address names none.
type Reference struct {
	Host       string
	Repository string
	Version    string

	// Digest is the image's or the package's own, where an address somebody
	// looks up ends with one ([ParsePinned]).
	Digest string
}

// Each compiled at its first use: every push's hook starts the binary and reads
// no address.
var (
	hostShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(:[0-9]{1,5})?$`)
	})
	// The two shapes the distribution protocol gives a name and a tag.
	repositoryShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*$`)
	})
	versionShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	})
	digestShape = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	})
)

// maxRepository is the protocol's bound on a name.
const maxRepository = 255

// ParseReference reads an address as a person writes it, such as
// `ghcr.io/acme/crewlet-stripe:2.1.0`.
func ParseReference(s string) (Reference, error) {
	host, rest, _ := strings.Cut(s, "/")
	repository, version, versioned := strings.Cut(rest, ":")
	switch {
	case strings.Contains(s, "://"):
		return Reference{}, fmt.Errorf("%q must be written without %s", s, s[:strings.Index(s, "://")+3])
	case strings.Contains(s, "@"):
		return Reference{}, fmt.Errorf("%q holds a digest; write the address and its version, and the digest apart", s)
	case !hostShape().MatchString(host):
		return Reference{}, fmt.Errorf("%q must begin with a registry's host, such as ghcr.io/acme/crewlet-stripe", s)
	case !repositoryShape().MatchString(repository) || len(repository) > maxRepository:
		return Reference{}, fmt.Errorf("%q must name a repository after the host, in small letters, such as ghcr.io/acme/crewlet-stripe", s)
	case versioned && !versionShape().MatchString(version):
		return Reference{}, fmt.Errorf("%q must end with a version, such as :2.1.0", s)
	}
	return Reference{Host: host, Repository: repository, Version: version}, nil
}

// ParsePinned is [ParseReference] for an address somebody looks up, which may
// end with a digest, such as `ghcr.io/acme/crewlet-stripe:2.1.0@sha256:…`.
func ParsePinned(s string) (Reference, error) {
	address, digest, pinned := strings.Cut(s, "@")
	r, err := ParseReference(address)
	switch {
	case err != nil:
		return Reference{}, err
	case pinned && !digestShape().MatchString(digest):
		return Reference{}, fmt.Errorf("%q must have sha256: and 64 hex digits after the @, or end before it", s)
	}
	r.Digest = digest
	return r, nil
}

// String is the address as [ParsePinned] reads it.
func (r Reference) String() string {
	s := r.Host + "/" + r.Repository
	if r.Version != "" {
		s += ":" + r.Version
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// api is where the registry answers for this repository. Docker Hub's own
// name for itself is not where its registry listens.
func (r Reference) api(path string) string {
	host := r.Host
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	return "https://" + host + "/v2/" + r.Repository + "/" + path
}

// Client asks registries.
type Client struct {
	http *http.Client

	// login is who it reads as, empty for anybody.
	login Login
}

// New is a client over the public-address guard.
func New() *Client { return over(httpx.Guarded(0)) }

// Own is a client for an address the node's operator wrote, which may be a
// registry inside their own network.
func Own() *Client { return over(httpx.Client(0)) }

// over takes a client's transport and holds every redirect to https: the
// digest would catch changed bytes, and nothing would catch a changed manifest.
func over(c *http.Client) *Client {
	held := *c
	held.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		switch {
		case next.URL.Scheme != "https":
			return fmt.Errorf("it redirects to %s://%s, and only https is followed", next.URL.Scheme, next.URL.Host)
		case len(via) >= 5:
			return errors.New("it redirects more than 5 times")
		}
		return nil
	}
	return &Client{http: &held}
}

// manifestKinds are what may stand under a version, an image for several platforms among
// them. A registry answers 404 for one of a kind that isn't asked for, so each left out reads
// as a version that nobody published.
var manifestKinds = []string{
	manifestKind, "application/vnd.docker.distribution.manifest.v2+json",
	"application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json",
}

// Resolve answers the package's digest for the version r names, and for the
// newest where it names none. A digest in r decides whatever version stands
// before it, and is a package's own unless the registry has an image by it.
func (c *Client) Resolve(ctx context.Context, r Reference) (string, error) {
	digest, err := c.resolve(ctx, r)
	if err != nil {
		return "", fmt.Errorf("%s: %w", r, err)
	}
	return digest, nil
}

func (c *Client) resolve(ctx context.Context, r Reference) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, 3*answerWithin, errSlow)
	defer cancel()
	at := cmp.Or(r.Digest, r.Version)
	if at == "" {
		var err error
		if at, err = c.newest(ctx, r); err != nil {
			return "", err
		}
	}
	body, err := c.read(ctx, http.MethodGet, r, "manifests/"+at, maxManifest, manifestKinds...)
	switch {
	case r.Digest != "" && errors.Is(err, ErrNotFound):
		return r.Digest, nil
	case err != nil:
		return "", err
	case r.Digest != "" && pack.Digest(body) != r.Digest:
		return "", fmt.Errorf("%w: asked for %s, got %s", ErrOtherBytes, r.Digest, pack.Digest(body))
	}
	var manifest struct {
		Manifests []json.RawMessage `json:"manifests"`
		Layers    []struct {
			Digest string `json:"digest"`
			Size   int64  `json:"size"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return "", fmt.Errorf("the registry's answer is no manifest: %w", err)
	}
	switch {
	case len(manifest.Manifests) > 0:
		return "", errors.New("it is an image for several platforms, not a module")
	case len(manifest.Layers) != 1:
		return "", fmt.Errorf("it is an image of %d layers, not a module, which has one", len(manifest.Layers))
	}
	layer := manifest.Layers[0]
	if !digestShape().MatchString(layer.Digest) {
		return "", fmt.Errorf("its layer is named %.80q, and a module's is named by its SHA-256", layer.Digest)
	}
	if layer.Size > pack.MaxArchive {
		return "", tooLarge(layer.Size, pack.MaxArchive)
	}
	return layer.Digest, nil
}

// maxVersions bounds one answer of a repository's versions, asked for whole.
const maxVersions = 1000

// newest is the highest version r's repository has. One with a suffix is not
// final, so somebody has to ask for it by name.
func (c *Client) newest(ctx context.Context, r Reference) (string, error) {
	body, err := c.read(ctx, http.MethodGet, r, "tags/list?n="+strconv.Itoa(maxVersions), maxManifest)
	if err != nil {
		return "", err
	}
	var list struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return "", fmt.Errorf("the registry's list of versions can't be read: %w", err)
	}
	var newest string
	var high [3]uint64
	for _, tag := range list.Tags {
		if n, ok := final(tag); ok && (newest == "" || slices.Compare(n[:], high[:]) > 0) {
			newest, high = tag, n
		}
	}
	if newest == "" {
		return "", errors.New("it has no version such as 2.1.0; end the address with the one you want")
	}
	return newest, nil
}

// final reads a tag that is three numbers and nothing else.
func final(tag string) ([3]uint64, bool) {
	var out [3]uint64
	numbers := strings.Split(tag, ".")
	if len(numbers) != len(out) {
		return out, false
	}
	for i, s := range numbers {
		n, err := strconv.ParseUint(s, 10, 31)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Fetch answers the archive digest names, from r's repository. The version
// plays no part: what is pinned is the digest.
func (c *Client) Fetch(ctx context.Context, r Reference, digest string) ([]byte, error) {
	return c.FetchWithin(ctx, r, digest, pack.MaxArchive)
}

// FetchWithin is [Client.Fetch] of a file whose size is known, and reads no more than most
// bytes of whatever the registry sends instead.
func (c *Client) FetchWithin(ctx context.Context, r Reference, digest string, most int64) ([]byte, error) {
	file, err := c.fetch(ctx, r, digest, most)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r, err)
	}
	return file, nil
}

func (c *Client) fetch(ctx context.Context, r Reference, digest string, most int64) ([]byte, error) {
	if !digestShape().MatchString(digest) {
		return nil, fmt.Errorf("the digest %.80q must be sha256: and 64 hex digits", digest)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, fetchWithin, errSlow)
	defer cancel()
	file, err := c.read(ctx, http.MethodGet, r, "blobs/"+digest, min(most, pack.MaxArchive))
	if err != nil {
		return nil, err
	}
	if got := pack.Digest(file); got != digest {
		return nil, fmt.Errorf("%w: asked for %s, got %s", ErrOtherBytes, digest, got)
	}
	return file, nil
}

// Find asks whether r's repository has the archive digest names, without fetching it: nil
// where it has, and [ErrNotFound] where it says it has not. A registry may answer this
// question alone with a refusal, so only a [Client.Fetch] is sure that an archive is gone.
func (c *Client) Find(ctx context.Context, r Reference, digest string) error {
	if !digestShape().MatchString(digest) {
		return fmt.Errorf("the digest %.80q must be sha256: and 64 hex digits", digest)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, 3*answerWithin, errSlow)
	defer cancel()
	if _, err := c.read(ctx, http.MethodHead, r, "blobs/"+digest, pack.MaxArchive); err != nil {
		return fmt.Errorf("%s: %w", r, err)
	}
	return nil
}

// read answers one path of r's repository whole, signing in where the registry
// asks for that.
func (c *Client) read(ctx context.Context, method string, r Reference, path string, most int64, accept ...string) ([]byte, error) {
	data, err := c.ask(ctx, method, r.api(path), "", most, accept)
	var asked *signIn
	if !errors.As(err, &asked) {
		return data, err
	}
	auth, err := c.authorize(ctx, asked.challenge, r, "pull")
	if err != nil {
		return nil, err
	}
	data, err = c.ask(ctx, method, r.api(path), auth, most, accept)
	if errors.As(err, &asked) {
		return nil, &NotFound{Answer: "401 again after a sign-in"}
	}
	return data, err
}

// signIn is a registry asking who is there. Where nobody is let in, it keeps
// the package to itself, so it reads as [ErrNotFound].
type signIn struct{ challenge string }

func (*signIn) Error() string { return ErrNotFound.Error() }
func (*signIn) Unwrap() error { return &NotFound{Answer: "401"} }

// ask sends one request and reads its answer to the end, at most most bytes.
// A registry that has not begun to answer within [answerWithin] is given up
// on; the answer itself stays under ctx's own bound.
func (c *Client) ask(ctx context.Context, method, address, auth string, most int64, accept []string) ([]byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return nil, err
	}
	// The pinned bytes are the compressed ones: left to itself the transport
	// asks for a compressed answer and hands over the opened one.
	req.Header.Set("Accept-Encoding", "identity")
	for _, kind := range accept {
		req.Header.Add("Accept", kind)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	silent := time.AfterFunc(answerWithin, func() { cancel(errSilent) })
	resp, err := c.http.Do(req)
	silent.Stop()
	if err != nil {
		return nil, said(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, &signIn{challenge: resp.Header.Get("WWW-Authenticate")}
	case http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusUnavailableForLegalReasons:
		return nil, &NotFound{Answer: strconv.Itoa(resp.StatusCode)}
	default:
		if words := httpx.ReadRefusal(resp); words != "" {
			return nil, fmt.Errorf("the registry answered %d: %s", resp.StatusCode, words)
		}
		return nil, fmt.Errorf("the registry answered %d", resp.StatusCode)
	}
	if resp.ContentLength > most {
		return nil, tooLarge(resp.ContentLength, most)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
	switch {
	case err != nil:
		return nil, said(ctx, err)
	case int64(len(data)) > most:
		return nil, tooLarge(int64(len(data)), most)
	}
	return data, nil
}

// authorize trades a registry's challenge for what the next request carries, for
// actions on r's repository.
func (c *Client) authorize(ctx context.Context, challenge string, r Reference, actions string) (string, error) {
	var basic string
	if c.login.Token != "" {
		basic = "Basic " + base64.StdEncoding.EncodeToString([]byte(c.login.User+":"+c.login.Token))
		if scheme, _, _ := strings.Cut(challenge, " "); strings.EqualFold(scheme, "Basic") {
			return basic, nil
		}
	}
	token, err := c.token(ctx, challenge, r, actions, basic)
	if err != nil {
		return "", err
	}
	return "Bearer " + token, nil
}

// token signs in where the registry's challenge says, for actions on r's
// repository: as anybody, or as whom basic names.
func (c *Client) token(ctx context.Context, challenge string, r Reference, actions, basic string) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", &NotFound{Answer: "401 with no sign-in for anybody"}
	}
	asked := parameters(params)
	realm, err := url.Parse(asked["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" {
		return "", fmt.Errorf("the registry signs in at %.200q, which is no https address", asked["realm"])
	}
	query := realm.Query()
	if asked["service"] != "" {
		query.Set("service", asked["service"])
	}
	// The scope is ours to state, never the registry's to widen.
	query.Set("scope", "repository:"+r.Repository+":"+actions)
	realm.RawQuery = query.Encode()
	answer, err := c.ask(ctx, http.MethodGet, realm.String(), basic, maxToken, nil)
	if err != nil {
		return "", fmt.Errorf("signing in at %s: %w", realm.Host, err)
	}
	// Both names are in use, and the protocol lets a registry send either.
	var given struct {
		Token  string `json:"token"`
		Access string `json:"access_token"`
	}
	if err := json.Unmarshal(answer, &given); err != nil {
		return "", fmt.Errorf("signing in at %s: its answer is no token: %w", realm.Host, err)
	}
	if given.Token == "" {
		given.Token = given.Access
	}
	if given.Token == "" {
		return "", fmt.Errorf("signing in at %s: its answer holds no token", realm.Host)
	}
	return given.Token, nil
}

// parameter is one `name="value"` of a challenge; a quoted value may hold a
// comma, as a scope of two actions does.
var parameter = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`([A-Za-z_]+)=(?:"([^"]*)"|([^",\s]+))`)
})

func parameters(s string) map[string]string {
	out := map[string]string{}
	for _, m := range parameter().FindAllStringSubmatch(s, -1) {
		out[strings.ToLower(m[1])] = m[2] + m[3]
	}
	return out
}

var (
	errSilent = fmt.Errorf("the registry did not answer within %s", answerWithin)
	errSlow   = errors.New("the registry took too long to send its answer")
)

// said is what a failed request is told as: which wait ran out, and never the
// address again, which every caller names.
func said(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	var asked *url.Error
	if errors.As(err, &asked) {
		err = asked.Err
	}
	if errors.Is(err, httpx.ErrNotPublic) {
		return fmt.Errorf("%w; a module from a registry inside a private network is added as a file", err)
	}
	return err
}

func tooLarge(size, most int64) error {
	return fmt.Errorf("the registry offers %d KB, and %d KB is the most", (size+1023)>>10, most>>10)
}
