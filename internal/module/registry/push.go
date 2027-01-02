package registry

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/module/pack"
)

// Login is who publishes: a registry's user and the token it gave them.
type Login struct{ User, Token string }

// as is the client for what login may see and do.
func (c *Client) as(login Login) *Client { return &Client{http: c.http, login: login} }

// The image a module travels as: one layer, and the empty configuration the
// protocol names for an artifact that has none. A catalog's list travels the same
// way, and the files it names of one module are the two layers of another.
const (
	manifestKind = "application/vnd.oci.image.manifest.v1+json"
	moduleKind   = "application/vnd.crewlet.module.v1"
	catalogKind  = "application/vnd.crewlet.catalog.v1"
	listedKind   = "application/vnd.crewlet.catalog.module.v1"
	logoKind     = "image/svg+xml"
	emptyKind    = "application/vnd.oci.empty.v1+json"
	emptyConfig  = "{}"
)

// layer is one file of an image, and what it is.
type layer struct {
	kind string
	file []byte
}

// ErrPublished is a version the registry already has, with other bytes. Its
// installs name those, so an author publishes a new version instead.
var ErrPublished = errors.New("this version is already published with other bytes; give the module a new version")

var errRefused = errors.New("the registry refused the sign-in: check its user and token, and that they may publish here")

// Push publishes archive at r, as an author does from their own machine or
// their pipeline. Publishing the same bytes again changes nothing.
func (c *Client) Push(ctx context.Context, r Reference, archive []byte, login Login) error {
	ctx, cancel := context.WithTimeoutCause(ctx, fetchWithin, errSlow)
	defer cancel()
	if err := c.push(ctx, r, moduleKind, login, layer{moduleKind + ".tar+gzip", archive}); err != nil {
		return fmt.Errorf("%s: %w", r, err)
	}
	return nil
}

// Published is the digest of the version r names, as login sees it. It is ""
// where the registry has no such version or keeps it from them, which
// registries answer alike. The empty login is anybody, as a node asks.
func (c *Client) Published(ctx context.Context, r Reference, login Login) (string, error) {
	digest, err := c.as(login).Resolve(ctx, r)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	return digest, err
}

// Replace publishes a catalog's list at r in place of the one there: nobody
// names a list by its digest, and everybody wants the newest.
func (c *Client) Replace(ctx context.Context, r Reference, list []byte, login Login) error {
	ctx, cancel := context.WithTimeoutCause(ctx, fetchWithin, errSlow)
	defer cancel()
	if err := c.push(ctx, r, catalogKind, login, layer{catalogKind + "+json", list}); err != nil {
		return fmt.Errorf("%s: %w", r, err)
	}
	return nil
}

// ReplaceListed publishes at r the two files that a catalog's list names of one module, in
// place of those there. A node asks for each by its digest. The image is what keeps them in
// the registry, and one that lost its tag to this keeps them for as long as it is there.
func (c *Client) ReplaceListed(ctx context.Context, r Reference, details, logo []byte, login Login) error {
	ctx, cancel := context.WithTimeoutCause(ctx, fetchWithin, errSlow)
	defer cancel()
	if err := c.push(ctx, r, listedKind, login, layer{listedKind + "+json", details}, layer{logoKind, logo}); err != nil {
		return fmt.Errorf("%s: %w", r, err)
	}
	return nil
}

func (c *Client) push(ctx context.Context, r Reference, kind string, login Login, files ...layer) error {
	if r.Version == "" {
		return errors.New("the address names no version; end it with one, such as :2.1.0")
	}
	p := &publisher{c: c.as(login), r: r}
	there, published, err := p.layers(ctx)
	if err != nil {
		return err
	}
	digests, layers := make([]string, len(files)), make([]any, len(files))
	for i, f := range files {
		digests[i] = pack.Digest(f.file)
		layers[i] = described(f.kind, digests[i], len(f.file))
	}
	switch {
	case slices.Equal(there, digests):
		return nil
	case published && kind == moduleKind:
		return ErrPublished
	}
	for i, f := range files {
		// What the image there has already is in the registry.
		if slices.Contains(there, digests[i]) {
			continue
		}
		if _, err = p.upload(ctx, f.file, f.kind); err != nil {
			return err
		}
	}
	config, err := p.upload(ctx, []byte(emptyConfig), emptyKind)
	if err != nil {
		return err
	}
	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": manifestKind, "artifactType": kind,
		"config": config, "layers": layers,
	})
	if err != nil {
		return err
	}
	// THE MANIFEST LAST: until it stands the version doesn't, and a publish
	// cut off before it leaves nothing anybody can install.
	_, err = p.do(ctx, http.MethodPut, r.api("manifests/"+r.Version), manifestKind, manifest, http.StatusCreated)
	return err
}

