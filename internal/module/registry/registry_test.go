package registry_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

var stripe = registry.Reference{Host: "registry.example.com", Repository: "acme/crewlet-stripe", Version: "2.1.0"}

const (
	manifests = "/v2/acme/crewlet-stripe/manifests/2.1.0"
	blobs     = "/v2/acme/crewlet-stripe/blobs/"
)

// shelf is a registry: what it answers at each path, and what it was asked.
type shelf struct {
	answers map[string]http.HandlerFunc

	mu    sync.Mutex
	asked []string
}

func (s *shelf) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.asked = append(s.asked, r.Host+r.URL.Path)
	s.mu.Unlock()
	if answer := s.answers[r.URL.Path]; answer != nil {
		answer(w, r)
		return
	}
	http.NotFound(w, r)
}

func (s *shelf) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

func body(b string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(b)) }
}

func manifest(digest string, size int) http.HandlerFunc {
	return body(fmt.Sprintf(`{"schemaVersion":2,"layers":[{"digest":%q,"size":%d}]}`, digest, size))
}

func client(t *testing.T, s *shelf) *registry.Client {
	t.Helper()
	return registry.Over(httpxtest.InProcess(t, s))
}

func TestAnAddressIsReadAsAPersonWritesIt(t *testing.T) {
	for _, s := range []string{
		"ghcr.io/acme/crewlet-stripe:2.1.0", "ghcr.io/acme/crewlet-stripe",
		"registry.example.com:5000/a/b/c_d:1.0.0-rc.1", "docker.io/acme/crm:latest",
	} {
		r, err := registry.ParseReference(s)
		if err != nil {
			t.Errorf("%s: %v", s, err)
		} else if r.String() != s {
			t.Errorf("%s reads as %s", s, r)
		}
	}
	for s, says := range map[string]string{
		"":                                    "begin with a registry's host",
		"datadog":                             "begin with a registry's host",
		"acme/datadog":                        "begin with a registry's host",
		"https://ghcr.io/acme/crm":            "without https://",
		"ghcr.io":                             "name a repository",
		"ghcr.io/":                            "name a repository",
		"ghcr.io/Acme/crm":                    "small letters",
		"ghcr.io/acme/../../etc":              "name a repository",
		"ghcr.io/acme//crm":                   "name a repository",
		"ghcr.io/acme/crm?x=1":                "name a repository",
		"ghcr.io/" + strings.Repeat("a", 256): "name a repository",
		"ghcr.io/acme/crm:":                   "end with a version",
		"ghcr.io/acme/crm:a/b":                "end with a version",
		"ghcr.io/acme/crm@sha256:00":          "holds a digest",
		"ghcr.io#x/acme/crm":                  "begin with a registry's host",
		"user:pw@ghcr.io/acme/crm":            "holds a digest",
	} {
		if r, err := registry.ParseReference(s); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q reads as %v, %v; want %q", s, r, err, says)
		}
	}
}

func TestAnAddressThatIsLookedUpMayEndWithADigest(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	for _, address := range []string{"ghcr.io/acme/crm", "ghcr.io/acme/crm:2.1.0"} {
		for _, s := range []string{address, address + "@" + digest} {
			if r, err := registry.ParsePinned(s); err != nil || r.String() != s {
				t.Errorf("%s reads as %s, %v", s, r, err)
			}
		}
	}
	for s, says := range map[string]string{
		"ghcr.io/acme/crm@sha256:00":       "64 hex digits",
		"ghcr.io/acme/crm@":                "64 hex digits",
		"ghcr.io/acme/crm@" + digest + "@": "64 hex digits",
		"user:pw@ghcr.io/acme/crm":         "begin with a registry's host",
	} {
		if r, err := registry.ParsePinned(s); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q reads as %v, %v; want %q", s, r, err, says)
		}
	}
}

