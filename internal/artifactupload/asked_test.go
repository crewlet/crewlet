package artifactupload_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/brandformat"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifacts/slideformat"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// firstAnswerLost is the domain's writes with the first write's answer lost
// to its caller after it landed, and every answer kept as the domain gave it.
type firstAnswerLost struct {
	artifactupload.Writes
	mu      sync.Mutex
	answers []statelog.Result
}

func (w *firstAnswerLost) kept(res statelog.Result, err error) error {
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answers = append(w.answers, res)
	if len(w.answers) == 1 {
		return errors.New("the write's answer was lost")
	}
	return nil
}

func (w *firstAnswerLost) Create(ctx context.Context, c artifactsdomain.Call,
	in artifactsdomain.CreateInput) (artifactsdomain.Published, error) {
	p, err := w.Writes.Create(ctx, c, in)
	if err = w.kept(p.Result, err); err != nil {
		return artifactsdomain.Published{}, err
	}
	return p, nil
}

func (w *firstAnswerLost) Publish(ctx context.Context, c artifactsdomain.Call,
	in artifactsdomain.PublishInput) (artifactsdomain.Published, error) {
	p, err := w.Writes.Publish(ctx, c, in)
	if err = w.kept(p.Result, err); err != nil {
		return artifactsdomain.Published{}, err
	}
	return p, nil
}

func (w *firstAnswerLost) AdoptBrand(ctx context.Context, c artifactsdomain.Call,
	in artifactsdomain.BrandAdoptInput) (artifactsdomain.Written, error) {
	written, err := w.Writes.AdoptBrand(ctx, c, in)
	if err = w.kept(written.Result, err); err != nil {
		return artifactsdomain.Written{}, err
	}
	return written, nil
}

// loneNode is the domain's reads on a fleet of one data node, whose own copy
// is the log's end, so a linearizable read is answered from it.
type loneNode struct{ artifactupload.Reads }

func (r loneNode) Artifact(ctx context.Context, id artifacts.ID, fresh statelog.Freshness) (
	artifactsdomain.Head, statelog.Position, error) {
	fresh.Level = statelog.ReadStale
	return r.Reads.Artifact(ctx, id, fresh)
}

