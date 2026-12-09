package artifactupload_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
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

// A RETRY AFTER AN UNKNOWN OUTCOME IS THE SAME OPERATION: a keyed create, a
// forced publish and a brand's adoption land and lose their answer, and the
// retry of the same request runs again, the forced publish composing against
// the head its first attempt moved, where its file is now one the artifact
// holds and carries: another input. The domain names each by what it asked,
// so the retry is the first's operation, collapsed by the state log into the
// first's result, never a second artifact, version or adoption.
//
// Mutation: derive the domain's keyed operation from the composed input.
func TestARetryAfterAnUnknownOutcomeIsTheSameOperation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// made is what the attempts write to, made before them.
		made    func(h *harness) artifacts.ID
		attempt func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID) error
	}{
		{"a create", func(*harness) artifacts.ID { return artifacts.ID{} },
			func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, _ artifacts.ID) error {
				_, _, err := node.Create(h.t.Context(), k, artifactupload.CreateRequest{
					Kind: artifacts.KindHTML, Title: "A page", Owner: "ada", OwnerKind: k.Authority.Actor.Kind,
					Entry: "index.html", Files: []artifactupload.FileSpec{{Path: "index.html", Inline: []byte(page)}}})
				return err
			}},
		{"a forced publish", func(h *harness) artifacts.ID {
			return h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
		}, func(h *harness, node *artifactupload.Service, k artifactsdomain.Call, id artifacts.ID) error {
			_, _, err := node.Publish(h.t.Context(), k, artifactupload.PublishRequest{Artifact: id,
				Base: 1, Force: true, Mode: manifest.ModePatch,
				Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}})
			return err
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
		}},
	} {
		name, made, attempt := c.name, c.made, c.attempt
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