// A REGISTRY'S PAGE WRITES THE IMAGE'S DIGEST, and the settings and `crewlet module push` the
// package's own, so somebody may paste either. The version before it plays no part.
func TestADigestIsTheImagesOrThePackagesOwn(t *testing.T) {
	const image = `{"schemaVersion":2,"layers":[{"digest":%q,"size":1}]}`
	own := pack.Digest([]byte("x"))
	page := pack.Digest(fmt.Appendf(nil, image, own))
	at := strings.TrimSuffix(manifests, stripe.Version)
	s := &shelf{answers: map[string]http.HandlerFunc{at + page: manifest(own, 1)}}
	for _, digest := range []string{own, page} {
		pinned := stripe
		pinned.Digest = digest
		if got, err := client(t, s).Resolve(t.Context(), pinned); err != nil || got != own {
			t.Errorf("%s is %s, %v; want the package's %s", digest, got, err, own)
		}
	}
	if slices.ContainsFunc(s.requests(), func(asked string) bool { return strings.HasSuffix(asked, stripe.Version) }) {
		t.Errorf("asked %v, and the digest names what is wanted", s.requests())
	}

	other := stripe
	other.Digest = pack.Digest([]byte("another image"))
	s.answers[at+other.Digest] = manifest(own, 1)
	if got, err := client(t, s).Resolve(t.Context(), other); !errors.Is(err, registry.ErrOtherBytes) {
		t.Errorf("another image than the digest names is %s, %v", got, err)
	}
}

// The company document pins the digest, so a fetch asks for that one blob: it
// needs no manifest, and an author who moves the version changes nothing.
func TestAPinnedPackageTakesOneRequest(t *testing.T) {
	archive := "the package's bytes"
	digest := pack.Digest([]byte(archive))
	s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: body(archive)}}
	got, err := client(t, s).Fetch(t.Context(), stripe, digest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != archive {
		t.Errorf("fetched %q", got)
	}
	if asked := s.requests(); len(asked) != 1 {
		t.Errorf("asked %v, want the blob alone", asked)
	}
}

func TestAVersionResolvesToItsLayersDigest(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	s := &shelf{answers: map[string]http.HandlerFunc{manifests: func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(strings.Join(r.Header.Values("Accept"), ","), "application/vnd.oci.image.manifest.v1+json") {
			http.Error(w, "no manifest of a kind you take", http.StatusNotFound)
			return
		}
		manifest(digest, 1)(w, r)
	}}}
	got, err := client(t, s).Resolve(t.Context(), stripe)
	if err != nil || got != digest {
		t.Errorf("resolved to %q, %v; want %s", got, err, digest)
	}
}

func TestAnImageThatIsNoModuleIsRefused(t *testing.T) {
	good := pack.Digest([]byte("x"))
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		says   string
	}{
		"several platforms": {body(`{"manifests":[{"digest":"` + good + `"}]}`), "several platforms"},
		"two layers":        {body(`{"layers":[{"digest":"` + good + `"},{"digest":"` + good + `"}]}`), "2 layers"},
		"no layer":          {body(`{}`), "0 layers"},
		"another hash":      {manifest("sha512:00", 1), "SHA-256"},
		"a path as digest":  {manifest("sha256:../../x", 1), "SHA-256"},
		"too large":         {manifest(good, pack.MaxArchive+1), "32768 KB is the most"},
		"no manifest":       {body(`<html>`), "no manifest"},
		"an endless one":    {body(strings.Repeat("x", 256<<10+1)), "256 KB is the most"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &shelf{answers: map[string]http.HandlerFunc{manifests: c.answer}}
			got, err := client(t, s).Resolve(t.Context(), stripe)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("resolved to %q, %v; want %q", got, err, c.says)
			}
			if err != nil && !strings.Contains(err.Error(), stripe.String()) {
				t.Errorf("%v doesn't name the package", err)
			}
		})
	}
}

