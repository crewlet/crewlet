package artifactupload_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/canvasformat"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/artifactupload/edits"
	"github.com/crewlet/crewlet/internal/artifactupload/lint"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/objstore"
)

const page = `<!doctype html><html><head><meta name="viewport" content="width=device-width">
<style>@media (prefers-color-scheme: dark) { body { background: #111 } }</style>
<script src="https://cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js"></script>
</head><body><h1>Quarterly plan</h1><button onclick="go()">Go</button>
<script>function go() { document.title = "go"; }</script></body></html>`

// A CREATE RUNS THE WHOLE PIPELINE: the page is linted (a nonce placeholder on
// every script, the CDN file copied into the version and the page pointing at
// the copy), its policy recorded on its entry, its text indexed, and the
// engine's own runtime pinned.
func TestACreateLintsCopiesAndPins(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	c := h.person("ada", h.opKey("create"))
	got := h.create(c, map[string]string{"index.html": page, "app.css": "body { margin: 0 }"})
	v := h.version(got.Artifact, 1)
	if v.Contract != artifacts.RuntimeContract {
		t.Errorf("the version pins %q, want the engine's own runtime", v.Contract)
	}
	stored := h.file(v, "index.html")
	if strings.Count(stored, artifacts.NoncePlaceholder) != 2 {
		t.Errorf("the stored page carries %d placeholders, want one per script:\n%s",
			strings.Count(stored, artifacts.NoncePlaceholder), stored)
	}
	copyPath := "_vendor/cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js"
	if !strings.Contains(stored, `src="`+copyPath+`"`) {
		t.Errorf("the page does not point at the version's copy:\n%s", stored)
	}
	if got := h.file(v, copyPath); got != "/* /npm/chart.js@4.4.1/dist/chart.umd.min.js */" {
		t.Errorf("the copy holds %q", got)
	}
	e, _ := manifest.EntryAt(v.Manifest, "index.html")
	if e.Script == nil || !e.Script.Nonced || len(e.Script.HandlerHashes) != 1 {
		t.Errorf("the entry's policy is %+v, want nonced with one handler", e.Script)
	}
	if _, ok := manifest.EntryAt(v.Manifest, "app.css"); !ok {
		t.Error("the stylesheet is not in the version")
	}
	if h.held() != 0 {
		t.Errorf("a create that landed leaves %d bytes held", h.held())
	}
	if n := h.unnamedBytes(); n != 0 {
		t.Errorf("a create that landed leaves %d bytes nothing names in the store", n)
	}
}

// AN EDIT APPLIES TO THE AUTHOR'S SOURCE OF THE BASE VERSION, the placeholders
// the linter wrote removed, and the result is linted again.
func TestAnEditAppliesToTheBaseVersionsSource(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	c := h.person("ada", h.opKey("create"))
	created := h.create(c, map[string]string{"index.html": page})
	next, report, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("publish")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Edits: []edits.Edit{{Old: `<script>function go()`, New: `<script>function go2()`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.Number != 2 {
		t.Fatalf("the edit published version %d", next.Number)
	}
	v := h.version(created.Artifact, 2)
	stored := h.file(v, "index.html")
	if !strings.Contains(stored, "<script"+lint.NonceAttr+">function go2()") {
		t.Fatalf("the edited page reads\n%s", stored)
	}
	if _, ok := manifest.EntryAt(v.Manifest, "_vendor/cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js"); !ok {
		t.Fatal("the page's copy of its CDN file was dropped by a patch")
	}
	_ = report
	if h.unnamedBytes() != 0 || h.held() != 0 {
		t.Fatalf("an edit leaves %d unnamed bytes and %d held", h.unnamedBytes(), h.held())
	}
}

// A RETRY OF A PUBLISH THAT LANDED IS ANSWERED WITH WHAT IT LANDED, and makes
// no second version.
func TestARetriedPublishIsAnsweredWithItsFirstOutcome(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	c := h.person("ada", h.opKey("publish"))
	up := h.upload(c, created.Artifact, map[string]string{"notes.txt": "first notes"})
	req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Upload: up, Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
	first, _, err := h.svc.Publish(t.Context(), c, req)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := h.svc.Publish(t.Context(), c, req)
	if err != nil {
		t.Fatalf("the retry was refused: %v", err)
	}
	if again.Number != first.Number || again.VersionID != first.VersionID {
		t.Fatalf("the retry answered version %d (%s), the first %d (%s)", again.Number,
			again.VersionID, first.Number, first.VersionID)
	}
	if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("other")), req); !errors.Is(err, artifactupload.ErrUploadConsumed) {
		t.Fatalf("another publish of a used upload answered %v", err)
	}
}

