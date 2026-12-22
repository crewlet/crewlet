package engine_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// nobody is a credential resolver that resolves nobody: this case tests the
// origin's wiring, never a decision.
type nobody struct{}

func (nobody) Principal(context.Context, string) (iam.Principal, iam.Resolution) {
	return iam.Principal{}, iam.Anonymous
}

// AN ENGINE BUILT WITHOUT THE PAGE RUNTIME STILL SERVES ITS ARTIFACT ORIGIN,
// over both trees such a build embeds: no directory of the runtime at all, and
// its .gitignore alone. The runtime's address is a 404 there, never a failure
// to boot; what a publish and a frame say is internal/artifactupload's and
// internal/artifactserve's to test.
func TestTheArtifactOriginIsBuiltWithoutThePageRuntime(t *testing.T) {
	t.Parallel()
	boot := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
		b.API.ExternalURL = "http://127.0.0.1:8000"
		b.API.Artifacts = config.APIArtifacts{Host: "127.0.0.1", Port: 8001,
			ExternalURL: "http://127.0.0.1:8001"}
	})
	e := newEngine(t, engine.Options{Bootstrap: boot})
	for name, tree := range map[string]fstest.MapFS{
		"no directory":       {"artifacts/kit/0.1.0/kit.css": {Data: []byte(":root{}")}},
		"only its gitignore": {"artifacts/runtime/.gitignore": {Data: []byte("/1.0.0/\n")}},
	} {
		h, stop, err := engine.ArtifactOrigin(e, boot, nobody{}, tree)
		if err != nil {
			t.Errorf("%s: ArtifactOrigin: %v", name, err)
			continue
		}
		t.Cleanup(stop)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet,
			"http://127.0.0.1:8001/_crewlet/runtime/1.0.0/runtime.js", nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: the absent runtime answered %d", name, rec.Code)
		}
	}
}

// THE ARTIFACT ORIGIN IS BUILT OVER THIS ENGINE, from its own Tier A: it serves
// the embedded runtime from the tree's `artifacts/` directory, answers the API's
// paths with an empty 404, and this data node's copy comes to answer for its
// authorizations. The origin's behaviour is internal/artifactserve's to test.
func TestTheArtifactOriginIsBuiltOverTheEngine(t *testing.T) {
	t.Parallel()
	boot := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
		b.API.ExternalURL = "http://127.0.0.1:8000"
		b.API.Artifacts = config.APIArtifacts{Host: "127.0.0.1", Port: 8001,
			ExternalURL: "http://127.0.0.1:8001"}
	})
	e := newEngine(t, engine.Options{Bootstrap: boot})
	tree := fstest.MapFS{"artifacts/runtime/1.0.0/runtime.js": {Data: []byte("window.crewlet = {};")}}
	h, stop, err := engine.ArtifactOrigin(e, boot, nobody{}, tree)
	if err != nil {
		t.Fatalf("ArtifactOrigin: %v", err)
	}
	t.Cleanup(stop)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://127.0.0.1:8001/_crewlet/runtime/1.0.0/runtime.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "window.crewlet = {};" {
		t.Errorf("the embedded runtime answered %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://127.0.0.1:8001/health", nil))
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Errorf("/health on the artifact origin answered %d with %q", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(30 * time.Second)
	for !e.ArtifactsCopyServes(t.Context()) {
		if time.Now().After(deadline) {
			t.Fatal("this data node's artifacts copy never came to answer for its own reads")
		}
		time.Sleep(50 * time.Millisecond)
	}

	if _, _, err := engine.ArtifactServing(e, nil); err == nil {
		t.Error("the origin was built with no Tier A")
	}
	if _, _, err := engine.ArtifactServing(nil, boot); err == nil {
		t.Error("the origin was built with no engine to read the fleet's time from")
	}
	unset := *boot
	unset.API.Artifacts.ExternalURL = ""
	if _, _, err := engine.ArtifactOrigin(e, &unset, nobody{}, tree); err == nil {
		t.Error("the origin was built with no external URL to name its frames by")
	}
}