// THERE, AND NO MODULE: a registry says 404 to whoever doesn't take the kind it has, and the
// image for several platforms that everybody can pull read as one that nobody published. A
// publish over it read the version as free. Mutation: leave one of the kinds out.
func TestAnImageForSeveralPlatformsIsThere(t *testing.T) {
	for _, kind := range []string{"application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json"} {
		s := &shelf{answers: map[string]http.HandlerFunc{manifests: func(w http.ResponseWriter, r *http.Request) {
			if !slices.Contains(r.Header.Values("Accept"), kind) {
				http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", kind)
			body(`{"manifests":[{"digest":"`+pack.Digest([]byte("x"))+`"}]}`)(w, r)
		}}}
		if _, err := client(t, s).Resolve(t.Context(), stripe); err == nil || errors.Is(err, registry.ErrNotFound) ||
			!strings.Contains(err.Error(), "it is an image for several platforms, not a module") {
			t.Errorf("%s: a look says %v", kind, err)
		}
		if err := client(t, s).Push(t.Context(), stripe, []byte("x"), registry.Login{}); !errors.Is(err, registry.ErrPublished) {
			t.Errorf("%s: a publish over it says %v", kind, err)
		}
	}
}

// A registry is a stranger: what it sends is checked before anybody sees it.
func TestOtherBytesThanThePinnedAreNeverHandedOut(t *testing.T) {
	digest := pack.Digest([]byte("what was agreed to"))
	s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: body("something else")}}
	got, err := client(t, s).Fetch(t.Context(), stripe, digest)
	if !errors.Is(err, registry.ErrOtherBytes) || got != nil {
		t.Errorf("handed out %q, %v", got, err)
	}
}

func TestAPackagePastTheBoundIsRefused(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	for name, answer := range map[string]http.HandlerFunc{
		"that says so": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(int64(1)<<40))
			w.WriteHeader(http.StatusOK)
		},
		"that doesn't": func(w http.ResponseWriter, r *http.Request) {
			chunk := make([]byte, 1<<20)
			for r.Context().Err() == nil {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: answer}}
			if _, err := client(t, s).Fetch(t.Context(), stripe, digest); err == nil || !strings.Contains(err.Error(), "32768 KB is the most") {
				t.Errorf("a package without end: %v", err)
			}
		})
	}
}

// A registry may hold even a public package behind a token anybody gets.
func TestAPublicPackageBehindASignInIsFetched(t *testing.T) {
	archive := "the package's bytes"
	digest := pack.Digest([]byte(archive))
	for name, field := range map[string]string{"token": "token", "access_token": "access_token"} {
		t.Run(name, func(t *testing.T) {
			var scope, service string
			s := &shelf{answers: map[string]http.HandlerFunc{
				blobs + digest: func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") != "Bearer for-anybody" {
						w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example.com/token",service="registry.example.com",scope="repository:everything:pull,push"`)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					body(archive)(w, r)
				},
				"/token": func(w http.ResponseWriter, r *http.Request) {
					scope, service = r.URL.Query().Get("scope"), r.URL.Query().Get("service")
					body(`{"`+field+`":"for-anybody"}`)(w, r)
				},
			}}
			got, err := client(t, s).Fetch(t.Context(), stripe, digest)
			if err != nil || string(got) != archive {
				t.Fatalf("fetched %q, %v", got, err)
			}
			if scope != "repository:acme/crewlet-stripe:pull" || service != "registry.example.com" {
				t.Errorf("signed in for %q at %q", scope, service)
			}
			if asked := s.requests(); len(asked) != 3 || asked[1] != "auth.example.com/token" {
				t.Errorf("asked %v", asked)
			}
		})
	}
}