// publisher is one publish: signed in once, for all its requests.
type publisher struct {
	c    *Client
	r    Reference
	auth string
}

// layers are the digests of what the registry has under the version, and false where it
// has nothing there.
func (p *publisher) layers(ctx context.Context) (digests []string, published bool, err error) {
	a, err := p.do(ctx, http.MethodGet, p.r.api("manifests/"+p.r.Version), "", nil, http.StatusOK, http.StatusNotFound)
	if err != nil || a.status == http.StatusNotFound {
		return nil, false, err
	}
	var manifest struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(a.body, &manifest); err != nil {
		return nil, true, nil //nolint:nilerr // Whatever stands there, it isn't this module.
	}
	for _, l := range manifest.Layers {
		digests = append(digests, l.Digest)
	}
	return digests, true, nil
}

// described is how a manifest names a blob.
func described(kind, digest string, size int) map[string]any {
	return map[string]any{"mediaType": kind, "digest": digest, "size": size}
}

// upload hands over one blob in one request, and answers how a manifest names
// it.
func (p *publisher) upload(ctx context.Context, blob []byte, kind string) (map[string]any, error) {
	begun, err := p.do(ctx, http.MethodPost, p.r.api("blobs/uploads/"), "", nil, http.StatusAccepted)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(p.r.api(""))
	if err != nil {
		return nil, err
	}
	to, err := base.Parse(begun.location)
	if err != nil || begun.location == "" || to.Scheme != "https" {
		return nil, fmt.Errorf("the registry takes uploads at %.200q, which is no https address", begun.location)
	}
	digest := pack.Digest(blob)
	query := to.Query()
	query.Set("digest", digest)
	to.RawQuery = query.Encode()
	if _, err := p.do(ctx, http.MethodPut, to.String(), "application/octet-stream", blob, http.StatusCreated); err != nil {
		return nil, err
	}
	return described(kind, digest, len(blob)), nil
}

type answer struct {
	status   int
	location string
	body     []byte
}

// do sends one request, signing in where the registry asks, and refuses any
// answer that is not one of want.
func (p *publisher) do(ctx context.Context, method, address, kind string, body []byte, want ...int) (answer, error) {
	a, challenge, err := p.once(ctx, method, address, kind, body, want)
	if err != nil || challenge == "" {
		return a, err
	}
	if p.auth != "" {
		return answer{}, errRefused
	}
	if p.c.login.Token == "" {
		return answer{}, errors.New("the registry wants a sign-in to publish")
	}
	if p.auth, err = p.signIn(ctx, challenge); err != nil {
		return answer{}, err
	}
	a, challenge, err = p.once(ctx, method, address, kind, body, want)
	if err == nil && challenge != "" {
		err = errRefused
	}
	return a, err
}

func (p *publisher) once(ctx context.Context, method, address, kind string, body []byte, want []int) (answer, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return answer{}, "", err
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	if method == http.MethodGet {
		req.Header["Accept"] = slices.Clone(manifestKinds)
	}
	// ONLY WHERE THE SIGN-IN IS FOR: a registry may send an upload to a
	// store elsewhere, whose address then carries its own permission.
	if home, unread := url.Parse(p.r.api("")); unread == nil && home.Host == req.URL.Host && p.auth != "" {
		req.Header.Set("Authorization", p.auth)
	}
	resp, err := p.c.http.Do(req)
	if err != nil {
		return answer{}, "", said(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized {
		// NEVER EMPTY, which would read as no refusal.
		return answer{}, cmp.Or(resp.Header.Get("WWW-Authenticate"), "none"), nil
	}
	for _, status := range want {
		if status == resp.StatusCode {
			got, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest))
			return answer{status: status, location: resp.Header.Get("Location"), body: got}, "", err
		}
	}
	if words := httpx.ReadRefusal(resp); words != "" {
		return answer{}, "", fmt.Errorf("the registry answered %d: %s", resp.StatusCode, words)
	}
	return answer{}, "", fmt.Errorf("the registry answered %d", resp.StatusCode)
}

// signIn trades the login for what the registry's challenge asks for.
func (p *publisher) signIn(ctx context.Context, challenge string) (string, error) {
	auth, err := p.c.authorize(ctx, challenge, p.r, "pull,push")
	if errors.Is(err, ErrNotFound) {
		// WHAT THE SIGN-IN ANSWERS a user it doesn't know, in the words of
		// a read by anybody.
		return "", errRefused
	}
	return auth, err
}