// A RETRY AFTER AN UNKNOWN OUTCOME IS THE SAME OPERATION: a keyed write lands
// and loses its answer, and the retry of the same request runs again, collapsed
// by the state log into the first's result, never a second artifact, version
// or adoption. Four retries compose another input: a forced publish's file is
// one the head it moved carries, a tool's, from its intent, too (also past its
// upload's window), and a deck's brand moved between. They tell a name taken
// from what was asked from one taken from the input; the create and the
// adoption compose the same input again on this build, and hold the rest.
//
// Mutation: derive the domain's keyed operation from the composed input, plan
// a keyed intent before answering it, or refuse a claimed upload's intent
// past its window.
func TestARetryAfterAnUnknownOutcomeIsTheSameOperation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// made is what the attempts write to, made before them.
		made    func(h *harness) artifacts.ID
		attempt func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID) error
		// between, where set, runs between the attempts.
		between func(h *harness)
	}{
		{"a create", func(*harness) artifacts.ID { return artifacts.ID{} },
			func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, _ artifacts.ID) error {
				_, _, err := node.Create(h.t.Context(), k, artifactupload.CreateRequest{
					Kind: artifacts.KindHTML, Title: "A page", Owner: "ada", OwnerKind: k.Authority.Actor.Kind,
					Entry: "index.html", Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte(page)}}})
				return err
			}, nil},
		{"a forced publish", func(h *harness) artifacts.ID {
			return h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
		}, func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID) error {
			_, _, err := node.Publish(h.t.Context(), k, artifactupload.PublishRequest{Artifact: id,
				Base: 1, Force: true, Mode: manifest.ModePatch,
				Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}})
			return err
		}, nil},
		{"a forced publish from its intent", func(h *harness) artifacts.ID {
			return h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
		}, func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID) error {
			return publishAsATool(h, node, k, id, map[string]string{"notes.txt": "notes"})
		}, nil},
		{"a tool's publish retried past its upload's window", func(h *harness) artifacts.ID {
			return h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
		}, func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID) error {
			return publishAsATool(h, node, k, id, map[string]string{"notes.txt": "notes"})
		}, func(h *harness) { h.clock.advance(objstore.PresignTerm(int64(len("notes"))) + time.Second) }},
		{"a create begun in a brand that moved", func(h *harness) artifacts.ID {
			h.adopt(h.t)
			return artifacts.ID{}
		}, func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, _ artifacts.ID) error {
			_, _, err := node.Create(h.t.Context(), k, artifactupload.CreateRequest{Kind: artifacts.KindSlides,
				Title: "Board review", Owner: "ada", OwnerKind: k.Authority.Actor.Kind, Starter: true,
				Deck: &slideformat.Plan{Theme: slideformat.BrandTheme}})
			return err
		}, func(h *harness) {
			font := brandFont("bold, recut")
			obj, err := h.objects.Put(h.t.Context(), bytes.NewReader(font), int64(len(font)),
				objstore.PutMeta{ContentType: "font/woff2"})
			if err != nil {
				h.t.Fatal(err)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			moved := *h.adopted
			moved.KitVersion++
			moved.Files = slices.Clone(moved.Files)
			for i, f := range moved.Files {
				if f.Slot == string(brandformat.FontFileSlot(brandformat.SlotFontHeading, 0)) {
					moved.Files[i].Object = obj
				}
			}
			h.adopted = &moved
		}},
		{"an adoption", func(h *harness) artifacts.ID {
			kit, err := createKit(h, kitFiles(h.t, "#111111"))
			if err != nil {
				h.t.Fatal(err)
			}
			return kit.Artifact
		}, func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID) error {
			_, err := node.AdoptBrand(h.t.Context(), k, id, 1)
			return err
		}, nil},
	} {
		name, made, attempt, between := c.name, c.made, c.attempt, c.between
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, options{})
			lost := &firstAnswerLost{Writes: h.deps.Writes}
			deps := h.deps
			deps.Writes, deps.Reads = lost, loneNode{Reads: h.deps.Reads}
			node, err := artifactupload.New(deps)
			if err != nil {
				t.Fatal(err)
			}
			id := made(h)
			k := h.person("ada", h.opKey("lost"))
			if err := attempt(h, node, k, id); err == nil {
				t.Fatal("premise: the first attempt's answer was not lost")
			}
			if between != nil {
				between(h)
			}
			if err := attempt(h, node, k, id); err != nil {
				t.Fatalf("the retry answered %v", err)
			}
			lost.mu.Lock()
			defer lost.mu.Unlock()
			if len(lost.answers) != 2 || lost.answers[0].OpID != lost.answers[1].OpID || !lost.answers[1].Collapsed {
				t.Errorf("the domain answered %+v, want the retry collapsed into the first's operation", lost.answers)
			}
		})
	}
}

// publishAsATool publishes files to id the way an agent's tool does: an
// intent, its transfers, and the publish built from its answer, each file
// carried where the intent said the artifact holds it, uploaded otherwise.
func publishAsATool(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID,
	files map[string]string) error {
	intent, err := node.Intend(h.t.Context(), k, id, declare(files))
	if err != nil {
		return err
	}
	for _, tr := range intent.Transfers {
		body := files[tr.Path]
		if err := node.Transfer(h.t.Context(), k, intent.Upload, tr.Path, strings.NewReader(body),
			int64(len(body))); err != nil && !errors.Is(err, artifactupload.ErrUploadConsumed) {
			return err
		}
	}
	var specs []artifactupload.FileSpec
	for p, body := range files {
		if slices.Contains(intent.Carried, p) {
			specs = append(specs, artifactupload.FileSpec{Path: p, Carry: objstore.HashOf([]byte(body))})
			continue
		}
		specs = append(specs, artifactupload.FileSpec{Path: p, Upload: true})
	}
	_, _, err = node.Publish(h.t.Context(), k, artifactupload.PublishRequest{Artifact: id, Base: 1, Force: true,
		Mode: manifest.ModePatch, Upload: intent.Upload, Files: specs})
	return err
}

