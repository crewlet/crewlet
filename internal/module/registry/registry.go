// Package registry fetches a module's package from the container registry its
// author published it to, over the OCI distribution protocol and net/http
// alone.
//
// # One request where the digest is known
//
// The package is the one layer of an image, so the digest a company document
// pins is the layer's own name in the registry. [Client.Fetch] asks for that
// blob and nothing else. The manifest is read only by [Client.Resolve], for
// the digest of a version somebody typed.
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
// no company document holds a registry's credential.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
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

// Reference is a package's address: a registry, a repository in it, and the
// version asked for, empty where the address names none.
type Reference struct {
	Host       string
	Repository string
	Version    string
}

var (
	hostShape = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(:[0-9]{1,5})?$`)
	// The two shapes the distribution protocol gives a name and a tag.
	repositoryShape = regexp.MustCompile(`^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*$`)
	versionShape    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestShape     = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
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
	case !hostShape.MatchString(host):
		return Reference{}, fmt.Errorf("%q must begin with a registry's host, such as ghcr.io/acme/crewlet-stripe", s)
	case !repositoryShape.MatchString(repository) || len(repository) > maxRepository:
		return Reference{}, fmt.Errorf("%q must name a repository after the host, in small letters, such as ghcr.io/acme/crewlet-stripe", s)
	case versioned && !versionShape.MatchString(version):
		return Reference{}, fmt.Errorf("%q must end with a version, such as :2.1.0", s)
	}
	return Reference{Host: host, Repository: repository, Version: version}, nil
}

// String is the address as [ParseReference] reads it.
func (r Reference) String() string {
	s := r.Host + "/" + r.Repository
	if r.Version != "" {
		s += ":" + r.Version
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
type Client struct{ http *http.Client }

// New is a client over the public-address guard.
func New() *Client { return over(httpx.Guarded(0)) }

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

// Resolve answers the digest of the version r names.
func (c *Client) Resolve(ctx context.Context, r Reference) (string, error) {
	digest, err := c.resolve(ctx, r)
	if err != nil {
		return "", fmt.Errorf("%s: %w", r, err)
	}
	return digest, nil
}

func (c *Client) resolve(ctx context.Context, r Reference) (string, error) {
	if r.Version == "" {
		return "", errors.New("the address names no version; end it with one, such as :2.1.0")
	}
	ctx, cancel := context.WithTimeoutCause(ctx, 2*answerWithin, errSlow)
	defer cancel()
	body, err := c.read(ctx, r, "manifests/"+r.Version, maxManifest,
		"application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json")
	if err != nil {
		return "", err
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
	if !digestShape.MatchString(layer.Digest) {
		return "", fmt.Errorf("its layer is named %.80q, and a module's is named by its SHA-256", layer.Digest)
	}
	if layer.Size > pack.MaxArchive {
		return "", tooLarge(layer.Size, pack.MaxArchive)
	}
	return layer.Digest, nil
}

// Fetch answers the archive digest names, from r's repository. The version
// plays no part: what is pinned is the digest.
func (c *Client) Fetch(ctx context.Context, r Reference, digest string) ([]byte, error) {
	archive, err := c.fetch(ctx, r, digest)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", r, err)
	}
	return archive, nil
}

func (c *Client) fetch(ctx context.Context, r Reference, digest string) ([]byte, error) {
	if !digestShape.MatchString(digest) {
		return nil, fmt.Errorf("the digest %.80q must be sha256: and 64 hex digits", digest)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, fetchWithin, errSlow)
	defer cancel()
	archive, err := c.read(ctx, r, "blobs/"+digest, pack.MaxArchive)
	if err != nil {
		return nil, err
	}
	if got := pack.Digest(archive); got != digest {
		return nil, fmt.Errorf("%w: asked for %s, got %s", ErrOtherBytes, digest, got)
	}
	return archive, nil
}

// read answers one path of r's repository whole, signing in as anybody where
// the registry asks for that.
func (c *Client) read(ctx context.Context, r Reference, path string, most int64, accept ...string) ([]byte, error) {
	data, err := c.get(ctx, r.api(path), "", most, accept)
	var asked *signIn
	if !errors.As(err, &asked) {
		return data, err
	}
	token, err := c.token(ctx, asked.challenge, r)
	if err != nil {
		return nil, err
	}
	return c.get(ctx, r.api(path), token, most, accept)
}

// signIn is a registry asking who is there. One that asks again after a token
// keeps the package to itself, so it reads as [ErrNotFound].
type signIn struct{ challenge string }

func (*signIn) Error() string { return ErrNotFound.Error() }
func (*signIn) Unwrap() error { return ErrNotFound }

// get sends one request and reads its answer to the end, at most most bytes.
// A registry that has not begun to answer within [answerWithin] is given up
// on; the answer itself stays under ctx's own bound.
func (c *Client) get(ctx context.Context, address, token string, most int64, accept []string) ([]byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	// The pinned bytes are the compressed ones: left to itself the transport
	// asks for a compressed answer and hands over the opened one.
	req.Header.Set("Accept-Encoding", "identity")
	for _, kind := range accept {
		req.Header.Add("Accept", kind)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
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
	case http.StatusForbidden, http.StatusNotFound:
		return nil, ErrNotFound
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

// token signs in as anybody: the registry's challenge names where, and for
// what.
func (c *Client) token(ctx context.Context, challenge string, r Reference) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", ErrNotFound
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
	query.Set("scope", "repository:"+r.Repository+":pull")
	realm.RawQuery = query.Encode()
	answer, err := c.get(ctx, realm.String(), "", maxToken, nil)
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
var parameter = regexp.MustCompile(`([A-Za-z_]+)=(?:"([^"]*)"|([^",\s]+))`)

func parameters(s string) map[string]string {
	out := map[string]string{}
	for _, m := range parameter.FindAllStringSubmatch(s, -1) {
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
