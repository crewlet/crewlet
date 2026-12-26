package registry_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	unversioned := stripe
	unversioned.Version = ""
	s := &shelf{}
	if _, err := client(t, s).Resolve(t.Context(), unversioned); err == nil || len(s.requests()) != 0 {
		t.Errorf("an address without a version: %v, asked %v", err, s.requests())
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
	for name, answer := range map[string]http.HandlerFunc{
		"not there":              refuse(http.StatusNotFound, ""),
		"forbidden":              refuse(http.StatusForbidden, ""),
		"a password":             refuse(http.StatusUnauthorized, `Basic realm="x"`),
		"a token that won't do":  refuse(http.StatusUnauthorized, `Bearer realm="https://auth.example.com/token"`),
		"a refusal with no word": refuse(http.StatusUnauthorized, ""),
	} {
		t.Run(name, func(t *testing.T) {
			s := &shelf{answers: map[string]http.HandlerFunc{blobs + digest: answer, "/token": body(`{"token":"t"}`)}}
			if _, err := client(t, s).Fetch(t.Context(), stripe, digest); !errors.Is(err, registry.ErrNotFound) {
				t.Errorf("says %v, want %v", err, registry.ErrNotFound)
			}
			if n := len(s.requests()); n > 3 {
				t.Errorf("asked %d times", n)
			}
		})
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