func TestAPackageTheRegistryKeepsToItselfIsNotFound(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	refuse := func(status int, challenge string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if challenge != "" {
				w.Header().Set("WWW-Authenticate", challenge)
			}
			w.WriteHeader(status)
		}
	}
	token, bearer := body(`{"token":"t"}`), `Bearer realm="https://auth.example.com/token"`
	for name, c := range map[string]struct {
		answer, token http.HandlerFunc
		read          string
	}{
		"not there":              {refuse(http.StatusNotFound, ""), token, "404"},
		"forbidden":              {refuse(http.StatusForbidden, ""), token, "403"},
		"gone for good":          {refuse(http.StatusGone, ""), token, "410"},
		"taken down":             {refuse(http.StatusUnavailableForLegalReasons, ""), token, "451"},
		"a password":             {refuse(http.StatusUnauthorized, `Basic realm="x"`), token, "401 with no sign-in for anybody"},
		"a token that won't do":  {refuse(http.StatusUnauthorized, bearer), token, "401 again after a sign-in"},
		"a refusal with no word": {refuse(http.StatusUnauthorized, ""), token, "401 with no sign-in for anybody"},
		"no token for anybody":   {refuse(http.StatusUnauthorized, bearer), refuse(http.StatusUnauthorized, bearer), "401"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: c.answer, "/token": c.token}}
			_, err := client(t, s).Fetch(t.Context(), stripe, digest)
			// WHICH ANSWER IT WAS is for who asks for it: a person reads the same words of each.
			var no *registry.NotFound
			if !errors.Is(err, registry.ErrNotFound) || !errors.As(err, &no) || no.Answer != c.read ||
				!strings.HasSuffix(err.Error(), ": "+registry.ErrNotFound.Error()) {
				t.Errorf("says %v, read from %+v, want %v from %q", err, no, registry.ErrNotFound, c.read)
			}
			if n := len(s.requests()); n > 3 {
				t.Errorf("asked %d times", n)
			}
		})
	}
}

// WHETHER A PACKAGE IS THERE is asked without fetching it, signed in as a fetch is.
func TestAPackageIsFoundWithoutBeingFetched(t *testing.T) {
	digest, gone, away := pack.Digest([]byte("x")), pack.Digest([]byte("y")), pack.Digest([]byte("z"))
	signedIn := func(then http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method != http.MethodHead:
				t.Errorf("it is asked for with %s", r.Method)
			case r.Header.Get("Authorization") != "Bearer t":
				w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example.com/token"`)
				w.WriteHeader(http.StatusUnauthorized)
			default:
				then(w, r)
			}
		}
	}
	c := client(t, &shelf{answers: map[string]http.HandlerFunc{
		"/token":       body(`{"token":"t"}`),
		blobs + digest: signedIn(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Length", "4096") }),
		blobs + gone:   signedIn(http.NotFound),
		blobs + away:   signedIn(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }),
	}})
	if err := c.Find(t.Context(), stripe, digest); err != nil {
		t.Errorf("a package that is there: %v", err)
	}
	if err := c.Find(t.Context(), stripe, gone); !errors.Is(err, registry.ErrNotFound) {
		t.Errorf("one that is gone: %v", err)
	}
	if err := c.Find(t.Context(), stripe, away); err == nil || errors.Is(err, registry.ErrNotFound) {
		t.Errorf("a registry that is away: %v", err)
	}
}

func TestASignInThatGivesNoTokenSaysSo(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	for name, c := range map[string]struct{ realm, answer, says string }{
		"over plain http": {"http://auth.example.com/token", `{"token":"t"}`, "no https address"},
		"nowhere":         {"", `{"token":"t"}`, "no https address"},
		"an empty answer": {"https://auth.example.com/token", `{}`, "holds no token"},
		"a page":          {"https://auth.example.com/token", `<html>`, "no token"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &shelf{answers: map[string]http.HandlerFunc{
				blobs + digest: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("WWW-Authenticate", `Bearer realm="`+c.realm+`"`)
					w.WriteHeader(http.StatusUnauthorized)
				},
				"/token": body(c.answer),
			}}
			if _, err := client(t, s).Fetch(t.Context(), stripe, digest); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("says %v, want %q", err, c.says)
			}
		})
	}
}