// ANOTHER REQUEST UNDER A KEY IS ANOTHER OPERATION, DOWN TO ITS RECORDS: a
// publish's own reservation and the claim it holds on an upload are named by
// the key and what it asked, so a second request under the key, an inline
// publish after the first landed, gets its own version rather than the
// first's answer, and one naming the first's upload is refused it, told that
// a key names one publish.
//
// Mutation: name a run's records by its key alone (operationOf without the
// digest), or refuse the upload without naming the key (ErrKeyReused).
func TestAnotherRequestUnderAKeyIsAnotherOperation(t *testing.T) {
	t.Parallel()
	t.Run("an inline publish", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, options{})
		id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
		c := h.person("ada", h.opKey("publish"))
		publish := func(base int, notes string) (artifactsdomain.Published, error) {
			got, _, err := h.svc.Publish(t.Context(), c, artifactupload.PublishRequest{Artifact: id, Base: base,
				Mode: manifest.ModePatch, Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte(notes)}}})
			return got, err
		}
		if first, err := publish(1, "first notes"); err != nil || first.Number != 2 {
			t.Fatalf("the first request answered version %d, %v", first.Number, err)
		}
		second, err := publish(2, "second notes")
		if err != nil || second.Number != 3 {
			t.Fatalf("the second request under the key answered version %d, %v; want version 3", second.Number, err)
		}
		if got := h.file(h.version(id, 3), "notes.txt"); got != "second notes" {
			t.Errorf("version 3 holds %q, want the second request's notes", got)
		}
	})
	t.Run("an upload's claim", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, options{})
		id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
		c := h.person("ada", h.opKey("publish"))
		files := map[string]string{"notes.txt": "notes"}
		up := h.upload(c, id, files)
		req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
			Upload: up, Files: specs(files), Label: "first"}
		if first, _, err := h.svc.Publish(t.Context(), c, req); err != nil || first.Number != 2 {
			t.Fatalf("the first request answered version %d, %v", first.Number, err)
		}
		// ANOTHER PUBLISH OF THE SAME FILES, begun as a client begins one: an
		// intent under the key over them is answered with the first's upload.
		if again := h.upload(c, id, files); again != up {
			t.Fatalf("an intent under the key over the same files named upload %s, want the first's %s", again, up)
		}
		other := req
		other.Base, other.Label = 2, "second"
		got, _, err := h.svc.Publish(t.Context(), c, other)
		if !errors.Is(err, artifactupload.ErrKeyReused) || !errors.Is(err, artifactupload.ErrUploadConsumed) ||
			!strings.Contains(err.Error(), "under a new key") {
			t.Errorf("another request naming the first's upload answered version %d, %v; want the upload "+
				"refused as claimed under this key, naming a new key", got.Number, err)
		}
	})
}

// A TURN IS CHARGED FOR EACH KEYED OPERATION, BY WHAT IT ASKED: requests that
// differ under one operation key each land their own artifact or version, so
// each counts against the turn's bounds, in all and on one artifact; a retry
// of one of them is answered with what it landed and charged nothing.
//
// Mutation: charge a publish by its operation key alone (turnGuard.publish).
func TestATurnIsChargedForEachRequestUnderAKey(t *testing.T) {
	t.Parallel()
	t.Run("on one artifact", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, options{})
		id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
		k := h.agent("bot", "turn-1", h.opKey("publish"))
		publish := func(base, n int) (artifactsdomain.Published, error) {
			got, _, err := h.svc.Publish(t.Context(), k, artifactupload.PublishRequest{Artifact: id, Base: base,
				Mode: manifest.ModePatch, Files: []artifactupload.FileSpec{{Path: "n.txt",
					Inline: []byte(strconv.Itoa(n))}}})
			return got, err
		}
		charged(t, artifacts.TurnPublishesPerArtifact, "publishes_on_artifact", func(n int) (string, error) {
			got, err := publish(n+1, n)
			return "version " + strconv.Itoa(got.Number), err
		})
	})
	t.Run("in all", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, options{})
		k := h.agent("bot", "turn-1", h.opKey("create"))
		charged(t, artifacts.TurnPublishes, "publishes", func(n int) (string, error) {
			got, _, err := h.svc.Create(t.Context(), k, artifactupload.CreateRequest{Kind: artifacts.KindHTML,
				Title: "Page " + strconv.Itoa(n), Owner: "bot", OwnerKind: k.Authority.Actor.Kind,
				Entry: "index.html", Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte(page)}}})
			return "artifact " + got.Artifact.String(), err
		})
	})
}