// A FILE THE ARTIFACT HOLDS IS CARRIED: the intent moves no byte for it, and
// the version names the object the artifact already held.
func TestAHeldFileIsCarriedNotUploaded(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")),
		map[string]string{"index.html": page, "data.json": `{"a":1}`})
	c := h.person("ada", h.opKey("publish"))
	intent, err := h.svc.Intend(t.Context(), c, created.Artifact,
		declare(map[string]string{"data.json": `{"a":1}`}))
	if err != nil {
		t.Fatal(err)
	}
	if intent.Upload != "" || !slices.Equal(intent.Carried, []string{"data.json"}) {
		t.Fatalf("the intent answered %+v, want data.json carried and nothing reserved", intent)
	}
	got, _, err := h.svc.Publish(t.Context(), c, artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModeWhole, Entry: "index.html",
		Files: []artifactupload.FileSpec{
			{Path: "index.html", From: 1},
			{Path: "data.json", Carry: objstore.HashOf([]byte(`{"a":1}`))},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	v1, v2 := h.version(created.Artifact, 1), h.version(created.Artifact, got.Number)
	a, _ := manifest.EntryAt(v1.Manifest, "data.json")
	b, _ := manifest.EntryAt(v2.Manifest, "data.json")
	if a.Object.Key != b.Object.Key || !b.Carried {
		t.Fatalf("data.json names %s (carried %v), want the held %s", b.Object.Key, b.Carried, a.Object.Key)
	}
	if _, ok := manifest.EntryAt(v2.Manifest, "_vendor/cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js"); !ok {
		t.Fatal("a carried page lost the copy of its CDN file in a whole publish")
	}
}

// A PUBLISH BASED ON A MOVED HEAD IS REFUSED WITH THE LIVE VERSION before any
// byte of its own is written.
func TestAPublishOnAMovedHeadIsRefusedWithTheLiveVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("p1")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch, Label: "one",
		Files: []artifactupload.FileSpec{{Path: "a.txt", Inline: []byte("a")}},
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("p2")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Edits: []edits.Edit{{Old: "Quarterly", New: "Annual"}},
	})
	var moved *artifactsdomain.VersionMoved
	if !errors.As(err, &moved) || moved.Head.HeadNumber != 2 || moved.Live.Number != 2 {
		t.Fatalf("a publish on a moved head answered %v", err)
	}
}