// Registries hand a blob over from somewhere else, so a redirect is followed,
// but never off https.
func TestARedirectIsFollowedOnHTTPSAlone(t *testing.T) {
	archive := "the package's bytes"
	digest := pack.Digest([]byte(archive))
	to := func(address string) *shelf {
		return &shelf{answers: map[string]http.HandlerFunc{
			blobs + digest: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, address, http.StatusTemporaryRedirect)
			},
			"/store": body(archive),
			"/round": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/round", http.StatusFound) },
		}}
	}
	if got, err := client(t, to("https://cdn.example.net/store")).Fetch(t.Context(), stripe, digest); err != nil || string(got) != archive {
		t.Errorf("fetched %q, %v", got, err)
	}
	plain := to("http://cdn.example.net/store")
	if _, err := client(t, plain).Fetch(t.Context(), stripe, digest); err == nil || !strings.Contains(err.Error(), "only https is followed") {
		t.Errorf("a redirect to http: %v", err)
	}
	if asked := plain.requests(); len(asked) != 1 {
		t.Errorf("asked %v after a redirect to http", asked)
	}
	if _, err := client(t, to("https://cdn.example.net/round")).Fetch(t.Context(), stripe, digest); err == nil || !strings.Contains(err.Error(), "more than 5 times") {
		t.Errorf("a redirect in a circle: %v", err)
	}
}

func TestARegistryThatHangsIsGivenUpOn(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	// ASLEEP PAST EVERY BOUND, not until its caller leaves: a handler that
	// returned then would hand over a short answer as a finished one.
	hang := func(http.ResponseWriter, *http.Request) {
		time.Sleep(time.Hour) //fixedwait:simulated a registry that never answers, on the case's bubble clock
	}
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		within time.Duration
		says   string
	}{
		"before a word": {hang, 15 * time.Second, "did not answer within 15s"},
		"in the middle": {func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			hang(w, r)
		}, 2 * time.Minute, "took too long"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: c.answer}}
				start := time.Now()
				_, err := client(t, s).Fetch(t.Context(), stripe, digest)
				if err == nil || !strings.Contains(err.Error(), c.says) {
					t.Errorf("says %v, want %q", err, c.says)
				}
				if took := time.Since(start); took != c.within {
					t.Errorf("gave up after %s, want %s", took, c.within)
				}
			})
		})
	}
}

// A FILE WHOSE SIZE IS KNOWN is read no further than that, whatever the registry says of it.
func TestAFileIsFetchedWithinItsSize(t *testing.T) {
	t.Parallel()
	digest := pack.Digest([]byte("x"))
	for name, sent := range map[string]string{"its own bytes": "x", "another as long": "y", "a longer one": "xx"} {
		s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: func(w http.ResponseWriter, _ *http.Request) {
			// Without a length: it is told from what arrives.
			_ = http.NewResponseController(w).Flush()
			_, _ = io.WriteString(w, sent)
		}}}
		got, err := client(t, s).FetchWithin(t.Context(), stripe, digest, 1)
		switch sent {
		case "x":
			if err != nil || string(got) != "x" {
				t.Errorf("%s: %q, %v", name, got, err)
			}
		case "y":
			if !errors.Is(err, registry.ErrOtherBytes) {
				t.Errorf("%s: %q, %v", name, got, err)
			}
		default:
			if err == nil || errors.Is(err, registry.ErrOtherBytes) {
				t.Errorf("%s: %q, %v", name, got, err)
			}
		}
	}
}

func TestACallerWhoLeavesEndsTheFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		digest := pack.Digest([]byte("x"))
		ctx, cancel := context.WithCancel(t.Context())
		s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: func(http.ResponseWriter, *http.Request) {
			cancel()
			time.Sleep(time.Hour)
		}}}
		start := time.Now()
		if _, err := client(t, s).Fetch(ctx, stripe, digest); !errors.Is(err, context.Canceled) {
			t.Errorf("says %v", err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("went on for %s after its caller left", took)
		}
	})
}