// charged sends limit different requests under one key through send (its
// n-th, answering what identifies what it landed), each landing; the last
// again, answered as before; then one more, refused as quota what.
func charged(t *testing.T, limit int64, what string, send func(n int) (string, error)) {
	t.Helper()
	var last string
	for n := range int(limit) {
		got, err := send(n)
		if err != nil {
			t.Fatalf("request %d under the key: %v", n, err)
		}
		last = got
	}
	if got, err := send(int(limit) - 1); err != nil || got != last {
		t.Fatalf("a retry of the last request answered %s, %v; want what it landed, %s, charged nothing",
			got, err, last)
	}
	_, err := send(int(limit))
	var quota *artifactupload.TurnQuota
	if !errors.As(err, &quota) || quota.What != what {
		t.Errorf("request %d under the key in the turn answered %v, want it refused as %s", limit, err, what)
	}
}

// heardAsked is the domain's writes, keeping the digest each write sent.
type heardAsked struct {
	artifactupload.Writes
	mu    sync.Mutex
	asked []string
}

func (w *heardAsked) heard(asked string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, asked)
}

func (w *heardAsked) Create(ctx context.Context, c artifactsdomain.Call,
	in artifactsdomain.CreateInput) (artifactsdomain.Published, error) {
	w.heard(in.Asked)
	return w.Writes.Create(ctx, c, in)
}

func (w *heardAsked) Publish(ctx context.Context, c artifactsdomain.Call,
	in artifactsdomain.PublishInput) (artifactsdomain.Published, error) {
	w.heard(in.Asked)
	return w.Writes.Publish(ctx, c, in)
}

func (w *heardAsked) AdoptBrand(ctx context.Context, c artifactsdomain.Call,
	in artifactsdomain.BrandAdoptInput) (artifactsdomain.Written, error) {
	w.heard(in.Asked)
	return w.Writes.AdoptBrand(ctx, c, in)
}

// ONLY A KEYED WRITE SENDS WHAT IT ASKED: a data node of the older build in a
// rolling upgrade refuses an argument it does not declare, so an unkeyed
// create, publish, rollback or adoption, which no retry is named by, sends no
// digest and is served there; a keyed one sends its digest.
//
// Mutation: send the digest under no key.
func TestOnlyAKeyedWriteSendsWhatItAsked(t *testing.T) {
	t.Parallel()
	for name, keyed := range map[string]bool{"keyed": true, "unkeyed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, options{})
			kit, err := createKit(h, kitFiles(t, "#111111"))
			if err != nil {
				t.Fatal(err)
			}
			heard := &heardAsked{Writes: h.deps.Writes}
			deps := h.deps
			deps.Writes = heard
			node, err := artifactupload.New(deps)
			if err != nil {
				t.Fatal(err)
			}
			call := func(verb string) artifactsdomain.Call {
				if keyed {
					return h.person("ada", h.opKey(verb))
				}
				return h.person("ada", "")
			}
			created, _, err := node.Create(t.Context(), call("create"), artifactupload.CreateRequest{
				Kind: artifacts.KindHTML, Title: "A page", Owner: "ada", OwnerKind: call("").Authority.Actor.Kind,
				Entry: "index.html", Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte(page)}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := node.Publish(t.Context(), call("publish"), artifactupload.PublishRequest{
				Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
				Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := node.Publish(t.Context(), call("restore"), artifactupload.PublishRequest{
				Artifact: created.Artifact, Base: 2, RestoreFrom: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := node.AdoptBrand(t.Context(), call("adopt"), kit.Artifact, 1); err != nil {
				t.Fatal(err)
			}
			heard.mu.Lock()
			defer heard.mu.Unlock()
			if len(heard.asked) != 4 {
				t.Fatalf("the domain heard %d writes, want 4", len(heard.asked))
			}
			for i, asked := range heard.asked {
				if keyed && len(asked) != 64 || !keyed && asked != "" {
					t.Errorf("write %d sent the digest %q", i+1, asked)
				}
			}
		})
	}
}