// THE RUNTIME CONTRACT IS RESOLVED AT PUBLISH: latest to the engine's own, an
// exact one this build does not serve refused as the author's to change, and a
// document kind pins none.
func TestTheRuntimeContractIsResolvedAtPublish(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	c := h.person("ada", h.opKey("create"))
	_, _, err := h.svc.Create(t.Context(), c, artifactupload.CreateRequest{
		Kind: artifacts.KindHTML, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "index.html",
		Contract: "9.9.9", Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte("<p>x</p>")}},
	})
	if !errors.Is(err, artifactupload.ErrContractUnknown) {
		t.Fatalf("an unknown contract answered %v", err)
	}
	_, _, err = h.svc.Create(t.Context(), h.person("ada", h.opKey("odd")), artifactupload.CreateRequest{
		Kind: artifacts.KindHTML, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "index.html",
		Contract: "1.0", Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte("<p>x</p>")}},
	})
	if !errors.Is(err, artifactupload.ErrContractUnknown) || !strings.Contains(err.Error(), "exact version") {
		t.Fatalf("a contract that is no exact version answered %v", err)
	}
	_, _, err = h.svc.Create(t.Context(), h.person("ada", h.opKey("md")), artifactupload.CreateRequest{
		Kind: artifacts.KindDoc, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "a.md",
		Contract: "latest", Files: []artifactupload.FileSpec{{Path: "a.md", Inline: []byte("# x")}},
	})
	if !errors.Is(err, artifactupload.ErrContractUnknown) {
		t.Fatalf("a doc pinning a runtime answered %v", err)
	}
	// A NATIVE KIND DECLARES NO CAPABILITY, named as such rather than as a
	// missing runtime: there is no page to grant one to.
	_, _, err = h.svc.Create(t.Context(), h.person("ada", h.opKey("mdcaps")), artifactupload.CreateRequest{
		Kind: artifacts.KindDoc, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "a.md",
		Capabilities: []artifacts.Capability{artifacts.CapabilityDB},
		Files:        []artifactupload.FileSpec{{Path: "a.md", Inline: []byte("# x")}},
	})
	if !errors.Is(err, artifactupload.ErrInvalid) || !strings.Contains(err.Error(), "declares no capabilities") {
		t.Fatalf("a doc declaring db answered %v", err)
	}
	got, _, err := h.svc.Create(t.Context(), h.person("ada", h.opKey("md2")), artifactupload.CreateRequest{
		Kind: artifacts.KindDoc, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "a.md",
		Files: []artifactupload.FileSpec{{Path: "a.md", Inline: []byte("# Notes on the plan")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v := h.version(got.Artifact, 1); v.Contract != "" {
		t.Fatalf("a doc version pins %q", v.Contract)
	}
}

// NO PAGE IS PUBLISHED WHOSE RUNTIME THIS ENGINE DOES NOT HOLD, one declaring
// nothing included: it would be stored and never shown. The refusal is the
// deployment's (ErrRuntimeMissing), comes before any finding of the linter's,
// which no rewrite would clear here, stores nothing, and leaves a document
// publishing. Every tree an engine built without its runtime embeds: no
// directory of a contract, the .gitignore alone, and an older contract, which is
// committed and which `latest` must never pin in silence.
func TestAnEngineWithoutThePageRuntimeRefusesEveryPage(t *testing.T) {
	t.Parallel()
	for name, tree := range map[string]fstest.MapFS{
		"no directory":       {},
		"only its gitignore": {".gitignore": {Data: []byte("/1.0.0/\n")}},
		"an older contract":  {"0.9.0/runtime.js": {Data: []byte("//")}},
	} {
		h := newHarness(t, options{runtimes: tree})
		for what, change := range map[string]func(*artifactupload.CreateRequest){
			"a page declaring nothing": func(*artifactupload.CreateRequest) {},
			"a page the linter refuses too": func(r *artifactupload.CreateRequest) {
				r.Files[0].Inline = []byte(`<script src="https://evil.example/x.js"></script>`)
			},
			"a page declaring db": func(r *artifactupload.CreateRequest) {
				r.Capabilities = []artifacts.Capability{artifacts.CapabilityDB}
			},
			"latest":           func(r *artifactupload.CreateRequest) { r.Contract = artifactupload.LatestContract },
			"its own, by name": func(r *artifactupload.CreateRequest) { r.Contract = artifacts.RuntimeContract },
			"a newer, by name": func(r *artifactupload.CreateRequest) { r.Contract = "999.0.0" },
			"a design's boards": func(r *artifactupload.CreateRequest) {
				r.Kind, r.Entry, r.Files, r.Starter = artifacts.KindDesign, "", nil, true
				r.Layout = &canvasformat.Layout{Boards: []canvasformat.LayoutBoard{{Title: "Home", W: 1440, H: 1024}}}
			},
		} {
			req := artifactupload.CreateRequest{
				Kind: artifacts.KindHTML, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "index.html",
				Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte("<p>x</p>")}},
			}
			change(&req)
			_, _, err := h.svc.Create(t.Context(), h.person("ada", h.opKey("page")), req)
			if !errors.Is(err, artifactupload.ErrRuntimeMissing) ||
				!strings.Contains(err.Error(), "built without the page runtime") {
				t.Errorf("%s: %s answered %v", name, what, err)
			}
		}
		if n := len(h.stored()) + len(h.named()); n != 0 {
			t.Errorf("%s: the refused pages left %d objects", name, n)
		}
		// THE DEPLOYMENT'S REFUSAL, so it spends the publish objective's
		// budget, as a full store's does.
		for _, e := range h.judged.take() {
			if e != (judgedEvent{objectives.PublishSuccess, false}) {
				t.Errorf("%s: a refused page was judged %+v", name, e)
			}
		}
		doc, _, err := h.svc.Create(t.Context(), h.person("ada", h.opKey("doc")), artifactupload.CreateRequest{
			Kind: artifacts.KindDoc, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "a.md",
			Files: []artifactupload.FileSpec{{Path: "a.md", Inline: []byte("# Notes on the plan")}},
		})
		if err != nil || doc.Number != 1 {
			t.Errorf("%s: a doc, which runs no runtime, answered version %d, %v", name, doc.Number, err)
		}
	}
}

// behindReads is a node whose copy holds no version yet.
type behindReads struct{ artifactupload.Reads }

func (behindReads) Version(context.Context, artifacts.ID, int) (artifactsdomain.Version, error) {
	return artifactsdomain.Version{}, artifactsdomain.ErrNotFound
}

// A RESTORE MAKES A NEW HEAD, so it is held to the runtime as a publish is, by
// the restored version's contract, and the head stays where it was. A document
// restores all the same. What the domain alone can answer is still its own: a
// version not kept, a head that moved, and the retry of a restore that landed.
//
// Mutations, red: ask only of a contract the request names; ask of the head's
// contract; ask before the base is known to be the head; refuse a version this
// node's copy lacks without asking the domain.
func TestARestoreIsHeldToTheRestoredVersionsRuntime(t *testing.T) {
	t.Parallel()
	const own, newer, older = artifacts.RuntimeContract, "999.0.0", "0.9.0"
	contracts := func(held ...string) fstest.MapFS {
		tree := fstest.MapFS{}
		for _, c := range held {
			tree[c+"/runtime.js"] = &fstest.MapFile{Data: []byte("//")}
		}
		return tree
	}
	h := newHarness(t, options{runtimes: contracts(own, newer, older)})
	node := func(held ...string) *artifactupload.Service {
		t.Helper()
		deps := h.deps
		var err error
		if deps.Runtimes, err = artifactupload.ReleasesIn(contracts(held...)); err != nil {
			t.Fatal(err)
		}
		svc, err := artifactupload.New(deps)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	// Versions 1 to 4 pin the engine's own contract, a newer, an older and its
	// own again, which is the head's.
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	for i, contract := range []string{newer, older, own} {
		if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("next")), artifactupload.PublishRequest{
			Artifact: id, Base: i + 1, Mode: manifest.ModePatch, Contract: contract,
			Files: []artifactupload.FileSpec{{Path: "a.txt", Inline: []byte(contract)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	restore := func(svc *artifactupload.Service, key string, base, from int) (artifactsdomain.Published, error) {
		got, _, err := svc.Publish(t.Context(), h.person("ada", key),
			artifactupload.PublishRequest{Artifact: id, Base: base, RestoreFrom: from})
		return got, err
	}
	h.judged.take()
	for what, c := range map[string]struct {
		node *artifactupload.Service
		from int
		says string
	}{
		"an unbuilt engine":                      {node(), 1, "built without the page runtime"},
		"an unbuilt engine holding an older one": {node(older), 1, "built without the page runtime"},
		"a node older than the version":          {node(own, older), 2, "upgrades this node"},
		"a contract no longer carried":           {node(own, newer), 3, "does not carry it"},
	} {
		_, err := restore(c.node, h.opKey("refused"), 4, c.from)
		if !errors.Is(err, artifactupload.ErrRuntimeMissing) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: restoring version %d answered %v, want one that says %q", what, c.from, err, c.says)
		}
		if got := h.judged.take(); !slices.Equal(got, []judgedEvent{{objectives.PublishSuccess, false}}) {
			t.Errorf("%s: the refused restore was judged %+v", what, got)
		}
	}
	unbuilt := node()
	if _, err := restore(unbuilt, h.opKey("gone"), 4, 77); !errors.Is(err, artifactsdomain.ErrNotFound) {
		t.Errorf("a version not kept answered %v", err)
	}
	var moved *artifactsdomain.VersionMoved
	if _, err := restore(unbuilt, h.opKey("moved"), 3, 1); !errors.As(err, &moved) || moved.Head.HeadNumber != 4 {
		t.Errorf("a restore based on version 3 answered %v, want the head at 4", err)
	}
	if got, err := restore(node(older), h.opKey("held"), 4, 3); err != nil || h.version(id, got.Number).Contract != older {
		t.Errorf("restoring a version whose contract the engine holds answered version %d, %v", got.Number, err)
	}
	deps := h.deps
	deps.Reads = behindReads{deps.Reads}
	behind, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = restore(behind, h.opKey("behind"), 5, 1); err != nil {
		t.Errorf("a version the domain keeps and this node's copy lacks answered %v", err)
	}
	key := h.opKey("landed")
	landed, err := restore(h.svc, key, 6, 1)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := restore(unbuilt, key, 6, 1); err != nil || again.Number != landed.Number {
		t.Errorf("the retry of the restore that landed version %d answered %d, %v", landed.Number, again.Number, err)
	}

	doc, _, err := unbuilt.Create(t.Context(), h.person("ada", h.opKey("doc")), artifactupload.CreateRequest{
		Kind: artifacts.KindDoc, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "a.md",
		Files: []artifactupload.FileSpec{{Path: "a.md", Inline: []byte("# Notes on the plan")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = unbuilt.Publish(t.Context(), h.person("ada", h.opKey("restore doc")),
		artifactupload.PublishRequest{Artifact: doc.Artifact, Base: 1, RestoreFrom: 1}); err != nil {
		t.Errorf("restoring a doc, which runs no runtime, answered %v", err)
	}
}

// A CONTRACT THE ENGINE STILL HOLDS IS PUBLISHED ON, built or not: an older
// one named exactly, and the one an artifact already pins.
func TestAnOlderContractTheEngineHoldsIsStillPublishedOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{runtimes: fstest.MapFS{"0.9.0/runtime.js": {Data: []byte("//")}}})
	got, _, err := h.svc.Create(t.Context(), h.person("ada", h.opKey("create")), artifactupload.CreateRequest{
		Kind: artifacts.KindHTML, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "index.html",
		Contract: "0.9.0", Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte("<p>x</p>")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	next, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("next")), artifactupload.PublishRequest{
		Artifact: got.Artifact, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte("<p>y</p>")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v := h.version(got.Artifact, next.Number); v.Contract != "0.9.0" {
		t.Errorf("the next version pins %q, want the contract the artifact is on", v.Contract)
	}
}

// A WEB FONT'S STYLESHEET IS COPIED WITH THE FONTS IT NAMES, each held to its
// format's bytes, and the copied stylesheet points at the copies.
func TestAStylesheetIsCopiedWithItsFonts(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	h.cdn.set("/css2", "text/css", "@font-face { font-family: Inter; "+
		"src: url(https://fonts.gstatic.com/s/inter/v13/inter.woff2) format('woff2'); }")
	h.cdn.set("/s/inter/v13/inter.woff2", "font/woff2", "wOF2"+strings.Repeat("\x00", 32))
	src := `<!doctype html><meta name="viewport" content="width=device-width">` +
		`<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Inter">` +
		`<style>@media (prefers-color-scheme: dark) { body { color: #eee } }</style><p>Fonts</p>`
	got := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": src})
	v := h.version(got.Artifact, 1)
	var css string
	for _, e := range v.Manifest.Files {
		if strings.HasPrefix(e.Path, "_vendor/fonts.googleapis.com/css2-") && strings.HasSuffix(e.Path, ".css") {
			css = h.file(v, e.Path)
			if !strings.Contains(h.file(v, "index.html"), `href="`+e.Path+`"`) {
				t.Errorf("the page does not point at %s:\n%s", e.Path, h.file(v, "index.html"))
			}
		}
	}
	if !strings.Contains(css, `url("../fonts.gstatic.com/s/inter/v13/inter.woff2")`) {
		t.Fatalf("the copied stylesheet reads %q", css)
	}
	if got := h.file(v, "_vendor/fonts.gstatic.com/s/inter/v13/inter.woff2"); !strings.HasPrefix(got, "wOF2") {
		t.Fatalf("the font copy holds %q", got)
	}

	// A FONT THAT IS NOT ONE is refused with the page.
	h.cdn.set("/s/inter/v14/inter.woff2", "font/woff2", "<html>not a font</html>")
	h.cdn.set("/css2", "text/css", "@font-face { src: url(https://fonts.gstatic.com/s/inter/v14/inter.woff2) }")
	_, _, err := h.svc.Create(t.Context(), h.person("ada", h.opKey("bad")), artifactupload.CreateRequest{
		Kind: artifacts.KindHTML, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "index.html",
		Files: []artifactupload.FileSpec{{Path: "index.html",
			Inline: []byte(`<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Other">`)}},
	})
	if !errors.Is(err, lint.ErrRefused) || !strings.Contains(err.Error(), "woff2") {
		t.Fatalf("a polyglot font answered %v", err)
	}
}

// A COPY NOTHING REFERENCES ANY MORE LEAVES THE VERSION: a page moved to
// another release of a library holds that release's copy and not the old one.
func TestACopyNothingReferencesLeavesTheVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	// THE SOURCE NAMES THE COPY: an edit moving the copy's own path to a
	// release the version does not hold is refused, the refusal saying to
	// name the CDN file instead.
	_, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("bump")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Edits: []edits.Edit{{Old: `chart.js@4.4.1`, New: `chart.js@4.4.2`}},
	})
	if !errors.Is(err, lint.ErrRefused) || !strings.Contains(err.Error(), "CDN file's own URL") {
		t.Fatalf("an edit pointing at a copy the version does not hold answered %v", err)
	}
	next, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("bump2")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "index.html",
			Inline: []byte(strings.ReplaceAll(page, "chart.js@4.4.1", "chart.js@4.4.2"))}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v := h.version(created.Artifact, next.Number)
	if _, ok := manifest.EntryAt(v.Manifest, "_vendor/cdn.jsdelivr.net/npm/chart.js@4.4.2/dist/chart.umd.min.js"); !ok {
		t.Fatal("the new release's copy is not in the version")
	}
	if _, ok := manifest.EntryAt(v.Manifest, "_vendor/cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js"); ok {
		t.Fatal("the old release's copy stayed in the version although nothing references it")
	}
}

// EVERY FILE'S REFUSALS ARE ANSWERED TOGETHER, so an author fixes the whole
// publish in one pass.
func TestEveryFilesRefusalsAreAnsweredTogether(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	_, _, err := h.svc.Create(t.Context(), h.person("ada", h.opKey("create")), artifactupload.CreateRequest{
		Kind: artifacts.KindHTML, Title: "x", Owner: "ada", OwnerKind: "human", Entry: "index.html",
		Files: []artifactupload.FileSpec{
			{Path: "index.html", Inline: []byte(`<script src="https://evil.example/a.js"></script>`)},
			{Path: "app.mjs", Inline: []byte(`import x from "https://esm.sh/x";`)},
		},
	})
	var refusal *lint.Refusal
	if !errors.As(err, &refusal) || len(refusal.Findings) != 2 {
		t.Fatalf("two refused files answered %v", err)
	}
	if len(h.stored()) != 0 {
		t.Fatalf("a refused create stored %d objects", len(h.stored()))
	}
}

// A VERSION'S TEXT IS READ BACK IN ITS AUTHOR'S FORM, a page of it cut at a
// character.
func TestSourceTextIsTheAuthorsForm(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	e, _ := manifest.EntryAt(h.version(created.Artifact, 1).Manifest, "index.html")
	text, complete, err := h.svc.SourceText(t.Context(), e, artifacts.MaxConflictEntryText)
	if err != nil || !complete {
		t.Fatalf("SourceText = complete %v, %v", complete, err)
	}
	if strings.Contains(string(text), artifacts.NoncePlaceholder) || !strings.Contains(string(text), "<script>function go()") {
		t.Fatalf("the source form reads\n%s", text)
	}
	cut, complete, err := h.svc.SourceText(t.Context(), e, 10)
	if err != nil || complete || len(cut) > 10 {
		t.Fatalf("a page of 10 bytes answered %q complete %v, %v", cut, complete, err)
	}
}