// The guard is New's, so this asks the client the engine uses.
func TestARegistryInsideThePrivateNetworkIsRefused(t *testing.T) {
	r := registry.Reference{Host: "127.0.0.1:1", Repository: "acme/crm"}
	_, err := registry.New().Fetch(t.Context(), r, pack.Digest([]byte("x")))
	if !errors.Is(err, httpx.ErrNotPublic) || !strings.Contains(err.Error(), "added as a file") {
		t.Errorf("says %v", err)
	}
}

func TestARegistrysOwnWordsReachThePerson(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "too many pulls from this address", http.StatusTooManyRequests)
	}}}
	if _, err := client(t, s).Fetch(t.Context(), stripe, digest); err == nil || !strings.Contains(err.Error(), "429: too many pulls") {
		t.Errorf("says %v", err)
	}
}

func TestDockerHubIsAskedWhereItsRegistryListens(t *testing.T) {
	digest := pack.Digest([]byte("x"))
	s := &shelf{answers: map[string]http.HandlerFunc{"/v2/acme/crm/blobs/" + digest: body("x")}}
	r := registry.Reference{Host: "docker.io", Repository: "acme/crm"}
	if _, err := client(t, s).Fetch(t.Context(), r, digest); err != nil {
		t.Fatal(err)
	}
	if asked := s.requests(); !strings.HasPrefix(asked[0], "registry-1.docker.io/") {
		t.Errorf("asked %v", asked)
	}
}

// THE NEWEST IS THE HIGHEST NUMBER, not the last published or the last by its
// letters, and never one its author calls unfinished.
func TestAnAddressWithNoVersionIsTheNewest(t *testing.T) {
	r := stripe
	r.Version = ""
	digest := pack.Digest([]byte("x"))
	const tags = "/v2/acme/crewlet-stripe/tags/list"
	s := &shelf{answers: map[string]http.HandlerFunc{
		tags: body(`{"tags":["2.9.0","latest","2.10.0","3.0.0-rc.1","1.99.0","v9.0.0","sha256-ab"]}`),
		"/v2/acme/crewlet-stripe/manifests/2.10.0": manifest(digest, 1),
	}}
	if got, err := client(t, s).Resolve(t.Context(), r); err != nil || got != digest {
		t.Errorf("the newest is %q (%v), after asking %q", got, err, s.requests())
	}
	s = &shelf{answers: map[string]http.HandlerFunc{tags: body(`{"tags":["latest"]}`)}}
	if _, err := client(t, s).Resolve(t.Context(), r); err == nil || !strings.Contains(err.Error(), "end the address with") {
		t.Errorf("no numbered version says %v", err)
	}
}

// harbour is a registry an author publishes to, which gives a token only to
// acme, and only for this repository.
type harbour struct {
	t      *testing.T
	stored map[string][]byte
	puts   []string

	// asked is what each token was wanted for.
	asked []string
}

func (h *harbour) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const repository = "/v2/acme/crewlet-stripe/"
	if r.URL.Path == "/token" {
		user, password, _ := r.BasicAuth()
		actions, ours := strings.CutPrefix(r.URL.Query().Get("scope"), "repository:acme/crewlet-stripe:")
		if user != "acme" || password != "secret" || !ours {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.asked = append(h.asked, actions)
		_, _ = w.Write([]byte(`{"token":"t0"}`))
		return
	}
	if r.Host == "store.example.net" {
		if r.Header.Get("Authorization") != "" {
			h.t.Error("the sign-in was sent to another host")
		}
	} else if r.Header.Get("Authorization") != "Bearer t0" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://registry.example.com/token",service="r"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch path := strings.TrimPrefix(r.URL.Path, repository); {
	case r.Method == http.MethodGet && h.stored[path] != nil:
		_, _ = w.Write(h.stored[path])
	case r.Method == http.MethodPost && path == "blobs/uploads/":
		w.Header().Set("Location", "https://store.example.net/up?state=s")
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodPut:
		got, _ := io.ReadAll(r.Body)
		if digest := r.URL.Query().Get("digest"); digest != "" {
			if r.URL.Query().Get("state") != "s" || pack.Digest(got) != digest {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			path = "blobs/" + digest
		}
		h.stored[path], h.puts = got, append(h.puts, path)
		w.WriteHeader(http.StatusCreated)
	default:
		http.NotFound(w, r)
	}
}

// WHAT AN AUTHOR PUBLISHES IS WHAT A NODE FETCHES, and a published version is
// never given other bytes: the companies that installed it name the first ones.
func TestAPublishedModuleIsFetchedAndNeverReplaced(t *testing.T) {
	h := &harbour{t: t, stored: map[string][]byte{}}
	c := registry.Over(httpxtest.InProcess(t, h))
	login, archive := registry.Login{User: "acme", Token: "secret"}, []byte("the package's bytes")
	if err := c.Push(t.Context(), stripe, archive, login); err != nil {
		t.Fatal(err)
	}
	if n := len(h.puts); n != 3 || h.puts[n-1] != "manifests/2.1.0" {
		t.Errorf("stored %q, want the manifest last", h.puts)
	}

	public := &shelf{answers: map[string]http.HandlerFunc{}}
	for path, stored := range h.stored {
		public.answers["/v2/acme/crewlet-stripe/"+path] = body(string(stored))
	}
	digest, err := client(t, public).Resolve(t.Context(), stripe)
	if err != nil || digest != pack.Digest(archive) {
		t.Fatalf("it reads as %q (%v)", digest, err)
	}
	if got, err := client(t, public).Fetch(t.Context(), stripe, digest); err != nil || string(got) != string(archive) {
		t.Errorf("a node fetches %q (%v)", got, err)
	}

	if err := c.Push(t.Context(), stripe, archive, login); err != nil || len(h.puts) != 3 {
		t.Errorf("the same again: %v, stored %q", err, h.puts)
	}
	if err := c.Push(t.Context(), stripe, []byte("other bytes"), login); !errors.Is(err, registry.ErrPublished) || len(h.puts) != 3 {
		t.Errorf("other bytes under one version: %v, stored %q", err, h.puts)
	}
	if want := []string{"pull,push", "pull,push", "pull,push"}; !slices.Equal(h.asked, want) {
		t.Errorf("signed in for %q, want %q", h.asked, want)
	}
	// A CATALOG'S LIST is always replaced.
	if err := c.Replace(t.Context(), stripe, []byte("the next list"), login); err != nil || len(h.puts) != 6 {
		t.Errorf("the next list: %v, stored %q", err, h.puts)
	}
}

// THE TWO FILES OF A LISTED MODULE stand in one image under its name: what is there already
// is not sent again, and nobody takes the image for a module.
func TestOnlyWhatChangedOfAListedModuleIsSent(t *testing.T) {
	h := &harbour{t: t, stored: map[string][]byte{}}
	c := registry.Over(httpxtest.InProcess(t, h))
	login, at := registry.Login{User: "acme", Token: "secret"}, stripe
	at.Version = "stripe"
	blob := func(file string) string { return "blobs/" + pack.Digest([]byte(file)) }
	for _, tc := range []struct {
		name, details, logo string
		sent                []string
	}{
		{"both", "details", "logo", []string{blob("details"), blob("logo"), blob("{}"), "manifests/stripe"}},
		{"nothing new", "details", "logo", nil},
		{"the details", "more details", "logo", []string{blob("more details"), blob("{}"), "manifests/stripe"}},
	} {
		h.puts = nil
		if err := c.ReplaceListed(t.Context(), at, []byte(tc.details), []byte(tc.logo), login); err != nil || !slices.Equal(h.puts, tc.sent) {
			t.Errorf("%s: %v, sent %q, want %q", tc.name, err, h.puts, tc.sent)
		}
	}
	var manifest struct {
		Layers []struct{ MediaType, Digest string }
	}
	if err := json.Unmarshal(h.stored["manifests/stripe"], &manifest); err != nil || len(manifest.Layers) != 2 ||
		manifest.Layers[0].Digest != pack.Digest([]byte("more details")) || manifest.Layers[1].Digest != pack.Digest([]byte("logo")) ||
		manifest.Layers[1].MediaType != "image/svg+xml" {
		t.Errorf("the image is %s (%v)", h.stored["manifests/stripe"], err)
	}
	if _, err := c.Published(t.Context(), at, login); err == nil || !strings.Contains(err.Error(), "not a module") {
		t.Errorf("looked up as a module it says %v", err)
	}
}

// A REPOSITORY ITS OWNER HASN'T OPENED YET is there for them and not for anybody
// else, and looking asks for no more than looking takes.
func TestAVersionIsSeenByWhoMaySeeIt(t *testing.T) {
	h := &harbour{t: t, stored: map[string][]byte{}}
	c := registry.Over(httpxtest.InProcess(t, h))
	acme, archive := registry.Login{User: "acme", Token: "secret"}, []byte("the package's bytes")
	if err := c.Push(t.Context(), stripe, archive, acme); err != nil {
		t.Fatal(err)
	}
	h.asked = nil
	later := stripe
	later.Version = "2.2.0"
	for _, tc := range []struct {
		name  string
		at    registry.Reference
		login registry.Login
		want  string
	}{
		{"its owner", stripe, acme, pack.Digest(archive)},
		{"anybody", stripe, registry.Login{}, ""},
		{"somebody else", stripe, registry.Login{User: "eve", Token: "secret"}, ""},
		{"its owner, a version not there", later, acme, ""},
	} {
		if got, err := c.Published(t.Context(), tc.at, tc.login); err != nil || got != tc.want {
			t.Errorf("%s sees %q (%v), want %q", tc.name, got, err, tc.want)
		}
	}
	if want := []string{"pull", "pull"}; !slices.Equal(h.asked, want) {
		t.Errorf("signed in for %q, want %q", h.asked, want)
	}
	h.stored["manifests/2.2.0"] = []byte(`{"layers":[{"digest":"a"},{"digest":"b"}]}`)
	if got, err := c.Published(t.Context(), later, acme); err == nil || !strings.Contains(err.Error(), "not a module") {
		t.Errorf("an image of two layers reads as %q (%v)", got, err)
	}
}

// SOME REGISTRIES TAKE THE LOGIN ITSELF, with no token between.
func TestARegistryWithoutTokensIsReadWithTheLogin(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	s := &shelf{answers: map[string]http.HandlerFunc{
		"/v2/acme/crewlet-stripe/manifests/2.1.0": func(w http.ResponseWriter, r *http.Request) {
			if user, password, _ := r.BasicAuth(); user != "acme" || password != "secret" {
				w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			manifest(digest, 1)(w, r)
		},
	}}
	for login, want := range map[registry.Login]string{{User: "acme", Token: "secret"}: digest, {User: "acme", Token: "old"}: "", {}: ""} {
		if got, err := client(t, s).Published(t.Context(), stripe, login); err != nil || got != want {
			t.Errorf("%q with %q sees %q (%v), want %q", login.User, login.Token, got, err, want)
		}
	}
}

func TestAPublishWithoutTheRightSignInSaysSo(t *testing.T) {
	for says, login := range map[string]registry.Login{
		"wants a sign-in":     {},
		"refused the sign-in": {User: "acme", Token: "wrong"},
	} {
		h := &harbour{t: t, stored: map[string][]byte{}}
		err := registry.Over(httpxtest.InProcess(t, h)).Push(t.Context(), stripe, []byte("x"), login)
		if err == nil || !strings.Contains(err.Error(), says) || len(h.puts) != 0 {
			t.Errorf("as %q: %v, stored %q; want %q", login.User, err, h.puts, says)
		}
	}
}
